package customer_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/testutil/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestCreateAndGet(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewDB(t)
	authSvc := auth.NewService(pool)
	a, _, err := authSvc.CreateTenant(ctx, "A", "USD")
	require.NoError(t, err)
	b, _, err := authSvc.CreateTenant(ctx, "B", "USD")
	require.NoError(t, err)
	svc := customer.NewService(pool)

	c, err := svc.Create(ctx, a.ID, "cus_acme", "Acme Inc")
	require.NoError(t, err)
	assert.Equal(t, "cus_acme", c.ExternalID)

	got, err := svc.Get(ctx, a.ID, "cus_acme")
	require.NoError(t, err)
	assert.Equal(t, c, got)

	_, err = svc.Create(ctx, a.ID, "cus_acme", "")
	require.ErrorIs(t, err, customer.ErrExists)

	// FR-AUTH-02: B can neither see A's customer nor collide with its ID.
	_, err = svc.Get(ctx, b.ID, "cus_acme")
	require.ErrorIs(t, err, customer.ErrNotFound)
	_, err = svc.Create(ctx, b.ID, "cus_acme", "")
	require.NoError(t, err)
}

func TestCreateValidation(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.NewDB(t)
	tn, _, err := auth.NewService(pool).CreateTenant(ctx, "A", "USD")
	require.NoError(t, err)
	svc := customer.NewService(pool)

	for _, c := range []struct{ id, name string }{
		{"", ""},
		{strings.Repeat("x", 256), ""},
		{"a\nb", ""},
		{"ok", strings.Repeat("n", 201)},
	} {
		_, err := svc.Create(ctx, tn.ID, c.id, c.name)
		var vErr *validate.Error
		assert.ErrorAs(t, err, &vErr, "%q", c.id)
	}
}
