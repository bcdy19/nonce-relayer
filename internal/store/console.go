package store

import (
	"context"
	"errors"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"
)

// SlotPage returns up to limit slots of a signer below the nonce before (all of them when before is
// 0), newest first, with their attempts and the request each one carries.
func (s *Store) SlotPage(ctx context.Context, signer common.Address, before uint64, limit int) ([]Slot, error) {
	if before == 0 {
		before = 1 << 62
	}
	rows, err := s.db.Query(ctx, `SELECT ns.nonce, ns.state, ns.epoch, ns.mined_hash, ns.mined_block, ns.mined_block_hash, ns.mined_status,
			r.id, r.status, r.cancel_requested
		FROM nonce_slots ns LEFT JOIN requests r ON r.id = ns.request_id
		WHERE ns.signer = $1 AND ns.nonce < $2 ORDER BY ns.nonce DESC LIMIT $3`, signer.Bytes(), int64(before), limit)
	if err != nil {
		return nil, err
	}
	var slots []Slot
	for rows.Next() {
		sl, err := scanSlot(rows, signer)
		if err != nil {
			rows.Close()
			return nil, err
		}
		slots = append(slots, sl)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.withAttempts(ctx, signer, slots)
}

// GetSlot returns one slot with its attempts.
func (s *Store) GetSlot(ctx context.Context, signer common.Address, nonce uint64) (*Slot, error) {
	row := s.db.QueryRow(ctx, `SELECT ns.nonce, ns.state, ns.epoch, ns.mined_hash, ns.mined_block, ns.mined_block_hash, ns.mined_status,
			r.id, r.status, r.cancel_requested
		FROM nonce_slots ns LEFT JOIN requests r ON r.id = ns.request_id
		WHERE ns.signer = $1 AND ns.nonce = $2`, signer.Bytes(), int64(nonce))
	sl, err := scanSlot(row, signer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	slots, err := s.withAttempts(ctx, signer, []Slot{sl})
	if err != nil {
		return nil, err
	}
	return &slots[0], nil
}

// SlotTimeline returns every event of one slot, oldest first.
func (s *Store) SlotTimeline(ctx context.Context, signer common.Address, nonce uint64) ([]SlotEvent, error) {
	rows, err := s.db.Query(ctx, `SELECT nonce, event, detail, instance, at FROM slot_events
		WHERE signer = $1 AND nonce = $2 ORDER BY id`, signer.Bytes(), int64(nonce))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SlotEvent{}
	for rows.Next() {
		var e SlotEvent
		var n int64
		if err := rows.Scan(&n, &e.Event, &e.Detail, &e.Instance, &e.At); err != nil {
			return nil, err
		}
		e.Nonce = uint64(n)
		out = append(out, e)
	}
	return out, rows.Err()
}

func scanSlot(row pgx.Row, signer common.Address) (Slot, error) {
	sl := Slot{Signer: signer}
	var nonce int64
	var minedHash, minedBlockHash []byte
	var minedBlock, reqID *int64
	var minedStatus *int16
	var status *string
	var cancel *bool
	if err := row.Scan(&nonce, &sl.State, &sl.Epoch, &minedHash, &minedBlock, &minedBlockHash, &minedStatus, &reqID, &status, &cancel); err != nil {
		return sl, err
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
		sl.Request = &SlotRequest{ID: *reqID, Status: *status, CancelRequested: *cancel}
	}
	return sl, nil
}

func (s *Store) withAttempts(ctx context.Context, signer common.Address, slots []Slot) ([]Slot, error) {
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

// RequestRow is a request in a list.
type RequestRow struct {
	ID        int64           `json:"id"`
	Key       string          `json:"idempotencyKey"`
	Status    string          `json:"status"`
	To        common.Address  `json:"to"`
	Value     string          `json:"value"`
	Signer    *common.Address `json:"signer"`
	SignerTag string          `json:"signerLabel"`
	Nonce     *int64          `json:"nonce"`
	Attempts  int             `json:"attempts"`
	Error     *string         `json:"error"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// Requests lists requests newest first, optionally only one status, below the id before (0: from the top).
func (s *Store) Requests(ctx context.Context, status string, before int64, limit int) ([]RequestRow, error) {
	if before == 0 {
		before = 1 << 62
	}
	rows, err := s.db.Query(ctx, `SELECT r.id, r.idempotency_key, r.status, r.to_address, r.value_wei::text, r.signer,
			coalesce(sg.label, ''), r.nonce,
			(SELECT count(*) FROM attempts a WHERE a.signer = r.signer AND a.nonce = r.nonce)::int,
			r.error, r.created_at, r.updated_at
		FROM requests r LEFT JOIN signers sg ON sg.address = r.signer
		WHERE r.id < $1 AND ($2 = '' OR r.status = $2)
		ORDER BY r.id DESC LIMIT $3`, before, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RequestRow{}
	for rows.Next() {
		var r RequestRow
		var to, signer []byte
		if err := rows.Scan(&r.ID, &r.Key, &r.Status, &to, &r.Value, &signer, &r.SignerTag, &r.Nonce, &r.Attempts,
			&r.Error, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.To = common.BytesToAddress(to)
		if signer != nil {
			a := common.BytesToAddress(signer)
			r.Signer = &a
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// InstanceView is a relayer instance and the signers it holds.
type InstanceView struct {
	ID      string    `json:"id"`
	SeenAt  time.Time `json:"seenAt"`
	Alive   bool      `json:"alive"`
	Signers []string  `json:"signers"`
}

// Instances lists the instances seen within the last hour; alive means seen within ttl.
func (s *Store) Instances(ctx context.Context, ttl time.Duration) ([]InstanceView, error) {
	rows, err := s.db.Query(ctx, `SELECT i.id, i.seen_at, i.seen_at > now() - make_interval(secs => $1),
			coalesce(array_agg(sg.label ORDER BY sg.label) FILTER (WHERE sg.label IS NOT NULL), '{}')
		FROM instances i LEFT JOIN signers sg ON sg.lease_owner = i.id AND sg.lease_until > now()
		WHERE i.seen_at > now() - interval '1 hour'
		GROUP BY i.id, i.seen_at ORDER BY i.id`, ttl.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InstanceView{}
	for rows.Next() {
		var v InstanceView
		if err := rows.Scan(&v.ID, &v.SeenAt, &v.Alive, &v.Signers); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// FirstNonce is the lowest nonce the relayer handed out for the signer in this database.
func (s *Store) FirstNonce(ctx context.Context, signer common.Address) (uint64, error) {
	var n int64
	err := s.db.QueryRow(ctx, `SELECT min(nonce) FROM nonce_slots WHERE signer = $1`, signer.Bytes()).Scan(&n)
	return uint64(n), err
}
