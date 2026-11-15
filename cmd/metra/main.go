// Command metra is the single metra binary. Subcommands select the role.
//
//	metra serve                                   run the HTTP API and partition maintenance
//	metra worker                                  run the aggregator, webhook dispatcher and simulator
//	metra migrate                                 apply pending migrations, create partitions
//	metra partitions create -from 2025-01 -to 2025-06   create event partitions for a backfill
//	metra tenant create -name N -currency USD     create a tenant and its first key
//	metra apikey create -tenant ID -name N        add a key to a tenant
//	metra apikey revoke -tenant ID -id KEY_ID     revoke a key
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/health"
	"github.com/untamedbilal/metra/internal/httpapi"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/limit"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/outbox"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/platform/config"
	"github.com/untamedbilal/metra/internal/platform/db"
	"github.com/untamedbilal/metra/internal/platform/logging"
	"github.com/untamedbilal/metra/internal/simulate"
)

const usage = `usage: metra <command> [flags]

commands:
  serve              run the HTTP API and partition maintenance
  worker             run the aggregator, the webhook dispatcher and the simulator
  migrate            apply pending database migrations and create partitions
  partitions create  create monthly event partitions (-from YYYY-MM -to YYYY-MM)
  tenant create      create a tenant and print its first API key
  apikey create      create an API key for a tenant
  apikey revoke      revoke an API key
`

// partitionCheckInterval is how often serve re-runs partition maintenance
// (FR-ING-11).
const partitionCheckInterval = 24 * time.Hour

// statsFlushInterval is how often serve adds its ingest counts to
// ingest_stats (ADR-0012).
const statsFlushInterval = 5 * time.Second

// workerInterval is how often an idle worker looks for new events and due
// webhook deliveries.
const workerInterval = time.Second

var errUsage = errors.New("unknown or missing command")

func main() {
	err := run(os.Args[1:], os.Stdout)
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "metra:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	log := logging.New(os.Stderr, cfg.LogLevel)

	switch cmd := args[0]; {
	case cmd == "serve":
		return serve(ctx, cfg, log)
	case cmd == "worker":
		return worker(ctx, cfg, log)
	case cmd == "migrate":
		return migrate(ctx, cfg, log)
	case cmd == "partitions" && len(args) > 1 && args[1] == "create":
		return partitionsCreate(ctx, cfg, log, args[2:])
	case cmd == "tenant" && len(args) > 1 && args[1] == "create":
		return tenantCreate(ctx, cfg, args[2:], stdout)
	case cmd == "apikey" && len(args) > 1 && args[1] == "create":
		return apikeyCreate(ctx, cfg, args[2:], stdout)
	case cmd == "apikey" && len(args) > 1 && args[1] == "revoke":
		return apikeyRevoke(ctx, cfg, args[2:], stdout)
	default:
		return errUsage
	}
}

func serve(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// Partitions must exist before the first event arrives; after that the
	// maintenance loop keeps them ahead (FR-ING-11).
	if _, err := ingest.EnsureWindow(ctx, pool, time.Now()); err != nil {
		return err
	}
	go ingest.MaintainPartitions(ctx, pool, log, partitionCheckInterval)

	invoices := invoice.NewService(pool, invoice.Options{
		SettleDelay: cfg.SettleDelay, FinalizeGrace: cfg.FinalizeGrace, Logger: log,
	})
	// Ingest outcomes for the health view, flushed off the request path
	// (FR-UI-06, ADR-0012).
	stats := ingest.NewStats(pool)
	go stats.Run(ctx, log, statsFlushInterval)
	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.NewHandler(httpapi.Deps{
			Logger:    log,
			Auth:      auth.NewService(pool),
			Customers: customer.NewService(pool),
			Meters:    meter.NewService(pool),
			Events:    ingest.NewService(pool, ingest.Options{MaxFuture: cfg.IngestMaxFuture, Stats: stats}),
			Plans:     plan.NewService(pool),
			Invoices:  invoices,
			// The API queues and reads simulations; workers run them.
			Simulations: simulate.NewService(pool, invoices, simulate.Options{SettleDelay: cfg.SettleDelay, Logger: log}),
			Webhooks:    outbox.NewEndpoints(pool, cfg.WebhookAllowInsecure),
			Limits:      limit.NewService(pool),
			Health:      health.NewService(pool),
			DB:          pool,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("http server listening", slog.String("addr", cfg.HTTPAddr))
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	// The last requests' counts.
	if ferr := stats.Flush(shutdownCtx); ferr != nil {
		log.Warn("ingest stats not flushed at shutdown", slog.String("error", ferr.Error()))
	}
	return err
}

// worker runs the aggregator (FR-AGG-02), which also raises threshold alerts
// (FR-WHK-02), the webhook dispatcher (FR-WHK-03), and the simulation runner
// (FR-SIM-01). Any number of workers may run: all claim their work with SKIP
// LOCKED.
func worker(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	agg := aggregate.NewWorker(pool, aggregate.Options{OnBatch: limit.Thresholds(), Logger: log})
	dispatcher := outbox.NewDispatcher(pool, outbox.DispatcherOptions{
		Client: outbox.SafeClient(cfg.WebhookAllowInsecure, outbox.DefaultTimeout),
		Logger: log,
	})
	invoices := invoice.NewService(pool, invoice.Options{
		SettleDelay: cfg.SettleDelay, FinalizeGrace: cfg.FinalizeGrace, Logger: log,
	})
	sims := simulate.NewService(pool, invoices, simulate.Options{SettleDelay: cfg.SettleDelay, Logger: log})
	if cfg.WebhookAllowInsecure {
		log.Warn("webhooks may go to plain http and private addresses: local development only")
	}

	log.Info("worker started")
	var wg sync.WaitGroup
	wg.Go(func() { agg.Run(ctx, workerInterval) })
	wg.Go(func() { dispatcher.Run(ctx, workerInterval) })
	wg.Go(func() { sims.Run(ctx, workerInterval) })
	wg.Wait()
	log.Info("worker stopped")
	return nil
}

func migrate(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	results, err := db.Migrate(ctx, pool)
	for _, r := range results {
		log.Info("migration applied", slog.String("source", r.Source.Path), slog.String("duration", r.Duration.String()))
	}
	if err != nil {
		return err
	}
	log.Info("migrations up to date", slog.Int("applied", len(results)))

	created, err := ingest.EnsureWindow(ctx, pool, time.Now())
	logCreated(log, created)
	return err
}

func partitionsCreate(ctx context.Context, cfg config.Config, log *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("partitions create", flag.ContinueOnError)
	fromFlag := fs.String("from", "", "first month, YYYY-MM")
	toFlag := fs.String("to", "", "last month, YYYY-MM (default: -from)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	from, err := ingest.ParseMonth(*fromFlag)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	to := from
	if *toFlag != "" {
		if to, err = ingest.ParseMonth(*toFlag); err != nil {
			return fmt.Errorf("-to: %w", err)
		}
	}

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	created, err := ingest.EnsurePartitions(ctx, pool, from, to)
	logCreated(log, created)
	return err
}

func logCreated(log *slog.Logger, partitions []string) {
	for _, name := range partitions {
		log.Info("partition created", slog.String("partition", name))
	}
}

func tenantCreate(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("tenant create", flag.ContinueOnError)
	name := fs.String("name", "", "tenant name")
	currency := fs.String("currency", "USD", "ISO 4217 currency code")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return withService(ctx, cfg, func(svc *auth.Service) error {
		tenant, key, err := svc.CreateTenant(ctx, *name, *currency)
		if err != nil {
			return err
		}
		return printJSON(stdout, map[string]any{
			"tenant_id":  tenant.ID,
			"name":       tenant.Name,
			"currency":   tenant.Currency,
			"api_key_id": key.ID,
			"api_key":    key.Plain,
		})
	})
}

func apikeyCreate(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("apikey create", flag.ContinueOnError)
	tenant := fs.String("tenant", "", "tenant ID")
	name := fs.String("name", "", "key name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenantID, err := uuid.Parse(*tenant)
	if err != nil {
		return fmt.Errorf("-tenant: %w", err)
	}
	return withService(ctx, cfg, func(svc *auth.Service) error {
		key, err := svc.CreateKey(ctx, tenantID, *name)
		if err != nil {
			return err
		}
		return printJSON(stdout, map[string]any{"api_key_id": key.ID, "name": key.Name, "api_key": key.Plain})
	})
}

func apikeyRevoke(ctx context.Context, cfg config.Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("apikey revoke", flag.ContinueOnError)
	tenant := fs.String("tenant", "", "tenant ID")
	id := fs.String("id", "", "API key ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenantID, err := uuid.Parse(*tenant)
	if err != nil {
		return fmt.Errorf("-tenant: %w", err)
	}
	keyID, err := uuid.Parse(*id)
	if err != nil {
		return fmt.Errorf("-id: %w", err)
	}
	return withService(ctx, cfg, func(svc *auth.Service) error {
		key, err := svc.RevokeKey(ctx, tenantID, keyID)
		if err != nil {
			return err
		}
		return printJSON(stdout, map[string]any{"api_key_id": key.ID, "revoked_at": key.RevokedAt})
	})
}

func withService(ctx context.Context, cfg config.Config, fn func(*auth.Service) error) error {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	return fn(auth.NewService(pool))
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
