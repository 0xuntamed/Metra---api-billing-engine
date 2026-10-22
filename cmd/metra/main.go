// Command metra is the single metra binary. Subcommands select the role.
//
//	metra serve                                   run the HTTP API
//	metra migrate                                 apply pending migrations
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
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/httpapi"
	"github.com/untamedbilal/metra/internal/platform/config"
	"github.com/untamedbilal/metra/internal/platform/db"
	"github.com/untamedbilal/metra/internal/platform/logging"
)

const usage = `usage: metra <command> [flags]

commands:
  serve            run the HTTP API
  migrate          apply pending database migrations
  tenant create    create a tenant and print its first API key
  apikey create    create an API key for a tenant
  apikey revoke    revoke an API key
`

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
	case cmd == "migrate":
		return migrate(ctx, cfg, log)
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

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.NewHandler(httpapi.Deps{
			Logger: log,
			Auth:   auth.NewService(pool),
			DB:     pool,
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
	return srv.Shutdown(shutdownCtx)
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
	return nil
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
