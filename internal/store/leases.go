package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/jackc/pgx/v5"
)

// ErrLeaseLost means another instance holds the signer now (or the lease ran out). The caller must
// stop working for that signer; the write it attempted did not happen.
var ErrLeaseLost = errors.New("signer lease lost")

// Lease is one instance's right to use a signer. Epoch is the fencing token: it changes on every
// takeover, so a write that carries an old epoch is refused even if the old owner is still running.
type Lease struct {
	Signer common.Address
	Owner  string
	Epoch  int64
}

// AddSigner registers a wallet. Registering it again changes nothing.
func (s *Store) AddSigner(ctx context.Context, addr common.Address, label string) error {
	// No conflict target: when several instances start together, their inserts of the same row can
	// collide on the label index before the primary key, and ON CONFLICT (address) would not cover that.
	if _, err := s.db.Exec(ctx, `INSERT INTO signers (address, label) VALUES ($1, $2) ON CONFLICT DO NOTHING`, addr.Bytes(), label); err != nil {
		return err
	}
	// The insert may also have been skipped because another address holds the label; that is a real error.
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM signers WHERE address = $1)`, addr.Bytes()).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("signer label %q is already used by another address", label)
	}
	return nil
}

// Heartbeat marks the instance alive and returns its fair share of the given signers: the enabled
// ones divided by the instances seen within ttl, rounded up.
func (s *Store) Heartbeat(ctx context.Context, instance string, ttl time.Duration, signers []common.Address) (share int, err error) {
	if _, err := s.db.Exec(ctx, `INSERT INTO instances (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET seen_at = now()`, instance); err != nil {
		return 0, err
	}
	var live, total int
	err = s.db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM instances WHERE seen_at > now() - make_interval(secs => $1)),
		(SELECT count(*) FROM signers WHERE enabled AND address = ANY($2))`,
		ttl.Seconds(), addrBytes(signers)).Scan(&live, &total)
	if err != nil || live == 0 {
		return 0, err
	}
	return (total + live - 1) / live, nil
}

// AcquireLease takes one signer whose lease is free or expired, raising its epoch. It returns nil
// when there is none.
func (s *Store) AcquireLease(ctx context.Context, owner string, ttl time.Duration, signers []common.Address) (*Lease, error) {
	var addr []byte
	var epoch int64
	err := s.db.QueryRow(ctx, `UPDATE signers
		SET lease_owner = $1, lease_epoch = lease_epoch + 1, lease_until = now() + make_interval(secs => $2)
		WHERE address = (
			SELECT address FROM signers
			WHERE enabled AND address = ANY($3) AND (lease_until IS NULL OR lease_until <= now())
			ORDER BY address LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING address, lease_epoch`, owner, ttl.Seconds(), addrBytes(signers)).Scan(&addr, &epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Lease{Signer: common.BytesToAddress(addr), Owner: owner, Epoch: epoch}, nil
}

// RenewLease extends a lease the instance still holds.
func (s *Store) RenewLease(ctx context.Context, l Lease, ttl time.Duration) error {
	tag, err := s.db.Exec(ctx, `UPDATE signers SET lease_until = now() + make_interval(secs => $4)
		WHERE address = $1 AND lease_owner = $2 AND lease_epoch = $3 AND lease_until > now()`,
		l.Signer.Bytes(), l.Owner, l.Epoch, ttl.Seconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// ReleaseLease hands a signer back so another instance can take it at once.
func (s *Store) ReleaseLease(ctx context.Context, l Lease) error {
	_, err := s.db.Exec(ctx, `UPDATE signers SET lease_owner = NULL, lease_until = NULL
		WHERE address = $1 AND lease_owner = $2 AND lease_epoch = $3`, l.Signer.Bytes(), l.Owner, l.Epoch)
	return err
}

// fenced runs fn in a transaction that first checks the lease is still held and locks the signer
// row against a takeover until the transaction ends. exclusive is for writes to the signer row itself.
func (s *Store) fenced(ctx context.Context, l Lease, exclusive bool, fn func(tx pgx.Tx) error) error {
	lock := "FOR SHARE"
	if exclusive {
		lock = "FOR NO KEY UPDATE"
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM signers
			WHERE address = $1 AND lease_owner = $2 AND lease_epoch = $3 AND lease_until > now() `+lock,
			l.Signer.Bytes(), l.Owner, l.Epoch).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		return fn(tx)
	})
}

func addrBytes(addrs []common.Address) [][]byte {
	out := make([][]byte, len(addrs))
	for i, a := range addrs {
		out[i] = a.Bytes()
	}
	return out
}
