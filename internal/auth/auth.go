// Package auth owns tenants, API keys, and the tenant scope of a request
// (FR-AUTH-01..04).
package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/auth/authdb"
	"github.com/untamedbilal/metra/internal/money"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

var (
	// ErrUnauthenticated means the key is missing, malformed, unknown, or
	// revoked. Callers must not tell these cases apart in responses.
	ErrUnauthenticated = errors.New("auth: unauthenticated")
	// ErrNotFound means the record does not exist for this tenant. A record
	// owned by another tenant is also "not found" (FR-AUTH-02).
	ErrNotFound = errors.New("auth: not found")
)

// Principal is the authenticated caller of a request.
type Principal struct {
	TenantID uuid.UUID
	KeyID    uuid.UUID
}

type Tenant struct {
	ID        uuid.UUID
	Name      string
	Currency  string
	CreatedAt time.Time
}

// APIKey is the stored view of a key. It never holds the plain key.
type APIKey struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	Name      string
	KeyPrefix string
	CreatedAt time.Time
	RevokedAt *time.Time
}

// NewKey is a freshly created key. Plain is shown once and never stored.
type NewKey struct {
	APIKey
	Plain string
}

// Service manages tenants and API keys.
type Service struct {
	pool *pgxpool.Pool
	q    *authdb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, q: authdb.New(pool)}
}

// CreateTenant creates a tenant and its first API key in one transaction.
func (s *Service) CreateTenant(ctx context.Context, name, currency string) (Tenant, NewKey, error) {
	if err := validate.Text("name", name, 200); err != nil {
		return Tenant{}, NewKey{}, err
	}
	if _, ok := money.Lookup(currency); !ok {
		return Tenant{}, NewKey{}, validate.Errorf("currency", "must be an ISO 4217 currency code with a minor unit, such as USD")
	}

	var (
		tenant Tenant
		key    NewKey
	)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		row, err := q.CreateTenant(ctx, authdb.CreateTenantParams{ID: id, Name: name, Currency: currency})
		if err != nil {
			return fmt.Errorf("insert tenant: %w", err)
		}
		tenant = Tenant(row)
		key, err = createKey(ctx, q, tenant.ID, "bootstrap")
		return err
	})
	if err != nil {
		return Tenant{}, NewKey{}, err
	}
	return tenant, key, nil
}

// CreateKey adds an API key to a tenant.
func (s *Service) CreateKey(ctx context.Context, tenantID uuid.UUID, name string) (NewKey, error) {
	if err := validate.Text("name", name, 100); err != nil {
		return NewKey{}, err
	}
	return createKey(ctx, s.q, tenantID, name)
}

func createKey(ctx context.Context, q *authdb.Queries, tenantID uuid.UUID, name string) (NewKey, error) {
	plain, err := GenerateKey()
	if err != nil {
		return NewKey{}, fmt.Errorf("generate key: %w", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return NewKey{}, err
	}
	row, err := q.CreateAPIKey(ctx, authdb.CreateAPIKeyParams{
		ID:        id,
		TenantID:  tenantID,
		Name:      name,
		KeyPrefix: displayPrefix(plain),
		KeyHash:   HashKey(plain),
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" { // foreign_key_violation
			return NewKey{}, ErrNotFound
		}
		return NewKey{}, fmt.Errorf("insert api key: %w", err)
	}
	return NewKey{APIKey: APIKey(row), Plain: plain}, nil
}

// ListKeys returns the tenant's keys, oldest first.
func (s *Service) ListKeys(ctx context.Context, tenantID uuid.UUID) ([]APIKey, error) {
	rows, err := s.q.ListAPIKeys(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	keys := make([]APIKey, len(rows))
	for i, r := range rows {
		keys[i] = APIKey(r)
	}
	return keys, nil
}

// RevokeKey revokes a key at once (FR-AUTH-03). Revoking twice is a no-op.
func (s *Service) RevokeKey(ctx context.Context, tenantID, keyID uuid.UUID) (APIKey, error) {
	row, err := s.q.RevokeAPIKey(ctx, authdb.RevokeAPIKeyParams{TenantID: tenantID, ID: keyID})
	if errors.Is(err, pgx.ErrNoRows) {
		return APIKey{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, fmt.Errorf("revoke api key: %w", err)
	}
	return APIKey(row), nil
}

// Authenticate resolves a plain API key to its tenant. There is no cache, so
// a revoked key fails on the very next request (FR-AUTH-03).
func (s *Service) Authenticate(ctx context.Context, plain string) (Principal, error) {
	if !wellFormed(plain) {
		return Principal{}, ErrUnauthenticated
	}
	row, err := s.q.AuthenticateAPIKey(ctx, HashKey(plain))
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, fmt.Errorf("authenticate: %w", err)
	}
	return Principal{TenantID: row.TenantID, KeyID: row.KeyID}, nil
}

type principalKey struct{}

// WithPrincipal returns a context scoped to the caller's tenant.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the caller set by the auth middleware.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// GetTenant returns a tenant by ID.
func (s *Service) GetTenant(ctx context.Context, id uuid.UUID) (Tenant, error) {
	row, err := s.q.GetTenant(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, fmt.Errorf("get tenant: %w", err)
	}
	return Tenant(row), nil
}
