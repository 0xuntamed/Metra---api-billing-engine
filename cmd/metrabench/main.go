// Command metrabench measures the non-functional requirements and prints
// results for docs/benchmarks.md.
//
//	metrabench ingest -url http://localhost:8080 -key mtr_... [-workers 8 -batch 100 -duration 30s]
//	    Load test of POST /v1/events (NFR-01 throughput, NFR-02 latency).
//
//	metrabench entitlements -url http://localhost:8080 -key mtr_... [-workers 4 -duration 30s]
//	    Latency of GET /v1/customers/{id}/entitlements/{meter} (FR-LIM-03).
//	    Creates the meter and the ingest benchmark's customers if missing, so
//	    run it once before the ingest load and again during it.
//
//	metrabench aggregate -database-url postgres://... [-events 10000000]
//	    Seeds one customer with N events in one month and times every meter
//	    aggregation over them (NFR-03 early check). Use a throwaway database:
//	    it creates a tenant and writes straight into the events table.
//
//	metrabench draft -database-url postgres://... [-events 10000000] [-reuse]
//	    Seeds as aggregate does, then times a whole draft invoice for the
//	    customer (NFR-03) and pricing under a version with every meter.
//
// Every mode takes -json FILE to also write its results as JSON.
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

	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/meter"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	switch {
	case len(os.Args) > 1 && os.Args[1] == "ingest":
		err = runIngest(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "entitlements":
		err = runEntitlements(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "aggregate":
		err = runAggregate(ctx, os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "draft":
		err = runDraft(ctx, os.Args[2:])
	default:
		err = errors.New("usage: metrabench ingest|entitlements|aggregate|draft [flags]")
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
	jsonOut := jsonFlag(fs)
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
	return writeReport(*jsonOut, "ingest", start,
		map[string]any{"workers": *workers, "batch": *batchSize, "duration_s": duration.Seconds(), "customers": *customers},
		map[string]any{
			"requests": len(latencies), "accepted": accepted.Load(),
			"events_per_s": float64(accepted.Load()) / elapsed.Seconds(), "batch_latency": stats(latencies),
		})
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

// benchMeter sums the input tokens of the ingest benchmark's events.
const benchMeter = "bench_input_tokens"

func runEntitlements(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("entitlements", flag.ContinueOnError)
	baseURL := fs.String("url", "http://localhost:8080", "metra base URL")
	key := fs.String("key", os.Getenv("METRA_KEY"), "API key (or METRA_KEY)")
	workers := fs.Int("workers", 4, "concurrent clients")
	duration := fs.Duration("duration", 30*time.Second, "test length")
	customers := fs.Int("customers", 100, "distinct customer IDs, as for ingest")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *key == "" {
		return errors.New("-key or METRA_KEY is required")
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *workers}}

	// Setup is idempotent: 409 means it exists already.
	setup := []struct{ path, body string }{
		{"/v1/meters", `{"key":"` + benchMeter + `","event_type":"llm.completion","aggregation":"sum","value_property":"input_tokens"}`},
	}
	for c := range *customers {
		setup = append(setup, struct{ path, body string }{"/v1/customers", fmt.Sprintf(`{"external_id":"cus_%d"}`, c)})
	}
	for _, s := range setup {
		status, body, err := call(ctx, client, http.MethodPost, *baseURL+s.path, *key, []byte(s.body))
		if err != nil {
			return err
		}
		if status != http.StatusCreated && status != http.StatusConflict {
			return fmt.Errorf("setup %s: status %d: %s", s.path, status, body)
		}
	}

	deadline := time.Now().Add(*duration)
	var (
		failures  atomic.Int64
		mu        sync.Mutex
		latencies []time.Duration
		wg        sync.WaitGroup
	)
	for w := range *workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(w))) //nolint:gosec // load-test data, not security
			var mine []time.Duration
			for time.Now().Before(deadline) && ctx.Err() == nil {
				url := fmt.Sprintf("%s/v1/customers/cus_%d/entitlements/%s", *baseURL, rng.IntN(*customers), benchMeter)
				start := time.Now()
				status, _, err := call(ctx, client, http.MethodGet, url, *key, nil)
				lat := time.Since(start)
				if err != nil || status != http.StatusOK {
					failures.Add(1)
					continue
				}
				mine = append(mine, lat)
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
	fmt.Printf("workers=%d duration=%s requests=%d failed=%d rate=%.0f/s\n",
		*workers, elapsed.Round(time.Millisecond), len(latencies), failures.Load(), float64(len(latencies))/elapsed.Seconds())
	fmt.Printf("entitlement latency p50=%s p95=%s p99=%s max=%s\n",
		pct(latencies, 50), pct(latencies, 95), pct(latencies, 99), pct(latencies, 100))
	if failures.Load() > 0 {
		return errors.New("some requests failed; results are not valid")
	}
	return writeReport(*jsonOut, "entitlements", start,
		map[string]any{"workers": *workers, "duration_s": duration.Seconds(), "customers": *customers},
		map[string]any{
			"requests": len(latencies), "requests_per_s": float64(len(latencies)) / elapsed.Seconds(),
			"latency": stats(latencies),
		})
}

// call sends one request and returns the status and body.
func call(ctx context.Context, client *http.Client, method, url, key string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func pct(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := (len(sorted)*p+99)/100 - 1
	return sorted[max(i, 0)].Round(100 * time.Microsecond)
}

func runAggregate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("aggregate", flag.ContinueOnError)
	f := newSeedFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	pool, tenantID, err := openSeeded(ctx, f)
	if err != nil {
		return err
	}
	defer pool.Close()
	started := time.Now()
	w := meter.Window{CustomerExternalID: benchCustomer, From: benchMonth, To: benchMonth.AddDate(0, 1, 0)}
	results, err := timeAggregations(ctx, meter.NewService(pool), tenantID, w, *f.runs)
	if err != nil {
		return err
	}
	return writeReport(*f.jsonOut, "aggregate", started, f.params(), results)
}

// benchMeters are the meters the database benchmarks time, one per
// aggregation, with and without a filter.
var benchMeters = []meter.Definition{
	{Key: "calls", Aggregation: meter.Count},
	{Key: "calls-large", Aggregation: meter.Count, Filters: json.RawMessage(`{"model":"large"}`)},
	{Key: "tokens", Aggregation: meter.Sum, ValueProperty: "tokens"},
	{Key: "tokens-large", Aggregation: meter.Sum, ValueProperty: "tokens", Filters: json.RawMessage(`{"model":"large"}`)},
	{Key: "peak", Aggregation: meter.Max, ValueProperty: "tokens"},
	{Key: "users", Aggregation: meter.UniqueCount, ValueProperty: "user"},
}

// ensureMeters creates the benchmark meters, or reads them if an earlier run
// created them.
func ensureMeters(ctx context.Context, meters *meter.Service, tenantID uuid.UUID) ([]meter.Meter, error) {
	out := make([]meter.Meter, 0, len(benchMeters))
	for _, d := range benchMeters {
		d.EventType = "llm.completion"
		m, err := meters.Create(ctx, tenantID, d)
		if errors.Is(err, meter.ErrExists) {
			m, err = meters.Get(ctx, tenantID, d.Key)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

type aggregateResult struct {
	Meter       string  `json:"meter"`
	Aggregation string  `json:"aggregation"`
	Matched     int64   `json:"matched"`
	Value       string  `json:"value"`
	MinMS       float64 `json:"min_ms"`
	MedianMS    float64 `json:"median_ms"`
}

// timeAggregations times every aggregation type over w.
func timeAggregations(ctx context.Context, meters *meter.Service, tenantID uuid.UUID, w meter.Window, runs int) ([]aggregateResult, error) {
	ms, err := ensureMeters(ctx, meters, tenantID)
	if err != nil {
		return nil, err
	}
	var results []aggregateResult
	for _, m := range ms {
		var times []time.Duration
		var u meter.Usage
		for range runs {
			t0 := time.Now()
			if u, err = meters.Aggregate(ctx, tenantID, m, w); err != nil {
				return nil, err
			}
			times = append(times, time.Since(t0))
		}
		slices.Sort(times)
		fmt.Printf("%-13s %-12s matched=%-9d value=%-14s min=%s median=%s\n",
			m.Key, m.Aggregation, u.Matched, u.Value, times[0].Round(time.Millisecond), times[len(times)/2].Round(time.Millisecond))
		results = append(results, aggregateResult{
			Meter: m.Key, Aggregation: string(m.Aggregation), Matched: u.Matched, Value: u.Value.String(),
			MinMS: msOf(times[0]), MedianMS: msOf(times[len(times)/2]),
		})
	}
	return results, nil
}
