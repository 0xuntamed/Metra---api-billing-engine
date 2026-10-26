// Package plan stores plans, their immutable versions, price components, and
// subscriptions (FR-PLN-01..08). What a price component means is defined by
// the rating package; this package stores it and hands it to rating.
package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/plan/plandb"
	"github.com/untamedbilal/metra/internal/platform/validate"
	"github.com/untamedbilal/metra/internal/rating"
)

var (
	// ErrNotFound means the tenant has no such plan, version, customer, or
	// subscription.
	ErrNotFound = errors.New("plan: not found")
	// ErrExists means the tenant already has a plan with this key.
	ErrExists = errors.New("plan: already exists")
	// ErrDraft means the plan version is not published, so no customer can
	// be subscribed to it yet.
	ErrDraft = errors.New("plan: the plan version is a draft; publish it first")
)

var keyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

type Plan struct {
	ID        uuid.UUID
	Key       string
	Name      string
	CreatedAt time.Time
	Versions  []Version
}

const (
	StatusDraft     = "draft"
	StatusPublished = "published"
)

// Version is a plan version with its components in plan order.
type Version struct {
	ID          uuid.UUID
	PlanKey     string
	Version     int
	Status      string
	CreatedAt   time.Time
	PublishedAt *time.Time
	// Components and MinimumCommit as the rating library reads them.
	Components    []rating.Component
	MinimumCommit *decimal.Decimal
	// Limits are per meter, per calendar month (FR-LIM-02).
	Limits []Limit
}

// Limit is a soft limit (an alert) and/or a hard limit (the tenant decides
// whether to block) on a meter's usage in a calendar month (FR-LIM-02).
// Only count, sum, and max meters can carry limits: their rollups add up
// exactly (FR-AGG-05).
type Limit struct {
	MeterKey string
	Soft     *decimal.Decimal
	Hard     *decimal.Decimal
}

// Rating returns the version in the form rating.Rate takes.
func (v Version) Rating() rating.PlanVersion {
	return rating.PlanVersion{ID: v.ID.String(), Components: v.Components, MinimumCommit: v.MinimumCommit}
}

// VersionInput is a new version. Component IDs are assigned on creation.
type VersionInput struct {
	Components    []rating.Component
	MinimumCommit *decimal.Decimal
	Limits        []Limit
}

type Service struct {
	pool *pgxpool.Pool
	q    *plandb.Queries
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, q: plandb.New(pool)}
}

// CreatePlan adds a plan. Versions are added with CreateVersion.
func (s *Service) CreatePlan(ctx context.Context, tenantID uuid.UUID, key, name string) (Plan, error) {
	if !keyRe.MatchString(key) {
		return Plan{}, validate.Errorf("key", "must match %s", keyRe)
	}
	if err := validate.Text("name", name, 200); err != nil {
		return Plan{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Plan{}, err
	}
	row, err := s.q.CreatePlan(ctx, plandb.CreatePlanParams{ID: id, TenantID: tenantID, Key: key, Name: name})
	if isCode(err, "23505") { // unique_violation
		return Plan{}, ErrExists
	}
	if err != nil {
		return Plan{}, fmt.Errorf("insert plan: %w", err)
	}
	return Plan{ID: row.ID, Key: row.Key, Name: row.Name, CreatedAt: row.CreatedAt}, nil
}

// GetPlan returns a plan with all its versions.
func (s *Service) GetPlan(ctx context.Context, tenantID uuid.UUID, key string) (Plan, error) {
	row, err := s.q.GetPlan(ctx, plandb.GetPlanParams{TenantID: tenantID, Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, fmt.Errorf("get plan: %w", err)
	}
	p := Plan{ID: row.ID, Key: row.Key, Name: row.Name, CreatedAt: row.CreatedAt}
	versions, err := s.q.ListPlanVersions(ctx, plandb.ListPlanVersionsParams{TenantID: tenantID, PlanID: row.ID})
	if err != nil {
		return Plan{}, fmt.Errorf("list versions: %w", err)
	}
	for _, v := range versions {
		full, err := s.loadVersion(ctx, s.q, tenantID, key, v)
		if err != nil {
			return Plan{}, err
		}
		p.Versions = append(p.Versions, full)
	}
	return p, nil
}

// maxPlans bounds the plans ListPlans returns.
const maxPlans = 500

// ListPlans returns the tenant's plans by key, each with all its versions,
// at most 500.
func (s *Service) ListPlans(ctx context.Context, tenantID uuid.UUID) ([]Plan, error) {
	rows, err := s.q.ListPlans(ctx, plandb.ListPlansParams{TenantID: tenantID, Lim: maxPlans})
	if err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	out := make([]Plan, 0, len(rows))
	for _, row := range rows {
		p, err := s.GetPlan(ctx, tenantID, row.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// CheckVersion validates a version as CreateVersion would, without storing
// it, and returns it in the form rating.Rate takes, with component IDs
// "1", "2", and so on. Limits are not checked: they do not price.
func (s *Service) CheckVersion(ctx context.Context, tenantID uuid.UUID, in VersionInput) (rating.PlanVersion, error) {
	v := rating.PlanVersion{ID: "preview", Components: make([]rating.Component, len(in.Components)), MinimumCommit: in.MinimumCommit}
	for i, c := range in.Components {
		c.ID = strconv.Itoa(i + 1)
		v.Components[i] = c
	}
	if err := v.Validate(); err != nil {
		return rating.PlanVersion{}, err
	}
	for i, c := range v.Components {
		if c.MeterKey == "" {
			continue
		}
		_, err := s.q.GetMeterID(ctx, plandb.GetMeterIDParams{TenantID: tenantID, Key: c.MeterKey})
		if errors.Is(err, pgx.ErrNoRows) {
			return rating.PlanVersion{}, validate.Errorf(fmt.Sprintf("components[%d].meter", i), "unknown meter %q", c.MeterKey)
		}
		if err != nil {
			return rating.PlanVersion{}, fmt.Errorf("find meter: %w", err)
		}
	}
	return v, nil
}

// CreateVersion adds the next version of a plan as a draft, with all its
// components. A version is complete when created and never edited; the
// only later change is Publish (FR-PLN-01).
func (s *Service) CreateVersion(ctx context.Context, tenantID uuid.UUID, planKey string, in VersionInput) (Version, error) {
	draft := rating.PlanVersion{ID: "new", Components: make([]rating.Component, len(in.Components)), MinimumCommit: in.MinimumCommit}
	for i, c := range in.Components {
		id, err := uuid.NewV7()
		if err != nil {
			return Version{}, err
		}
		c.ID = id.String()
		draft.Components[i] = c
	}
	if err := draft.Validate(); err != nil {
		return Version{}, err
	}
	if err := checkLimits(in.Limits); err != nil {
		return Version{}, err
	}

	var out Version
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		p, err := q.LockPlan(ctx, plandb.LockPlanParams{TenantID: tenantID, Key: planKey})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock plan: %w", err)
		}
		n, err := q.NextVersion(ctx, plandb.NextVersionParams{TenantID: tenantID, PlanID: p.ID})
		if err != nil {
			return fmt.Errorf("next version: %w", err)
		}
		versionID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		var commit *string
		if in.MinimumCommit != nil {
			c := in.MinimumCommit.String()
			commit = &c
		}
		row, err := q.CreatePlanVersion(ctx, plandb.CreatePlanVersionParams{
			ID: versionID, TenantID: tenantID, PlanID: p.ID, Version: n, MinimumCommit: commit,
		})
		if err != nil {
			return fmt.Errorf("insert version: %w", err)
		}

		for i, c := range draft.Components {
			var meterID *uuid.UUID
			if c.MeterKey != "" {
				id, err := q.GetMeterID(ctx, plandb.GetMeterIDParams{TenantID: tenantID, Key: c.MeterKey})
				if errors.Is(err, pgx.ErrNoRows) {
					return validate.Errorf(fmt.Sprintf("components[%d].meter", i), "unknown meter %q", c.MeterKey)
				}
				if err != nil {
					return fmt.Errorf("find meter: %w", err)
				}
				meterID = &id
			}
			config, err := json.Marshal(toConfig(c))
			if err != nil {
				return err
			}
			if err := q.CreatePriceComponent(ctx, plandb.CreatePriceComponentParams{
				ID:            uuid.MustParse(c.ID),
				TenantID:      tenantID,
				PlanVersionID: versionID,
				Position:      int32(i), //nolint:gosec // at most 50 components
				Name:          c.Name,
				MeterID:       meterID,
				Model:         string(c.Model),
				Config:        config,
			}); err != nil {
				return fmt.Errorf("insert component: %w", err)
			}
		}
		if err := storeLimits(ctx, q, tenantID, versionID, in.Limits); err != nil {
			return err
		}
		out, err = s.loadVersion(ctx, q, tenantID, planKey, row)
		return err
	})
	if err != nil {
		return Version{}, err
	}
	return out, nil
}

// GetVersion returns version n of a plan.
func (s *Service) GetVersion(ctx context.Context, tenantID uuid.UUID, planKey string, n int) (Version, error) {
	p, err := s.q.GetPlan(ctx, plandb.GetPlanParams{TenantID: tenantID, Key: planKey})
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, ErrNotFound
	}
	if err != nil {
		return Version{}, fmt.Errorf("get plan: %w", err)
	}
	row, err := s.q.GetPlanVersion(ctx, plandb.GetPlanVersionParams{TenantID: tenantID, PlanID: p.ID, Version: int32(n)}) //nolint:gosec // caller-bounded
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, ErrNotFound
	}
	if err != nil {
		return Version{}, fmt.Errorf("get version: %w", err)
	}
	return s.loadVersion(ctx, s.q, tenantID, planKey, row)
}

// Publish makes a draft version available to subscriptions. Publishing a
// published version returns it unchanged.
func (s *Service) Publish(ctx context.Context, tenantID uuid.UUID, planKey string, n int) (Version, error) {
	v, err := s.GetVersion(ctx, tenantID, planKey, n)
	if err != nil || v.Status == StatusPublished {
		return v, err
	}
	_, err = s.q.PublishPlanVersion(ctx, plandb.PublishPlanVersionParams{TenantID: tenantID, ID: v.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) { // no row: a concurrent call published it
		return Version{}, fmt.Errorf("publish: %w", err)
	}
	return s.GetVersion(ctx, tenantID, planKey, n)
}

func (s *Service) loadVersion(ctx context.Context, q *plandb.Queries, tenantID uuid.UUID, planKey string, row plandb.PlanVersion) (Version, error) {
	v := Version{
		ID:          row.ID,
		PlanKey:     planKey,
		Version:     int(row.Version),
		Status:      row.Status,
		CreatedAt:   row.CreatedAt,
		PublishedAt: row.PublishedAt,
	}
	if row.MinimumCommit != nil {
		c, err := decimal.NewFromString(*row.MinimumCommit)
		if err != nil {
			return Version{}, fmt.Errorf("version %s: minimum commit: %w", row.ID, err)
		}
		v.MinimumCommit = &c
	}
	comps, err := q.ListPriceComponents(ctx, plandb.ListPriceComponentsParams{TenantID: tenantID, PlanVersionID: row.ID})
	if err != nil {
		return Version{}, fmt.Errorf("list components: %w", err)
	}
	for _, r := range comps {
		var cfg componentConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return Version{}, fmt.Errorf("component %s: config: %w", r.ID, err)
		}
		c := cfg.component()
		c.ID, c.Name, c.Model = r.ID.String(), r.Name, rating.Model(r.Model)
		if r.MeterKey != nil {
			c.MeterKey = *r.MeterKey
		}
		v.Components = append(v.Components, c)
	}
	limits, err := q.ListPlanLimits(ctx, plandb.ListPlanLimitsParams{TenantID: tenantID, PlanVersionID: row.ID})
	if err != nil {
		return Version{}, fmt.Errorf("list limits: %w", err)
	}
	for _, l := range limits {
		v.Limits = append(v.Limits, Limit{MeterKey: l.MeterKey, Soft: l.SoftLimit, Hard: l.HardLimit})
	}
	return v, nil
}

// componentConfig is the stored price_components.config: prices as decimal
// strings (MR-2).
type componentConfig struct {
	Amount    *decimal.Decimal `json:"amount,omitempty"`
	UnitPrice *decimal.Decimal `json:"unit_price,omitempty"`
	Included  *decimal.Decimal `json:"included,omitempty"`
	Tiers     []tierConfig     `json:"tiers,omitempty"`
}

type tierConfig struct {
	UpTo      *decimal.Decimal `json:"up_to"`
	UnitPrice decimal.Decimal  `json:"unit_price"`
}

func toConfig(c rating.Component) componentConfig {
	var cfg componentConfig
	switch c.Model {
	case rating.Flat:
		cfg.Amount = &c.Amount
	case rating.PerUnit:
		cfg.UnitPrice, cfg.Included = &c.UnitPrice, &c.Included
	default:
		cfg.Included = &c.Included
		for _, t := range c.Tiers {
			cfg.Tiers = append(cfg.Tiers, tierConfig(t))
		}
	}
	return cfg
}

func (cfg componentConfig) component() rating.Component {
	var c rating.Component
	if cfg.Amount != nil {
		c.Amount = *cfg.Amount
	}
	if cfg.UnitPrice != nil {
		c.UnitPrice = *cfg.UnitPrice
	}
	if cfg.Included != nil {
		c.Included = *cfg.Included
	}
	for _, t := range cfg.Tiers {
		c.Tiers = append(c.Tiers, rating.Tier(t))
	}
	return c
}

func isCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// VersionByID returns a plan version by its ID: the version an adjustment
// re-rates its original period with (TL-1).
func (s *Service) VersionByID(ctx context.Context, tenantID, id uuid.UUID) (Version, error) {
	row, err := s.q.GetPlanVersionByID(ctx, plandb.GetPlanVersionByIDParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, ErrNotFound
	}
	if err != nil {
		return Version{}, fmt.Errorf("get version: %w", err)
	}
	key, err := s.q.GetPlanKeyForVersion(ctx, plandb.GetPlanKeyForVersionParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Version{}, fmt.Errorf("get plan key: %w", err)
	}
	return s.loadVersion(ctx, s.q, tenantID, key, row)
}

const maxLimits = 50

// checkLimits validates limits without the database: at least one of soft
// and hard, both non-negative with at most 12 decimal places, soft <= hard,
// and one limit per meter.
func checkLimits(limits []Limit) error {
	if len(limits) > maxLimits {
		return validate.Errorf("limits", "at most %d limits", maxLimits)
	}
	seen := map[string]bool{}
	for i, l := range limits {
		field := fmt.Sprintf("limits[%d]", i)
		if err := validate.Text(field+".meter", l.MeterKey, 64); err != nil {
			return err
		}
		if seen[l.MeterKey] {
			return validate.Errorf(field+".meter", "meter %q has two limits", l.MeterKey)
		}
		seen[l.MeterKey] = true
		if l.Soft == nil && l.Hard == nil {
			return validate.Errorf(field, "set soft_limit, hard_limit, or both")
		}
		for name, v := range map[string]*decimal.Decimal{"soft_limit": l.Soft, "hard_limit": l.Hard} {
			if v != nil && (v.IsNegative() || !v.Equal(v.Truncate(12))) {
				return validate.Errorf(field+"."+name, "must be non-negative with at most 12 decimal places")
			}
		}
		if l.Soft != nil && l.Hard != nil && l.Soft.GreaterThan(*l.Hard) {
			return validate.Errorf(field+".soft_limit", "must not exceed hard_limit")
		}
	}
	return nil
}

// storeLimits resolves each limit's meter and stores it with the version.
func storeLimits(ctx context.Context, q *plandb.Queries, tenantID, versionID uuid.UUID, limits []Limit) error {
	for i, l := range limits {
		field := fmt.Sprintf("limits[%d].meter", i)
		m, err := q.GetMeterForLimit(ctx, plandb.GetMeterForLimitParams{TenantID: tenantID, Key: l.MeterKey})
		if errors.Is(err, pgx.ErrNoRows) {
			return validate.Errorf(field, "unknown meter %q", l.MeterKey)
		}
		if err != nil {
			return fmt.Errorf("find meter: %w", err)
		}
		if m.Aggregation == "unique_count" {
			return validate.Errorf(field, "unique_count meters cannot carry limits: their rollups do not add up (FR-AGG-05)")
		}
		if err := q.CreatePlanLimit(ctx, plandb.CreatePlanLimitParams{
			PlanVersionID: versionID, TenantID: tenantID, MeterID: m.ID, SoftLimit: l.Soft, HardLimit: l.Hard,
		}); err != nil {
			return fmt.Errorf("insert limit: %w", err)
		}
	}
	return nil
}
