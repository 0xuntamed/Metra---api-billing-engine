# ADR-0009: Late events, adjustments, and the void guard

**Status:** accepted (Phase 4)
**Requirements:** FR-INV-05, FR-INV-10, FR-INV-11, section 9.3, TL-1..4, INV-4, INV-8, R-1

## Context

An event can arrive for a period that already has a finalized invoice. The invoice never changes (INV-2), so the event must be billed as an adjustment line on the **next** invoice. The adjustment is rated under the original period's plan version (TL-1), as `rate(all usage) - rate(usage already billed)` (TL-3), and stores `prior_quantity` and a delta (TL-3a). Across the original line and all adjustments, nothing may be lost or counted twice (INV-8).

Rescanning every past period of every customer on every invoice would be far too slow. So ingest must leave a mark that says which months need a second look. The hard part is making sure no event falls between the invoice and the mark.

- **First version (Phase 4 plan):** ingest marked a month only when it already had a finalized invoice. An event ingested after the invoice's `cutoff_at`, but before finalize committed, was in neither. A pinned finalize, which keeps the draft's older cutoff (ADR-0007), widened that window to the whole time since the draft.
- **A second gap:** an ingest transaction that began before the cutoff but committed after the invoice was computed was not in the invoice either. Its mark looked older than the cutoff, so the month looked settled. Only the 5 s settle delay (TL-4) made this unlikely, the same assumption as R-1.

## Decision

**Ingest marks every month that has ended.** In the ingest transaction, every accepted event whose month has ended by the database clock, or whose month has a live invoice, upserts `late_periods(tenant, customer, month)`. The upsert:
- adds to `late_events`;
- raises `last_seen` to the transaction's `now()`, which equals the events' `ingested_at`;
- raises `max_xid` to the transaction's ID.

The event and its mark commit together, or not at all. Whether the month is finalized yet no longer matters, so ingest and finalize cannot race.

**Finalize records what it could see.** Before computing, finalize reads the snapshot frontier, `pg_snapshot_xmin(pg_current_snapshot())`, and stores it as `invoices.frontier_xid`. Every ingest transaction below the frontier had committed, so the invoice saw its events if they were ingested by `cutoff_at`.

**A marked month is settled only when an invoice saw all of it.** A month M needs a second look unless a finalized, non-voided invoice of the customer, for M or a later period, has both:
- `last_seen <= cutoff_at`;
- `max_xid < frontier_xid`.

Each such invoice billed M, or checked it for adjustments, at its cutoff. Drafts and finalizes compute adjustments only for months that are not settled. Most marks come from stragglers in the first hours after month end, and the month's own invoice settles those (its cutoff is after the watermark). They cost nothing afterwards. The test is conservative: a month may be rechecked once more than needed, giving no line, never a missed one. The settle delay is now an optimization that keeps adjustments rare, not a correctness assumption.

**Adjustments compare full recomputations.** For each unsettled month with a live invoice, and for each part of that month (one per subscription stretch):
1. Re-rate the part under its original plan version, with usage recomputed at the new invoice's `cutoff_at`.
2. Compare with what was already billed: the original lines, plus adjustment lines on later finalized, non-voided invoices.

Each component whose amount changed gets one adjustment line. The line holds `prior_quantity`, the quantity delta, the amount delta, the part bounds, the plan version, and `adjusts_invoice_id`. Its lineage is the original window at the new cutoff, so explain recomputes `prior_quantity + quantity` (INV-4). The minimum-commit top-up is re-rated the same way: late usage can shrink it. A usage component whose quantity did not change gets no line, for example a late event that does not raise a `max`. Drafts show adjustments but bill nothing; only finalized invoices count as billed. If a month's invoice was voided and not replaced, the month is skipped: the replacement will count the events itself.

**Void waits for adjusting invoices** (`409 has_adjustments`). An invoice cannot be voided while a later live invoice carries adjustments against it. A replacement for the voided invoice would count the late events again, on top of the adjustment lines that already billed them. Void the later invoice first.

## Consequences

- INV-8 holds whatever the transaction durations and commit order. R-1 is resolved for invoices.
- In the first day of a month, concurrent ingests of one customer's previous-month events serialize on that customer's mark row, for the length of their (short) transactions. Review with R-3 in Phase 6 if it shows up in ingest benchmarks.
- Each invoice recomputes only unsettled months. A customer whose late events never change a quantity (for example events matching no meter) is rechecked until an invoice settles the month.
- Voids must go newest first when adjustments are involved. The error code says so.
