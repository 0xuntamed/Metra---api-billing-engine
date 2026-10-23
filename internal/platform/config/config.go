// Package config loads process configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Config is the runtime configuration shared by all metra roles.
type Config struct {
	// DatabaseURL is a Postgres connection string. It holds a password, so it
	// must never be logged (NFR-06).
	DatabaseURL     string
	HTTPAddr        string
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	// IngestMaxFuture is how far ahead of now occurred_at may be (FR-ING-08).
	// Zero means the ingest default of 7 days.
	IngestMaxFuture time.Duration
	// SettleDelay is subtracted from the database clock to get an invoice's
	// cutoff, so in-flight ingest transactions have committed (TL-4).
	SettleDelay time.Duration
	// FinalizeGrace is how long after a period ends it becomes eligible to
	// finalize: the watermark is period end + grace (FR-INV-09).
	FinalizeGrace time.Duration
	// WebhookAllowInsecure lets webhooks go to plain http and private
	// addresses. Local development and tests only (ADR-0010).
	WebhookAllowInsecure bool
}

// Load reads the configuration through getenv (os.Getenv in production) and
// fails fast on missing or invalid values.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		DatabaseURL:     getenv("METRA_DATABASE_URL"),
		HTTPAddr:        getenv("METRA_HTTP_ADDR"),
		ShutdownTimeout: 15 * time.Second,
		SettleDelay:     5 * time.Second,
		FinalizeGrace:   24 * time.Hour,
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("METRA_DATABASE_URL is required")
	}
	if cfg.HTTPAddr == "" {
		cfg.HTTPAddr = ":8080"
	}

	level := getenv("METRA_LOG_LEVEL")
	if level == "" {
		level = "info"
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(strings.ToUpper(level))); err != nil {
		return Config{}, fmt.Errorf("METRA_LOG_LEVEL: %w", err)
	}

	switch v := getenv("METRA_WEBHOOK_ALLOW_INSECURE"); v {
	case "", "false":
	case "true":
		cfg.WebhookAllowInsecure = true
	default:
		return Config{}, fmt.Errorf("METRA_WEBHOOK_ALLOW_INSECURE: want true or false, got %q", v)
	}

	for name, dst := range map[string]*time.Duration{
		"METRA_SHUTDOWN_TIMEOUT":  &cfg.ShutdownTimeout,
		"METRA_INGEST_MAX_FUTURE": &cfg.IngestMaxFuture,
		"METRA_SETTLE_DELAY":      &cfg.SettleDelay,
		"METRA_FINALIZE_GRACE":    &cfg.FinalizeGrace,
	} {
		if v := getenv(name); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return Config{}, fmt.Errorf("%s: invalid duration %q", name, v)
			}
			*dst = d
		}
	}
	return cfg, nil
}
