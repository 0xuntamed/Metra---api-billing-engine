package db_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This is a guard, not a SQL parser. It enforces FR-AUTH-04 and rule 15.2:
// every query in a sqlc query file that touches a table with a tenant_id
// column must scope by tenant_id, in its WHERE clause or its INSERT column
// list. A query that cannot do so must say why with a comment:
//
//	-- tenant-scope: exempt (reason)

var repo = os.DirFS("../../..")

var (
	createTableRe = regexp.MustCompile(`(?is)CREATE TABLE\s+(\w+)\s*\((.*?)\n\);`)
	tableRefRe    = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+(\w+)`)
	insertColsRe  = regexp.MustCompile(`(?is)INSERT\s+INTO\s+\w+\s*\(([^)]*)\)`)
	whereTenantRe = regexp.MustCompile(`(?is)\bWHERE\b.*\btenant_id\s*(=|IN\b)`)
	exemptRe      = regexp.MustCompile(`--\s*tenant-scope:\s*exempt\s*\(.+\)`)
	queryNameRe   = regexp.MustCompile(`--\s*name:\s*(\w+)`)
)

func TestQueriesAreTenantScoped(t *testing.T) {
	scoped := tenantScopedTables(t)
	require.NotEmpty(t, scoped, "no tenant-scoped tables found; the check would pass vacuously")

	queries := 0
	err := fs.WalkDir(repo, "internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".sql" {
			return err
		}
		src, err := fs.ReadFile(repo, path)
		if err != nil {
			return err
		}
		for _, q := range splitQueries(string(src)) {
			queries++
			if name, table := unscoped(q, scoped); table != "" {
				t.Errorf("%s: query %s touches tenant-scoped table %q without scoping by tenant_id "+
					"(add it, or a `-- tenant-scope: exempt (reason)` comment)", path, name, table)
			}
		}
		return nil
	})
	require.NoError(t, err)
	require.NotZero(t, queries, "no queries found; the check would pass vacuously")
}

func tenantScopedTables(t *testing.T) map[string]bool {
	t.Helper()
	files, err := fs.Glob(repo, "migrations/*.sql")
	require.NoError(t, err)
	scoped := map[string]bool{}
	for _, f := range files {
		src, err := fs.ReadFile(repo, f)
		require.NoError(t, err)
		for _, m := range createTableRe.FindAllStringSubmatch(string(src), -1) {
			if regexp.MustCompile(`(?m)^\s*tenant_id\s`).MatchString(m[2]) {
				scoped[strings.ToLower(m[1])] = true
			}
		}
	}
	return scoped
}

func splitQueries(src string) []string {
	parts := strings.Split(src, "-- name:")
	out := make([]string, 0, len(parts))
	for _, p := range parts[1:] {
		out = append(out, "-- name:"+p)
	}
	return out
}

// unscoped returns the query name and the tenant-scoped table it touches
// without a tenant_id scope, or an empty table if the query is fine.
func unscoped(q string, scoped map[string]bool) (name, table string) {
	name = queryNameRe.FindStringSubmatch(q)[1]
	if exemptRe.MatchString(q) {
		return name, ""
	}
	code := stripComments(q)

	for _, m := range tableRefRe.FindAllStringSubmatch(code, -1) {
		if scoped[strings.ToLower(m[1])] {
			table = m[1]
			break
		}
	}
	if table == "" {
		return name, ""
	}

	if cols := insertColsRe.FindStringSubmatch(code); cols != nil {
		if regexp.MustCompile(`\btenant_id\b`).MatchString(cols[1]) {
			return name, ""
		}
	} else if whereTenantRe.MatchString(code) {
		return name, ""
	}
	return name, table
}

// The guard itself must be seen to fail on bad queries.
func TestTenantScopeGuard(t *testing.T) {
	scoped := map[string]bool{"api_keys": true}
	for q, wantFlag := range map[string]bool{
		"-- name: A :many\nSELECT id, tenant_id FROM api_keys;":                                       true,
		"-- name: B :many\nSELECT id FROM api_keys WHERE id = $1;":                                    true,
		"-- name: C :exec\nUPDATE api_keys SET name = $1 WHERE id = $2;":                              true,
		"-- name: D :exec\nDELETE FROM api_keys WHERE id = $1; -- tenant_id = later":                  true,
		"-- name: E :one\nINSERT INTO api_keys (id, name) VALUES ($1, $2);":                           true,
		"-- name: F :many\nSELECT id FROM api_keys WHERE tenant_id = $1;":                             false,
		"-- name: G :one\nINSERT INTO api_keys (id, tenant_id) VALUES ($1, $2);":                      false,
		"-- name: H :many\nSELECT k.id FROM api_keys k WHERE k.tenant_id IN (SELECT 1);":              false,
		"-- name: I :one\n-- tenant-scope: exempt (auth lookup)\nSELECT id FROM api_keys WHERE x=$1;": false,
		"-- name: J :one\n-- tenant-scope: exempt\nSELECT id FROM api_keys WHERE x = $1;":             true,
		"-- name: K :one\nSELECT id FROM tenants WHERE id = $1;":                                      false,
	} {
		name, table := unscoped(q, scoped)
		assert.Equal(t, wantFlag, table != "", "query %s", name)
	}
}

func stripComments(q string) string {
	var b strings.Builder
	for _, line := range strings.Split(q, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}
