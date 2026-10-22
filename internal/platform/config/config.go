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
}

// Load reads the configuration through getenv (os.Getenv in production) and
// fails fast on missing or invalid values.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		DatabaseURL:     getenv("METRA_DATABASE_URL"),
		HTTPAddr:        getenv("METRA_HTTP_ADDR"),
		ShutdownTimeout: 15 * time.Second,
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

	if v := getenv("METRA_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("METRA_SHUTDOWN_TIMEOUT: invalid duration %q", v)
		}
		cfg.ShutdownTimeout = d
	}
	return cfg, nil
}
