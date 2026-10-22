package outbox

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/outbox/outboxdb"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// ErrNotFound means the tenant has no such endpoint.
var ErrNotFound = errors.New("outbox: endpoint not found")

// Endpoint is a tenant's webhook receiver.
type Endpoint struct {
	ID         uuid.UUID
	URL        string
	Events     []string
	CreatedAt  time.Time
	DisabledAt *time.Time
	// Secret signs every request. It is returned only by Create.
	Secret string
}

// Endpoints manages webhook endpoints.
type Endpoints struct {
	q             *outboxdb.Queries
	allowInsecure bool
}

// NewEndpoints returns the endpoint service. allowInsecure permits plain
// http and private addresses: for local development and tests only.
func NewEndpoints(pool *pgxpool.Pool, allowInsecure bool) *Endpoints {
	return &Endpoints{q: outboxdb.New(pool), allowInsecure: allowInsecure}
}

// Create adds an endpoint and returns its signing secret, once.
func (s *Endpoints) Create(ctx context.Context, tenantID uuid.UUID, rawURL string, events []string) (Endpoint, error) {
	if err := s.checkURL(rawURL); err != nil {
		return Endpoint{}, err
	}
	if len(events) == 0 {
		return Endpoint{}, validate.Errorf("events", "subscribe to at least one of %v", EventTypes)
	}
	for _, ev := range events {
		if !slices.Contains(EventTypes, ev) {
			return Endpoint{}, validate.Errorf("events", "unknown event %q; known: %v", ev, EventTypes)
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return Endpoint{}, err
	}
	secret := "whsec_" + base64.RawURLEncoding.EncodeToString(b)
	id, err := uuid.NewV7()
	if err != nil {
		return Endpoint{}, err
	}
	row, err := s.q.CreateEndpoint(ctx, outboxdb.CreateEndpointParams{
		ID: id, TenantID: tenantID, Url: rawURL, Secret: secret, Events: slices.Compact(slices.Sorted(slices.Values(events))),
	})
	if err != nil {
		return Endpoint{}, fmt.Errorf("insert endpoint: %w", err)
	}
	return Endpoint{ID: row.ID, URL: row.Url, Events: row.Events, CreatedAt: row.CreatedAt, DisabledAt: row.DisabledAt, Secret: secret}, nil
}

// List returns the tenant's endpoints, without secrets.
func (s *Endpoints) List(ctx context.Context, tenantID uuid.UUID) ([]Endpoint, error) {
	rows, err := s.q.ListEndpoints(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list endpoints: %w", err)
	}
	out := make([]Endpoint, len(rows))
	for i, r := range rows {
		out[i] = Endpoint{ID: r.ID, URL: r.Url, Events: r.Events, CreatedAt: r.CreatedAt, DisabledAt: r.DisabledAt}
	}
	return out, nil
}

// Disable stops new deliveries to an endpoint. Disabling twice keeps the
// first time.
func (s *Endpoints) Disable(ctx context.Context, tenantID, id uuid.UUID) (Endpoint, error) {
	row, err := s.q.DisableEndpoint(ctx, outboxdb.DisableEndpointParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Endpoint{}, ErrNotFound
	}
	if err != nil {
		return Endpoint{}, fmt.Errorf("disable endpoint: %w", err)
	}
	return Endpoint{ID: row.ID, URL: row.Url, Events: row.Events, CreatedAt: row.CreatedAt, DisabledAt: row.DisabledAt}, nil
}

func (s *Endpoints) checkURL(raw string) error {
	if len(raw) == 0 || len(raw) > 2048 {
		return validate.Errorf("url", "must be 1 to 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return validate.Errorf("url", "must be an absolute URL")
	}
	if u.User != nil {
		return validate.Errorf("url", "must not contain credentials")
	}
	if u.Scheme != "https" && (!s.allowInsecure || u.Scheme != "http") {
		return validate.Errorf("url", "must use https")
	}
	return nil
}

// SafeClient returns the HTTP client for webhook deliveries. Endpoint URLs
// come from tenants, so unless allowInsecure is set it refuses to connect
// to loopback, private, link-local, and other non-public addresses. The
// check runs on the resolved address at connect time, so DNS tricks cannot
// get around it. It never follows redirects.
func SafeClient(allowInsecure bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	if !allowInsecure {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || !publicIP(ip) {
				return fmt.Errorf("webhook: blocked address %s (not a public address)", host)
			}
			return nil
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	transport.Proxy = nil
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// sharedAddressSpace is 100.64.0.0/10 (carrier-grade NAT, RFC 6598).
var sharedAddressSpace = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func publicIP(ip net.IP) bool {
	switch {
	case ip.IsLoopback(), ip.IsPrivate(), ip.IsUnspecified(),
		ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast(), ip.IsMulticast(),
		sharedAddressSpace.Contains(ip):
		return false
	}
	return true
}
