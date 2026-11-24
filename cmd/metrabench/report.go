package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"
)

// report is one benchmark run in machine-readable form, for comparing runs
// and machines when docs/benchmarks.md is updated. Durations are in
// milliseconds.
type report struct {
	Benchmark string         `json:"benchmark"`
	StartedAt time.Time      `json:"started_at"`
	Client    clientInfo     `json:"client"`
	Params    map[string]any `json:"params"`
	Results   any            `json:"results"`
}

type clientInfo struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	CPUs int    `json:"cpus"`
}

func jsonFlag(fs *flag.FlagSet) *string {
	return fs.String("json", "", "also write the results as JSON to this file")
}

// writeReport writes r to path, if a path was given.
func writeReport(path, benchmark string, started time.Time, params map[string]any, results any) error {
	if path == "" {
		return nil
	}
	r := report{
		Benchmark: benchmark,
		StartedAt: started.UTC(),
		Client:    clientInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()},
		Params:    params,
		Results:   results,
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// ms is a duration in milliseconds, for reports.
func msOf(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

// latencyStats is a latency distribution for reports.
type latencyStats struct {
	P50 float64 `json:"p50_ms"`
	P95 float64 `json:"p95_ms"`
	P99 float64 `json:"p99_ms"`
	Max float64 `json:"max_ms"`
}

func stats(sorted []time.Duration) latencyStats {
	return latencyStats{P50: msOf(pct(sorted, 50)), P95: msOf(pct(sorted, 95)), P99: msOf(pct(sorted, 99)), Max: msOf(pct(sorted, 100))}
}
