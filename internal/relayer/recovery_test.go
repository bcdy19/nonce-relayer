package relayer_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/relayer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/crypto"
)

// A request the node refuses for good (its value is more than the wallet holds) must not leave its
// nonce empty: the request fails, the nonce carries a 0-ETH fill, and the requests behind it go through.
func TestRefusedRequestFailsAndItsNonceIsFilled(t *testing.T) {
	w := newWorld(t, ether(1))
	w.start("relayer-1", nil)
	before := w.request("before", big.NewInt(1))
	tooMuch := w.request("too-much", ether(5))
	after := w.request("after", big.NewInt(1))

	w.waitStatus(before, "confirmed")
	w.waitStatus(after, "confirmed")
	failed := w.waitStatus(tooMuch, "failed")
	w.waitIdle()
	w.verify()

	failed = w.get(tooMuch)
	if kind := minedKind(failed); kind != "fill" {
		t.Errorf("nonce %d was used by a %q attempt, want the fill", *failed.Nonce, kind)
	}
	if failed.Error == "" {
		t.Error("failed request has no error")
	}
	t.Logf("refused request: %s", failed.Error)
}

// A signer with no money for gas is a wallet problem, not a request problem: nothing may be failed,
// no new nonces handed out, and everything continues once the wallet is funded.
func TestUnfundedSignerWaitsForFunds(t *testing.T) {
	w := newWorld(t, new(big.Int))
	w.start("relayer-1", nil)
	ids := []int64{w.request("a", big.NewInt(1)), w.request("b", big.NewInt(1)), w.request("c", big.NewInt(1))}

	time.Sleep(time.Second)
	counts, err := w.st.RequestCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if counts["failed"] != 0 || counts["pending"] != 1 || counts["queued"] != 2 {
		t.Fatalf("while unfunded: %v, want 1 pending (the refused one) and 2 queued", counts)
	}

	w.sendDirect(w.bank, 0, w.signers[0].Address(), ether(1))
	for _, id := range ids {
		w.waitStatus(id, "confirmed")
	}
	w.waitIdle()
	w.verify()
	if !contains(w.events(w.signers[0].Address(), 0), "signer_unfunded") {
		t.Error("no signer_unfunded event on the timeline")
	}
}

// A transaction priced below the base fee sits in the pool forever. Once it is next in line for
// StuckAfter, the relayer replaces it with both fees raised by at least 10%.
func TestStuckTransactionIsReplacedWithHigherFees(t *testing.T) {
	w := newWorld(t, ether(10))
	w.chain.set(func(f *faulty) { f.lowball = true })
	w.start("relayer-1", func(c *relayer.Config) { c.StuckAfter = 300 * time.Millisecond })
	id := w.request("stuck", big.NewInt(1))
	w.eventually("the underpriced transaction to be sent", 10*time.Second, func() bool { return len(w.get(id).Attempts) > 0 })
	w.chain.set(func(f *faulty) { f.lowball = false })

	r := w.waitStatus(id, "confirmed")
	w.verify()
	if len(r.Attempts) < 2 {
		t.Fatalf("%d attempts, want a replacement", len(r.Attempts))
	}
	first, mined := r.Attempts[0], r.Attempts[len(r.Attempts)-1]
	if minedKind(r) != "replacement" {
		t.Errorf("mined attempt is %q, want a replacement", minedKind(r))
	}
	for i := 1; i < len(r.Attempts); i++ {
		prev, next := r.Attempts[i-1], r.Attempts[i]
		if next.Tip.Cmp(plus10(prev.Tip)) < 0 || next.MaxFee.Cmp(plus10(prev.MaxFee)) < 0 {
			t.Errorf("attempt %d did not raise both fees by 10%%: tip %s→%s, maxFee %s→%s", i, prev.Tip, next.Tip, prev.MaxFee, next.MaxFee)
		}
	}
	t.Logf("maxFeePerGas %s → %s wei over %d attempts", first.MaxFee, mined.MaxFee, len(r.Attempts))
}

// The send of nonce 1 never reaches the node and the response to nonce 3 is lost. Both look the same
// to the relayer (a timeout); it must neither skip a nonce nor send anything twice.
func TestLostSendAndLostResponse(t *testing.T) {
	w := newWorld(t, ether(10))
	w.chain.set(func(f *faulty) { f.swallow[1], f.loseResponse[3] = true, true })
	w.start("relayer-1", func(c *relayer.Config) { c.StuckAfter = 300 * time.Millisecond })
	w.enqueue(0, 6)
	w.waitConfirmed(6, 30*time.Second)
	w.waitIdle()
	w.verify()

	addr := w.signers[0].Address()
	if ev := w.events(addr, 1); !contains(ev, "dropped") {
		t.Errorf("nonce 1 timeline %v has no dropped event", ev)
	}
	r, err := w.st.GetRequest(context.Background(), 4) // request ids start at 1, so nonce 3 is request 4
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Attempts) != 1 {
		t.Errorf("nonce 3 has %d attempts; a lost response must not cause a new transaction", len(r.Attempts))
	}
}

// The key is used outside the relayer: once for a nonce the relayer had already signed (its own
// transaction never reached the node), once for a nonce it had not handed out yet. The request that
// lost its nonce is requeued and sent with a new one; the counter skips the used nonce.
func TestNonceUsedOutsideTheRelayer(t *testing.T) {
	w := newWorld(t, ether(10))
	w.start("relayer-1", func(c *relayer.Config) { c.StuckAfter, c.Rebroadcast = time.Minute, time.Minute })
	w.waitStatus(w.request("r0", big.NewInt(1)), "confirmed")
	w.waitStatus(w.request("r1", big.NewInt(1)), "confirmed")

	w.chain.set(func(f *faulty) { f.swallow[2] = true })
	lost := w.request("r2", big.NewInt(1))
	w.eventually("r2 to be sent", 10*time.Second, func() bool { return len(w.get(lost).Attempts) > 0 })

	key := w.keys[0]
	self := crypto.PubkeyToAddress(key.PublicKey)
	w.sendDirect(key, 2, self, big.NewInt(0))
	w.sendDirect(key, 3, self, big.NewInt(0))

	r := w.waitStatus(lost, "confirmed")
	w.waitIdle()
	w.verify()
	if r.Nonce == nil || *r.Nonce != 4 {
		t.Errorf("requeued request got nonce %v, want 4", r.Nonce)
	}
	for _, n := range []uint64{2, 3} {
		if ev := w.events(self, n); !contains(ev, "external") {
			t.Errorf("nonce %d timeline %v has no external event", n, ev)
		}
	}
}

// Cancelling a request that already holds a nonce replaces its transaction with a 0-ETH fill.
func TestCancelPendingRequest(t *testing.T) {
	w := newWorld(t, ether(10))
	w.chain.set(func(f *faulty) { f.lowball = true })
	w.start("relayer-1", func(c *relayer.Config) { c.StuckAfter = time.Minute })
	id := w.request("cancel-me", big.NewInt(1))
	w.eventually("the request to be sent", 10*time.Second, func() bool { return len(w.get(id).Attempts) > 0 })

	// The original was signed at 1 wei and stays stuck; the fill is priced at the real fees.
	w.chain.set(func(f *faulty) { f.lowball = false })
	if err := w.st.CancelRequest(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	r := w.waitStatus(id, "cancelled")
	w.waitIdle()
	w.verify()
	if minedKind(r) != "fill" {
		t.Errorf("mined attempt is %q, want the fill", minedKind(r))
	}
	if err := w.st.CancelRequest(context.Background(), id); err != store.ErrNotCancellable {
		t.Errorf("cancelling a settled request: %v", err)
	}
}

func plus10(v *big.Int) *big.Int {
	out := new(big.Int).Mul(v, big.NewInt(110))
	out.Add(out, big.NewInt(99))
	return out.Div(out, big.NewInt(100))
}
