package store_test

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/bcdy19/nonce-relayer/internal/testenv"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/jackc/pgx/v5"
)

// An instance that lost its lease (paused past the TTL, cut off from the database) must not hand out
// nonces or record transactions, even though it still believes it holds the signer.
func TestStaleLeaseIsFencedOff(t *testing.T) {
	url := testenv.SchemaURL(t)
	st := testenv.OpenStoreAt(t, url)
	ctx := context.Background()
	signer := common.HexToAddress("0x00000000000000000000000000000000000000a1")
	signers := []common.Address{signer}
	if err := st.AddSigner(ctx, signer, "signer-1"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"r1", "r2"} {
		if _, _, err := st.InsertRequest(ctx, store.NewRequest{IdempotencyKey: key, To: signer, Value: big.NewInt(1), GasLimit: 21000}); err != nil {
			t.Fatal(err)
		}
	}

	a, err := st.AcquireLease(ctx, "instance-a", time.Minute, signers)
	if err != nil || a == nil {
		t.Fatalf("acquire a: %v %v", a, err)
	}
	if again, _ := st.AcquireLease(ctx, "instance-b", time.Minute, signers); again != nil {
		t.Fatal("a held lease was handed out twice")
	}

	// instance-a stalls past its TTL and instance-b takes over.
	raw, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close(ctx)
	if _, err := raw.Exec(ctx, `UPDATE signers SET lease_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	b, err := st.AcquireLease(ctx, "instance-b", time.Minute, signers)
	if err != nil || b == nil {
		t.Fatalf("acquire b: %v %v", b, err)
	}
	if b.Epoch != a.Epoch+1 {
		t.Fatalf("epoch %d after takeover, want %d", b.Epoch, a.Epoch+1)
	}

	if _, err := st.AssignNext(ctx, *a); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("stale assign: %v, want ErrLeaseLost", err)
	}
	if err := st.RenewLease(ctx, *a, time.Minute); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("stale renew: %v, want ErrLeaseLost", err)
	}
	slot, err := st.AssignNext(ctx, *b)
	if err != nil || slot == nil || slot.Nonce != 0 {
		t.Fatalf("assign b: %+v %v", slot, err)
	}
	attempt := store.Attempt{Hash: crypto.Keccak256Hash([]byte("tx")), Raw: []byte{1}, Kind: "original",
		MaxFee: big.NewInt(2), Tip: big.NewInt(1), GasLimit: 21000}
	if _, err := st.AddAttempt(ctx, *a, slot.Nonce, attempt); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("stale attempt: %v, want ErrLeaseLost", err)
	}
	if _, err := st.AddAttempt(ctx, *b, slot.Nonce, attempt); err != nil {
		t.Fatal(err)
	}
	if problems, err := st.Check(ctx); err != nil || len(problems) > 0 {
		t.Fatalf("check: %v %v", problems, err)
	}
}

func TestIdempotencyKey(t *testing.T) {
	st := testenv.OpenStore(t)
	ctx := context.Background()
	req := store.NewRequest{IdempotencyKey: "order-1", To: common.HexToAddress("0x01"), Value: big.NewInt(5), Data: []byte{0xab}, GasLimit: 30000}
	id, created, err := st.InsertRequest(ctx, req)
	if err != nil || !created {
		t.Fatalf("first insert: %v %v", created, err)
	}
	req.GasLimit = 31000 // a fresh gas estimate does not make it a different request
	again, created, err := st.InsertRequest(ctx, req)
	if err != nil || created || again != id {
		t.Fatalf("same request again: id %d created %v err %v", again, created, err)
	}
	req.Value = big.NewInt(6)
	if _, _, err := st.InsertRequest(ctx, req); !errors.Is(err, store.ErrIdempotencyConflict) {
		t.Fatalf("different request, same key: %v", err)
	}
}

func TestCancelQueuedRequest(t *testing.T) {
	st := testenv.OpenStore(t)
	ctx := context.Background()
	id, _, err := st.InsertRequest(ctx, store.NewRequest{IdempotencyKey: "k", To: common.HexToAddress("0x01"), Value: big.NewInt(1), GasLimit: 21000})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CancelRequest(ctx, id); err != nil {
		t.Fatal(err)
	}
	r, err := st.GetRequest(ctx, id)
	if err != nil || r.Status != "cancelled" || r.CancelRequested {
		t.Fatalf("after cancel: %+v %v", r, err)
	}
	if err := st.CancelRequest(ctx, id); !errors.Is(err, store.ErrNotCancellable) {
		t.Fatalf("second cancel: %v", err)
	}
	if err := st.CancelRequest(ctx, id+100); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

// Several instances start at once and register the same signers. Every one of them must get through,
// even when their inserts of the same row race on the label index rather than the primary key.
func TestAddSignerConcurrently(t *testing.T) {
	st := testenv.OpenStoreAt(t, testenv.SchemaURL(t))
	ctx := context.Background()
	for round := range 30 {
		addr := common.BigToAddress(big.NewInt(int64(0xa000 + round)))
		label := "signer-" + addr.Hex()[36:]
		start := make(chan struct{})
		errs := make(chan error, 8)
		for range 8 {
			go func() {
				<-start
				errs <- st.AddSigner(ctx, addr, label)
			}()
		}
		close(start)
		for range 8 {
			if err := <-errs; err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
	}

	// A label already taken by another address is a real conflict, not a race.
	err := st.AddSigner(ctx, common.HexToAddress("0x00000000000000000000000000000000000000b1"), "signer-"+common.BigToAddress(big.NewInt(0xa000)).Hex()[36:])
	if err == nil {
		t.Fatal("a label used by another address was accepted")
	}
}
