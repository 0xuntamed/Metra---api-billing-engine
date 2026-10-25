package invoice_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/customer"
	"github.com/untamedbilal/metra/internal/ingest"
	"github.com/untamedbilal/metra/internal/ingest/ingestdb"
	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/meter"
	"github.com/untamedbilal/metra/internal/plan"
	"github.com/untamedbilal/metra/internal/rating"
)

// Late events and adjustment lines (FR-INV-10, TL-1..3a, INV-8). Written
// before the adjustment code, as rule 15.1.3 asks for core rules.

var (
	oct = mustMonth("2026-10")
	nov = mustMonth("2026-11")
	// December 15: September, October, and November are all past their
	// watermark for the eligibility check.
	dec15 = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
)

func adjustEnv(t *testing.T) *env {
	t.Helper()
	return newEnv(t, invoice.Options{Now: func() time.Time { return dec15 }})
}

// sendAs ingests events for any customer.
func (e *env) sendAs(t *testing.T, customerID string, at time.Time, props ...string) {
	t.Helper()
	raw := make([]json.RawMessage, len(props))
	for i, p := range props {
		e.seq++
		raw[i] = json.RawMessage(fmt.Sprintf(
			`{"event_id":"ev%d","customer_id":%q,"event_type":"llm.completion","occurred_at":%q,"properties":%s}`,
			e.seq, customerID, at.Format(time.RFC3339Nano), p))
	}
	rs, err := e.ingest.Ingest(ctx, e.tenant, raw)
	require.NoError(t, err)
	for _, r := range rs {
		require.Equal(t, ingest.StatusAccepted, r.Status, r.Reason)
	}
}

// publish creates and publishes a one-version plan.
func (e *env) publish(t *testing.T, key string, commit *decimal.Decimal, cs ...rating.Component) {
	t.Helper()
	_, err := e.plans.CreatePlan(ctx, e.tenant, key, key)
	require.NoError(t, err)
	_, err = e.plans.CreateVersion(ctx, e.tenant, key, plan.VersionInput{MinimumCommit: commit, Components: cs})
	require.NoError(t, err)
	_, err = e.plans.Publish(ctx, e.tenant, key, 1)
	require.NoError(t, err)
}

// customerOn creates a customer subscribed to a plan from September 1.
func (e *env) customerOn(t *testing.T, customerID, planKey string) {
	t.Helper()
	_, err := customer.NewService(e.pool).Create(ctx, e.tenant, customerID, "")
	require.NoError(t, err)
	_, err = e.plans.Subscribe(ctx, e.tenant, plan.SubscribeInput{CustomerExternalID: customerID, PlanKey: planKey, Version: 1, StartsAt: sepFrom})
	require.NoError(t, err)
}

// finalizeMonth drafts and finalizes a customer's invoice for a month.
func (e *env) finalizeMonth(t *testing.T, customerID string, m ingest.Month) invoice.Invoice {
	t.Helper()
	draft, err := e.invoices.Draft(ctx, e.tenant, customerID, m, nil)
	require.NoError(t, err)
	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.NoError(t, err)
	require.NoError(t, e.invoices.Verify(ctx, e.tenant, inv.ID))
	return inv
}

func adjustmentLines(inv invoice.Invoice) []invoice.Line {
	var out []invoice.Line
	for _, l := range inv.Lines {
		if l.Kind == "adjustment" {
			out = append(out, l)
		}
	}
	return out
}

func lineFor(t *testing.T, lines []invoice.Line, meterKey string) invoice.Line {
	t.Helper()
	for _, l := range lines {
		if l.MeterKey == meterKey {
			return l
		}
	}
	t.Fatalf("no line for meter %q", meterKey)
	return invoice.Line{}
}

// assertINV8 checks that, for one customer, period, and meter, the billed
// quantities (original line plus adjustments, on finalized non-voided
// invoices) equal the meter over all accepted events (INV-8).
func (e *env) assertINV8(t *testing.T, customerID string, period ingest.Month, meterKey string) {
	t.Helper()
	var billed decimal.Decimal
	require.NoError(t, e.pool.QueryRow(ctx, `
		SELECT coalesce(sum(l.quantity), 0)
		FROM invoice_lines l
		JOIN invoices i ON i.id = l.invoice_id
		JOIN customers c ON c.id = i.customer_id
		WHERE i.tenant_id = $1 AND c.external_id = $2 AND l.meter_key = $3
		  AND i.status = 'finalized' AND NOT EXISTS (SELECT 1 FROM invoice_voids v WHERE v.invoice_id = i.id)
		  AND l.part_start >= $4 AND l.part_start < $5
		  AND (l.kind = 'adjustment' OR (l.kind = 'usage' AND i.period_start = $4))`,
		e.tenant, customerID, meterKey, period.Time(), period.Add(1).Time()).Scan(&billed))

	m, err := e.meters.Get(ctx, e.tenant, meterKey)
	require.NoError(t, err)
	u, err := e.meters.Aggregate(ctx, e.tenant, m, meter.Window{CustomerExternalID: customerID, From: period.Time(), To: period.Add(1).Time()})
	require.NoError(t, err)
	assert.True(t, billed.Equal(u.Value), "INV-8 %s/%s: billed %s, events say %s", customerID, meterKey, billed, u.Value)
}

// Phase 4 acceptance (TL-1, TL-3): an event for a finalized period becomes
// an adjustment on the next invoice, rated under the ORIGINAL plan version,
// as rate(all usage) - rate(usage already billed).
func TestLateEventBecomesAdjustment(t *testing.T) {
	e := adjustEnv(t)
	at := sepFrom.Add(48 * time.Hour)
	e.send(t, at, `{"tokens":3000000}`, `{"tokens":2800000}`)
	sept := e.finalizeMonth(t, "cus_1", sep)
	// 5.8M tokens, 1M free: 4.8M x 0.002 = 9,600.00; 2 calls x 0.01; fee 49.
	require.Equal(t, int64(4900+960000+2), sept.TotalMinor)

	// In October the customer moves to a plan with very different prices.
	e.publish(t, "pro2", nil,
		rating.Component{Name: "Fee", Model: rating.Flat, Amount: d("10")},
		rating.Component{Name: "Tokens", MeterKey: "tokens", Model: rating.PerUnit, UnitPrice: d("1")},
		rating.Component{Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("5")})
	subs, err := e.plans.ListSubscriptions(ctx, e.tenant, "cus_1")
	require.NoError(t, err)
	_, err = e.plans.ChangeSubscription(ctx, e.tenant, subs[0].ID, plan.ChangeInput{PlanKey: "pro2", Version: 1, At: oct.Time()})
	require.NoError(t, err)

	e.send(t, sepFrom.Add(19*24*time.Hour), `{"tokens":400000}`) // late: September is finalized
	octInv := e.finalizeMonth(t, "cus_1", oct)

	adj := adjustmentLines(octInv)
	require.Len(t, adj, 2, "tokens and calls changed")
	tokens := lineFor(t, adj, "tokens")
	// 6.2M tokens: 5M x 0.002 + 0.2M x 0.0015 = 10,300.00, minus 9,600.00
	// billed = 700.00. Rating the late 400k alone would give 800.00, and the
	// October plan would give 400,000.00.
	assert.Equal(t, int64(70000), tokens.AmountMinor)
	assert.True(t, d("400000").Equal(tokens.Quantity), "quantity is the delta")
	require.NotNil(t, tokens.PriorQuantity)
	assert.True(t, d("5800000").Equal(*tokens.PriorQuantity))
	assert.Equal(t, sept.Lines[0].PlanVersionID, tokens.PlanVersionID, "TL-1: the original plan version")
	require.NotNil(t, tokens.AdjustsInvoiceID)
	assert.Equal(t, sept.ID, *tokens.AdjustsInvoiceID, "TL-2: names the corrected invoice")
	assert.True(t, sepFrom.Equal(tokens.PartStart), "TL-2: the original period")
	assert.Contains(t, tokens.Description, "2026-09")
	require.NotNil(t, tokens.Lineage)
	assert.True(t, octInv.CutoffAt.Equal(tokens.Lineage.CutoffAt), "TL-3a: lineage with the new cutoff")

	calls := lineFor(t, adj, "calls")
	assert.Equal(t, int64(1), calls.AmountMinor, "one more call at 0.01, not 5.00")
	assert.True(t, d("1").Equal(calls.Quantity))

	// October itself: fee 10.00, no October usage.
	assert.Equal(t, int64(70000+1+1000), octInv.TotalMinor)

	// FR-EXP-03 on an adjustment line: its events give prior + quantity.
	ex, err := e.invoices.Explain(ctx, e.tenant, octInv.ID, tokens.ID, "", 10)
	require.NoError(t, err)
	assert.True(t, d("6200000").Equal(ex.Check.Recomputed))

	e.assertINV8(t, "cus_1", sep, "tokens")
	e.assertINV8(t, "cus_1", sep, "calls")
}

// Adjustments already billed are not billed again; a later late event is
// adjusted against the new baseline.
func TestAdjustmentsAreBilledOnce(t *testing.T) {
	e := adjustEnv(t)
	e.send(t, sepFrom.Add(48*time.Hour), `{"tokens":3000000}`, `{"tokens":2800000}`)
	e.finalizeMonth(t, "cus_1", sep)
	e.send(t, sepFrom.Add(10*24*time.Hour), `{"tokens":400000}`)
	e.finalizeMonth(t, "cus_1", oct)

	novDraft, err := e.invoices.Draft(ctx, e.tenant, "cus_1", nov, nil)
	require.NoError(t, err)
	assert.Empty(t, adjustmentLines(novDraft), "October already billed the adjustment")

	e.send(t, sepFrom.Add(11*24*time.Hour), `{"tokens":100000}`)
	novInv := e.finalizeMonth(t, "cus_1", nov)
	adj := adjustmentLines(novInv)
	tokens := lineFor(t, adj, "tokens")
	// 6.3M: 5M x 0.002 + 0.3M x 0.0015 = 10,450.00, minus 10,300.00 billed.
	assert.Equal(t, int64(15000), tokens.AmountMinor)
	assert.True(t, d("100000").Equal(tokens.Quantity))
	assert.True(t, d("6200000").Equal(*tokens.PriorQuantity))
	e.assertINV8(t, "cus_1", sep, "tokens")
}

// Phase 4 acceptance (TL-3a, INV-8): a late event that raises a max gives
// an adjustment with the right prior quantity; one that does not raise it
// gives no line.
func TestLateEventsOnAMaxMeter(t *testing.T) {
	e := adjustEnv(t)
	e.publish(t, "peaky", nil, rating.Component{Name: "Peak tokens", MeterKey: "peak", Model: rating.PerUnit, UnitPrice: d("0.01")})
	e.customerOn(t, "cus_2", "peaky")
	e.sendAs(t, "cus_2", sepFrom.Add(time.Hour), `{"tokens":100}`, `{"tokens":300}`)
	sept := e.finalizeMonth(t, "cus_2", sep)
	require.Equal(t, int64(300), sept.TotalMinor)

	e.sendAs(t, "cus_2", sepFrom.Add(2*time.Hour), `{"tokens":250}`)
	draft, err := e.invoices.Draft(ctx, e.tenant, "cus_2", oct, nil)
	require.NoError(t, err)
	assert.Empty(t, adjustmentLines(draft), "250 does not raise the max of 300")

	e.sendAs(t, "cus_2", sepFrom.Add(3*time.Hour), `{"tokens":900}`)
	octInv := e.finalizeMonth(t, "cus_2", oct)
	peak := lineFor(t, adjustmentLines(octInv), "peak")
	assert.True(t, d("300").Equal(*peak.PriorQuantity))
	assert.True(t, d("600").Equal(peak.Quantity))
	assert.Equal(t, int64(600), peak.AmountMinor)
	e.assertINV8(t, "cus_2", sep, "peak")
}

// Late usage that shrinks a minimum-commit top-up: the usage goes up and
// the top-up comes down by the same amount (TL-3: rate(all) - rate(billed)).
func TestLateUsageShrinksTopUp(t *testing.T) {
	e := adjustEnv(t)
	e.publish(t, "committed", dp("100"), rating.Component{Name: "Calls", MeterKey: "calls", Model: rating.PerUnit, UnitPrice: d("1")})
	e.customerOn(t, "cus_3", "committed")
	thirty := make([]string, 30)
	for i := range thirty {
		thirty[i] = `{}`
	}
	e.sendAs(t, "cus_3", sepFrom.Add(time.Hour), thirty...)
	sept := e.finalizeMonth(t, "cus_3", sep)
	require.Equal(t, int64(10000), sept.TotalMinor, "30.00 of calls plus a 70.00 top-up")

	e.sendAs(t, "cus_3", sepFrom.Add(2*time.Hour), thirty[:20]...)
	octInv := e.finalizeMonth(t, "cus_3", oct)
	adj := adjustmentLines(octInv)
	require.Len(t, adj, 2)
	calls := lineFor(t, adj, "calls")
	assert.Equal(t, int64(2000), calls.AmountMinor)
	var topUp invoice.Line
	for _, l := range adj {
		if l.MeterKey == "" {
			topUp = l
		}
	}
	assert.Equal(t, int64(-2000), topUp.AmountMinor, "the top-up shrinks from 70.00 to 50.00")
	assert.Contains(t, topUp.Description, "Minimum commit")
	assert.Nil(t, topUp.Lineage)
}

// Section 9.3, ADR-0009: ingest marks every month that has ended when one
// of its events arrives, finalized or not, with the latest ingest time.
func TestIngestMarksLatePeriods(t *testing.T) {
	e := adjustEnv(t)
	e.send(t, sepFrom.Add(time.Hour), `{"tokens":1}`)
	e.finalizeMonth(t, "cus_1", sep)
	e.send(t, sepFrom.Add(2*time.Hour), `{"tokens":1}`, `{"tokens":2}`)
	last := e.dbNow(t)
	e.send(t, last, `{"tokens":3}`) // this month has not ended: not marked

	var months, lastSeen []time.Time
	var counts []int64
	rows, err := e.pool.Query(ctx, `SELECT period_start, late_events, last_seen FROM late_periods WHERE tenant_id = $1 ORDER BY 1`, e.tenant)
	require.NoError(t, err)
	for rows.Next() {
		var m, seen time.Time
		var n int64
		require.NoError(t, rows.Scan(&m, &n, &seen))
		months, counts, lastSeen = append(months, m), append(counts, n), append(lastSeen, seen)
	}
	require.NoError(t, rows.Err())
	require.Len(t, months, 1)
	assert.True(t, sepFrom.Equal(months[0]))
	assert.Equal(t, []int64{3}, counts, "before and after finalize")
	assert.True(t, lastSeen[0].Before(last), "the latest ingest of a September event")
}

// ADR-0009: an event ingested after the invoice's cutoff but before its
// finalize commits is in neither the invoice nor, at ingest, a finalized
// month. It must still be adjusted on the next invoice (INV-8: no loss).
// A pinned finalize keeps the draft's older cutoff, which makes the window
// easy to hit.
func TestEventsAfterTheCutoffAreAdjusted(t *testing.T) {
	e := adjustEnv(t)
	e.send(t, sepFrom.Add(time.Hour), `{"tokens":2000000}`)
	draft, err := e.invoices.Draft(ctx, e.tenant, "cus_1", sep, nil)
	require.NoError(t, err)

	e.send(t, sepFrom.Add(2*time.Hour), `{"tokens":1000}`) // after the draft's cutoff
	e.rollUp(t)
	sept, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, draft.ContentHash)
	require.NoError(t, err)
	require.True(t, d("2000000").Equal(lineFor(t, sept.Lines, "tokens").Quantity), "the pinned cutoff leaves the event out")

	octInv := e.finalizeMonth(t, "cus_1", oct)
	tokens := lineFor(t, adjustmentLines(octInv), "tokens")
	assert.True(t, d("1000").Equal(tokens.Quantity))
	e.assertINV8(t, "cus_1", sep, "tokens")
	e.assertINV8(t, "cus_1", sep, "calls")

	novDraft, err := e.invoices.Draft(ctx, e.tenant, "cus_1", nov, nil)
	require.NoError(t, err)
	assert.Empty(t, adjustmentLines(novDraft), "billed once")
}

// slowIngest runs ingest's statements for one cus_1 event in a transaction
// it leaves open, as an ingest that outlives the settle delay would.
func (e *env) slowIngest(t *testing.T, at time.Time, props string) pgx.Tx {
	t.Helper()
	tx, err := e.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	e.seq++
	id, eventID, hash := uuid.New(), fmt.Sprintf("slow%d", e.seq), make([]byte, 32) // a SHA-256
	q := ingestdb.New(tx)
	_, err = q.InsertEventKeys(ctx, ingestdb.InsertEventKeysParams{
		TenantID: e.tenant, EventIds: []string{eventID}, EventUuids: []uuid.UUID{id},
		OccurredAts: []time.Time{at}, PayloadHashes: [][]byte{hash},
	})
	require.NoError(t, err)
	require.NoError(t, q.InsertEvents(ctx, ingestdb.InsertEventsParams{
		Ids: []uuid.UUID{id}, TenantID: e.tenant, EventIds: []string{eventID}, CustomerExternalIds: []string{"cus_1"},
		EventTypes: []string{"llm.completion"}, OccurredAts: []time.Time{at}, Properties: []string{props}, PayloadHashes: [][]byte{hash},
	}))
	require.NoError(t, q.MarkLatePeriods(ctx, ingestdb.MarkLatePeriodsParams{
		TenantID: e.tenant, CustomerExternalIds: []string{"cus_1"}, OccurredAts: []time.Time{at},
	}))
	return tx
}

// R-1, ADR-0009: an ingest transaction that began before an invoice's
// cutoff but committed after the invoice was computed is not in the
// invoice, and its late mark is older than the cutoff. The transaction IDs
// on the mark and the invoice still get it adjusted, so INV-8 does not rest
// on the settle delay.
func TestSlowIngestIsAdjusted(t *testing.T) {
	e := adjustEnv(t)
	e.send(t, sepFrom.Add(time.Hour), `{"tokens":2000000}`)
	slow := e.slowIngest(t, sepFrom.Add(2*time.Hour), `{"tokens":1000}`)
	time.Sleep(10 * time.Millisecond) // the invoice's cutoff falls after slow began

	sept := e.finalizeMonth(t, "cus_1", sep)
	require.True(t, sept.CutoffAt.After(e.slowStart(t, slow)))
	require.True(t, d("2000000").Equal(lineFor(t, sept.Lines, "tokens").Quantity), "the open transaction is not in the invoice")
	require.NoError(t, slow.Commit(ctx))

	octInv := e.finalizeMonth(t, "cus_1", oct)
	tokens := lineFor(t, adjustmentLines(octInv), "tokens")
	assert.True(t, d("1000").Equal(tokens.Quantity))
	e.assertINV8(t, "cus_1", sep, "tokens")
	e.assertINV8(t, "cus_1", sep, "calls")

	novInv := e.finalizeMonth(t, "cus_1", nov)
	assert.Empty(t, adjustmentLines(novInv), "billed once")
}

// slowStart is when tx began, which is its events' ingested_at.
func (e *env) slowStart(t *testing.T, tx pgx.Tx) time.Time {
	t.Helper()
	var at time.Time
	require.NoError(t, tx.QueryRow(ctx, `SELECT now()`).Scan(&at))
	return at
}

// ADR-0009: an invoice that a later live invoice adjusts cannot be voided
// first; otherwise its replacement would bill the late events again.
func TestVoidWaitsForAdjustingInvoices(t *testing.T) {
	e := adjustEnv(t)
	e.send(t, sepFrom.Add(time.Hour), `{"tokens":2000000}`)
	sept := e.finalizeMonth(t, "cus_1", sep)
	e.send(t, sepFrom.Add(2*time.Hour), `{"tokens":1000}`)
	octInv := e.finalizeMonth(t, "cus_1", oct)
	require.NotEmpty(t, adjustmentLines(octInv))

	_, err := e.invoices.Void(ctx, e.tenant, sept.ID, "wrong")
	require.ErrorIs(t, err, invoice.ErrHasAdjustments)
	_, err = e.invoices.Void(ctx, e.tenant, octInv.ID, "redo")
	require.NoError(t, err)
	_, err = e.invoices.Void(ctx, e.tenant, sept.ID, "wrong")
	require.NoError(t, err, "with the adjusting invoice voided, September can be voided")
}
