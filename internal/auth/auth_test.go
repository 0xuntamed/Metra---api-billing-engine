package auth_test

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestCreateTenantAndAuthenticate(t *testing.T) {
	ctx := context.Background()
	svc := auth.NewService(pgtest.NewDB(t))

	tenant, key, err := svc.CreateTenant(ctx, "Acme", "USD")
	require.NoError(t, err)
	assert.Equal(t, "Acme", tenant.Name)
	assert.Equal(t, "USD", tenant.Currency)
	assert.Equal(t, tenant.ID, key.TenantID)
	assert.Equal(t, key.Plain[:8], key.KeyPrefix)

	p, err := svc.Authenticate(ctx, key.Plain)
	require.NoError(t, err)
	assert.Equal(t, auth.Principal{TenantID: tenant.ID, KeyID: key.ID}, p)
}

func TestAuthenticateRejectsUnknownAndMalformed(t *testing.T) {
	ctx := context.Background()
	svc := auth.NewService(pgtest.NewDB(t))

	unknown, err := auth.GenerateKey()
	require.NoError(t, err)
	for _, k := range []string{"", "nope", unknown} {
		_, err := svc.Authenticate(ctx, k)
		assert.ErrorIs(t, err, auth.ErrUnauthenticated, "key %q", k)
	}
}

// FR-AUTH-03: a revoked key fails at once. Revoking twice is a no-op.
func TestRevokeKeyFailsAtOnce(t *testing.T) {
	ctx := context.Background()
	svc := auth.NewService(pgtest.NewDB(t))
	tenant, _, err := svc.CreateTenant(ctx, "Acme", "USD")
	require.NoError(t, err)
	key, err := svc.CreateKey(ctx, tenant.ID, "ci")
	require.NoError(t, err)

	revoked, err := svc.RevokeKey(ctx, tenant.ID, key.ID)
	require.NoError(t, err)
	require.NotNil(t, revoked.RevokedAt)

	_, err = svc.Authenticate(ctx, key.Plain)
	assert.ErrorIs(t, err, auth.ErrUnauthenticated)

	again, err := svc.RevokeKey(ctx, tenant.ID, key.ID)
	require.NoError(t, err)
	assert.Equal(t, revoked.RevokedAt, again.RevokedAt)
}

// FR-AUTH-02, FR-AUTH-04: a tenant cannot see or revoke another tenant's keys.
func TestServiceTenantIsolation(t *testing.T) {
	ctx := context.Background()
	svc := auth.NewService(pgtest.NewDB(t))
	a, keyA, err := svc.CreateTenant(ctx, "A", "USD")
	require.NoError(t, err)
	b, keyB, err := svc.CreateTenant(ctx, "B", "EUR")
	require.NoError(t, err)

	keysA, err := svc.ListKeys(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, keysA, 1)
	assert.Equal(t, keyA.ID, keysA[0].ID)

	_, err = svc.RevokeKey(ctx, a.ID, keyB.ID)
	assert.ErrorIs(t, err, auth.ErrNotFound)

	_, err = svc.Authenticate(ctx, keyB.Plain)
	require.NoError(t, err, "B's key must still work")
	keysB, err := svc.ListKeys(ctx, b.ID)
	require.NoError(t, err)
	require.Len(t, keysB, 1)
	assert.Nil(t, keysB[0].RevokedAt)
}

// FR-AUTH-01, NFR-06: only the hash of a key is stored.
func TestOnlyKeyHashIsStored(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewDB(t)
	svc := auth.NewService(pool)
	_, key, err := svc.CreateTenant(ctx, "Acme", "USD")
	require.NoError(t, err)

	var row string
	var hash []byte
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT k::text, key_hash FROM api_keys k WHERE id = $1`, key.ID).Scan(&row, &hash))
	assert.NotContains(t, row, key.Plain)
	want := sha256.Sum256([]byte(key.Plain))
	assert.Equal(t, want[:], hash)
}

func TestValidation(t *testing.T) {
	ctx := context.Background()
	svc := auth.NewService(pgtest.NewDB(t))

	var vErr *validate.Error
	_, _, err := svc.CreateTenant(ctx, "", "USD")
	require.ErrorAs(t, err, &vErr)
	assert.Equal(t, "name", vErr.Field)

	for _, cur := range []string{"usd", "ABC", "XAU"} { // XAU has no minor unit (ADR-0006)
		_, _, err = svc.CreateTenant(ctx, "Acme", cur)
		require.ErrorAs(t, err, &vErr, cur)
		assert.Equal(t, "currency", vErr.Field)
	}
	for _, cur := range []string{"JPY", "BHD"} {
		_, _, err = svc.CreateTenant(ctx, "Acme "+cur, cur)
		require.NoError(t, err, cur)
	}

	tenant, _, err := svc.CreateTenant(ctx, "Acme", "USD")
	require.NoError(t, err)
	_, err = svc.CreateKey(ctx, tenant.ID, "")
	require.ErrorAs(t, err, &vErr)
}

func TestCreateKeyForUnknownTenant(t *testing.T) {
	svc := auth.NewService(pgtest.NewDB(t))
	_, err := svc.CreateKey(context.Background(), uuid.New(), "ci")
	assert.ErrorIs(t, err, auth.ErrNotFound)
}
