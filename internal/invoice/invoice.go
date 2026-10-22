// Package invoice builds, finalizes, voids, and explains invoices
// (FR-INV-*, FR-EXP-*). An invoice is a function of the events, the plan
// versions, the period, and the cutoff (section 1): usage comes from raw
// events through meter.Aggregate, and money from rating.Rate.
package invoice

import (
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"github.com/untamedbilal/metra/internal/aggregate"
	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/invoice/invoicedb"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
)

var (
	// ErrNotFound means the tenant has no such invoice, line, or customer.
	ErrNotFound = errors.New("invoice: not found")
	// ErrPeriodFinalized means the customer already has a finalized,
	// non-voided invoice for the period (FR-INV-11).
	ErrPeriodFinalized = errors.New("invoice: the period already has a finalized invoice; void it to replace it")
	// ErrNotEligible means the period's watermark has not passed (FR-INV-09).
	ErrNotEligible = errors.New("invoice: the period is not eligible to finalize until its watermark (period end + grace)")
	// ErrHashMismatch means the invoice would not match expected_content_hash.
	ErrHashMismatch = errors.New("invoice: the invoice no longer matches expected_content_hash; refresh the draft and review it again")
	// ErrDraftStale means a hash-pinned finalize was asked for a draft
	// computed before the watermark.
	ErrDraftStale = errors.New("invoice: the draft was computed before the watermark; refresh it before finalizing it as reviewed")
	// ErrNotFinalized means only a finalized invoice can be voided.
	ErrNotFinalized = errors.New("invoice: only a finalized invoice can be voided")
	// ErrLineageMismatch means the events behind a line no longer aggregate
	// to its quantity (FR-EXP-03). It is an alert, never expected.
	ErrLineageMismatch = errors.New("invoice: the line's events no longer aggregate to its quantity")
	// ErrHasAdjustments means a later live invoice adjusts this one, so it
	// cannot be voided before that invoice is (ADR-0009).
	ErrHasAdjustments = errors.New("invoice: a later live invoice carries adjustments for this one; void that invoice first")
	// ErrRollupsBehind means finalize must wait for the aggregator (INV-3a).
	// Retryable, not an alert.
	ErrRollupsBehind = aggregate.ErrRollupsBehind
	// ErrReconciliation means rollups disagree with raw events, so finalize
	// refuses (INV-3b). It is an alert.
	ErrReconciliation = errors.New("invoice: rollups do not match raw events; finalize refused")
)

const (
	StatusDraft     = "draft"
	StatusFinalized = "finalized"
)

// Invoice is an invoice with its lines in canonical order (CJ-4).
type Invoice struct {
	ID                 uuid.UUID
	CustomerID         uuid.UUID
	CustomerExternalID string
	PeriodStart        time.Time
	PeriodEnd          time.Time
	Status             string
	Currency           string
	CutoffAt           time.Time
	TotalMinor         int64
	ContentHash        string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	FinalizedAt        *time.Time
	// Void is set when the invoice has been voided (FR-INV-05).
	Void  *Void
	Lines []Line
}

// Void is the reversing record of a voided invoice.
type Void struct {
	VoidedAt    time.Time
	Reason      string
	ContentHash string
}

// Line is one invoice line.
type Line struct {
	ID            uuid.UUID
	Position      int
	Kind          string
	Description   string
	PartStart     time.Time
	PartEnd       time.Time
	PlanVersionID uuid.UUID
	ComponentID   *uuid.UUID
	MeterKey      string
	Quantity      decimal.Decimal
	PriorQuantity *decimal.Decimal
	AmountMinor   int64
	// Lineage is set on usage lines (FR-INV-07).
	Lineage *Lineage
	Steps   []rating.Step
	// AdjustsInvoiceID is set on adjustment lines: the finalized invoice
	// whose period the line corrects (TL-2).
	AdjustsInvoiceID *uuid.UUID
}

// Lineage is the frozen query behind a usage line: enough to re-run the
// exact aggregation (FR-INV-07). The meter is copied whole; meters are
// immutable, so the copy always matches.
type Lineage struct {
	CustomerID string       `json:"customer_id"`
	Meter      LineageMeter `json:"meter"`
	From       time.Time    `json:"from"`
	To         time.Time    `json:"to"`
	CutoffAt   time.Time    `json:"cutoff_at"`
}

type LineageMeter struct {
	ID            uuid.UUID       `json:"id"`
	Key           string          `json:"key"`
	EventType     string          `json:"event_type"`
	Aggregation   string          `json:"aggregation"`
	ValueProperty string          `json:"value_property,omitempty"`
	Filters       json.RawMessage `json:"filters"`
}

// Summary is an invoice in a list.
type Summary struct {
	ID          uuid.UUID
	PeriodStart time.Time
	PeriodEnd   time.Time
	Status      string
	Voided      bool
	Currency    string
	TotalMinor  int64
	ContentHash string
	CreatedAt   time.Time
	FinalizedAt *time.Time
}

type Options struct {
	// SettleDelay is subtracted from the database clock to get a cutoff
	// (TL-4). Default 5s.
	SettleDelay time.Duration
	// FinalizeGrace is added to a period's end to get its watermark
	// (FR-INV-09). Default 24h.
	FinalizeGrace time.Duration
	// Now is the clock for the watermark check; tests override it.
	Now func() time.Time
	// Logger receives alerts such as lineage mismatches.
	Logger *slog.Logger
}

type Service struct {
	pool      *pgxpool.Pool
	q         *invoicedb.Queries
	tenants   *auth.Service
	customers *customer.Service
	plans     *plan.Service
	meters    *meter.Service
	checker   *aggregate.Checker
	settle    time.Duration
	grace     time.Duration
	now       func() time.Time
	log       *slog.Logger
}

func NewService(pool *pgxpool.Pool, opts Options) *Service {
	s := &Service{
		pool:      pool,
		q:         invoicedb.New(pool),
		tenants:   auth.NewService(pool),
		customers: customer.NewService(pool),
		plans:     plan.NewService(pool),
		meters:    meter.NewService(pool),
		checker:   aggregate.NewChecker(pool),
		settle:    5 * time.Second,
		grace:     24 * time.Hour,
		now:       time.Now,
		log:       slog.Default(),
	}
	if opts.SettleDelay > 0 {
		s.settle = opts.SettleDelay
	}
	if opts.FinalizeGrace > 0 {
		s.grace = opts.FinalizeGrace
	}
	if opts.Now != nil {
		s.now = opts.Now
	}
	if opts.Logger != nil {
		s.log = opts.Logger
	}
	return s
}
