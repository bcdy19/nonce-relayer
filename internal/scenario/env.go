// Package scenario runs the relayer against the local Anvil chain and breaks things on purpose: fee
// spikes, a flushed mempool, reorgs, a key used elsewhere, a flaky RPC, an empty wallet. Each run uses
// its own database and its own signer keys, checks the invariants at the end, and writes a report.
package scenario

import (
	"context"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/faultproxy"
	"github.com/bcdy19/nonce-relayer/internal/relayer"
	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/jackc/pgx/v5"
)

// Options are shared by every scenario.
type Options struct {
	DatabaseURL string // any database on the server; each scenario creates its own next to it
	RPCURL      string // Anvil
	Verbose     bool
}

// Env is one scenario run.
type Env struct {
	ctx     context.Context
	name    string
	opts    Options
	rpc     *rpc.Client       // Anvil, for anvil_* and evm_* calls
	eth     *ethclient.Client // Anvil, direct
	proxy   *faultproxy.Proxy // between the relayers and Anvil
	proxyAt string
	dbURL   string
	st      *store.Store
	chainID *big.Int
	signers []signer.Signer
	log     *slog.Logger
	report  *Report
	t0      time.Time
	seq     int
	stops   []func()
}

func newEnv(ctx context.Context, name string, opts Options, signers int) (*Env, error) {
	e := &Env{ctx: ctx, name: name, opts: opts, t0: time.Now()}
	var err error
	if e.rpc, err = rpc.DialContext(ctx, opts.RPCURL); err != nil {
		return nil, err
	}
	e.eth = ethclient.NewClient(e.rpc)
	if e.chainID, err = e.eth.ChainID(ctx); err != nil {
		return nil, err
	}
	if e.chainID.Uint64() != 31337 {
		return nil, fmt.Errorf("scenarios change the chain (base fee, mining, reorgs) and only run on the local Anvil chain, not chain %d", e.chainID)
	}
	if e.dbURL, err = freshDatabase(ctx, opts.DatabaseURL, "scenario_"+strings.ReplaceAll(name, "-", "_")); err != nil {
		return nil, err
	}
	if e.st, err = store.Open(ctx, e.dbURL); err != nil {
		return nil, err
	}
	if err := e.st.Migrate(ctx); err != nil {
		return nil, err
	}
	if err := e.st.BindChain(ctx, e.chainID.Uint64()); err != nil {
		return nil, err
	}

	// Keys of their own per scenario, so a scenario never inherits another one's pending transactions.
	for i := 1; i <= signers; i++ {
		label := fmt.Sprintf("signer-%d", i)
		s := signer.NewLocal(signer.DevKey("scenario/"+name+"/"+label), e.chainID)
		if err := e.SetBalance(s.Address(), ether(100)); err != nil {
			return nil, err
		}
		if err := e.st.AddSigner(ctx, s.Address(), label); err != nil {
			return nil, err
		}
		e.signers = append(e.signers, s)
	}

	e.proxy = faultproxy.New(opts.RPCURL)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: e.proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	e.stops = append(e.stops, func() { _ = srv.Close() })
	e.proxyAt = "http://" + ln.Addr().String()

	level := slog.LevelWarn
	if opts.Verbose {
		level = slog.LevelInfo
	}
	e.log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	e.report = &Report{Name: name, Started: e.t0, Signers: signers}
	return e, nil
}

// close stops the relayers and puts Anvil back the way the other scenarios expect it.
func (e *Env) close() {
	for i := len(e.stops) - 1; i >= 0; i-- {
		e.stops[i]()
	}
	ctx := context.Background()
	_ = e.rpc.CallContext(ctx, nil, "evm_setIntervalMining", 2)
	_ = e.rpc.CallContext(ctx, nil, "anvil_setNextBlockBaseFeePerGas", hexutil.EncodeBig(big.NewInt(params.GWei)))
	if e.st != nil {
		e.st.Close()
	}
	e.rpc.Close()
}

// relayerConfig is tuned for a 2-second block chain so a scenario finishes in a minute or so.
func (e *Env) relayerConfig(instance string) relayer.Config {
	return relayer.Config{Instance: instance, LeaseTTL: 5 * time.Second, Poll: 200 * time.Millisecond, Confirmations: 3,
		StuckAfter: 4 * time.Second, Rebroadcast: 10 * time.Second, ExternalAfterBlocks: 3}
}

// StartRelayer runs an instance in-process. Its RPC goes through the fault proxy.
func (e *Env) StartRelayer(cfg relayer.Config) error {
	st, err := store.Open(e.ctx, e.dbURL)
	if err != nil {
		return err
	}
	client, err := ethclient.DialContext(e.ctx, e.proxyAt)
	if err != nil {
		return err
	}
	r := relayer.New(cfg, st, client, e.chainID, e.signers, e.log)
	ctx, cancel := context.WithCancel(e.ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = r.Run(ctx) }()
	e.stops = append(e.stops, func() { cancel(); wg.Wait(); client.Close(); st.Close() })
	return nil
}

// Send queues n transfers of 1 wei and returns their ids.
func (e *Env) Send(n int) ([]int64, error) {
	ids := make([]int64, 0, n)
	for range n {
		e.seq++
		to := common.BigToAddress(big.NewInt(int64(0xc0de0000 + e.seq)))
		id, _, err := e.st.InsertRequest(e.ctx, store.NewRequest{IdempotencyKey: fmt.Sprintf("%s-%d-%d", e.name, e.t0.Unix(), e.seq),
			To: to, Value: big.NewInt(1), GasLimit: 21000})
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	e.report.Requests += n
	return ids, nil
}

// Step records what the scenario did, for the report.
func (e *Env) Step(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	e.report.Steps = append(e.report.Steps, step{At: time.Since(e.t0), Text: line})
	fmt.Printf("  %6.1fs  %s\n", time.Since(e.t0).Seconds(), line)
}

// Anvil calls a test RPC method on the chain directly (not through the proxy).
func (e *Env) Anvil(method string, args ...any) error {
	return e.rpc.CallContext(e.ctx, nil, method, args...)
}

func (e *Env) SetBalance(addr common.Address, wei *big.Int) error {
	return e.Anvil("anvil_setBalance", addr, hexutil.EncodeBig(wei))
}

// PauseMining stops block production; queued transactions stay in the pool.
func (e *Env) PauseMining() error { return e.Anvil("evm_setIntervalMining", 0) }

// ResumeMining goes back to a block every 2 seconds.
func (e *Env) ResumeMining() error { return e.Anvil("evm_setIntervalMining", 2) }

// Until polls cond every 200ms until it holds or the timeout passes.
func (e *Env) Until(what string, timeout time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := cond()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s", timeout, what)
		}
		select {
		case <-e.ctx.Done():
			return e.ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Broadcast waits until every request has at least one signed attempt.
func (e *Env) Broadcast(ids []int64) error {
	return e.Until("the requests to be sent", 30*time.Second, func() (bool, error) {
		for _, id := range ids {
			r, err := e.st.GetRequest(e.ctx, id)
			if err != nil {
				return false, err
			}
			if len(r.Attempts) == 0 || r.Attempts[len(r.Attempts)-1].Broadcasts == 0 {
				return false, nil
			}
		}
		return true, nil
	})
}

// Settled waits until no request is queued or pending and no slot is open.
func (e *Env) Settled(timeout time.Duration) error {
	err := e.Until("every request to settle", timeout, func() (bool, error) {
		counts, err := e.st.RequestCounts(e.ctx)
		if err != nil || counts["queued"]+counts["pending"] > 0 {
			return false, err
		}
		views, err := e.st.Signers(e.ctx)
		if err != nil {
			return false, err
		}
		for _, v := range views {
			if v.Open > 0 {
				return false, nil
			}
		}
		return true, nil
	})
	e.report.Settled = time.Since(e.t0)
	return err
}

// SlotsIn counts the slots in a state across all signers.
func (e *Env) SlotsIn(state string) (int, error) {
	n := 0
	for _, s := range e.signers {
		slots, err := e.st.OpenSlots(e.ctx, s.Address())
		if err != nil {
			return 0, err
		}
		for _, sl := range slots {
			if sl.State == state {
				n++
			}
		}
	}
	return n, nil
}

// freshDatabase drops and recreates a database next to the one in baseURL and returns its URL.
func freshDatabase(ctx context.Context, baseURL, name string) (string, error) {
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		return "", err
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", err
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}

func ether(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(params.Ether)) }

func gwei(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(params.GWei)) }
