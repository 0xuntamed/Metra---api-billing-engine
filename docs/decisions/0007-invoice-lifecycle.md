# ADR-0007: Invoice lifecycle, hash, and explain

**Status:** accepted (Phase 3)
**Requirements:** FR-INV-01..09, FR-INV-11, FR-EXP-01..03, section 7.6.1, INV-2, INV-4..6, TL-4

## Context

An invoice is `f(events, plan_version, billing_period, cutoff)` (section 1). Drafts must be cheap to recompute (FR-INV-02), finalized invoices must never change (INV-2), void is a record rather than a status (FR-INV-05), and there may be at most one live invoice per customer and period (FR-INV-11). The explain view needs stable invoice and line IDs.

## Decision

**Drafts are stored rows, refreshed in place.** `POST /v1/invoices/draft` recomputes and rewrites the one draft for a customer and period (a partial unique index). A draft claims nothing and creates no adjustments, so "no side effects" holds: it is a cached preview with IDs that explain can use.

**Finalize recomputes.** It rates again at `cutoff_at = database now - settle delay` (default 5 s, TL-4), so events that arrived during the grace window count. It is allowed only after the watermark, `period_end + grace` (default 24 h, FR-INV-09). Finalizing a finalized invoice returns it unchanged, also under concurrency (FR-INV-06).

**Pinned finalize (`expected_content_hash`).** The content hash covers `cutoff_at`, so a recompute at a new cutoff can never reproduce a reviewed draft's hash. A pinned finalize therefore recomputes at the **draft's own cutoff** and succeeds only if the result has exactly the expected hash. It refuses a draft computed before the watermark (`draft_stale`), because such a draft could miss usage from the end of the period. Events ingested after that cutoff become adjustments on the next invoice (Phase 4).

**Canonical JSON is stored as exact bytes.** The `canonical` column holds the bytes whose SHA-256 is `content_hash`. `GET /v1/invoices/{id}/json` returns them unchanged, so anyone can check the hash. `Verify` rebuilds the canonical JSON from the stored invoice and lines and compares it with the stored bytes and hash. The content follows CJ-1..4: lines carry their part bounds, plan version and component IDs, and lineage. Calculation steps are stored for explain but are not hashed.

**One live invoice per period uses a claim table.** "Voided" is derived from `invoice_voids`, so a partial unique index on `invoices` cannot express "finalized and not voided". Finalize inserts `live_invoices(tenant, customer, period)`, whose primary key is the rule. Void inserts the reversing record and deletes the claim in one transaction, and a trigger allows deleting a claim only when its invoice has a void record. Drafts and finalizes for one customer and period are serialized with an advisory lock.

**Database triggers enforce immutability.** No update or delete of a finalized invoice. No insert, update, or delete of a finalized invoice's lines. `invoice_voids` is append-only. Finalize writes the lines before it flips the status.

**Explain checks on the first page.** It re-runs the meter's own aggregation over all lineage events and compares the result with the line quantity (plus `prior_quantity` for adjustments). A mismatch returns `500 lineage_mismatch` and logs an error with `alert=lineage_mismatch`. Later pages skip the check: events are append-only and the lineage has a fixed cutoff, so the answer cannot change between pages.

**PDF uses a pure-Go library.** `signintech/gopdf` with the Go fonts from `golang.org/x/image` (BSD license), so the image needs no headless Chrome. The plan named Noto Sans; the Go fonts arrive through the Go module proxy like every other dependency, instead of a font file fetched from elsewhere. They cover Latin, Greek, and Cyrillic; other characters print as `?`. The PDF is for people; the canonical JSON is the record, and the PDF prints its hash.

## Consequences

- Every invoice can be checked by anyone holding the JSON export and the hash.
- A void followed by a new draft and finalize replaces an invoice cleanly; the voided one stays readable forever.
- Each draft or finalize runs one aggregation per usage component and period part over raw events. At 10M events per customer this is the NFR-03 cost described in ADR-0005.
- Adding a CJK-capable font later only changes the PDF, never the hash.
