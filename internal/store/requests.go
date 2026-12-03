package store

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"
)

// ErrIdempotencyConflict means the key was already used for a different transaction.
var ErrIdempotencyConflict = errors.New("idempotency key already used for a different request")

// ErrNotFound means no row matched.
var ErrNotFound = errors.New("not found")

type NewRequest struct {
	IdempotencyKey string
	To             common.Address
	Value          *big.Int
	Data           []byte
	GasLimit       uint64
}

type Request struct {
	ID       int64
	Key      string
	To       common.Address
	Value    *big.Int
	Data     []byte
	GasLimit uint64
	Status   string
	Signer   *common.Address
	Nonce    *uint64
	Error    string
	// CancelRequested: the caller asked to cancel after the request got a nonce.
	CancelRequested bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
	// Filled by GetRequest: the slot's attempts and the mined one, if any.
	Attempts  []Attempt
	MinedHash *common.Hash
}

// InsertRequest queues a request. If the key was used before for the same destination, value and
// data, it returns the earlier request with created=false; for anything else it fails.
func (s *Store) InsertRequest(ctx context.Context, r NewRequest) (id int64, created bool, err error) {
	if r.Data == nil {
		r.Data = []byte{}
	}
	err = s.db.QueryRow(ctx, `INSERT INTO requests (idempotency_key, to_address, value_wei, data, gas_limit)
		VALUES ($1, $2, $3::numeric, $4, $5)
		ON CONFLICT (idempotency_key) DO NOTHING RETURNING id`,
		r.IdempotencyKey, r.To.Bytes(), r.Value.String(), r.Data, int64(r.GasLimit)).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	var to, data []byte
	var value string
	if err := s.db.QueryRow(ctx, `SELECT id, to_address, value_wei::text, data FROM requests WHERE idempotency_key = $1`,
		r.IdempotencyKey).Scan(&id, &to, &value, &data); err != nil {
		return 0, false, err
	}
	if !bytes.Equal(to, r.To.Bytes()) || value != r.Value.String() || !bytes.Equal(data, r.Data) {
		return 0, false, ErrIdempotencyConflict
	}
	return id, false, nil
}

// GetRequest returns a request with the attempts of its current slot.
func (s *Store) GetRequest(ctx context.Context, id int64) (*Request, error) {
	var r Request
	var to, signer []byte
	var value string
	var gas int64
	var nonce *int64
	var errText *string
	var mined []byte
	err := s.db.QueryRow(ctx, `SELECT r.id, r.idempotency_key, r.to_address, r.value_wei::text, r.data, r.gas_limit,
			r.status, r.signer, r.nonce, r.error, r.cancel_requested, r.created_at, r.updated_at, ns.mined_hash
		FROM requests r LEFT JOIN nonce_slots ns ON ns.signer = r.signer AND ns.nonce = r.nonce
		WHERE r.id = $1`, id).Scan(&r.ID, &r.Key, &to, &value, &r.Data, &gas, &r.Status, &signer, &nonce,
		&errText, &r.CancelRequested, &r.CreatedAt, &r.UpdatedAt, &mined)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.To = common.BytesToAddress(to)
	r.Value, _ = new(big.Int).SetString(value, 10)
	r.GasLimit = uint64(gas)
	if errText != nil {
		r.Error = *errText
	}
	if signer != nil {
		a := common.BytesToAddress(signer)
		n := uint64(*nonce)
		r.Signer, r.Nonce = &a, &n
		attempts, err := s.attempts(ctx, s.db, a, []uint64{n})
		if err != nil {
			return nil, err
		}
		r.Attempts = attempts[n]
	}
	if mined != nil {
		h := common.BytesToHash(mined)
		r.MinedHash = &h
	}
	return &r, nil
}

// ErrNotCancellable means the request is already settled.
var ErrNotCancellable = errors.New("request is already settled")

// CancelRequest cancels a queued request at once. For a request that already holds a nonce it only
// records the wish: the nonce still has to be used, so the worker replaces the transaction with a
// 0-ETH fill, and whichever of the two gets mined decides the outcome.
func (s *Store) CancelRequest(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `UPDATE requests SET
			status = CASE WHEN status = 'queued' THEN 'cancelled' ELSE status END,
			cancel_requested = (status = 'pending'),
			updated_at = now()
		WHERE id = $1 AND status IN ('queued', 'pending')`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM requests WHERE id = $1)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		return ErrNotCancellable
	}
	return nil
}
