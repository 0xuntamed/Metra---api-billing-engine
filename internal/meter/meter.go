// Package meter defines meters and turns events into usage numbers
// (FR-MTR-01..05).
package meter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/untamedbilal/metra/internal/canonjson"
	"github.com/untamedbilal/metra/internal/meter/meterdb"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// Aggregation is how a meter turns events into a number (FR-MTR-02).
type Aggregation string

const (
	Count       Aggregation = "count"
	Sum         Aggregation = "sum"
	Max         Aggregation = "max"
	UniqueCount Aggregation = "unique_count"
)

var (
	// ErrExists means the tenant already has a meter with this key.
	ErrExists = errors.New("meter: already exists")
	// ErrNotFound means the tenant has no such meter.
	ErrNotFound = errors.New("meter: not found")
)

const (
	maxFilterProps  = 20
	maxFilterValues = 100
	// maxFilterSets caps the combinations filterSets expands to.
	maxFilterSets = 1000
)

var keyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// Meter is a stored meter. Meters never change once created; to change one,
// create a new meter with a new key (FR-MTR-04).
type Meter struct {
	ID            uuid.UUID
	Key           string
	EventType     string
	Aggregation   Aggregation
	ValueProperty string // empty for count
	// Filters is canonical JSON: {"property": [allowed values, ...]}.
	Filters   json.RawMessage
	CreatedAt time.Time
}

// Definition is the input for a new meter.
type Definition struct {
	Key           string
	EventType     string
	Aggregation   Aggregation
	ValueProperty string
	// Filters maps a property to one allowed value or a list of them
	// (FR-MTR-03). Null or empty means no filter.
	Filters json.RawMessage
}

type Service struct {
	q *meterdb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{q: meterdb.New(pool)}
}

// Create validates and stores a meter.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, d Definition) (Meter, error) {
	filters, err := checkDefinition(d)
	if err != nil {
		return Meter{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Meter{}, err
	}
	var valueProp *string
	if d.Aggregation != Count {
		valueProp = &d.ValueProperty
	}
	row, err := s.q.CreateMeter(ctx, meterdb.CreateMeterParams{
		ID:            id,
		TenantID:      tenantID,
		Key:           d.Key,
		EventType:     d.EventType,
		Aggregation:   string(d.Aggregation),
		ValueProperty: valueProp,
		Filters:       filters,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
			return Meter{}, ErrExists
		}
		return Meter{}, fmt.Errorf("insert meter: %w", err)
	}
	return fromRow(row), nil
}

// List returns the tenant's meters by key.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID) ([]Meter, error) {
	rows, err := s.q.ListMeters(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list meters: %w", err)
	}
	out := make([]Meter, len(rows))
	for i, r := range rows {
		out[i] = fromRow(r)
	}
	return out, nil
}

// Get returns one meter by key.
func (s *Service) Get(ctx context.Context, tenantID uuid.UUID, key string) (Meter, error) {
	row, err := s.q.GetMeter(ctx, meterdb.GetMeterParams{TenantID: tenantID, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return Meter{}, ErrNotFound
	}
	if err != nil {
		return Meter{}, fmt.Errorf("get meter: %w", err)
	}
	return fromRow(row), nil
}

func fromRow(r meterdb.Meter) Meter {
	m := Meter{
		ID:          r.ID,
		Key:         r.Key,
		EventType:   r.EventType,
		Aggregation: Aggregation(r.Aggregation),
		Filters:     json.RawMessage(r.Filters),
		CreatedAt:   r.CreatedAt,
	}
	if r.ValueProperty != nil {
		m.ValueProperty = *r.ValueProperty
	}
	return m
}

// checkDefinition validates d and returns its filters in canonical form.
func checkDefinition(d Definition) ([]byte, error) {
	if !keyRe.MatchString(d.Key) {
		return nil, validate.Errorf("key", "must match %s", keyRe)
	}
	if err := validate.Text("event_type", d.EventType, 255); err != nil {
		return nil, err
	}
	switch d.Aggregation {
	case Count:
		if d.ValueProperty != "" {
			return nil, validate.Errorf("value_property", "must be empty for a count meter")
		}
	case Sum, Max, UniqueCount:
		if err := validate.Text("value_property", d.ValueProperty, 255); err != nil {
			return nil, err
		}
	default:
		return nil, validate.Errorf("aggregation", "must be one of count, sum, max, unique_count")
	}
	return normalizeFilters(d.Filters)
}

// normalizeFilters turns {"p": v} or {"p": [v, ...]} into canonical
// {"p": [v, ...]}. Values must be strings, numbers, or booleans.
func normalizeFilters(raw json.RawMessage) ([]byte, error) {
	out := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		v, err := canonjson.Parse(raw)
		if err != nil {
			return nil, validate.Errorf("filters", "must be a JSON object")
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, validate.Errorf("filters", "must be a JSON object")
		}
		if len(obj) > maxFilterProps {
			return nil, validate.Errorf("filters", "at most %d properties", maxFilterProps)
		}
		for prop, val := range obj {
			if err := validate.Text("filters", prop, 255); err != nil {
				return nil, validate.Errorf("filters", "property names must be 1 to 255 characters without control characters")
			}
			values, ok := val.([]any)
			if !ok {
				values = []any{val}
			}
			if len(values) == 0 || len(values) > maxFilterValues {
				return nil, validate.Errorf("filters", "%q needs 1 to %d values", prop, maxFilterValues)
			}
			for _, x := range values {
				switch x.(type) {
				case string, json.Number, bool:
				default:
					return nil, validate.Errorf("filters", "%q values must be strings, numbers, or booleans", prop)
				}
			}
			out[prop] = values
		}
	}
	b, err := canonjson.Marshal(out)
	if err != nil {
		return nil, validate.Errorf("filters", "%s", err)
	}
	if _, err := filterSets(b); err != nil {
		return nil, err
	}
	return b, nil
}

// filterSets expands canonical filters into every combination of one
// allowed value per property, each a canonical JSON object. An event matches
// the filters when its properties contain one of the sets, which Postgres
// checks with a single jsonb containment per row (ADR-0005). No filters
// gives no sets.
func filterSets(filters []byte) ([][]byte, error) {
	v, err := canonjson.Parse(filters)
	if err != nil {
		return nil, err
	}
	obj, _ := v.(map[string]any)
	if len(obj) == 0 {
		return nil, nil
	}
	props := make([]string, 0, len(obj))
	for p := range obj {
		props = append(props, p)
	}
	slices.Sort(props)

	sets := []map[string]any{{}}
	for _, p := range props {
		values, _ := obj[p].([]any)
		if len(sets)*len(values) > maxFilterSets {
			return nil, validate.Errorf("filters", "allow at most %d combinations of values", maxFilterSets)
		}
		next := make([]map[string]any, 0, len(sets)*len(values))
		for _, s := range sets {
			for _, val := range values {
				c := maps.Clone(s)
				c[p] = val
				next = append(next, c)
			}
		}
		sets = next
	}

	out := make([][]byte, len(sets))
	for i, s := range sets {
		if out[i], err = canonjson.Marshal(s); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// FilterSets returns m's filters in the form every event query tests with
// one jsonb containment per row (ADR-0005). The aggregator and the rollup
// check use it, so all of them select exactly the same events.
func FilterSets(m Meter) ([][]byte, error) { return filterSets(m.Filters) }
