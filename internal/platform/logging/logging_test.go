package logging

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
)

// NFR-06: secrets never reach the logs, even when code logs them by mistake.
func TestNewRedactsSecrets(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf, slog.LevelInfo)

	log.Info("oops",
		slog.String("Authorization", "Bearer mtr_secret1"),
		slog.String("api_key", "mtr_secret2"),
		slog.String("database_url", "postgres://u:hunter2@db/metra"),
		slog.String("tenant_id", "t-1"))

	out := buf.String()
	for _, secret := range []string{"mtr_secret1", "mtr_secret2", "hunter2"} {
		assert.NotContains(t, out, secret)
	}
	assert.Contains(t, out, `"tenant_id":"t-1"`)
	assert.Contains(t, out, redacted)
}

func TestNewRespectsLevel(t *testing.T) {
	var buf bytes.Buffer
	New(&buf, slog.LevelWarn).Info("hidden")
	assert.Empty(t, buf.String())
}
