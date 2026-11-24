package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/platform/db"
)

// The database benchmarks seed October 2026, a month with a partition.
var benchMonth = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

// benchCustomer is the customer with the measured events.
const benchCustomer = "cus_big"

// seedFlags are the flags of the benchmarks that time database work over
// one customer's large month (NFR-03).
type seedFlags struct {
	dbURL   *string
	events  *int
	noise   *int
	runs    *int
	reuse   *bool
	jsonOut *string
}

func newSeedFlags(fs *flag.FlagSet) seedFlags {
	return seedFlags{
		dbURL:   fs.String("database-url", os.Getenv("METRA_DATABASE_URL"), "throwaway Postgres (or METRA_DATABASE_URL)"),
		events:  fs.Int("events", 10_000_000, "events for the measured customer"),
		noise:   fs.Int("noise", 1_000_000, "events for 100 other customers in the same month"),
		runs:    fs.Int("runs", 3, "timed runs"),
		reuse:   fs.Bool("reuse", false, "time the events seeded by an earlier run instead of seeding"),
		jsonOut: jsonFlag(fs),
	}
}

func (f seedFlags) params() map[string]any {
	return map[string]any{"events": *f.events, "noise": *f.noise, "runs": *f.runs, "reuse": *f.reuse}
}

// openSeeded opens the throwaway database, migrates it, and returns the
// bench tenant: a new one with seeded events, or with -reuse the latest
// one an earlier run seeded.
func openSeeded(ctx context.Context, f seedFlags) (*pgxpool.Pool, uuid.UUID, error) {
	pool, err := db.Open(ctx, *f.dbURL)
	if err != nil {
		return nil, uuid.Nil, err
	}
	tenantID, err := seedTenant(ctx, pool, f)
	if err != nil {
		pool.Close()
		return nil, uuid.Nil, err
	}
	return pool, tenantID, nil
}

func seedTenant(ctx context.Context, pool *pgxpool.Pool, f seedFlags) (uuid.UUID, error) {
	if _, err := db.Migrate(ctx, pool); err != nil {
		return uuid.Nil, err
	}
	month := ingest.MonthOf(benchMonth)
	if _, err := ingest.EnsurePartitions(ctx, pool, month, month); err != nil {
		return uuid.Nil, err
	}
	var tenantID uuid.UUID
	if *f.reuse {
		if err := pool.QueryRow(ctx, `SELECT id FROM tenants WHERE name = 'bench' ORDER BY created_at DESC LIMIT 1`).Scan(&tenantID); err != nil {
			return uuid.Nil, fmt.Errorf("no earlier seed to reuse: %w", err)
		}
		return tenantID, nil
	}
	tenant, _, err := auth.NewService(pool).CreateTenant(ctx, "bench", "USD")
	if err != nil {
		return uuid.Nil, err
	}

	// Seed with generate_series on the server: far faster than the API, and
	// the API path is measured by the ingest benchmark. Events spread evenly
	// over the month; properties look like LLM usage.
	monthMicros := benchMonth.AddDate(0, 1, 0).Sub(benchMonth).Microseconds()
	seed := func(label string, count, customers int) error {
		const chunk = 1_000_000
		for done := 0; done < count; done += chunk {
			size := min(chunk, count-done)
			_, err := pool.Exec(ctx, `
				INSERT INTO events (id, tenant_id, event_id, customer_external_id, event_type,
				                    occurred_at, properties, payload_hash)
				SELECT gen_random_uuid(), $1, 'bench-' || $2::text || '-' || g,
				       CASE WHEN $3::int = 1 THEN $9::text ELSE 'cus_' || (g % $3::int) END,
				       'llm.completion',
				       $4::timestamptz + (g * ($5::bigint / $6::bigint)) * interval '1 microsecond',
				       jsonb_build_object(
				           'model', CASE WHEN g % 3 = 0 THEN 'small' ELSE 'large' END,
				           'tokens', (g % 4000) + 1,
				           'user', 'u' || (g % 5000)),
				       '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea
				FROM generate_series($7::bigint, $7::bigint + $8::bigint - 1) AS g`,
				tenant.ID, label, customers, benchMonth, monthMicros, count, done, size, benchCustomer)
			if err != nil {
				return fmt.Errorf("seed: %w", err)
			}
			fmt.Fprintf(os.Stderr, "seeded %s %d/%d\n", label, done+size, count)
		}
		return nil
	}
	start := time.Now()
	if err := seed("big", *f.events, 1); err != nil {
		return uuid.Nil, err
	}
	if err := seed("noise", *f.noise, 100); err != nil {
		return uuid.Nil, err
	}
	if _, err := pool.Exec(ctx, `ANALYZE events`); err != nil {
		return uuid.Nil, err
	}
	fmt.Printf("seeded %d + %d noise events in %s\n", *f.events, *f.noise, time.Since(start).Round(time.Second))
	return tenant.ID, nil
}
