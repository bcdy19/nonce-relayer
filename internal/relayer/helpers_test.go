package relayer_test

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/chain"
	"github.com/bcdy19/nonce-relayer/internal/relayer"
	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/bcdy19/nonce-relayer/internal/testenv"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/ethereum/go-ethereum/params"
)

func ether(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(params.Ether)) }

type world struct {
	t       *testing.T
	url     string
	st      *store.Store
	sim     *simulated.Backend
	chain   *faulty
	chainID *big.Int
	keys    []*ecdsa.PrivateKey
	signers []signer.Signer
	bank    *ecdsa.PrivateKey // funded account that is not a relayer signer
}

// newWorld starts an in-process chain that mines a block every 50ms and registers one signer per
// balance in a fresh schema.
func newWorld(t *testing.T, balances ...*big.Int) *world {
	t.Helper()
	w := &world{t: t, bank: signer.DevKey("test-bank")}
	alloc := types.GenesisAlloc{crypto.PubkeyToAddress(w.bank.PublicKey): {Balance: ether(1000)}}
	for i, bal := range balances {
		key := signer.DevKey(fmt.Sprintf("test-signer-%d", i+1))
		w.keys = append(w.keys, key)
		alloc[crypto.PubkeyToAddress(key.PublicKey)] = types.Account{Balance: bal}
	}
	w.sim = simulated.NewBackend(alloc)
	t.Cleanup(func() { _ = w.sim.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	var mining sync.WaitGroup
	mining.Add(1)
	go func() {
		defer mining.Done()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				w.sim.Commit()
			}
		}
	}()
	t.Cleanup(func() { cancel(); mining.Wait() })

	w.chain = &faulty{Client: w.sim.Client(), swallow: map[uint64]bool{}, loseResponse: map[uint64]bool{}}
	var err error
	if w.chainID, err = w.chain.ChainID(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.url = testenv.SchemaURL(t)
	w.st = testenv.OpenStoreAt(t, w.url)
	for i, key := range w.keys {
		s := signer.NewLocal(key, w.chainID)
		w.signers = append(w.signers, s)
		if err := w.st.AddSigner(context.Background(), s.Address(), fmt.Sprintf("signer-%d", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func evenly(n int) []*big.Int {
	out := make([]*big.Int, n)
	for i := range out {
		out[i] = ether(1000)
	}
	return out
}

// start runs one relayer instance with its own database pool, like a separate process.
func (w *world) start(instance string, tweak func(*relayer.Config)) (stop func()) {
	w.t.Helper()
	st := testenv.OpenStoreAt(w.t, w.url)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cfg := relayer.Config{Instance: instance, LeaseTTL: 900 * time.Millisecond, Poll: 20 * time.Millisecond, Confirmations: 2}
	if tweak != nil {
		tweak(&cfg)
	}
	r := relayer.New(cfg, st, w.chain, w.chainID, w.signers, log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	var once sync.Once
	stop = func() { once.Do(func() { cancel(); <-done }) }
	w.t.Cleanup(stop)
	return stop
}

func (w *world) request(key string, value *big.Int) int64 {
	w.t.Helper()
	to := common.BytesToAddress(crypto.Keccak256([]byte(key))[:20])
	id, _, err := w.st.InsertRequest(context.Background(), store.NewRequest{IdempotencyKey: key, To: to, Value: value, GasLimit: 21000})
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *world) enqueue(from, n int) {
	w.t.Helper()
	for i := from; i < from+n; i++ {
		w.request(fmt.Sprintf("req-%d", i), big.NewInt(1))
	}
}

func (w *world) get(id int64) *store.Request {
	w.t.Helper()
	r, err := w.st.GetRequest(context.Background(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

// eventually polls cond until it holds or the timeout passes.
func (w *world) eventually(what string, timeout time.Duration, cond func() bool) {
	w.t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			w.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (w *world) waitStatus(id int64, status string) *store.Request {
	w.t.Helper()
	var r *store.Request
	w.eventually(fmt.Sprintf("request %d to be %s", id, status), 30*time.Second, func() bool {
		r = w.get(id)
		return r.Status == status
	})
	return r
}

// waitConfirmed waits until at least n requests are confirmed.
func (w *world) waitConfirmed(n int, timeout time.Duration) {
	w.t.Helper()
	w.eventually(fmt.Sprintf("%d confirmed requests", n), timeout, func() bool {
		counts, err := w.st.RequestCounts(context.Background())
		if err != nil {
			w.t.Fatal(err)
		}
		return counts["confirmed"] >= n
	})
}

// waitIdle waits until no signer has an open slot.
func (w *world) waitIdle() {
	w.t.Helper()
	w.eventually("all slots to close", 30*time.Second, func() bool {
		views, err := w.st.Signers(context.Background())
		if err != nil {
			w.t.Fatal(err)
		}
		for _, v := range views {
			if v.Open > 0 {
				return false
			}
		}
		return true
	})
}

// verify checks the database invariants and that every signer's nonce on chain matches the
// relayer's counter, i.e. every nonce handed out was used exactly once.
func (w *world) verify() []store.SignerView {
	w.t.Helper()
	ctx := context.Background()
	problems, err := w.st.Check(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, p := range problems {
		w.t.Error(p)
	}
	views, err := w.st.Signers(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, v := range views {
		onChain, err := w.chain.NonceAt(ctx, v.Address, nil)
		if err != nil {
			w.t.Fatal(err)
		}
		if onChain != v.NextNonce {
			w.t.Errorf("%s: chain nonce %d, relayer next nonce %d", v.Label, onChain, v.NextNonce)
		}
		if v.Open != 0 {
			w.t.Errorf("%s: %d slots still open", v.Label, v.Open)
		}
	}
	return views
}

// events returns the names of the timeline events of one signer's nonce.
func (w *world) events(signer common.Address, nonce uint64) []string {
	w.t.Helper()
	evs, err := w.st.SlotEvents(context.Background(), signer, nonce, 1000)
	if err != nil {
		w.t.Fatal(err)
	}
	var names []string
	for _, e := range evs {
		if e.Nonce == nonce {
			names = append(names, e.Event)
		}
	}
	return names
}

// sendDirect signs and sends a transfer outside the relayer, as if the key were used by another tool.
func (w *world) sendDirect(key *ecdsa.PrivateKey, nonce uint64, to common.Address, value *big.Int) {
	w.t.Helper()
	tx, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{ChainID: w.chainID, Nonce: nonce,
		GasTipCap: big.NewInt(params.GWei), GasFeeCap: big.NewInt(100 * params.GWei), Gas: 21000, To: &to, Value: value}),
		types.LatestSignerForChainID(w.chainID), key)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.sim.Client().SendTransaction(context.Background(), tx); err != nil {
		w.t.Fatal(err)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func minedKind(r *store.Request) string {
	for _, a := range r.Attempts {
		if r.MinedHash != nil && a.Hash == *r.MinedHash {
			return a.Kind
		}
	}
	return ""
}

// faulty wraps the chain client and injects the failures the relayer has to survive.
type faulty struct {
	chain.Client
	mu sync.Mutex
	// lowball makes the node look cheaper than it is (base fee 0, tip 1 wei), so the relayer signs
	// transactions the chain will not mine at the real base fee.
	lowball bool
	// swallow drops the send of that nonce before it reaches the node and reports a timeout.
	swallow map[uint64]bool
	// loseResponse lets the send of that nonce reach the node and then reports a timeout.
	loseResponse map[uint64]bool
}

var errTimeout = errors.New("Post \"http://node\": context deadline exceeded (Client.Timeout exceeded while awaiting headers)")

func (f *faulty) set(fn func(f *faulty)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *faulty) HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error) {
	h, err := f.Client.HeaderByNumber(ctx, number)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil && number == nil && f.lowball {
		h = types.CopyHeader(h)
		h.BaseFee = new(big.Int)
	}
	return h, err
}

func (f *faulty) SuggestGasTipCap(ctx context.Context) (*big.Int, error) {
	f.mu.Lock()
	low := f.lowball
	f.mu.Unlock()
	if low {
		return big.NewInt(1), nil
	}
	return f.Client.SuggestGasTipCap(ctx)
}

func (f *faulty) SendTransaction(ctx context.Context, tx *types.Transaction) error {
	f.mu.Lock()
	swallow, lose := f.swallow[tx.Nonce()], f.loseResponse[tx.Nonce()]
	delete(f.swallow, tx.Nonce())
	delete(f.loseResponse, tx.Nonce())
	f.mu.Unlock()
	if swallow {
		return errTimeout
	}
	if err := f.Client.SendTransaction(ctx, tx); err != nil {
		return err
	}
	if lose {
		return errTimeout
	}
	return nil
}
