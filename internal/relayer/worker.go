package relayer

import (
	"context"
	"errors"
	"log/slog"
	"math/big"
	"strings"
	"time"

	"github.com/bcdy19/nonce-relayer/internal/chain"
	"github.com/bcdy19/nonce-relayer/internal/signer"
	"github.com/bcdy19/nonce-relayer/internal/store"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/core/types"
)

// sendTimeout bounds one broadcast. A send that times out may still have reached the node, which is
// why the signed bytes are stored first and sending them again is harmless.
const sendTimeout = 10 * time.Second

// fillGas is the gas of a plain transfer, which is what a gap fill is.
const fillGas = 21000

// worker serves one signer while its instance holds the lease. One goroutine does everything for the
// signer, so its nonces are signed and sent in order.
type worker struct {
	r      *Relayer
	lease  store.Lease
	signer signer.Signer
	log    *slog.Logger
	cancel context.CancelFunc
	done   chan struct{}

	// missing holds, per nonce the chain shows as used without any of our receipts, the head block
	// at which that was first seen.
	missing map[uint64]uint64
	// resentAt is when a transaction the node had lost was sent again; the stuck clock restarts there.
	resentAt map[int64]time.Time
	// capped remembers slots whose replacement the fee cap blocks, so the warning is logged once.
	capped map[uint64]bool
	// head is the nonce next in line (the account nonce) and headSince when it became so. A
	// transaction is only stuck once it has been first in line for StuckAfter: waiting behind an
	// earlier nonce is not its fault, and a bump would not help it.
	head      uint64
	headSince time.Time
	// unfunded: the signer cannot pay for gas. No new nonces are handed out until needFunds arrive.
	unfunded  bool
	needFunds *big.Int
}

func (r *Relayer) startWorker(parent context.Context, lease store.Lease) *worker {
	ctx, cancel := context.WithCancel(parent)
	w := &worker{r: r, lease: lease, signer: r.signers[lease.Signer], cancel: cancel, done: make(chan struct{}),
		log:     r.log.With("signer", lease.Signer, "epoch", lease.Epoch),
		missing: map[uint64]uint64{}, resentAt: map[int64]time.Time{}, capped: map[uint64]bool{}}
	go w.run(ctx)
	return w
}

func (w *worker) stop() {
	w.cancel()
	<-w.done
}

func (w *worker) finished() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

func (w *worker) run(ctx context.Context) {
	defer close(w.done)
	if err := w.sync(ctx); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("worker could not start", "err", err)
		}
		return
	}
	t := time.NewTicker(w.r.cfg.Poll)
	defer t.Stop()
	for {
		err := w.tick(ctx)
		if errors.Is(err, store.ErrLeaseLost) {
			w.log.Warn("lease lost, worker stops")
			return
		}
		if err != nil && ctx.Err() == nil {
			w.log.Warn("worker round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (w *worker) sync(ctx context.Context) error {
	pending, err := w.r.chain.PendingNonceAt(ctx, w.lease.Signer)
	if err != nil {
		return err
	}
	next, err := w.r.st.SyncNonce(ctx, w.lease, pending)
	if err != nil {
		return err
	}
	w.log.Info("worker started", "nextNonce", next, "chainPending", pending)
	return nil
}

// round is what one tick knows about the chain.
type round struct {
	head *types.Header
	// used is the account nonce at the head: every nonce below it is in a block, none at or above it is.
	used uint64
	fees *feeQuote
	// funded is true in the round where the signer got enough funds back.
	funded bool
	// refused is set when the node refused a transaction sent in this round.
	refused bool
	// dropped is set when the node turned out to have lost the next transaction in line. The ones
	// behind it were usually lost with it (a node restart, a pool flush), so they are resent too.
	dropped bool
}

// tick follows the open slots and then hands out nonces to queued requests while there is room.
func (w *worker) tick(ctx context.Context) error {
	head, err := w.r.chain.HeaderByNumber(ctx, nil)
	if err != nil {
		return err
	}
	used, err := w.r.chain.NonceAt(ctx, w.lease.Signer, nil)
	if err != nil {
		return err
	}
	rd := &round{head: head, used: used, fees: &feeQuote{w: w, head: head}}
	if w.headSince.IsZero() || used != w.head {
		w.head, w.headSince = used, time.Now()
	}

	next, err := w.r.st.NextNonce(ctx, w.lease.Signer)
	if err != nil {
		return err
	}
	if used > next {
		// Nonces the relayer never handed out are used: the key signed elsewhere.
		w.log.Warn("chain nonce is ahead of the relayer; the key was used elsewhere", "chainNonce", used, "nextNonce", next)
		if _, err := w.r.st.AdvancePastExternal(ctx, w.lease, used); err != nil {
			return err
		}
	}
	if w.unfunded {
		balance, err := w.r.chain.BalanceAt(ctx, w.lease.Signer, nil)
		if err != nil {
			return err
		}
		if balance.Cmp(w.needFunds) >= 0 {
			w.log.Info("signer funded again", "balance", balance)
			w.unfunded, rd.funded = false, true
		}
	}

	slots, err := w.r.st.OpenSlots(ctx, w.lease.Signer)
	if err != nil {
		return err
	}
	inFlight := 0
	for i := range slots {
		sl := &slots[i]
		switch sl.State {
		case "assigned":
			// Handed out but never signed: the previous holder stopped in between.
			inFlight++
			if wantsFill(sl) {
				err = w.replace(ctx, sl, nil, rd, "fill")
			} else {
				err = w.signAndSend(ctx, sl, rd)
			}
		case "broadcast":
			inFlight++
			if sl.Nonce < used {
				err = w.findMined(ctx, sl, rd)
			} else {
				delete(w.missing, sl.Nonce)
				err = w.recover(ctx, sl, rd)
			}
		case "mined":
			err = w.followMined(ctx, sl, rd)
		}
		if err != nil {
			return err
		}
	}
	if w.unfunded {
		return nil
	}
	for inFlight < w.r.cfg.MaxInFlight {
		sl, err := w.r.st.AssignNext(ctx, w.lease)
		if err != nil || sl == nil {
			return err
		}
		inFlight++
		if err := w.signAndSend(ctx, sl, rd); err != nil {
			return err
		}
		// A refusal is looked at next round. Until then, do not stack more nonces behind it.
		if rd.refused {
			return nil
		}
	}
	return nil
}

// wantsFill: the slot's nonce must be used without its request (none, failed, or cancelled).
func wantsFill(sl *store.Slot) bool {
	return sl.Request == nil || sl.Request.CancelRequested || sl.Request.Status == "failed"
}

// recover decides what an unmined slot needs: a fill, a fee bump, a resend, or nothing yet.
func (w *worker) recover(ctx context.Context, sl *store.Slot, rd *round) error {
	a := sl.Latest()
	if wantsFill(sl) && a.Kind != "fill" {
		return w.replace(ctx, sl, a, rd, "fill")
	}
	switch a.LastResult {
	case chain.Rejected.String():
		if rd.funded {
			return w.resend(ctx, sl, a) // it may have been refused only for want of gas money
		}
		return w.handleRejected(ctx, sl, a, rd)
	case chain.FeeTooLow.String():
		return w.replace(ctx, sl, a, rd, nextKind(a))
	}

	if rd.dropped && (a.LastSentAt == nil || time.Since(*a.LastSentAt) > w.r.cfg.StuckAfter) {
		w.resentAt[a.ID] = time.Now()
		return w.resend(ctx, sl, a)
	}
	// The stuck clock starts at the latest of: the attempt was signed, it was sent again after the
	// node lost it, and (for the transaction first in line) it became first in line.
	since := a.CreatedAt
	if t, ok := w.resentAt[a.ID]; ok && t.After(since) {
		since = t
	}
	pricedOut := rd.head.BaseFee != nil && a.MaxFee.Cmp(rd.head.BaseFee) < 0
	first := sl.Nonce == rd.used
	if first && w.headSince.After(since) {
		since = w.headSince
	}
	if time.Since(since) > w.r.cfg.StuckAfter && (first || pricedOut) {
		// Next in line (or priced out) and still not mined. Does the node still have it?
		_, _, err := w.r.chain.TransactionByHash(ctx, a.Hash)
		if errors.Is(err, ethereum.NotFound) {
			w.log.Warn("node lost the transaction, sending it again", "nonce", sl.Nonce, "tx", a.Hash)
			if err := w.r.st.SignerEvent(ctx, w.lease, sl.Nonce, "dropped", map[string]any{"tx": a.Hash.Hex()}); err != nil {
				return err
			}
			w.resentAt[a.ID] = time.Now()
			rd.dropped = true
			return w.resend(ctx, sl, a)
		}
		if err != nil {
			return err
		}
		return w.replace(ctx, sl, a, rd, nextKind(a))
	}
	if a.LastSentAt == nil || time.Since(*a.LastSentAt) > w.r.cfg.Rebroadcast {
		return w.resend(ctx, sl, a)
	}
	return nil
}

func nextKind(a *store.Attempt) string {
	if a.Kind == "fill" {
		return "fill"
	}
	return "replacement"
}

// handleRejected reads a refusal that sending again will not fix. If the signer cannot even pay for
// the transaction's gas, the wallet is the problem: stop handing out nonces until it is funded. If it
// can, the request is the problem (its value is more than the wallet holds, its gas limit is
// impossible): fail it and use the nonce for a 0-ETH fill, so the nonces behind it are not stuck.
func (w *worker) handleRejected(ctx context.Context, sl *store.Slot, a *store.Attempt, rd *round) error {
	balance, err := w.r.chain.BalanceAt(ctx, w.lease.Signer, nil)
	if err != nil {
		return err
	}
	gasCost := new(big.Int).Mul(new(big.Int).SetUint64(a.GasLimit), a.MaxFee)
	if balance.Cmp(gasCost) < 0 {
		if !w.unfunded {
			w.log.Warn("signer cannot pay for gas; waiting for funds", "balance", balance, "needed", gasCost)
			if err := w.r.st.SignerEvent(ctx, w.lease, sl.Nonce, "signer_unfunded",
				map[string]any{"balance": balance.String(), "needed": gasCost.String()}); err != nil {
				return err
			}
		}
		w.unfunded, w.needFunds = true, gasCost
		return nil
	}
	if a.Kind == "fill" {
		// A funded signer's fill was refused: nothing sensible to change, so retry it now and then.
		if a.LastSentAt == nil || time.Since(*a.LastSentAt) > w.r.cfg.Rebroadcast {
			return w.resend(ctx, sl, a)
		}
		return nil
	}
	if strings.Contains(strings.ToLower(a.LastError), "insufficient funds") {
		// The refusal may predate a top-up: the balance read here can be newer than the node's answer.
		// If the signer now covers the whole transaction, send the same one again instead of failing it.
		var tx types.Transaction
		if err := tx.UnmarshalBinary(a.Raw); err != nil {
			return err
		}
		if balance.Cmp(tx.Cost()) >= 0 {
			return w.resend(ctx, sl, a)
		}
	}
	if sl.Request != nil && sl.Request.Status == "pending" {
		w.log.Warn("node refused the request's transaction; failing it and filling the nonce", "nonce", sl.Nonce,
			"request", sl.Request.ID, "err", a.LastError)
		if err := w.r.st.FailRequest(ctx, w.lease, sl.Nonce, sl.Request.ID, a.LastError); err != nil {
			return err
		}
	}
	return w.replace(ctx, sl, a, rd, "fill")
}

func (w *worker) signAndSend(ctx context.Context, sl *store.Slot, rd *round) error {
	tip, err := rd.fees.tip(ctx)
	if err != nil {
		return err
	}
	return w.signAttempt(ctx, sl, rd, "original", tip, rd.fees.maxFee(tip))
}

// replace signs a new attempt for the slot: a fee bump of the same transaction, or a 0-ETH fill.
// A node only swaps a pooled transaction for one that raises both the tip and the fee cap by at least
// 10%, so the new fees are the larger of that and what the chain asks for now.
func (w *worker) replace(ctx context.Context, sl *store.Slot, prev *store.Attempt, rd *round, kind string) error {
	tip, err := rd.fees.tip(ctx)
	if err != nil {
		return err
	}
	if prev == nil {
		return w.signAttempt(ctx, sl, rd, kind, tip, rd.fees.maxFee(tip))
	}
	minTip, minMax := plus10(prev.Tip), plus10(prev.MaxFee)
	tip = maxBig(tip, minTip)
	maxFee := maxBig(rd.fees.uncappedMaxFee(tip), minMax)
	if limit := w.r.cfg.MaxFee; limit != nil && maxFee.Cmp(limit) > 0 {
		maxFee = new(big.Int).Set(limit)
	}
	if maxFee.Cmp(minMax) < 0 || tip.Cmp(maxFee) > 0 {
		if !w.capped[sl.Nonce] {
			w.capped[sl.Nonce] = true
			w.log.Warn("fee cap blocks the replacement", "nonce", sl.Nonce, "needed", minMax, "cap", w.r.cfg.MaxFee)
			if err := w.r.st.SignerEvent(ctx, w.lease, sl.Nonce, "bump_capped",
				map[string]any{"needed": minMax.String(), "cap": w.r.cfg.MaxFee.String()}); err != nil {
				return err
			}
		}
		return nil
	}
	delete(w.capped, sl.Nonce)
	return w.signAttempt(ctx, sl, rd, kind, tip, maxFee)
}

// signAttempt signs, stores, then broadcasts one transaction for the slot.
func (w *worker) signAttempt(ctx context.Context, sl *store.Slot, rd *round, kind string, tip, maxFee *big.Int) error {
	inner := &types.DynamicFeeTx{ChainID: w.r.chainID, Nonce: sl.Nonce, GasTipCap: tip, GasFeeCap: maxFee}
	if kind == "fill" {
		self := w.lease.Signer
		inner.To, inner.Value, inner.Gas = &self, new(big.Int), fillGas
	} else {
		to := sl.Request.To
		inner.To, inner.Value, inner.Data, inner.Gas = &to, sl.Request.Value, sl.Request.Data, sl.Request.GasLimit
	}
	tx, err := w.signer.Sign(ctx, types.NewTx(inner))
	if err != nil {
		return err
	}
	raw, err := tx.MarshalBinary()
	if err != nil {
		return err
	}
	id, err := w.r.st.AddAttempt(ctx, w.lease, sl.Nonce, store.Attempt{
		Hash: tx.Hash(), Raw: raw, Kind: kind, MaxFee: maxFee, Tip: tip, GasLimit: tx.Gas()})
	if err != nil {
		return err
	}
	if kind != "original" {
		w.log.Info("replacement signed", "nonce", sl.Nonce, "kind", kind, "tx", tx.Hash(), "tip", tip, "maxFee", maxFee)
	}
	result, err := w.send(ctx, sl.Nonce, id, tx)
	if result == chain.Rejected || result == chain.FeeTooLow {
		rd.refused = true
	}
	return err
}

func (w *worker) resend(ctx context.Context, sl *store.Slot, a *store.Attempt) error {
	var tx types.Transaction
	if err := tx.UnmarshalBinary(a.Raw); err != nil {
		return err
	}
	_, err := w.send(ctx, sl.Nonce, a.ID, &tx)
	return err
}

func (w *worker) send(ctx context.Context, nonce uint64, attemptID int64, tx *types.Transaction) (chain.SendResult, error) {
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	err := w.r.chain.SendTransaction(sctx, tx)
	cancel()
	result := chain.Classify(err)
	errText := ""
	if err != nil {
		errText = err.Error()
		w.log.Info("broadcast answer", "nonce", nonce, "tx", tx.Hash(), "result", result, "err", err)
	}
	return result, w.r.st.MarkSent(ctx, w.lease, nonce, attemptID, tx.Hash(), result.String(), errText)
}

// findMined looks for the attempt that used the nonce, newest first since a replacement is the
// likelier winner. If none of ours shows up for ExternalAfterBlocks, something else used the nonce
// and the request goes back to the queue for a new one.
func (w *worker) findMined(ctx context.Context, sl *store.Slot, rd *round) error {
	for i := len(sl.Attempts) - 1; i >= 0; i-- {
		a := sl.Attempts[i]
		rcpt, err := w.r.chain.TransactionReceipt(ctx, a.Hash)
		if errors.Is(err, ethereum.NotFound) {
			continue
		}
		if err != nil {
			return err
		}
		delete(w.missing, sl.Nonce)
		return w.r.st.MarkMined(ctx, w.lease, sl.Nonce, a.Hash, rcpt.BlockNumber.Uint64(), rcpt.BlockHash, rcpt.Status)
	}
	head := rd.head.Number.Uint64()
	first, seen := w.missing[sl.Nonce]
	if !seen {
		w.missing[sl.Nonce] = head
		return nil
	}
	if head-first < w.r.cfg.ExternalAfterBlocks {
		return nil
	}
	delete(w.missing, sl.Nonce)
	w.log.Warn("nonce used by a transaction the relayer did not sign; requeueing the request", "nonce", sl.Nonce)
	return w.r.st.MarkExternal(ctx, w.lease, *sl)
}

// followMined confirms a slot once its block is deep enough, and puts it back if the block left the chain.
func (w *worker) followMined(ctx context.Context, sl *store.Slot, rd *round) error {
	if sl.Nonce >= rd.used {
		// The account nonce went back below this one: the block that held it is gone. This costs no
		// RPC call, so a reorg is noticed in the next round instead of at confirmation depth.
		w.log.Warn("account nonce fell below a mined transaction; its block left the chain", "nonce", sl.Nonce, "block", sl.MinedBlock)
		return w.r.st.Unmine(ctx, w.lease, sl.Nonce, sl.MinedBlock)
	}
	// Still used, but possibly by the same transaction in another block: compare the block hash
	// before confirming.
	head := rd.head
	depth := head.Number.Uint64() + 1 - sl.MinedBlock
	if head.Number.Uint64() < sl.MinedBlock || depth < w.r.cfg.Confirmations {
		return nil
	}
	hdr, err := w.r.chain.HeaderByNumber(ctx, new(big.Int).SetUint64(sl.MinedBlock))
	if err != nil {
		return err
	}
	if hdr.Hash() != sl.MinedBlockHash {
		w.log.Warn("block of a mined transaction left the chain", "nonce", sl.Nonce, "block", sl.MinedBlock)
		return w.r.st.Unmine(ctx, w.lease, sl.Nonce, sl.MinedBlock)
	}
	return w.r.st.Confirm(ctx, w.lease, *sl)
}

// feeQuote asks the node for the tip at most once per round, and only if something is signed.
type feeQuote struct {
	w    *worker
	head *types.Header
	tipV *big.Int
}

func (f *feeQuote) tip(ctx context.Context) (*big.Int, error) {
	if f.tipV == nil {
		tip, err := f.w.r.chain.SuggestGasTipCap(ctx)
		if err != nil {
			return nil, err
		}
		f.tipV = tip
	}
	return new(big.Int).Set(f.tipV), nil
}

// uncappedMaxFee is twice the base fee plus the tip, which survives several full blocks of base fee
// growth (12.5% each) before the transaction is priced out.
func (f *feeQuote) uncappedMaxFee(tip *big.Int) *big.Int {
	base := f.head.BaseFee
	if base == nil {
		base = new(big.Int)
	}
	return new(big.Int).Add(new(big.Int).Mul(base, big.NewInt(2)), tip)
}

// maxFee is uncappedMaxFee held to the configured cap; the tip is lowered to fit under it if needed.
func (f *feeQuote) maxFee(tip *big.Int) *big.Int {
	maxFee := f.uncappedMaxFee(tip)
	if limit := f.w.r.cfg.MaxFee; limit != nil && maxFee.Cmp(limit) > 0 {
		maxFee = new(big.Int).Set(limit)
	}
	if tip.Cmp(maxFee) > 0 {
		tip.Set(maxFee)
	}
	return maxFee
}

// plus10 is the smallest value a replacement must reach: 10% more, rounded up.
func plus10(v *big.Int) *big.Int {
	out := new(big.Int).Mul(v, big.NewInt(110))
	out.Add(out, big.NewInt(99))
	return out.Div(out, big.NewInt(100))
}

func maxBig(a, b *big.Int) *big.Int {
	if a.Cmp(b) >= 0 {
		return new(big.Int).Set(a)
	}
	return new(big.Int).Set(b)
}
