package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EmekaNkwo/nexora/backend/pkg/protocol"
)

// Row is one raw telemetry sample.
type Row struct {
	DeviceID string
	TS       time.Time
	Metric   protocol.Metric
	Value    float32
}

// Source selects which table History reads from.
type Source int

// History sources: raw samples, 1-minute aggregate, 1-hour aggregate.
const (
	SourceRaw Source = iota
	Source1m
	Source1h
)

// Bucket is one downsampled interval preserving the min/max envelope.
type Bucket struct {
	TS       time.Time
	Avg      float64
	Min, Max float64
	Count    int64
}

// TelemetryRepo persists and queries telemetry.
type TelemetryRepo struct{ pool *pgxpool.Pool }

// NewTelemetryRepo returns a TelemetryRepo backed by pool.
func NewTelemetryRepo(pool *pgxpool.Pool) *TelemetryRepo { return &TelemetryRepo{pool: pool} }

// CopyRows bulk-inserts rows, silently skipping primary-key duplicates; it returns the rows inserted.
func (r *TelemetryRepo) CopyRows(ctx context.Context, rows []Row) (int64, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE telemetry_in (LIKE telemetry INCLUDING DEFAULTS) ON COMMIT DROP`); err != nil {
		return 0, fmt.Errorf("temp table: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"telemetry_in"}, []string{"device_id", "ts", "metric", "value"},
		pgx.CopyFromSlice(len(rows), func(i int) ([]any, error) {
			return []any{rows[i].DeviceID, rows[i].TS, int16(rows[i].Metric), rows[i].Value}, nil
		})); err != nil {
		return 0, fmt.Errorf("copy: %w", err)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO telemetry SELECT * FROM telemetry_in ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, fmt.Errorf("insert: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Re-bucketing an aggregate must combine min-of-mins, max-of-maxes and a count-weighted mean.
var historySQL = map[Source]string{
	SourceRaw: `SELECT time_bucket($5::interval, ts) AS b, avg(value), min(value), max(value), count(*)
	            FROM telemetry WHERE device_id=$1 AND metric=$2 AND ts >= $3 AND ts < $4 GROUP BY b ORDER BY b`,
	Source1m: `SELECT time_bucket($5::interval, bucket) AS b, sum(avg*count)/sum(count), min(min), max(max), sum(count)::bigint
	           FROM telemetry_1m WHERE device_id=$1 AND metric=$2 AND bucket >= $3 AND bucket < $4 GROUP BY b ORDER BY b`,
	Source1h: `SELECT time_bucket($5::interval, bucket) AS b, sum(avg*count)/sum(count), min(min), max(max), sum(count)::bigint
	           FROM telemetry_1h WHERE device_id=$1 AND metric=$2 AND bucket >= $3 AND bucket < $4 GROUP BY b ORDER BY b`,
}

// History returns downsampled buckets of width for one device metric over [from, to).
func (r *TelemetryRepo) History(ctx context.Context, src Source, deviceID string, m protocol.Metric, from, to time.Time, width time.Duration) ([]Bucket, error) {
	q, ok := historySQL[src]
	if !ok {
		return nil, fmt.Errorf("unknown source %d", src)
	}
	rows, err := r.pool.Query(ctx, q, deviceID, int16(m), from, to, width)
	if err != nil {
		return nil, fmt.Errorf("history query: %w", err)
	}
	buckets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Bucket, error) {
		var b Bucket
		err := row.Scan(&b.TS, &b.Avg, &b.Min, &b.Max, &b.Count)
		return b, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan history: %w", err)
	}
	return buckets, nil
}
