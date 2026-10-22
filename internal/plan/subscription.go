package plan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/untamedbilal/metra/internal/plan/plandb"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

var (
	// ErrOverlap means the customer already has a subscription in that time
	// range (FR-PLN-06).
	ErrOverlap = errors.New("plan: the customer already has a subscription in that time range")
	// ErrEnded means the subscription already has an end time.
	ErrEnded = errors.New("plan: the subscription already has an end")
)

// Subscription links a customer to a published plan version for
// [StartsAt, EndsAt). EndsAt nil means open-ended.
type Subscription struct {
	ID                 uuid.UUID
	CustomerExternalID string
	PlanKey            string
	Version            int
	PlanVersionID      uuid.UUID
	StartsAt           time.Time
	EndsAt             *time.Time
	CreatedAt          time.Time
}

type SubscribeInput struct {
	CustomerExternalID string
	PlanKey            string
	Version            int
	StartsAt           time.Time
	EndsAt             *time.Time
}

// Subscribe assigns a published plan version to a customer. The customer
// must exist. Overlap with another subscription of the customer is refused
// by the database, so concurrent requests cannot both win (FR-PLN-06).
func (s *Service) Subscribe(ctx context.Context, tenantID uuid.UUID, in SubscribeInput) (Subscription, error) {
	if in.EndsAt != nil && !in.EndsAt.After(in.StartsAt) {
		return Subscription{}, validate.Errorf("ends_at", "must be after starts_at")
	}
	var id uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		id, err = s.subscribe(ctx, s.q.WithTx(tx), tenantID, in)
		return err
	})
	if err != nil {
		return Subscription{}, err
	}
	return s.GetSubscription(ctx, tenantID, id)
}

func (s *Service) subscribe(ctx context.Context, q *plandb.Queries, tenantID uuid.UUID, in SubscribeInput) (uuid.UUID, error) {
	customerID, err := q.GetCustomerID(ctx, plandb.GetCustomerIDParams{TenantID: tenantID, ExternalID: in.CustomerExternalID})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("customer %q: %w", in.CustomerExternalID, ErrNotFound)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("find customer: %w", err)
	}
	p, err := q.GetPlan(ctx, plandb.GetPlanParams{TenantID: tenantID, Key: in.PlanKey})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("plan %q: %w", in.PlanKey, ErrNotFound)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("find plan: %w", err)
	}
	v, err := q.GetPlanVersion(ctx, plandb.GetPlanVersionParams{TenantID: tenantID, PlanID: p.ID, Version: int32(in.Version)}) //nolint:gosec // caller-bounded
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("plan %q version %d: %w", in.PlanKey, in.Version, ErrNotFound)
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("find version: %w", err)
	}
	if v.Status != StatusPublished {
		return uuid.Nil, ErrDraft
	}

	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	_, err = q.CreateSubscription(ctx, plandb.CreateSubscriptionParams{
		ID: id, TenantID: tenantID, CustomerID: customerID, PlanVersionID: v.ID,
		StartsAt: in.StartsAt, EndsAt: in.EndsAt,
	})
	if isCode(err, "23P01") { // exclusion_violation
		return uuid.Nil, ErrOverlap
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("insert subscription: %w", err)
	}
	return id, nil
}

// EndSubscription sets the end of an open subscription. The end can be set
// only once.
func (s *Service) EndSubscription(ctx context.Context, tenantID, id uuid.UUID, at time.Time) (Subscription, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.end(ctx, s.q.WithTx(tx), tenantID, id, at)
	})
	if err != nil {
		return Subscription{}, err
	}
	return s.GetSubscription(ctx, tenantID, id)
}

func (s *Service) end(ctx context.Context, q *plandb.Queries, tenantID, id uuid.UUID, at time.Time) error {
	sub, err := q.LockSubscription(ctx, plandb.LockSubscriptionParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock subscription: %w", err)
	}
	if sub.EndsAt != nil {
		return ErrEnded
	}
	if !at.After(sub.StartsAt) {
		return validate.Errorf("ends_at", "must be after the subscription start %s", sub.StartsAt.UTC().Format(time.RFC3339))
	}
	if _, err := q.EndSubscription(ctx, plandb.EndSubscriptionParams{TenantID: tenantID, ID: id, EndsAt: &at}); err != nil {
		return fmt.Errorf("end subscription: %w", err)
	}
	return nil
}

type ChangeInput struct {
	PlanKey string
	Version int
	At      time.Time
}

// ChangeSubscription moves a customer to another plan version at a point in
// time (FR-PLN-07): the open subscription ends at At and a new one starts
// at At, in one transaction. If any step fails, nothing changes.
func (s *Service) ChangeSubscription(ctx context.Context, tenantID, id uuid.UUID, in ChangeInput) (Subscription, error) {
	var newID uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := s.end(ctx, q, tenantID, id, in.At); err != nil {
			return err
		}
		old, err := q.GetSubscriptionView(ctx, plandb.GetSubscriptionViewParams{TenantID: tenantID, ID: id})
		if err != nil {
			return fmt.Errorf("read subscription: %w", err)
		}
		newID, err = s.subscribe(ctx, q, tenantID, SubscribeInput{
			CustomerExternalID: old.CustomerExternalID, PlanKey: in.PlanKey, Version: in.Version, StartsAt: in.At,
		})
		return err
	})
	if err != nil {
		return Subscription{}, err
	}
	return s.GetSubscription(ctx, tenantID, newID)
}

func (s *Service) GetSubscription(ctx context.Context, tenantID, id uuid.UUID) (Subscription, error) {
	row, err := s.q.GetSubscriptionView(ctx, plandb.GetSubscriptionViewParams{TenantID: tenantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Subscription{}, ErrNotFound
	}
	if err != nil {
		return Subscription{}, fmt.Errorf("get subscription: %w", err)
	}
	return fromView(row), nil
}

// ListSubscriptions returns a customer's subscriptions by start time.
func (s *Service) ListSubscriptions(ctx context.Context, tenantID uuid.UUID, customerExternalID string) ([]Subscription, error) {
	rows, err := s.q.ListCustomerSubscriptions(ctx, plandb.ListCustomerSubscriptionsParams{TenantID: tenantID, ExternalID: customerExternalID})
	if err != nil {
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}
	out := make([]Subscription, len(rows))
	for i, r := range rows {
		out[i] = fromView(plandb.GetSubscriptionViewRow(r))
	}
	return out, nil
}

func fromView(r plandb.GetSubscriptionViewRow) Subscription {
	return Subscription{
		ID:                 r.ID,
		CustomerExternalID: r.CustomerExternalID,
		PlanKey:            r.PlanKey,
		Version:            int(r.Version),
		PlanVersionID:      r.PlanVersionID,
		StartsAt:           r.StartsAt,
		EndsAt:             r.EndsAt,
		CreatedAt:          r.CreatedAt,
	}
}

// Part is the stretch [Start, End) of a period covered by one subscription,
// with the plan version that prices it (FR-PLN-07).
type Part struct {
	Start, End     time.Time
	SubscriptionID uuid.UUID
	Version        Version
}

// PartsInPeriod returns the customer's subscriptions clipped to [from, to),
// by start time. Gaps between subscriptions are not billed.
func (s *Service) PartsInPeriod(ctx context.Context, tenantID uuid.UUID, customerExternalID string, from, to time.Time) ([]Part, error) {
	rows, err := s.q.SubscriptionsInRange(ctx, plandb.SubscriptionsInRangeParams{
		TenantID: tenantID, CustomerExternalID: customerExternalID, FromTime: from, ToTime: to,
	})
	if err != nil {
		return nil, fmt.Errorf("subscriptions in range: %w", err)
	}
	parts := make([]Part, 0, len(rows))
	for _, r := range rows {
		row, err := s.q.GetPlanVersionByID(ctx, plandb.GetPlanVersionByIDParams{TenantID: tenantID, ID: r.PlanVersionID})
		if err != nil {
			return nil, fmt.Errorf("plan version %s: %w", r.PlanVersionID, err)
		}
		v, err := s.loadVersion(ctx, s.q, tenantID, r.PlanKey, row)
		if err != nil {
			return nil, err
		}
		p := Part{Start: r.StartsAt, End: to, SubscriptionID: r.ID, Version: v}
		if p.Start.Before(from) {
			p.Start = from
		}
		if r.EndsAt != nil && r.EndsAt.Before(to) {
			p.End = *r.EndsAt
		}
		parts = append(parts, p)
	}
	return parts, nil
}
