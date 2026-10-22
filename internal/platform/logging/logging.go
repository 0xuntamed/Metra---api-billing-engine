// Package logging builds the structured JSON logger used by every role.
package logging

import (
	"io"
	"log/slog"
	"strings"
)

// redactedKeys are attribute keys whose values are never written to logs,
// whatever their content (NFR-06).
var redactedKeys = map[string]bool{
	"authorization": true,
	"api_key":       true,
	"password":      true,
	"database_url":  true,
}

const redacted = "[REDACTED]"

// New returns a JSON logger that writes to w at the given level and redacts
// secret-bearing attributes.
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if redactedKeys[strings.ToLower(a.Key)] {
				return slog.String(a.Key, redacted)
			}
			return a
		},
	}))
}
