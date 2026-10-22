package db_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/platform/db"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// NFR-09: migrations apply to an empty database, and a second run is a no-op.
func TestMigrateFromEmpty(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewDB(t) // already migrated once

	results, err := db.Migrate(ctx, pool)
	require.NoError(t, err)
	assert.Empty(t, results, "second run must apply nothing")

	for _, table := range []string{"tenants", "api_keys"} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = $1)`, table).Scan(&exists))
		assert.True(t, exists, table)
	}
}

func TestOpenRejectsBadURLWithoutEchoingIt(t *testing.T) {
	_, err := db.Open(context.Background(), "postgres://user:hunter2@[bad")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "hunter2")
}
