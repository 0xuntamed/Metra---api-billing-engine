package config

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadRequiresDatabaseURL(t *testing.T) {
	_, err := Load(env(nil))
	require.ErrorContains(t, err, "METRA_DATABASE_URL")
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"METRA_DATABASE_URL": "postgres://x"}))
	require.NoError(t, err)
	assert.Equal(t, ":8080", cfg.HTTPAddr)
	assert.Equal(t, slog.LevelInfo, cfg.LogLevel)
	assert.Equal(t, 15*time.Second, cfg.ShutdownTimeout)
	assert.Equal(t, 5*time.Second, cfg.SettleDelay)
	assert.Equal(t, 24*time.Hour, cfg.FinalizeGrace)
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"METRA_DATABASE_URL":      "postgres://x",
		"METRA_HTTP_ADDR":         ":9000",
		"METRA_LOG_LEVEL":         "debug",
		"METRA_SHUTDOWN_TIMEOUT":  "3s",
		"METRA_INGEST_MAX_FUTURE": "48h",
	}))
	require.NoError(t, err)
	assert.Equal(t, ":9000", cfg.HTTPAddr)
	assert.Equal(t, slog.LevelDebug, cfg.LogLevel)
	assert.Equal(t, 3*time.Second, cfg.ShutdownTimeout)
	assert.Equal(t, 48*time.Hour, cfg.IngestMaxFuture)
}

func TestLoadRejectsBadValues(t *testing.T) {
	for name, m := range map[string]map[string]string{
		"log level": {"METRA_DATABASE_URL": "postgres://x", "METRA_LOG_LEVEL": "loud"},
		"timeout":   {"METRA_DATABASE_URL": "postgres://x", "METRA_SHUTDOWN_TIMEOUT": "soon"},
		"negative":  {"METRA_DATABASE_URL": "postgres://x", "METRA_SHUTDOWN_TIMEOUT": "-1s"},
		"future":    {"METRA_DATABASE_URL": "postgres://x", "METRA_INGEST_MAX_FUTURE": "week"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(env(m))
			require.Error(t, err)
		})
	}
}

func TestLoadWebhookAllowInsecure(t *testing.T) {
	cfg, err := Load(env(map[string]string{"METRA_DATABASE_URL": "postgres://x"}))
	require.NoError(t, err)
	assert.False(t, cfg.WebhookAllowInsecure, "secure by default")

	cfg, err = Load(env(map[string]string{"METRA_DATABASE_URL": "postgres://x", "METRA_WEBHOOK_ALLOW_INSECURE": "true"}))
	require.NoError(t, err)
	assert.True(t, cfg.WebhookAllowInsecure)

	_, err = Load(env(map[string]string{"METRA_DATABASE_URL": "postgres://x", "METRA_WEBHOOK_ALLOW_INSECURE": "yes"}))
	require.Error(t, err)
}
