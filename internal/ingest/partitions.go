package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Partition maintenance for the events table (FR-ING-10, FR-ING-11,
// ADR-0004). Monthly partitions are named events_pYYYY_MM and cover
// [first of month, first of next month) in UTC.

// partitionLockKey serializes partition DDL across instances.
const partitionLockKey = "metra.events.partitions"

// Month is the first instant of a UTC calendar month.
type Month time.Time

// MonthOf returns the UTC month that holds t.
func MonthOf(t time.Time) Month {
	t = t.UTC()
	return Month(time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC))
}

// ParseMonth parses "YYYY-MM".
func ParseMonth(s string) (Month, error) {
	t, err := time.Parse("2006-01", s)
	if err != nil {
		return Month{}, fmt.Errorf("month %q: want YYYY-MM", s)
	}
	return MonthOf(t), nil
}

func (m Month) Time() time.Time       { return time.Time(m) }
func (m Month) Add(months int) Month  { return Month(m.Time().AddDate(0, months, 0)) }
func (m Month) Before(o Month) bool   { return m.Time().Before(o.Time()) }
func (m Month) String() string        { return m.Time().Format("2006-01") }
func (m Month) partitionName() string { return m.Time().Format("events_p2006_01") }
func (m Month) bound() string         { return m.Time().Format("2006-01-02 15:04:05+00") }

// EnsurePartitions creates the monthly partitions from..to inclusive that do
// not exist yet and returns the names it created. It is idempotent and safe
// to run from several instances at once.
func EnsurePartitions(ctx context.Context, pool *pgxpool.Pool, from, to Month) ([]string, error) {
	if to.Before(from) {
		return nil, fmt.Errorf("partitions: %s is after %s", from, to)
	}
	var created []string
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, partitionLockKey); err != nil {
			return err
		}
		for m := from; !to.Before(m); m = m.Add(1) {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, m.partitionName()).Scan(&exists); err != nil {
				return err
			}
			if exists {
				continue
			}
			// Identifiers and bounds come from a time.Time, never from input.
			ddl := fmt.Sprintf(`CREATE TABLE %s PARTITION OF events FOR VALUES FROM ('%s') TO ('%s')`,
				m.partitionName(), m.bound(), m.Add(1).bound())
			if _, err := tx.Exec(ctx, ddl); err != nil {
				return fmt.Errorf("create partition %s (rows for this month in events_default block it): %w",
					m.partitionName(), err)
			}
			created = append(created, m.partitionName())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// EnsureWindow creates partitions from last month to two months ahead of now
// (FR-ING-11).
func EnsureWindow(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]string, error) {
	cur := MonthOf(now)
	return EnsurePartitions(ctx, pool, cur.Add(-1), cur.Add(2))
}

// DefaultPartitionRows counts events that fell outside every monthly
// partition.
func DefaultPartitionRows(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var n int64
	err := pool.QueryRow(ctx, `SELECT count(*) FROM events_default`).Scan(&n)
	return n, err
}

// MaintainPartitions runs EnsureWindow and the DEFAULT check now and then
// every interval until ctx ends. Rows in events_default are logged at error
// level: this is the FR-ING-11 alert until metrics exist (NFR-07).
func MaintainPartitions(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, interval time.Duration) {
	run := func() {
		created, err := EnsureWindow(ctx, pool, time.Now())
		if err != nil {
			log.ErrorContext(ctx, "partition maintenance failed", slog.String("error", err.Error()))
			return
		}
		for _, name := range created {
			log.InfoContext(ctx, "partition created", slog.String("partition", name))
		}
		n, err := DefaultPartitionRows(ctx, pool)
		if err != nil {
			log.ErrorContext(ctx, "default partition check failed", slog.String("error", err.Error()))
			return
		}
		if n > 0 {
			log.ErrorContext(ctx, "events in default partition: create partitions for their months",
				slog.Int64("rows", n), slog.String("alert", "events_default_not_empty"))
		}
	}

	run()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
