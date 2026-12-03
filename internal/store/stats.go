package store

import (
	"context"
	"time"
)

// Percentiles are p50, p95, p99 and max of a duration, in seconds.
type Percentiles struct {
	P50, P95, P99, Max float64
}

// LoadStats summarises how settled requests moved through the relayer. Times come from the slot
// timeline, so "mined" is when the relayer saw the receipt (at most one poll after the block).
type LoadStats struct {
	Settled     int
	First, Last time.Time // first request created, last request settled
	Queue       Percentiles
	Inclusion   Percentiles // created → mined
	Confirm     Percentiles // created → confirmed
	Buckets     []Bucket
}

// Bucket counts what happened in one window of the run.
type Bucket struct {
	Start                     time.Duration
	Created, Mined, Confirmed int
}

// LoadStats measures the requests whose transaction was mined and buried (confirmed or reverted).
// bucket is the window size for the time series.
func (s *Store) LoadStats(ctx context.Context, bucket time.Duration) (*LoadStats, error) {
	const timeline = `WITH t AS (
		SELECT r.id, r.created_at,
			(SELECT min(e.at) FROM slot_events e WHERE e.signer = r.signer AND e.nonce = r.nonce AND e.event = 'assigned') AS assigned_at,
			(SELECT max(e.at) FROM slot_events e WHERE e.signer = r.signer AND e.nonce = r.nonce AND e.event = 'mined') AS mined_at,
			(SELECT max(e.at) FROM slot_events e WHERE e.signer = r.signer AND e.nonce = r.nonce AND e.event = 'confirmed') AS confirmed_at
		FROM requests r WHERE r.status IN ('confirmed', 'reverted'))`
	st := &LoadStats{}
	pct := func(expr string, p *Percentiles) error {
		return s.db.QueryRow(ctx, timeline+`SELECT
			coalesce(percentile_cont(0.50) WITHIN GROUP (ORDER BY `+expr+`), 0),
			coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY `+expr+`), 0),
			coalesce(percentile_cont(0.99) WITHIN GROUP (ORDER BY `+expr+`), 0),
			coalesce(max(`+expr+`), 0) FROM t`).Scan(&p.P50, &p.P95, &p.P99, &p.Max)
	}
	if err := pct(`extract(epoch FROM assigned_at - created_at)`, &st.Queue); err != nil {
		return nil, err
	}
	if err := pct(`extract(epoch FROM mined_at - created_at)`, &st.Inclusion); err != nil {
		return nil, err
	}
	if err := pct(`extract(epoch FROM confirmed_at - created_at)`, &st.Confirm); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(ctx, timeline+`SELECT count(*), coalesce(min(created_at), now()), coalesce(max(confirmed_at), now()) FROM t`).
		Scan(&st.Settled, &st.First, &st.Last); err != nil {
		return nil, err
	}

	rows, err := s.db.Query(ctx, timeline+`, b AS (
			SELECT floor(extract(epoch FROM created_at - $1) / $2)::int AS i, 1 AS c, 0 AS m, 0 AS f FROM t
			UNION ALL SELECT floor(extract(epoch FROM mined_at - $1) / $2)::int, 0, 1, 0 FROM t
			UNION ALL SELECT floor(extract(epoch FROM confirmed_at - $1) / $2)::int, 0, 0, 1 FROM t)
		SELECT i, sum(c)::int, sum(m)::int, sum(f)::int FROM b GROUP BY i ORDER BY i`, st.First, bucket.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b Bucket
		var i int
		if err := rows.Scan(&i, &b.Created, &b.Mined, &b.Confirmed); err != nil {
			return nil, err
		}
		b.Start = time.Duration(i) * bucket
		st.Buckets = append(st.Buckets, b)
	}
	return st, rows.Err()
}

// MaxEpochs returns each signer's lease epoch: how many times its lease changed hands.
func (s *Store) MaxEpochs(ctx context.Context) (map[string]int, error) {
	return s.countBy(ctx, `SELECT label, lease_epoch::int FROM signers`)
}
