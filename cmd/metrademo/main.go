// Command metrademo runs the Phase 5 demo (docs/demo.md) against a running
// stack: it seeds a fresh tenant with last month's usage, drafts invoices,
// explains a line, simulates a new plan version and finalizes one invoice.
//
//	metrademo -key mtr_... [-url http://localhost:8080 -dashboard http://localhost:3000]
//
// The tenant must be new: the demo refuses to run if its plan already exists.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/untamedbilal/metra/internal/demo"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "metrademo:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("metrademo", flag.ContinueOnError)
	baseURL := fs.String("url", "http://localhost:8080", "metra base URL")
	key := fs.String("key", os.Getenv("METRA_KEY"), "API key of a new tenant (or METRA_KEY)")
	settle := fs.Duration("settle", 6*time.Second, "wait after sending events, longer than the server's settle delay")
	timeout := fs.Duration("timeout", 2*time.Minute, "bound on each wait for the worker")
	dashboard := fs.String("dashboard", "http://localhost:3000", "dashboard URL for links; empty to omit them")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *key == "" {
		return errors.New("-key or METRA_KEY is required")
	}
	_, err := demo.Run(ctx, demo.Options{
		BaseURL:      *baseURL,
		APIKey:       *key,
		Now:          time.Now(),
		SettleWait:   *settle,
		Timeout:      *timeout,
		DashboardURL: *dashboard,
		Out:          os.Stdout,
	})
	return err
}
