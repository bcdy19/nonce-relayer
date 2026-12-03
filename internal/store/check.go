package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// Check looks for states that must never happen, whatever crashed or raced. It returns one line per
// problem; an empty result means the database is consistent.
func (s *Store) Check(ctx context.Context) ([]string, error) {
	checks := []struct{ name, sql string }{
		{"nonce gap or overrun", `
			SELECT encode(s.address, 'hex') || ': slots ' || coalesce(min(ns.nonce)::text, '-') || '..' || coalesce(max(ns.nonce)::text, '-')
				|| ' (' || count(ns.nonce) || ' rows), next_nonce ' || s.next_nonce
			FROM signers s JOIN nonce_slots ns ON ns.signer = s.address
			GROUP BY s.address, s.next_nonce
			HAVING count(*) <> max(ns.nonce) - min(ns.nonce) + 1 OR max(ns.nonce) <> s.next_nonce - 1`},
		{"request without its slot", `
			SELECT 'request ' || r.id || ' is ' || r.status FROM requests r
			LEFT JOIN nonce_slots ns ON ns.signer = r.signer AND ns.nonce = r.nonce AND ns.request_id = r.id
			WHERE r.status IN ('pending', 'confirmed', 'reverted') AND ns.nonce IS NULL`},
		{"queued request holding a nonce", `
			SELECT 'request ' || r.id FROM requests r JOIN nonce_slots ns ON ns.request_id = r.id WHERE r.status = 'queued'`},
		{"mined hash not one of our attempts", `
			SELECT encode(ns.signer, 'hex') || '/' || ns.nonce FROM nonce_slots ns
			WHERE ns.mined_hash IS NOT NULL AND NOT EXISTS (
				SELECT 1 FROM attempts a WHERE a.signer = ns.signer AND a.nonce = ns.nonce AND a.tx_hash = ns.mined_hash)`},
		{"external slot still holding a request", `
			SELECT encode(ns.signer, 'hex') || '/' || ns.nonce || ' request ' || ns.request_id FROM nonce_slots ns
			WHERE ns.state = 'external' AND ns.request_id IS NOT NULL`},
		{"settled request on an unsettled slot", `
			SELECT 'request ' || r.id || ' is ' || r.status || ', slot is ' || ns.state FROM requests r
			JOIN nonce_slots ns ON ns.request_id = r.id
			WHERE r.status IN ('confirmed', 'reverted') AND ns.state <> 'confirmed'`},
	}
	var problems []string
	for _, c := range checks {
		rows, err := s.db.Query(ctx, c.sql)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				return nil, err
			}
			problems = append(problems, c.name+": "+line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return problems, nil
}

// SignerView is a signer as the API and the console show it.
type SignerView struct {
	Address    common.Address `json:"address"`
	Label      string         `json:"label"`
	NextNonce  uint64         `json:"nextNonce"`
	LeaseOwner *string        `json:"leaseOwner"`
	LeaseEpoch int64          `json:"leaseEpoch"`
	LeaseUntil *time.Time     `json:"leaseUntil"`
	Open       int            `json:"open"`
	Confirmed  int            `json:"confirmed"`
}

func (s *Store) Signers(ctx context.Context) ([]SignerView, error) {
	rows, err := s.db.Query(ctx, `SELECT s.address, s.label, s.next_nonce, s.lease_owner, s.lease_epoch, s.lease_until,
			count(ns.nonce) FILTER (WHERE ns.state IN ('assigned', 'broadcast', 'mined')),
			count(ns.nonce) FILTER (WHERE ns.state = 'confirmed')
		FROM signers s LEFT JOIN nonce_slots ns ON ns.signer = s.address
		GROUP BY s.address ORDER BY s.label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SignerView
	for rows.Next() {
		var v SignerView
		var addr []byte
		var next int64
		if err := rows.Scan(&addr, &v.Label, &next, &v.LeaseOwner, &v.LeaseEpoch, &v.LeaseUntil, &v.Open, &v.Confirmed); err != nil {
			return nil, err
		}
		v.Address, v.NextNonce = common.BytesToAddress(addr), uint64(next)
		out = append(out, v)
	}
	return out, rows.Err()
}

// RequestCounts counts requests by status.
func (s *Store) RequestCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `SELECT status, count(*) FROM requests GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

// AssignmentsByInstance counts the nonces each instance handed out.
func (s *Store) AssignmentsByInstance(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.Query(ctx, `SELECT instance, count(*) FROM slot_events WHERE event = 'assigned' GROUP BY instance`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var inst string
		var n int
		if err := rows.Scan(&inst, &n); err != nil {
			return nil, err
		}
		out[inst] = n
	}
	return out, rows.Err()
}

// SlotEvent is one line of a slot's timeline.
type SlotEvent struct {
	Nonce    uint64          `json:"nonce"`
	Event    string          `json:"event"`
	Detail   json.RawMessage `json:"detail"`
	Instance string          `json:"instance"`
	At       time.Time       `json:"at"`
}

// SlotEvents returns a signer's timeline from a nonce on, oldest first.
func (s *Store) SlotEvents(ctx context.Context, signer common.Address, fromNonce uint64, limit int) ([]SlotEvent, error) {
	rows, err := s.db.Query(ctx, `SELECT nonce, event, detail, instance, at FROM slot_events
		WHERE signer = $1 AND nonce >= $2 ORDER BY id LIMIT $3`, signer.Bytes(), int64(fromNonce), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SlotEvent
	for rows.Next() {
		var e SlotEvent
		var nonce int64
		if err := rows.Scan(&nonce, &e.Event, &e.Detail, &e.Instance, &e.At); err != nil {
			return nil, err
		}
		e.Nonce = uint64(nonce)
		out = append(out, e)
	}
	return out, rows.Err()
}

// EventCounts counts timeline events by name.
func (s *Store) EventCounts(ctx context.Context) (map[string]int, error) {
	return s.countBy(ctx, `SELECT event, count(*) FROM slot_events GROUP BY event`)
}

// AttemptCounts counts signed transactions by kind (original, replacement, fill).
func (s *Store) AttemptCounts(ctx context.Context) (map[string]int, error) {
	return s.countBy(ctx, `SELECT kind, count(*) FROM attempts GROUP BY kind`)
}

func (s *Store) countBy(ctx context.Context, sql string) (map[string]int, error) {
	rows, err := s.db.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// BusiestSlot is the slot with the longest timeline, the most interesting one to show.
func (s *Store) BusiestSlot(ctx context.Context) (common.Address, uint64, error) {
	var addr []byte
	var nonce int64
	err := s.db.QueryRow(ctx, `SELECT signer, nonce FROM slot_events GROUP BY signer, nonce
		ORDER BY count(*) DESC, nonce LIMIT 1`).Scan(&addr, &nonce)
	return common.BytesToAddress(addr), uint64(nonce), err
}
