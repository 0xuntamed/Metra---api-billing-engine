// Command metrabench measures the non-functional requirements and prints
// results for docs/benchmarks.md.
//
//	metrabench ingest -url http://localhost:8080 -key mtr_... [-workers 8 -batch 100 -duration 30s]
//	    Load test of POST /v1/events (NFR-01 throughput, NFR-02 latency).
//
//	metrabench aggregate -database-url postgres://... [-events 10000000]
//	    Seeds one customer with N events in one month and times every meter
//	    aggregation over them (NFR-03 early check). Use a throwaway database:
//	    it creates a tenant and writes straight into the events table.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/platform/db"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	switch {
	case len(os.Args) > 1 && os.Args[1] == "ingest":
		err = runIngest(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "aggregate":
		err = runAggregate(ctx, os.Args[2:])
	default:
		err = errors.New("usage: metrabench ingest|aggregate [flags]")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "metrabench:", err)
		os.Exit(1)
	}
}

func runIngest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	baseURL := fs.String("url", "http://localhost:8080", "metra base URL")
	key := fs.String("key", os.Getenv("METRA_KEY"), "API key (or METRA_KEY)")
	workers := fs.Int("workers", 8, "concurrent clients")
	batchSize := fs.Int("batch", 100, "events per request")
	duration := fs.Duration("duration", 30*time.Second, "test length")
	customers := fs.Int("customers", 100, "distinct customer IDs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *key == "" {
		return errors.New("-key or METRA_KEY is required")
	}

	run := time.Now().UnixNano()
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *workers}}
	deadline := time.Now().Add(*duration)

	var (
		accepted, other, failures atomic.Int64
		mu                        sync.Mutex
		latencies                 []time.Duration
		wg                        sync.WaitGroup
	)
	for w := range *workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(run), uint64(w))) //nolint:gosec // load-test data, not security
			var mine []time.Duration
			for seq := 0; time.Now().Before(deadline) && ctx.Err() == nil; seq++ {
				body := ingestBody(run, w, seq, *batchSize, *customers, rng)
				start := time.Now()
				statuses, err := post(ctx, client, *baseURL+"/v1/events", *key, body)
				lat := time.Since(start)
				if err != nil {
					failures.Add(1)
					continue
				}
				mine = append(mine, lat)
				for _, s := range statuses {
					if s == ingest.StatusAccepted {
						accepted.Add(1)
					} else {
						other.Add(1)
					}
				}
			}
			mu.Lock()
			latencies = append(latencies, mine...)
			mu.Unlock()
		})
	}
	start := time.Now()
	wg.Wait()
	elapsed := time.Since(start)

	slices.Sort(latencies)
	fmt.Printf("workers=%d batch=%d duration=%s\n", *workers, *batchSize, elapsed.Round(time.Millisecond))
	fmt.Printf("requests=%d failed=%d accepted=%d not_accepted=%d\n",
		len(latencies), failures.Load(), accepted.Load(), other.Load())
	fmt.Printf("throughput=%.0f events/s\n", float64(accepted.Load())/elapsed.Seconds())
	fmt.Printf("batch latency p50=%s p95=%s p99=%s max=%s\n",
		pct(latencies, 50), pct(latencies, 95), pct(latencies, 99), pct(latencies, 100))
	if other.Load() > 0 || failures.Load() > 0 {
		return errors.New("some events were not accepted; results are not valid")
	}
	return nil
}

func ingestBody(run int64, worker, seq, n, customers int, rng *rand.Rand) []byte {
	type event struct {
		EventID    string         `json:"event_id"`
		CustomerID string         `json:"customer_id"`
		EventType  string         `json:"event_type"`
		OccurredAt string         `json:"occurred_at"`
		Properties map[string]any `json:"properties"`
	}
	now := time.Now().UTC()
	events := make([]event, n)
	for i := range events {
		events[i] = event{
			EventID:    fmt.Sprintf("bench-%d-%d-%d-%d", run, worker, seq, i),
			CustomerID: fmt.Sprintf("cus_%d", rng.IntN(customers)),
			EventType:  "llm.completion",
			OccurredAt: now.Add(-time.Duration(rng.IntN(3600)) * time.Second).Format(time.RFC3339Nano),
			Properties: map[string]any{
				"model":         []string{"small", "large"}[rng.IntN(2)],
				"input_tokens":  rng.IntN(4000),
				"output_tokens": rng.IntN(1000),
			},
		}
	}
	b, _ := json.Marshal(map[string]any{"events": events})
	return b
}

func post(ctx context.Context, client *http.Client, url, key string, body []byte) ([]ingest.Status, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, b)
	}
	var out struct {
		Results []struct {
			Status ingest.Status `json:"status"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	statuses := make([]ingest.Status, len(out.Results))
	for i, r := range out.Results {
		statuses[i] = r.Status
	}
	return statuses, nil
}

func pct(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := (len(sorted)*p+99)/100 - 1
	return sorted[max(i, 0)].Round(100 * time.Microsecond)
}

// The aggregate benchmark seeds October 2026, a month with a partition.
var benchMonth = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

func runAggregate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("aggregate", flag.ContinueOnError)
	dbURL := fs.String("database-url", os.Getenv("METRA_DATABASE_URL"), "throwaway Postgres (or METRA_DATABASE_URL)")
	n := fs.Int("events", 10_000_000, "events for the measured customer")
	noise := fs.Int("noise", 1_000_000, "events for 100 other customers in the same month")
	runs := fs.Int("runs", 3, "timed runs per aggregation")
	reuse := fs.Bool("reuse", false, "time the events seeded by an earlier run instead of seeding")
	if err := fs.Parse(args); err != nil {
		return err
	}

	pool, err := db.Open(ctx, *dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if _, err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	month := ingest.MonthOf(benchMonth)
	if _, err := ingest.EnsurePartitions(ctx, pool, month, month); err != nil {
		return err
	}
	meters := meter.NewService(pool)
	w := meter.Window{CustomerExternalID: "cus_big", From: benchMonth, To: benchMonth.AddDate(0, 1, 0)}

	var tenantID uuid.UUID
	if *reuse {
		if err := pool.QueryRow(ctx, `SELECT id FROM tenants WHERE name = 'bench' ORDER BY created_at DESC LIMIT 1`).Scan(&tenantID); err != nil {
			return fmt.Errorf("no earlier seed to reuse: %w", err)
		}
		return timeAggregations(ctx, meters, tenantID, w, *runs)
	}
	tenant, _, err := auth.NewService(pool).CreateTenant(ctx, "bench", "USD")
	if err != nil {
		return err
	}
	tenantID = tenant.ID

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
				       CASE WHEN $3::int = 1 THEN 'cus_big' ELSE 'cus_' || (g % $3::int) END,
				       'llm.completion',
				       $4::timestamptz + (g * ($5::bigint / $6::bigint)) * interval '1 microsecond',
				       jsonb_build_object(
				           'model', CASE WHEN g % 3 = 0 THEN 'small' ELSE 'large' END,
				           'tokens', (g % 4000) + 1,
				           'user', 'u' || (g % 5000)),
				       '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea
				FROM generate_series($7::bigint, $7::bigint + $8::bigint - 1) AS g`,
				tenant.ID, label, customers, benchMonth, monthMicros, count, done, size)
			if err != nil {
				return fmt.Errorf("seed: %w", err)
			}
			fmt.Fprintf(os.Stderr, "seeded %s %d/%d\n", label, done+size, count)
		}
		return nil
	}
	start := time.Now()
	if err := seed("big", *n, 1); err != nil {
		return err
	}
	if err := seed("noise", *noise, 100); err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `ANALYZE events`); err != nil {
		return err
	}
	fmt.Printf("seeded %d + %d noise events in %s\n", *n, *noise, time.Since(start).Round(time.Second))
	return timeAggregations(ctx, meters, tenantID, w, *runs)
}

// timeAggregations times every aggregation type over w. Meters are created
// on the first run and reused after.
func timeAggregations(ctx context.Context, meters *meter.Service, tenantID uuid.UUID, w meter.Window, runs int) error {
	for _, d := range []meter.Definition{
		{Key: "calls", Aggregation: meter.Count},
		{Key: "calls-large", Aggregation: meter.Count, Filters: json.RawMessage(`{"model":"large"}`)},
		{Key: "tokens", Aggregation: meter.Sum, ValueProperty: "tokens"},
		{Key: "tokens-large", Aggregation: meter.Sum, ValueProperty: "tokens", Filters: json.RawMessage(`{"model":"large"}`)},
		{Key: "peak", Aggregation: meter.Max, ValueProperty: "tokens"},
		{Key: "users", Aggregation: meter.UniqueCount, ValueProperty: "user"},
	} {
		d.EventType = "llm.completion"
		m, err := meters.Create(ctx, tenantID, d)
		if errors.Is(err, meter.ErrExists) {
			m, err = meters.Get(ctx, tenantID, d.Key)
		}
		if err != nil {
			return err
		}
		var times []time.Duration
		var u meter.Usage
		for range runs {
			t0 := time.Now()
			if u, err = meters.Aggregate(ctx, tenantID, m, w); err != nil {
				return err
			}
			times = append(times, time.Since(t0))
		}
		slices.Sort(times)
		fmt.Printf("%-13s %-12s matched=%-9d value=%-14s min=%s median=%s\n",
			d.Key, d.Aggregation, u.Matched, u.Value, times[0].Round(time.Millisecond), times[len(times)/2].Round(time.Millisecond))
	}
	return nil
}
