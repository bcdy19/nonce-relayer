// Package relayer runs the signer workers of one relayer instance. Instances share the signers through
// leases in Postgres: each instance holds about (signers / live instances) of them, a worker per held
// signer hands out that signer's nonces and follows them, and a signer whose holder disappears is
// picked up by another instance once the lease runs out.
package relayer

import (
	"context"
	"errors"
	"log/slog"
	"math/big"
	"sort"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/chain"
	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum/common"
)

type Config struct {
	Instance string
	// LeaseTTL is how long a lease lasts without renewal. Leases are renewed every LeaseTTL/3, so an
	// instance that stops is replaced after at most LeaseTTL.
	LeaseTTL time.Duration
	// Poll is how often a worker looks at its signer's slots and the queue.
	Poll time.Duration
	// Confirmations is how many blocks (including its own) a transaction needs before it counts.
	Confirmations uint64
	// MaxInFlight limits the unmined transactions per signer. Nodes keep only so many pending
	// transactions per account (geth guarantees 16), and a long chain behind a stuck one only grows.
	MaxInFlight int
	// Rebroadcast is how long an unmined transaction waits before its signed bytes are sent again.
	Rebroadcast time.Duration
	// StuckAfter is how long the next transaction in line may stay unmined before the relayer checks
	// whether the node still has it and, if so, replaces it with higher fees.
	StuckAfter time.Duration
	// ExternalAfterBlocks is how many blocks the chain may show a nonce as used, with none of our
	// receipts found, before the relayer decides someone else used it. Receipts can lag the nonce by
	// a block or two on a busy node, and deciding too early would send the request a second time.
	ExternalAfterBlocks uint64
	// MaxFee caps the fee per gas the relayer will sign. nil means no cap.
	MaxFee *big.Int
	// CrashOnStop leaves the leases held when Run returns, as if the process had died. Tests use it.
	CrashOnStop bool
}

func (c *Config) defaults() {
	if c.LeaseTTL == 0 {
		c.LeaseTTL = 10 * time.Second
	}
	if c.Poll == 0 {
		c.Poll = 200 * time.Millisecond
	}
	if c.Confirmations == 0 {
		c.Confirmations = 3
	}
	if c.MaxInFlight == 0 {
		c.MaxInFlight = 16
	}
	if c.Rebroadcast == 0 {
		c.Rebroadcast = 30 * time.Second
	}
	if c.StuckAfter == 0 {
		c.StuckAfter = 45 * time.Second
	}
	if c.ExternalAfterBlocks == 0 {
		c.ExternalAfterBlocks = 3
	}
}

type Relayer struct {
	cfg     Config
	st      *store.Store
	chain   chain.Client
	signers map[common.Address]signer.Signer
	addrs   []common.Address
	chainID *big.Int
	log     *slog.Logger
}

func New(cfg Config, st *store.Store, client chain.Client, chainID *big.Int, signers []signer.Signer, log *slog.Logger) *Relayer {
	cfg.defaults()
	r := &Relayer{cfg: cfg, st: st, chain: client, chainID: chainID, signers: map[common.Address]signer.Signer{}, log: log.With("instance", cfg.Instance)}
	for _, s := range signers {
		r.signers[s.Address()] = s
		r.addrs = append(r.addrs, s.Address())
	}
	sort.Slice(r.addrs, func(i, j int) bool { return r.addrs[i].Cmp(r.addrs[j]) < 0 })
	return r
}

// Run holds leases and runs workers until ctx is done, then stops the workers and releases the leases.
func (r *Relayer) Run(ctx context.Context) error {
	workers := map[common.Address]*worker{}
	defer func() {
		for _, w := range workers {
			w.stop()
			if !r.cfg.CrashOnStop {
				_ = r.st.ReleaseLease(context.Background(), w.lease)
			}
		}
	}()
	tick := time.NewTicker(r.cfg.LeaseTTL / 3)
	defer tick.Stop()
	for {
		if err := r.balance(ctx, workers); err != nil && ctx.Err() == nil {
			r.log.Warn("lease round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// balance renews the held leases, drops the ones lost, sheds signers above the fair share and takes
// free ones up to it.
func (r *Relayer) balance(ctx context.Context, workers map[common.Address]*worker) error {
	share, err := r.st.Heartbeat(ctx, r.cfg.Instance, r.cfg.LeaseTTL, r.addrs)
	if err != nil {
		return err
	}
	for addr, w := range workers {
		if w.finished() {
			delete(workers, addr)
			continue
		}
		if err := r.st.RenewLease(ctx, w.lease, r.cfg.LeaseTTL); err != nil {
			if !errors.Is(err, store.ErrLeaseLost) {
				return err
			}
			r.log.Warn("lease lost", "signer", addr, "epoch", w.lease.Epoch)
			w.stop()
			delete(workers, addr)
		}
	}
	for len(workers) > share {
		w := workers[highest(workers)]
		w.stop()
		if err := r.st.ReleaseLease(ctx, w.lease); err != nil {
			return err
		}
		r.log.Info("lease released", "signer", w.lease.Signer, "epoch", w.lease.Epoch)
		delete(workers, w.lease.Signer)
	}
	for len(workers) < share {
		lease, err := r.st.AcquireLease(ctx, r.cfg.Instance, r.cfg.LeaseTTL, r.addrs)
		if err != nil || lease == nil {
			return err
		}
		r.log.Info("lease acquired", "signer", lease.Signer, "epoch", lease.Epoch)
		workers[lease.Signer] = r.startWorker(ctx, *lease)
	}
	return nil
}

func highest(workers map[common.Address]*worker) common.Address {
	var top common.Address
	for addr := range workers {
		if addr.Cmp(top) > 0 {
			top = addr
		}
	}
	return top
}
