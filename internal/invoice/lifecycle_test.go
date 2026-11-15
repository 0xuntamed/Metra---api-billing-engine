package invoice_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/invoice"
	"github.com/untamedbilal/metra/internal/outbox"
)

// Invoice immutability and hash tests (INV-2, INV-5, INV-6, FR-INV-02..11).
// Written before the invoice code, as rule 15.1.3 asks for core rules.

func sumLines(inv invoice.Invoice) int64 {
	var n int64
	for _, l := range inv.Lines {
		n += l.AmountMinor
	}
	return n
}

// Phase 3 acceptance (INV-6): re-running a draft for the same cutoff gives
// the identical hash, even after newer events arrive.
func TestDraftHashIsStableForACutoff(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	e.usage(t)
	cutoff := e.dbNow(t)

	first := e.draft(t, &cutoff)
	require.Len(t, first.ContentHash, 64)
	assert.Equal(t, invoice.StatusDraft, first.Status)
	assert.Equal(t, sumLines(first), first.TotalMinor, "INV-5")
	// 49 fee + 14,500 tokens (worked example) + 3 calls x 0.01 = 14,549.03
	assert.Equal(t, int64(1_454_903), first.TotalMinor)

	e.send(t, sepFrom.Add(48*time.Hour), `{"tokens":1000000,"user":"u9"}`) // ingested after the cutoff
	again := e.draft(t, &cutoff)
	assert.Equal(t, first.ID, again.ID, "a refresh rewrites the same draft")
	assert.Equal(t, first.ContentHash, again.ContentHash, "same cutoff, same hash")
	assert.Equal(t, first.TotalMinor, again.TotalMinor)

	later := e.dbNow(t)
	newer := e.draft(t, &later)
	assert.NotEqual(t, first.ContentHash, newer.ContentHash, "a later cutoff sees the new event")
	assert.Greater(t, newer.TotalMinor, first.TotalMinor)
}

// Phase 3 acceptance (INV-2): a finalized invoice's hash matches its
// content, and the exported bytes hash to it.
func TestFinalizedInvoiceVerifies(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	e.usage(t)
	draft := e.draft(t, nil)

	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.NoError(t, err)
	assert.Equal(t, invoice.StatusFinalized, inv.Status)
	require.NotNil(t, inv.FinalizedAt)
	assert.Equal(t, int64(1_454_903), inv.TotalMinor, "the usage is in the finalized invoice")
	assert.Equal(t, sumLines(inv), inv.TotalMinor, "INV-5")
	require.NoError(t, e.invoices.Verify(ctx, e.tenant, inv.ID))

	body, err := e.invoices.Canonical(ctx, e.tenant, inv.ID)
	require.NoError(t, err)
	sum := sha256.Sum256(body)
	assert.Equal(t, inv.ContentHash, hex.EncodeToString(sum[:]))
}

// Phase 3 acceptance (FR-INV-06): finalize twice returns the same invoice,
// also when the calls race.
func TestFinalizeTwiceReturnsSameInvoice(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	e.usage(t)
	draft := e.draft(t, nil)
	e.rollUp(t)

	results := make([]invoice.Invoice, 5)
	errs := make([]error, 5)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i], errs[i] = e.invoices.Finalize(ctx, e.tenant, draft.ID, "") })
	}
	wg.Wait()
	for i := range results {
		require.NoError(t, errs[i])
		assert.Equal(t, results[0].ID, results[i].ID)
		assert.Equal(t, results[0].ContentHash, results[i].ContentHash)
		assert.Equal(t, results[0].FinalizedAt, results[i].FinalizedAt)
	}
	again, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.NoError(t, err)
	assert.Equal(t, results[0].ContentHash, again.ContentHash)
}

// Phase 3 acceptance (INV-2): direct SQL cannot change a finalized invoice.
func TestFinalizedInvoiceIsImmutable(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	e.usage(t)
	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, e.draft(t, nil).ID, "")
	require.NoError(t, err)

	for _, stmt := range []string{
		`UPDATE invoices SET total_minor = 1`,
		`UPDATE invoices SET status = 'draft', finalized_at = NULL`,
		`DELETE FROM invoices`,
		`UPDATE invoice_lines SET amount_minor = 1`,
		`DELETE FROM invoice_lines`,
		`INSERT INTO invoice_lines (id, tenant_id, invoice_id, position, kind, description, part_start, part_end,
		                            plan_version_id, quantity, amount_minor, steps)
		 SELECT gen_random_uuid(), tenant_id, invoice_id, 99, 'credit', 'sneaky', part_start, part_end,
		        plan_version_id, 1, -100, '[]' FROM invoice_lines LIMIT 1`,
		`DELETE FROM live_invoices`,
		`UPDATE live_invoices SET period_start = period_start + interval '1 day'`,
	} {
		_, err := e.pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt)
		}
	}
	require.NoError(t, e.invoices.Verify(ctx, e.tenant, inv.ID))
}

// Phase 3 acceptance (FR-INV-05, FR-INV-11): void leaves the invoice and its
// hash unchanged, and a replacement can then be finalized.
func TestVoidAndReplace(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	e.usage(t)
	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, e.draft(t, nil).ID, "")
	require.NoError(t, err)

	_, err = e.invoices.Draft(ctx, e.tenant, "cus_1", sep, nil)
	require.ErrorIs(t, err, invoice.ErrPeriodFinalized, "one live invoice per period")

	voided, err := e.invoices.Void(ctx, e.tenant, inv.ID, "wrong plan")
	require.NoError(t, err)
	require.NotNil(t, voided.Void)
	assert.Equal(t, "wrong plan", voided.Void.Reason)
	assert.Len(t, voided.Void.ContentHash, 64)
	assert.Equal(t, inv.ContentHash, voided.ContentHash, "the invoice itself is unchanged")
	assert.Equal(t, invoice.StatusFinalized, voided.Status, "void is derived, not a status")
	require.NoError(t, e.invoices.Verify(ctx, e.tenant, inv.ID))

	again, err := e.invoices.Void(ctx, e.tenant, inv.ID, "another reason")
	require.NoError(t, err)
	assert.Equal(t, voided.Void, again.Void, "void is idempotent")

	for _, stmt := range []string{`UPDATE invoice_voids SET reason = 'x'`, `DELETE FROM invoice_voids`} {
		_, err := e.pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, err, &pgErr, stmt) {
			assert.Equal(t, "23001", pgErr.Code, stmt)
		}
	}

	replacement := e.draft(t, nil)
	assert.NotEqual(t, inv.ID, replacement.ID)
	e.rollUp(t)
	final, err := e.invoices.Finalize(ctx, e.tenant, replacement.ID, "")
	require.NoError(t, err)
	assert.Equal(t, invoice.StatusFinalized, final.Status)
	assert.Nil(t, final.Void)
}

func TestVoidRefusesDrafts(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	_, err := e.invoices.Void(ctx, e.tenant, e.draft(t, nil).ID, "nope")
	require.ErrorIs(t, err, invoice.ErrNotFinalized)
	_, err = e.invoices.Void(ctx, e.tenant, uuid.New(), "nope")
	require.ErrorIs(t, err, invoice.ErrNotFound)
}

// FR-INV-09: no finalize before the watermark.
func TestFinalizeWaitsForTheWatermark(t *testing.T) {
	justBefore := sepTo.Add(24*time.Hour - time.Second)
	e := newEnv(t, invoice.Options{Now: func() time.Time { return justBefore }})
	draft := e.draft(t, nil)
	_, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.ErrorIs(t, err, invoice.ErrNotEligible)

	got, err := e.invoices.Get(ctx, e.tenant, draft.ID)
	require.NoError(t, err)
	assert.Equal(t, invoice.StatusDraft, got.Status)
}

// A finalize pinned to a reviewed draft's hash finalizes exactly that
// draft, or nothing.
func TestFinalizePinnedToReviewedHash(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	e.usage(t)
	reviewed := e.draft(t, nil)

	_, err := e.invoices.Finalize(ctx, e.tenant, reviewed.ID, "0000000000000000000000000000000000000000000000000000000000000000")
	require.ErrorIs(t, err, invoice.ErrHashMismatch)
	still, err := e.invoices.Get(ctx, e.tenant, reviewed.ID)
	require.NoError(t, err)
	assert.Equal(t, invoice.StatusDraft, still.Status, "a mismatch changes nothing")

	// Events arriving after the review do not sneak into a pinned finalize.
	e.send(t, sepFrom.Add(72*time.Hour), `{"tokens":5}`)
	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, reviewed.ID, reviewed.ContentHash)
	require.NoError(t, err)
	assert.Equal(t, reviewed.ContentHash, inv.ContentHash)
	assert.True(t, reviewed.CutoffAt.Equal(inv.CutoffAt))
}

func TestPinnedFinalizeRefusesADraftFromBeforeTheWatermark(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	early := sepTo.Add(time.Hour) // before Oct 2, the watermark
	stale := e.draft(t, &early)
	_, err := e.invoices.Finalize(ctx, e.tenant, stale.ID, stale.ContentHash)
	require.ErrorIs(t, err, invoice.ErrDraftStale)
}

// Phase 4 acceptance (INV-3a): with the aggregator stopped, finalize waits:
// rollups_behind, and no alert.
func TestFinalizeWithStoppedAggregator(t *testing.T) {
	var logs bytes.Buffer
	e := newEnv(t, invoice.Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	e.usage(t)
	draft := e.draft(t, nil)

	_, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.ErrorIs(t, err, invoice.ErrRollupsBehind)
	assert.NotContains(t, logs.String(), "alert")
	got, err := e.invoices.Get(ctx, e.tenant, draft.ID)
	require.NoError(t, err)
	assert.Equal(t, invoice.StatusDraft, got.Status)

	assert.Empty(t, e.checks(t), "lag is not a reconciliation outcome")

	e.rollUp(t)
	_, err = e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.NoError(t, err, "once the aggregator catches up, finalize goes through")
	assert.Equal(t, []string{"ok"}, e.checks(t), "FR-UI-06: the passed check is recorded")
}

// checks lists the tenant's recorded reconciliation outcomes, oldest first.
func (e *env) checks(t *testing.T) []string {
	t.Helper()
	rows, err := e.pool.Query(ctx, `SELECT outcome || coalesce(': ' || detail, '') FROM reconciliation_checks WHERE tenant_id = $1 ORDER BY checked_at, id`, e.tenant)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// Phase 4 acceptance (INV-3b): a corrupted rollup makes finalize fail with
// an alert.
func TestFinalizeWithCorruptRollup(t *testing.T) {
	var logs bytes.Buffer
	e := newEnv(t, invoice.Options{Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	e.usage(t)
	draft := e.draft(t, nil)
	e.rollUp(t)
	_, err := e.pool.Exec(ctx, `UPDATE meter_rollups SET sum_value = sum_value + 1 WHERE sum_value IS NOT NULL`)
	require.NoError(t, err)

	_, err = e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.ErrorIs(t, err, invoice.ErrReconciliation)
	assert.Contains(t, logs.String(), `"alert":"reconciliation_failed"`)
	got, err := e.invoices.Get(ctx, e.tenant, draft.ID)
	require.NoError(t, err)
	assert.Equal(t, invoice.StatusDraft, got.Status, "nothing was finalized")
	checks := e.checks(t)
	require.Len(t, checks, 1, "FR-UI-06: the refused finalize is still recorded")
	assert.Contains(t, checks[0], "mismatch: ")
}

// FR-WHK-02: finalize and void write their webhook in the same transaction;
// a refused finalize writes none.
func TestFinalizeAndVoidEnqueueWebhooks(t *testing.T) {
	e := newEnv(t, invoice.Options{})
	_, err := outbox.NewEndpoints(e.pool, true).Create(ctx, e.tenant, "https://hooks.example.com/metra", outbox.EventTypes)
	require.NoError(t, err)
	count := func(eventType string) int {
		var n int
		require.NoError(t, e.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_messages m JOIN webhook_deliveries d ON d.message_id = m.id WHERE m.event_type = $1`, eventType).Scan(&n))
		return n
	}

	e.usage(t)
	draft := e.draft(t, nil)
	_, err = e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.ErrorIs(t, err, invoice.ErrRollupsBehind)
	assert.Zero(t, count(outbox.EventInvoiceFinalized), "a refused finalize sends nothing")

	e.rollUp(t)
	inv, err := e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.NoError(t, err)
	_, err = e.invoices.Finalize(ctx, e.tenant, draft.ID, "")
	require.NoError(t, err)
	assert.Equal(t, 1, count(outbox.EventInvoiceFinalized), "one message, even when finalize is repeated")

	_, err = e.invoices.Void(ctx, e.tenant, inv.ID, "test")
	require.NoError(t, err)
	_, err = e.invoices.Void(ctx, e.tenant, inv.ID, "test")
	require.NoError(t, err)
	assert.Equal(t, 1, count(outbox.EventInvoiceVoided))

	var body string
	require.NoError(t, e.pool.QueryRow(ctx, `SELECT body FROM outbox_messages WHERE event_type = $1`, outbox.EventInvoiceVoided).Scan(&body))
	assert.Contains(t, body, inv.ID.String())
	assert.Contains(t, body, `"reason":"test"`)
}
