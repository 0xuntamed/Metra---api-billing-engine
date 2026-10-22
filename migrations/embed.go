// Package migrations embeds the versioned SQL migrations so the metra binary
// can apply them without the source tree (NFR-09).
package migrations

import "embed"

// FS holds every migration file, applied in version order by goose.
//
//go:embed *.sql
var FS embed.FS
