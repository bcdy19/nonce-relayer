package store

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"
)

// Slot is one nonce handed out for a signer, with the request it carries (nil for a gap fill).
type Slot struct {
	Signer         common.Address
	Nonce          uint64
	State          string
	Epoch          int64
	Request        *SlotRequest
	MinedHash      *common.Hash
	MinedBlock     uint64
	MinedBlockHash common.Hash
	MinedStatus    uint64
	Attempts       []Attempt // oldest first
}

type SlotRequest struct {
	ID              int64
	To              common.Address
	Value           *big.Int
	Data            []byte
	GasLimit        uint64
	Status          string
	CancelRequested bool
}

type Attempt struct {
	ID         int64
	Hash       common.Hash
	Raw        []byte
	Kind       string
	MaxFee     *big.Int
	Tip        *big.Int
	GasLimit   uint64
	Broadcasts int
	LastSentAt *time.Time
	LastResult string // chain.SendResult of the last broadcast
	LastError  string
	CreatedAt  time.Time
}

// MinedAttempt is the attempt that is in a block, if any.
func (s *Slot) MinedAttempt() *Attempt {
	for i := range s.Attempts {
		if s.MinedHash != nil && s.Attempts[i].Hash == *s.MinedHash {
			return &s.Attempts[i]
		}
	}
	return nil
}

// Latest is the newest attempt, the one to rebroadcast.
func (s *Slot) Latest() *Attempt {
	if len(s.Attempts) == 0 {
		return nil
	}
	return &s.Attempts[len(s.Attempts)-1]
}

// SyncNonce lines the signer's next nonce up with the chain when the relayer has never used the
// signer: the wallet may have sent transactions before it was added. Returns the next nonce.
func (s *Store) SyncNonce(ctx context.Context, l Lease, chainPending uint64) (next uint64, err error) {
	err = s.fenced(ctx, l, true, func(tx pgx.Tx) error {
		var n int64
		err := tx.QueryRow(ctx, `UPDATE signers SET next_nonce = greatest(next_nonce, $2)
			WHERE address = $1 AND NOT EXISTS (SELECT 1 FROM nonce_slots WHERE signer = $1)
			RETURNING next_nonce`, l.Signer.Bytes(), int64(chainPending)).Scan(&n)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `SELECT next_nonce FROM signers WHERE address = $1`, l.Signer.Bytes()).Scan(&n)
		}
		next = uint64(n)
		return err
	})
	return next, err
}

// AssignNext takes the oldest queued request and gives it the signer's next nonce, all in one
// transaction: the nonce counter, the slot and the request move together or not at all. It returns
// nil when nothing is queued.
func (s *Store) AssignNext(ctx context.Context, l Lease) (*Slot, error) {
	var slot *Slot
	err := s.fenced(ctx, l, true, func(tx pgx.Tx) error {
		var req SlotRequest
		var to []byte
		var value string
		var gas int64
		err := tx.QueryRow(ctx, `SELECT id, to_address, value_wei::text, data, gas_limit FROM requests
			WHERE status = 'queued' ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&req.ID, &to, &value, &req.Data, &gas)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		req.To, req.GasLimit = common.BytesToAddress(to), uint64(gas)
		req.Value, _ = new(big.Int).SetString(value, 10)

		var nonce int64
		if err := tx.QueryRow(ctx, `UPDATE signers SET next_nonce = next_nonce + 1 WHERE address = $1 RETURNING next_nonce - 1`,
			l.Signer.Bytes()).Scan(&nonce); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO nonce_slots (signer, nonce, request_id, state, epoch) VALUES ($1, $2, $3, 'assigned', $4)`,
			l.Signer.Bytes(), nonce, req.ID, l.Epoch); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE requests SET status = 'pending', signer = $2, nonce = $3, updated_at = now() WHERE id = $1`,
			req.ID, l.Signer.Bytes(), nonce); err != nil {
			return err
		}
		if err := event(ctx, tx, l, uint64(nonce), "assigned", map[string]any{"request": req.ID, "epoch": l.Epoch}); err != nil {
			return err
		}
		slot = &Slot{Signer: l.Signer, Nonce: uint64(nonce), State: "assigned", Epoch: l.Epoch, Request: &req}
		return nil
	})
	return slot, err
}

// AddAttempt stores a signed transaction for a slot before it is broadcast.
func (s *Store) AddAttempt(ctx context.Context, l Lease, nonce uint64, a Attempt) (int64, error) {
	var id int64
	err := s.fenced(ctx, l, false, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO attempts (signer, nonce, tx_hash, raw_tx, kind, max_fee_wei, tip_wei, gas_limit, epoch)
			VALUES ($1, $2, $3, $4, $5, $6::numeric, $7::numeric, $8, $9) RETURNING id`,
			l.Signer.Bytes(), int64(nonce), a.Hash.Bytes(), a.Raw, a.Kind, a.MaxFee.String(), a.Tip.String(),
			int64(a.GasLimit), l.Epoch).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE nonce_slots SET state = 'broadcast', updated_at = now()
			WHERE signer = $1 AND nonce = $2 AND state = 'assigned'`, l.Signer.Bytes(), int64(nonce)); err != nil {
			return err
		}
		return event(ctx, tx, l, nonce, "signed", map[string]any{
			"tx": a.Hash.Hex(), "kind": a.Kind, "maxFee": a.MaxFee.String(), "tip": a.Tip.String()})
	})
	return id, err
}

// MarkSent records the outcome of one broadcast. It is an observation, not a decision, so it is
// written even by an instance that just lost the lease.
func (s *Store) MarkSent(ctx context.Context, l Lease, nonce uint64, attemptID int64, hash common.Hash, result, errText string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var lastErr *string
		if errText != "" {
			lastErr = &errText
		}
		if _, err := tx.Exec(ctx, `UPDATE attempts SET broadcasts = broadcasts + 1, last_sent_at = now(), last_result = $2, last_error = $3 WHERE id = $1`,
			attemptID, result, lastErr); err != nil {
			return err
		}
		detail := map[string]any{"tx": hash.Hex(), "result": result}
		if errText != "" {
			detail["error"] = errText
		}
		return event(ctx, tx, l, nonce, "sent", detail)
	})
}

// OpenSlots returns the slots of a signer that are not confirmed yet, lowest nonce first.
func (s *Store) OpenSlots(ctx context.Context, signer common.Address) ([]Slot, error) {
	rows, err := s.db.Query(ctx, `SELECT ns.nonce, ns.state, ns.epoch, ns.mined_hash, ns.mined_block, ns.mined_block_hash, ns.mined_status,
			r.id, r.to_address, r.value_wei::text, r.data, r.gas_limit, r.status, r.cancel_requested
		FROM nonce_slots ns LEFT JOIN requests r ON r.id = ns.request_id
		WHERE ns.signer = $1 AND ns.state IN ('assigned', 'broadcast', 'mined')
		ORDER BY ns.nonce`, signer.Bytes())
	if err != nil {
		return nil, err
	}
	var slots []Slot
	for rows.Next() {
		sl := Slot{Signer: signer}
		var nonce int64
		var minedHash, minedBlockHash, to, data []byte
		var minedBlock, gas, reqID *int64
		var minedStatus *int16
		var value, status *string
		var cancel *bool
		if err := rows.Scan(&nonce, &sl.State, &sl.Epoch, &minedHash, &minedBlock, &minedBlockHash, &minedStatus,
			&reqID, &to, &value, &data, &gas, &status, &cancel); err != nil {
			rows.Close()
			return nil, err
		}
		sl.Nonce = uint64(nonce)
		if minedHash != nil {
			h := common.BytesToHash(minedHash)
			sl.MinedHash = &h
			sl.MinedBlock = uint64(*minedBlock)
			sl.MinedBlockHash = common.BytesToHash(minedBlockHash)
			sl.MinedStatus = uint64(*minedStatus)
		}
		if reqID != nil {
			v, _ := new(big.Int).SetString(*value, 10)
			sl.Request = &SlotRequest{ID: *reqID, To: common.BytesToAddress(to), Value: v, Data: data, GasLimit: uint64(*gas),
				Status: *status, CancelRequested: *cancel}
		}
		slots = append(slots, sl)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	nonces := make([]uint64, len(slots))
	for i, sl := range slots {
		nonces[i] = sl.Nonce
	}
	attempts, err := s.attempts(ctx, s.db, signer, nonces)
	if err != nil {
		return nil, err
	}
	for i := range slots {
		slots[i].Attempts = attempts[slots[i].Nonce]
	}
	return slots, nil
}

// MarkMined records which attempt of the slot is in a block, and that block.
func (s *Store) MarkMined(ctx context.Context, l Lease, nonce uint64, hash common.Hash, block uint64, blockHash common.Hash, status uint64) error {
	return s.fenced(ctx, l, false, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE nonce_slots SET state = 'mined', mined_hash = $3, mined_block = $4, mined_block_hash = $5,
				mined_status = $6, updated_at = now() WHERE signer = $1 AND nonce = $2`,
			l.Signer.Bytes(), int64(nonce), hash.Bytes(), int64(block), blockHash.Bytes(), int16(status)); err != nil {
			return err
		}
		return event(ctx, tx, l, nonce, "mined", map[string]any{"tx": hash.Hex(), "block": block, "status": status})
	})
}

// Unmine puts a slot back to waiting after the block that held its transaction left the chain.
func (s *Store) Unmine(ctx context.Context, l Lease, nonce uint64, oldBlock uint64) error {
	return s.fenced(ctx, l, false, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE nonce_slots SET state = 'broadcast', mined_hash = NULL, mined_block = NULL,
				mined_block_hash = NULL, mined_status = NULL, updated_at = now() WHERE signer = $1 AND nonce = $2`,
			l.Signer.Bytes(), int64(nonce)); err != nil {
			return err
		}
		return event(ctx, tx, l, nonce, "reorged", map[string]any{"block": oldBlock})
	})
}

// Confirm closes a mined slot once its block is deep enough, and settles the request by what was
// mined: its own transaction (confirmed, or reverted if it failed; the nonce is used either way) or
// a 0-ETH fill (cancelled, or failed if the request had already failed).
func (s *Store) Confirm(ctx context.Context, l Lease, sl Slot) error {
	mined := sl.MinedAttempt()
	if mined == nil {
		return errors.New("confirm: mined hash is not one of the slot's attempts")
	}
	return s.fenced(ctx, l, false, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE nonce_slots SET state = 'confirmed', updated_at = now() WHERE signer = $1 AND nonce = $2`,
			l.Signer.Bytes(), int64(sl.Nonce)); err != nil {
			return err
		}
		if sl.Request != nil {
			if _, err := tx.Exec(ctx, `UPDATE requests SET updated_at = now(), status = CASE
					WHEN $2 = 'fill' THEN (CASE WHEN status = 'failed' THEN 'failed' ELSE 'cancelled' END)
					WHEN $3 THEN 'confirmed' ELSE 'reverted' END
				WHERE id = $1`, sl.Request.ID, mined.Kind, sl.MinedStatus == 1); err != nil {
				return err
			}
		}
		return event(ctx, tx, l, sl.Nonce, "confirmed", map[string]any{"tx": sl.MinedHash.Hex(), "block": sl.MinedBlock, "kind": mined.Kind})
	})
}

// FailRequest gives up on a request whose transaction the node refused for good. Its nonce still has
// to be used, so the slot stays open for a fill.
func (s *Store) FailRequest(ctx context.Context, l Lease, nonce uint64, requestID int64, reason string) error {
	return s.fenced(ctx, l, false, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE requests SET status = 'failed', error = $2, updated_at = now() WHERE id = $1 AND status = 'pending'`,
			requestID, reason); err != nil {
			return err
		}
		return event(ctx, tx, l, nonce, "request_failed", map[string]any{"request": requestID, "error": reason})
	})
}

// MarkExternal records that the chain used the nonce for a transaction the relayer never signed (the
// key was used somewhere else). The request loses the nonce and goes back to the queue.
func (s *Store) MarkExternal(ctx context.Context, l Lease, sl Slot) error {
	return s.fenced(ctx, l, false, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE nonce_slots SET state = 'external', request_id = NULL, updated_at = now()
			WHERE signer = $1 AND nonce = $2`, l.Signer.Bytes(), int64(sl.Nonce)); err != nil {
			return err
		}
		detail := map[string]any{}
		if sl.Request != nil {
			detail["request"] = sl.Request.ID
			if _, err := tx.Exec(ctx, `UPDATE requests SET status = 'queued', signer = NULL, nonce = NULL, updated_at = now()
				WHERE id = $1 AND status = 'pending'`, sl.Request.ID); err != nil {
				return err
			}
		}
		return event(ctx, tx, l, sl.Nonce, "external", detail)
	})
}

// AdvancePastExternal moves the counter up to the chain's nonce when transactions the relayer never
// signed used nonces it had not handed out yet. Those nonces get slots marked external, so the slots
// stay contiguous. Returns the new next nonce.
func (s *Store) AdvancePastExternal(ctx context.Context, l Lease, used uint64) (uint64, error) {
	var next int64
	err := s.fenced(ctx, l, true, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT next_nonce FROM signers WHERE address = $1`, l.Signer.Bytes()).Scan(&next); err != nil {
			return err
		}
		for ; next < int64(used); next++ {
			if _, err := tx.Exec(ctx, `INSERT INTO nonce_slots (signer, nonce, state, epoch) VALUES ($1, $2, 'external', $3)`,
				l.Signer.Bytes(), next, l.Epoch); err != nil {
				return err
			}
			if err := event(ctx, tx, l, uint64(next), "external", map[string]any{}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE signers SET next_nonce = $2 WHERE address = $1`, l.Signer.Bytes(), next)
		return err
	})
	return uint64(next), err
}

// NextNonce is the next nonce the relayer will hand out for the signer.
func (s *Store) NextNonce(ctx context.Context, signer common.Address) (uint64, error) {
	var n int64
	err := s.db.QueryRow(ctx, `SELECT next_nonce FROM signers WHERE address = $1`, signer.Bytes()).Scan(&n)
	return uint64(n), err
}

// SignerEvent records something about the signer as a whole on one of its slots' timelines.
func (s *Store) SignerEvent(ctx context.Context, l Lease, nonce uint64, name string, detail map[string]any) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return event(ctx, tx, l, nonce, name, detail) })
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s *Store) attempts(ctx context.Context, q querier, signer common.Address, nonces []uint64) (map[uint64][]Attempt, error) {
	out := map[uint64][]Attempt{}
	if len(nonces) == 0 {
		return out, nil
	}
	ns := make([]int64, len(nonces))
	for i, n := range nonces {
		ns[i] = int64(n)
	}
	rows, err := q.Query(ctx, `SELECT nonce, id, tx_hash, raw_tx, kind, max_fee_wei::text, tip_wei::text, gas_limit,
			broadcasts, last_sent_at, last_result, last_error, created_at
		FROM attempts WHERE signer = $1 AND nonce = ANY($2) ORDER BY id`, signer.Bytes(), ns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Attempt
		var nonce, gas int64
		var hash []byte
		var maxFee, tip string
		var lastResult, lastErr *string
		if err := rows.Scan(&nonce, &a.ID, &hash, &a.Raw, &a.Kind, &maxFee, &tip, &gas, &a.Broadcasts, &a.LastSentAt,
			&lastResult, &lastErr, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.Hash = common.BytesToHash(hash)
		a.MaxFee, _ = new(big.Int).SetString(maxFee, 10)
		a.Tip, _ = new(big.Int).SetString(tip, 10)
		a.GasLimit = uint64(gas)
		if lastResult != nil {
			a.LastResult = *lastResult
		}
		if lastErr != nil {
			a.LastError = *lastErr
		}
		out[uint64(nonce)] = append(out[uint64(nonce)], a)
	}
	return out, rows.Err()
}

func event(ctx context.Context, tx pgx.Tx, l Lease, nonce uint64, name string, detail map[string]any) error {
	body, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO slot_events (signer, nonce, event, detail, instance) VALUES ($1, $2, $3, $4, $5)`,
		l.Signer.Bytes(), int64(nonce), name, body, l.Owner)
	return err
}
