// Package customer manages the end customers of a tenant. Customers are
// keyed by the tenant's own external ID, which events refer to (FR-ING-02).
package customer

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/customer/customerdb"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

var (
	// ErrExists means the tenant already has a customer with this external ID.
	ErrExists = errors.New("customer: already exists")
	// ErrNotFound means the tenant has no such customer.
	ErrNotFound = errors.New("customer: not found")
)

type Customer struct {
	ID         uuid.UUID
	TenantID   uuid.UUID
	ExternalID string
	Name       string
	CreatedAt  time.Time
}

type Service struct {
	q *customerdb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{q: customerdb.New(pool)}
}

// Create adds a customer. The name is optional.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, externalID, name string) (Customer, error) {
	if err := validate.Text("external_id", externalID, 255); err != nil {
		return Customer{}, err
	}
	if utf8.RuneCountInString(name) > 200 {
		return Customer{}, validate.Errorf("name", "must be at most 200 characters")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Customer{}, err
	}
	row, err := s.q.CreateCustomer(ctx, customerdb.CreateCustomerParams{
		ID: id, TenantID: tenantID, ExternalID: externalID, Name: name,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
			return Customer{}, ErrExists
		}
		return Customer{}, fmt.Errorf("insert customer: %w", err)
	}
	return Customer(row), nil
}

// Get returns a customer by the tenant's external ID.
func (s *Service) Get(ctx context.Context, tenantID uuid.UUID, externalID string) (Customer, error) {
	row, err := s.q.GetCustomer(ctx, customerdb.GetCustomerParams{TenantID: tenantID, ExternalID: externalID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Customer{}, ErrNotFound
	}
	if err != nil {
		return Customer{}, fmt.Errorf("get customer: %w", err)
	}
	return Customer(row), nil
}

// List returns a page of the tenant's customers by external ID, and the
// cursor of the next page ("" on the last).
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, cursor string, limit int) ([]Customer, string, error) {
	if limit < 1 || limit > 1000 {
		return nil, "", validate.Errorf("limit", "must be 1 to 1000")
	}
	after := ""
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || len(b) == 0 {
			return nil, "", validate.Errorf("cursor", "is not a cursor from this list")
		}
		after = string(b)
	}
	rows, err := s.q.ListCustomers(ctx, customerdb.ListCustomersParams{TenantID: tenantID, After: after, Lim: int32(limit) + 1}) //nolint:gosec // bounded
	if err != nil {
		return nil, "", fmt.Errorf("list customers: %w", err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(rows[limit-1].ExternalID))
	}
	out := make([]Customer, len(rows))
	for i, r := range rows {
		out[i] = Customer(r)
	}
	return out, next, nil
}
