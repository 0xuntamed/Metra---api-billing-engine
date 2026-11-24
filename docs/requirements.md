# Metra — Usage Metering and Billing Engine

**Document type:** Requirements and design specification
**Audience:** The developer (Bilal) and Claude Code
**Status:** v1.3 — Phase 5 decisions folded in (see section 18)
**Working name:** Metra (change it at any time)

---

## 0. How to use this document

This document is the single source of truth for the project.

- Read sections 1 to 5 first. They explain *what* we build and *why*.
- Sections 6 to 12 give the exact requirements. Each has an ID (for example `FR-ING-03`). Use the IDs in commit messages and tests.
- Section 14 gives the build phases. Build **one phase at a time**. Do not start a phase until the previous phase passes its acceptance checks.
- Section 15 gives rules for Claude Code.

If this document and the code disagree, stop and ask. Do not guess.

---

## 1. Summary

Metra is a billing engine for companies that sell **usage-based** products, such as APIs, AI models, and developer tools.

A company sends usage events to Metra. Metra counts them, applies the pricing plan, and creates correct, auditable invoices.

**Core idea:** An invoice is a **pure function**.

```
invoice = f(events, plan_version, billing_period, cutoff)
```

The same input must always give the same invoice, byte for byte. This one rule drives the design, the tests, and the main product features.

---

## 2. Problem statement

Companies that charge by usage face the same problems:

| Problem | Example |
|---|---|
| Duplicate events | A client retries a request. The event arrives twice. |
| Late events | An event for last month arrives after the invoice is final. |
| Out-of-order events | Events arrive in a different order than they happened. |
| Complex pricing | Tiers, free allowance, minimum commit, prepaid credits. |
| Plan changes | A customer changes plan in the middle of a month. |
| Audit questions | "Why is my invoice $4,312?" Nobody can show the proof. |
| Money errors | Floating-point math gives wrong totals. |

Most teams build a weak version of this system in-house. It breaks at scale and nobody trusts it. Metra solves it once, correctly.

---

## 3. Goals and non-goals

### 3.1 Goals

1. **Correctness first.** No lost events. No double-counted events. No wrong money.
2. **Determinism.** Same input gives the same output.
3. **Explainability.** Every invoice line links back to the exact events behind it.
4. **Immutability.** A finalized invoice never changes. Fixes use adjustments.
5. **Simplicity.** Modular monolith, Postgres, no extra infrastructure until a benchmark proves it is needed.
6. **Demonstrable.** A dashboard and a pricing simulator that show the engine working.

### 3.2 Non-goals (for v1)

- Payment collection. We integrate with Stripe in a later phase. We do not build payments.
- Tax calculation. We provide hooks only.
- Multi-currency conversion. One currency per tenant in v1.
- A customer-facing billing portal.
- Kafka, Kubernetes, microservices, GraphQL, and CQRS.

---

## 4. Users and use cases

| Actor | Goal |
|---|---|
| **Tenant developer** | Send events from their product through the API. |
| **Tenant finance person** | Define plans, review invoices, finalize invoices. |
| **Tenant support person** | Explain an invoice line to an end customer. |
| **End customer** (of the tenant) | Is billed. Does not use Metra directly in v1. |

Key user stories:

- **US-1:** As a developer, I send usage events and I can safely retry them.
- **US-2:** As a finance person, I define a plan with tiers and a free allowance.
- **US-3:** As a finance person, I preview a draft invoice at any time.
- **US-4:** As a finance person, I finalize an invoice and it becomes immutable.
- **US-5:** As a support person, I click an invoice line and see the events behind it.
- **US-6:** As a finance person, I test a new plan against last month's real events and see the revenue change before I release it.

---

## 5. System overview

### 5.1 Terms

| Term | Meaning |
|---|---|
| **Tenant** | A company that uses Metra. |
| **Customer** | An end customer of a tenant. The one who gets billed. |
| **Event** | One record of usage. Example: "customer C used 1,200 tokens". |
| **Meter** | A rule that turns events into a number. Example: "sum of `tokens`". |
| **Plan** | A set of prices. It has versions. |
| **Plan version** | An immutable snapshot of a plan. |
| **Subscription** | Links a customer to a plan version for a time range. |
| **Rating** | The step that turns usage numbers into money. |
| **Billing period** | A time range, for example one calendar month (UTC). |
| **Watermark** | The time after which a period is closed for normal processing. |
| **Cutoff** | A fixed point in ingestion time. Events ingested after it are not in the invoice. |
| **Adjustment** | An invoice line that corrects an earlier closed period. |

### 5.2 Architecture

```mermaid
flowchart LR
    subgraph Clients
        A[Tenant product<br/>sends events]
        B[Finance user<br/>dashboard]
    end

    subgraph Metra["Metra (modular monolith, Go)"]
        direction TB
        API[HTTP API<br/>auth, validation]
        ING[Ingest module<br/>dedup + append]
        AGG[Aggregator worker<br/>hourly rollups]
        RATE[Rating engine<br/>pure library, no I/O]
        INV[Invoice module<br/>draft, finalize, PDF]
        SIM[Simulator module<br/>replay under new plan]
        OUT[Outbox worker<br/>webhooks]
    end

    DB[(PostgreSQL<br/>ledger + events)]
    UI[Next.js dashboard]
    WH[Tenant webhook URL]

    A -->|POST /v1/events| API
    B --> UI --> API
    API --> ING --> DB
    AGG --> DB
    INV --> RATE
    SIM --> RATE
    API --> INV
    API --> SIM
    INV --> DB
    OUT --> DB
    OUT --> WH
```

**Key design choices:**

- One Go binary with clear module boundaries. We can split it later.
- Postgres is the only datastore in v1.
- The **rating engine has no I/O**. It takes data in and returns data out. This makes it easy to test and replay.

### 5.3 Data flow summary

```mermaid
flowchart LR
    E[Raw events] -->|dedup via event_keys<br/>tenant + event_id| L[(Event log<br/>append-only)]
    L -->|aggregator| R[(Hourly rollups<br/>cache for dashboard)]
    L -->|at finalize: recompute from raw events| U[Usage per meter<br/>per period]
    U --> RT[Rating engine]
    P[Plan version] --> RT
    RT --> D[Draft invoice lines]
    D -->|finalize| F[(Final invoice<br/>immutable)]
    R -.->|reconciliation check| U
```

The **raw event log is the source of truth**. Rollups are a cache. At finalize, the engine recomputes from raw events and checks the result against the rollups (see INV-3).

---

## 6. Domain model

```mermaid
erDiagram
    TENANT ||--o{ API_KEY : has
    TENANT ||--o{ CUSTOMER : has
    TENANT ||--o{ METER : defines
    TENANT ||--o{ PLAN : defines
    PLAN ||--|{ PLAN_VERSION : "has versions"
    PLAN_VERSION ||--|{ PRICE_COMPONENT : contains
    METER ||--o{ PRICE_COMPONENT : "is priced by"
    CUSTOMER ||--o{ SUBSCRIPTION : has
    PLAN_VERSION ||--o{ SUBSCRIPTION : "is used by"
    CUSTOMER ||--o{ EVENT : generates
    EVENT_KEY ||--|| EVENT : "dedups"
    CUSTOMER ||--o{ INVOICE : receives
    INVOICE ||--|{ INVOICE_LINE : contains
    INVOICE ||--o| INVOICE_VOID : "voided by"
    PRICE_COMPONENT ||--o{ INVOICE_LINE : "produces"
    TENANT ||--o{ OUTBOX_MESSAGE : emits

    TENANT {
        uuid id PK
        text name
        text currency "ISO 4217, one per tenant"
    }
    CUSTOMER {
        uuid id PK
        uuid tenant_id
        text external_id "tenant's own ID, unique per tenant"
    }
    EVENT_KEY {
        uuid tenant_id PK
        text event_id PK "client supplied"
        uuid event_uuid "EVENT.id"
        timestamptz occurred_at
        bytea payload_hash
    }
    EVENT {
        uuid id PK
        timestamptz occurred_at PK "client time, partition key"
        uuid tenant_id
        text event_id "client supplied"
        text customer_external_id "CUSTOMER.external_id"
        text event_type
        timestamptz ingested_at "server time"
        jsonb properties
        bytea payload_hash
    }
    METER {
        uuid id PK
        text key
        text event_type
        text aggregation "count, sum, max, unique_count"
        text value_property "for sum, max, unique_count"
        jsonb filters
    }
    PLAN_VERSION {
        uuid id PK
        uuid plan_id
        int version
        timestamptz created_at
        text status "draft, published"
    }
    PRICE_COMPONENT {
        uuid id PK
        uuid plan_version_id
        uuid meter_id "null for flat fee"
        text model "flat, per_unit, graduated, volume"
        jsonb config "tiers, unit price, allowance"
    }
    SUBSCRIPTION {
        uuid id PK
        uuid customer_id
        uuid plan_version_id
        timestamptz starts_at
        timestamptz ends_at "null means open"
    }
    INVOICE {
        uuid id PK
        uuid customer_id
        timestamptz period_start
        timestamptz period_end
        text status "draft, finalized (void is derived, see INVOICE_VOID)"
        timestamptz cutoff_at
        bigint total_minor "integer minor units"
        text content_hash
    }
    INVOICE_LINE {
        uuid id PK
        uuid invoice_id
        text kind "usage, flat, minimum, adjustment, credit"
        text description
        numeric quantity "usage before allowance; delta for adjustments"
        numeric prior_quantity "adjustments only: quantity already billed"
        bigint amount_minor
        jsonb lineage "frozen query that produced the line"
    }
    INVOICE_VOID {
        uuid invoice_id PK
        timestamptz voided_at
        text reason
        text content_hash "hash of the reversing record"
    }
```

### 6.1 Money rules

- **MR-1:** All stored money amounts are **integers in minor units** (for example cents). Never use `float`.
- **MR-2:** Unit prices can have many decimal places (for example `0.0004` per token). Store unit prices as **decimal strings** and use a decimal library (`shopspring/decimal` or `math/big`).
- **MR-3:** Round **once per invoice line**, after the full line calculation. Use **round half to even** (banker's rounding). Document this in the code.
- **MR-4:** The invoice total is the **sum of rounded lines**. It is never rounded again.

---

## 7. Functional requirements

### 7.1 Authentication and tenancy (`AUTH`)

| ID | Requirement |
|---|---|
| FR-AUTH-01 | Each tenant has one or more API keys. Store only a **hash** of each key. |
| FR-AUTH-02 | Every request is scoped to one tenant. A tenant can never read or write another tenant's data. |
| FR-AUTH-03 | Keys can be created and revoked. A revoked key fails with `401` at once. |
| FR-AUTH-04 | Every database query includes `tenant_id`. Add a test that proves tenant isolation. |

### 7.2 Event ingestion (`ING`)

| ID | Requirement |
|---|---|
| FR-ING-01 | `POST /v1/events` accepts a **batch** of 1 to 1,000 events. |
| FR-ING-02 | Each event has: `event_id` (string, client supplied), `customer_id`, `event_type`, `occurred_at` (RFC 3339), `properties` (JSON object). `customer_id` is the **tenant's own** customer ID (`CUSTOMER.external_id`), stored on the event as `customer_external_id`. Events for a customer that does not exist yet are accepted; they are billed once the customer and a subscription exist. |
| FR-ING-03 | **Idempotency:** The pair `(tenant_id, event_id)` is unique. It is enforced by the primary key of a separate, **unpartitioned** `event_keys` table (see FR-ING-10). A repeated event with the same payload returns `duplicate` and changes nothing. |
| FR-ING-04 | If the same `(tenant_id, event_id)` arrives with a **different payload**, reject that event with `conflict`. Never overwrite. Compare using `payload_hash`: SHA-256 of the canonical JSON (section 7.6.1 rules) of `customer_id`, `event_type`, `occurred_at`, and `properties`. |
| FR-ING-05 | The response lists a **per-event status**: `accepted`, `duplicate`, `conflict`, or `invalid` (with a reason). One bad event does not fail the batch. |
| FR-ING-06 | `ingested_at` is set by the **database**, not the client. |
| FR-ING-07 | Events are **append-only**. No update. No delete. |
| FR-ING-08 | Reject events with `occurred_at` more than 7 days in the future. (Configurable.) |
| FR-ING-09 | Max event size is 16 KB. Max batch size is 5 MB. |
| FR-ING-10 | The events table is **partitioned by `occurred_at`** (monthly). Postgres requires every unique index on a partitioned table to include the partition key, so `events` cannot enforce `(tenant_id, event_id)` itself. Its primary key is `(id, occurred_at)`. Dedup uses `event_keys` (FR-ING-03). Both rows are written in the **same transaction**. |
| FR-ING-11 | Monthly partitions are created **at least 2 months ahead** (at startup and by a daily job). A `DEFAULT` partition catches any event outside them. A row in `DEFAULT` raises an alert, because it blocks creating the matching partition. |

### 7.3 Meters (`MTR`)

| ID | Requirement |
|---|---|
| FR-MTR-01 | A meter has a `key`, an `event_type`, an `aggregation`, an optional `value_property`, and optional `filters`. |
| FR-MTR-02 | Supported aggregations: `count`, `sum`, `max`, `unique_count`. |
| FR-MTR-03 | Filters are equality or `in` checks on properties. Example: `{"model": ["gpt-large"]}`. |
| FR-MTR-04 | A meter is **immutable after first use**. To change it, create a new meter. |
| FR-MTR-05 | A `sum` meter ignores events that miss the `value_property`, and the count of ignored events is reported. |

### 7.4 Plans and pricing (`PLN`)

| ID | Requirement |
|---|---|
| FR-PLN-01 | A plan has many **versions**. A published version is **immutable**. |
| FR-PLN-02 | A plan version has one or more **price components**. |
| FR-PLN-03 | Supported pricing models: `flat`, `per_unit`, `graduated`, `volume`. (See section 8.) |
| FR-PLN-04 | A component can have an **included allowance** (free units per period). |
| FR-PLN-05 | A plan version can have a **minimum commit** per period. If the total is lower, add a "minimum commit top-up" line. |
| FR-PLN-06 | A subscription links a customer to a plan version for a time range. A customer has **at most one** active subscription at any time (v1). |
| FR-PLN-07 | A plan change in the middle of a period **splits the period** at the change time. Each part is rated with its own plan version. Flat fees are **prorated by time** (by seconds). |
| FR-PLN-08 | Each part of a split period is a **separate usage window**. Meters aggregate inside each part on their own: `max` is the max within the part, and `unique_count` counts distinct values within the part (a value seen in both parts counts in both). In each part, the included allowance and the minimum commit are **prorated by seconds** like flat fees (the allowance stays a decimal and is not rounded). Tier thresholds are **not** prorated. |

### 7.5 Aggregation (`AGG`)

| ID | Requirement |
|---|---|
| FR-AGG-01 | An aggregator worker builds **hourly rollups** per `(tenant, customer, meter, hour)`. |
| FR-AGG-02 | The worker is **restart safe** and **multi-instance safe**. Events are append-only (FR-ING-07), so progress is **not** marked on event rows. Each event records its ingest transaction ID (`ingest_xid`). Each meter has a cursor row `aggregator_cursors(tenant_id, meter_id, through_xid, through_at)`. A worker claims a meter with `FOR UPDATE SKIP LOCKED` and takes the events with `ingest_xid` above `through_xid` and below the oldest running transaction, so every one of them has committed. It upserts the rollups and moves the cursor, **all in one transaction**. No settle delay is needed. A transaction left open anywhere in the database holds the cursor back; the worker logs a warning after a minute. See ADR-0008. |
| FR-AGG-03 | A late event updates the rollup for its **original hour** (based on `occurred_at`). |
| FR-AGG-04 | Rollups are a **cache**. The dashboard reads them. Invoices do **not** read them (see INV-3). |
| FR-AGG-05 | Rollups store `count`, `sum`, and `max` exactly (a late event merges with `+` or `greatest`). Hourly `unique_count` cannot be merged across hours, so its rollup is for display only and is **excluded** from INV-3. |

### 7.6 Invoicing (`INV`)

| ID | Requirement |
|---|---|
| FR-INV-01 | The invoice lifecycle is: `draft` → `finalized` → (`void`). See the state diagram below. |
| FR-INV-02 | A **draft** can be created and recreated at any time for any period. It is cheap and has no side effects. |
| FR-INV-03 | **Finalize** freezes the invoice. It stores `cutoff_at`, all lines, the total, and a `content_hash` (SHA-256 of canonical JSON, see 7.6.1). |
| FR-INV-04 | A finalized invoice **never changes**. No update. No delete. |
| FR-INV-05 | **Void** inserts a row in `invoice_voids` (the reversing record). It does not update or delete the invoice row or its lines, so the trigger in INV-2 stays strict. "Voided" is derived: an invoice is voided if it has an `invoice_voids` row. Void is idempotent. Void is refused (`409 has_adjustments`) while a later live invoice carries adjustment lines against the invoice: void that one first, or the replacement would bill the late events twice (ADR-0009). |
| FR-INV-06 | Finalize is **idempotent**. A second call returns the same invoice. |
| FR-INV-07 | Each usage line stores a **lineage**: customer, meter, time window (`occurred_at` range of the period part), filters, and `cutoff_at` (only events with `ingested_at <= cutoff_at`). This is enough to re-run the exact query. |
| FR-INV-08 | An invoice can be exported as **PDF** and as **canonical JSON**. |
| FR-INV-09 | A period is **eligible to finalize** only after its watermark (`period_end + grace`). Default grace is 24 hours. |
| FR-INV-10 | Events for a closed period that the finalized invoice did not see (ingested after its cutoff, or committed after it was computed) create an **adjustment line** on the **next** invoice. See section 9.3 and ADR-0009. |
| FR-INV-11 | A customer has **at most one** finalized, non-voided invoice per period (enforced in the database). After a void, a replacement invoice for that period can be drafted and finalized. Its `prior_quantity` baseline for later adjustments comes from the replacement, not the voided invoice. |

```mermaid
stateDiagram-v2
    [*] --> Draft: create or recompute
    Draft --> Draft: recompute (new events, plan fix)
    Draft --> Finalized: finalize (after watermark)
    Finalized --> Void: void (inserts invoice_voids row)
    Finalized --> [*]
    Void --> [*]
    note right of Finalized
        Immutable.
        Has cutoff_at and content_hash.
    end note
    note right of Void
        Derived state. The invoice row
        itself is never updated.
    end note
```

#### 7.6.1 Canonical JSON and content hash

The content hash proves "same input, same invoice" (section 1), so it must cover only the **inputs and results**, not anything generated at random or at run time.

- **CJ-1 Included:** tenant currency, customer `external_id`, period start and end, `cutoff_at`, plan version IDs per period part, and every line (kind, description, meter key, quantity, `prior_quantity`, amount, lineage), plus the total.
- **CJ-2 Excluded:** invoice ID, line IDs, `created_at`, `finalized_at`, status, and `content_hash` itself.
- **CJ-3 Encoding:** UTF-8, object keys sorted, no extra whitespace. Money as JSON integers (minor units). Decimals (quantities, unit prices) as strings in normalized form, with no trailing zeros and no exponent. Timestamps as RFC 3339 in UTC with microsecond precision.
- **CJ-4 Line order:** sorted by (period part start, kind, meter key, price component ID, description), so that query order does not change the hash.

### 7.7 Explainability (`EXP`)

| ID | Requirement |
|---|---|
| FR-EXP-01 | `GET /v1/invoices/{id}/lines/{line_id}/explain` returns the **calculation steps** (usage, allowance, each tier, rounding). |
| FR-EXP-02 | The same endpoint returns a **paged list of the events** behind the line, using the stored lineage. |
| FR-EXP-03 | The server re-runs the **meter's own aggregation** (`count`, `sum`, `max`, or `unique_count`) over **all** lineage events, not just the returned page. The result **must equal** the line quantity (for an adjustment line: `prior_quantity + quantity`). If not, return an error and raise an alert. A plain sum is wrong for `max` and `unique_count` meters. |

### 7.8 Simulator (`SIM`)

| ID | Requirement |
|---|---|
| FR-SIM-01 | `POST /v1/simulations` takes: a period, a set of customers (or all), and a **candidate plan version**. |
| FR-SIM-02 | It re-rates the real events of that period under the candidate plan. It **writes nothing** to the invoice tables. |
| FR-SIM-03 | The result shows, per customer: current total, simulated total, and the difference. It also shows the total revenue change. |
| FR-SIM-04 | The simulator uses the **same rating library** as real invoices. There is no second implementation. |
| FR-SIM-05 | *(Added in v1.3.)* A simulation runs **asynchronously**: `POST` answers `202` with a `queued` simulation, and a worker runs it. Its cutoff is fixed when it starts (TL-4), and all its results are stored at once. The candidate may be a draft or published version; the period must not be in the future; at most 1,000 listed customers. See ADR-0011. |
| FR-SIM-06 | *(Added in v1.3.)* "Current" is the **finalized invoice's total** where the period is finalized, with the candidate priced at that invoice's cutoff. Otherwise both sides are priced at the simulation's cutoff. Adjustments for earlier periods are left out of both. Simulating the version a customer has gives a difference of exactly zero. |

### 7.9 Webhooks (`WHK`) — Phase 4

| ID | Requirement |
|---|---|
| FR-WHK-01 | Events: `invoice.finalized`, `invoice.voided`, `threshold.reached`. |
| FR-WHK-02 | Use the **transactional outbox** pattern. The outbox row is written in the same transaction as the state change. |
| FR-WHK-03 | Delivery is **at least once** with exponential backoff (10 s doubling to 6 h, with jitter; give up after 15 attempts). Each message has an ID (`Metra-Message-Id`) so receivers can deduplicate. Disabling an endpoint stops new deliveries and pending retries. |
| FR-WHK-04 | Sign each request with HMAC-SHA256: `Metra-Signature: v1=hex(HMAC(secret, timestamp + "." + body))`, with `Metra-Timestamp` in Unix seconds. The secret is shown once, at creation. |
| FR-WHK-05 | Endpoint URLs must use `https` and carry no credentials. Delivery refuses non-public addresses at connect time and never follows redirects. `METRA_WEBHOOK_ALLOW_INSECURE=true` lifts this for local development only. See ADR-0010. |

### 7.10 Entitlements and limits (`LIM`) — Phase 4

| ID | Requirement |
|---|---|
| FR-LIM-01 | `GET /v1/customers/{id}/entitlements/{meter}` returns used, limit, and remaining for the current calendar month (UTC). An unknown customer or meter is `404`. |
| FR-LIM-02 | A plan version can define, per meter, a **soft limit** (alert) and a **hard limit** (the tenant decides to block). Limits are part of the version and never change. Only `count`, `sum` and `max` meters can have limits. Reaching a level sends `threshold.reached` once per customer, meter, month, and level. |
| FR-LIM-03 | The check must answer in under 50 ms at p99 (use rollups plus a recent-events delta). |

### 7.11 Dashboard (`UI`)

| ID | Requirement |
|---|---|
| FR-UI-01 | **Usage view:** live chart per customer and meter. |
| FR-UI-02 | **Plan editor:** create a plan version with price components and a **live price preview** (move a slider, see the cost). |
| FR-UI-03 | **Invoice view:** draft preview, finalize button, status, PDF link. |
| FR-UI-04 | **Explain view:** click a line, see the steps and the events (FR-EXP-01, FR-EXP-02). |
| FR-UI-05 | **Simulator view:** pick a candidate plan, see the revenue change per customer. |
| FR-UI-06 | **Health view:** ingest rate, dedup rate, late-event rate, reconciliation status. |
| FR-UI-07 | *(Added in v1.3.)* The browser never holds an API key. The dashboard's server seals the key into an encrypted `httpOnly` session cookie and forwards only an allowlist of API calls. Money is formatted from integer minor units; the browser never prices. See ADR-0012. |

---

## 8. Pricing semantics

All formulas use `usage` = the metered quantity for the period, after the free allowance.

### 8.1 Models

| Model | Rule |
|---|---|
| `flat` | A fixed fee per period. Not tied to usage. |
| `per_unit` | `amount = billable_units × unit_price`. |
| `graduated` | Each tier prices only the units **inside** that tier. |
| `volume` | The tier that holds the **total** usage sets the price for **all** units. |

**Tier boundaries:** Each tier has an `up_to` value (the last one has none). A tier covers billable units in the half-open range `(previous up_to, up_to]`. The first tier starts at 0. This works for decimal quantities and has no gaps. With `volume`, usage of exactly `up_to` falls in the lower tier. Usage of 0 uses tier 1 and costs 0.

**Lines:** Each price component produces **one** invoice line per period part, including `graduated` components. Tier amounts are added together **unrounded**, and the line is rounded once (MR-3). The per-tier breakdown appears in the explain steps (FR-EXP-01), not as separate lines.

### 8.2 Allowance

```
billable_units = max(0, usage - included_allowance)
```

The allowance is applied **before** tiers.

### 8.3 Worked example: graduated

Plan: first 1,000,000 tokens free. Then graduated.

| Tier | `up_to` | Range (billable units) | Price per unit |
|---|---|---|---|
| 1 | 5,000,000 | `(0, 5,000,000]` | $0.0020 |
| 2 | 20,000,000 | `(5,000,000, 20,000,000]` | $0.0015 |
| 3 | — | above 20,000,000 | $0.0010 |

Usage: **9,000,000 tokens**.

```
billable = 9,000,000 - 1,000,000 = 8,000,000
tier 1:  5,000,000 × 0.0020 = $10,000.00
tier 2:  3,000,000 × 0.0015 =  $4,500.00
tier 3:          0
line total                  = $14,500.00  → 1,450,000 minor units
```

### 8.4 Worked example: volume

Same tiers and usage, volume model:

```
billable = 8,000,000  → falls in tier 2
amount   = 8,000,000 × 0.0015 = $12,000.00
```

### 8.5 Minimum commit

```
if sum(usage lines) < minimum_commit:
    add line "Minimum commit top-up" = minimum_commit - sum(usage lines)
```

- Only **usage** lines count toward the commit. Flat fees, adjustments, and credits do not.
- The comparison uses the **rounded** usage line amounts, so the top-up is an exact integer.
- In a split period, each part compares its own usage lines against its own prorated commit (FR-PLN-08) and gets its own top-up line (kind `minimum`).

### 8.6 Proration of flat fees

```
flat_fee_part = flat_fee × (seconds_in_part / seconds_in_period)
```

Round once per line (MR-3).

---

## 9. Time, lateness, and correctness

### 9.1 Two clocks

| Clock | Field | Set by | Used for |
|---|---|---|---|
| Event time | `occurred_at` | Client | Which period an event belongs to |
| Ingest time | `ingested_at` | Database | Which events an invoice **includes** (cutoff) |
| Ingest transaction | `ingest_xid` | Database | Which events the rollups and a finalized invoice have certainly seen (ADR-0008, ADR-0009) |

### 9.2 Period lifecycle

```mermaid
flowchart LR
    A[Period open<br/>events arrive] --> B[Period end<br/>reached]
    B --> C[Grace window<br/>default 24h<br/>late events still count]
    C --> D[Watermark passed<br/>eligible to finalize]
    D --> E[Finalized<br/>immutable, cutoff stored]
    E --> F[Later: very late event<br/>→ adjustment on next invoice]
```

### 9.3 Late event handling

```mermaid
flowchart TD
    N[New event arrives] --> Q{Month of<br/>occurred_at<br/>ended?}
    Q -- No --> OK[Normal path:<br/>counts in the invoice<br/>for its own month]
    Q -- Yes --> AD[Mark the month in late_periods,<br/>in the same transaction]
    AD --> S{Month finalized,<br/>and the invoice<br/>saw the event?}
    S -- Not finalized yet --> OK
    S -- Saw it --> DONE[Already billed]
    S -- Did not see it --> NX[Next invoice gets an<br/>adjustment line:<br/>rated under the plan version<br/>of the ORIGINAL period]
```

**Rules:**

- **TL-1:** An adjustment is rated under the **plan version that applied in the original period**, not today's plan.
- **TL-2:** An adjustment line names the original period and links to its events (lineage).
- **TL-3:** Because tiers can be non-linear, compute the adjustment as: `rate(all usage incl. late) − rate(usage already billed)`. Do not rate the late events alone. The same rule handles `max` and `unique_count` meters, where the late events cannot be aggregated alone either.
- **TL-3a:** An adjustment line stores `prior_quantity` (the quantity already billed for that meter and period part, across the original line and earlier adjustments) and `quantity` (recomputed quantity − `prior_quantity`). Its lineage is the original window with the **new** invoice's `cutoff_at`. If the recomputed quantity equals `prior_quantity`, no adjustment line is created (for example, a late event that does not change a `max`).
- **TL-4:** Finalize uses `cutoff_at = now() − settle_delay` (default 5 seconds). The settle delay lets in-flight ingest transactions commit first, so fewer events need adjustments. It is not needed for correctness: TL-6 adjusts any event the invoice missed. Store `cutoff_at` in the invoice.
- **TL-5:** In the ingest transaction, every event whose month has ended (or whose month has a live invoice) marks `late_periods(tenant, customer, month)`, raising `last_seen` to the ingest time and `max_xid` to the ingest transaction ID. Whether the month is finalized yet does not matter, so ingest cannot race finalize.
- **TL-6:** Finalize stores `frontier_xid`, the oldest transaction still running when it computed the invoice. A marked month is **settled** when a finalized, non-voided invoice for that month or later has `last_seen <= cutoff_at` and `max_xid < frontier_xid`: it saw every marked event. Drafts and finalizes compute adjustments only for months that are not settled.

### 9.4 Exactly-once effect

We use three tools together:

1. At-least-once delivery from clients (they retry).
2. An idempotency key `(tenant_id, event_id)` with a unique index.
3. A transactional outbox for outgoing messages.

The combined result is that each event has **exactly one effect**.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant API as Ingest API
    participant DB as PostgreSQL

    C->>API: POST /v1/events [e1, e2, e3]
    API->>API: Validate each event
    API->>DB: BEGIN
    API->>DB: INSERT INTO event_keys ... ON CONFLICT (tenant_id, event_id) DO NOTHING RETURNING event_id
    DB-->>API: e1 new, e2 exists, e3 new
    API->>DB: INSERT INTO events (e1, e3)
    API->>DB: For existing keys: compare payload_hash in event_keys
    DB-->>API: e2 same hash → duplicate
    API->>DB: COMMIT
    API-->>C: [e1 accepted, e2 duplicate, e3 accepted]
    Note over C,API: If the response is lost, the client retries.<br/>The retry is safe because of the unique key.
```

---

## 10. Invariants (must always be true)

These are checked by tests and by a background **reconciliation job**.

| ID | Invariant |
|---|---|
| INV-1 | No two events share `(tenant_id, event_id)`. Every row in `events` has exactly one row in `event_keys`, and the reverse. |
| INV-2 | A finalized invoice never changes. Its `content_hash` always matches its content. |
| INV-3 | At finalize, the rollups are checked against **raw events**, per `count`, `sum` and `max` meter (FR-AGG-05), in one `REPEATABLE READ` snapshot. (a) If the invoice counted an event the meter's rollups have not seen (`ingested_at <= cutoff_at` and `ingest_xid > through_xid`), finalize fails with the retryable error `rollups_behind`. This is lag, not corruption, so there is no alert. (b) Otherwise, raw events with `ingest_xid <= through_xid` are aggregated per hour and compared with the rollups for the period. Comparing at the cursor instead of `cutoff_at` avoids false failures from events ingested between the two. Any mismatch makes finalize **fail** (`reconciliation_failed`) and raises an alert. The invoice itself always uses `cutoff_at`. |
| INV-4 | For each usage line, the meter's aggregation over its lineage events equals the line quantity. For an adjustment line, it equals `prior_quantity + quantity`. (FR-EXP-03) |
| INV-5 | Invoice total = sum of line amounts. |
| INV-6 | Rating is deterministic: the same input always gives the same output. |
| INV-7 | No tenant can read another tenant's data. |
| INV-8 | For each customer, meter, and period part: the original line quantity plus all adjustment quantities equals the meter's aggregation over all accepted events in that window, up to the latest invoice's `cutoff_at` (no loss, no double count). This holds for every aggregation type, because adjustment quantities are deltas (TL-3a). |

---

## 11. API overview

Base path: `/v1`. Auth: `Authorization: Bearer <api_key>`. Format: JSON. Errors use a standard shape: `{ "error": { "code": "...", "message": "...", "details": {} } }`. Invalid input is `400` with code `invalid_request` and `details.field` naming the field. Lists are paged with `limit` and an opaque `cursor`; a page returns `next_cursor`, `null` on the last page.

| Area | Method and path | Purpose |
|---|---|---|
| Events | `POST /events` | Ingest a batch. |
| Events | `GET /events?customer_id=&from=&to=` | List events (paged). |
| Customers | `POST /customers`, `GET /customers`, `GET /customers/{id}` | Manage and list customers. |
| Meters | `POST /meters`, `GET /meters` | Manage meters. |
| Plans | `POST /plans`, `GET /plans`, `GET /plans/{id}`, `POST /plans/{id}/versions`, `GET /plans/{id}/versions/{v}`, `POST /plans/{id}/versions/{v}/publish` | Manage and list plans. |
| Plans | `POST /price-preview` | Price draft components against sample usage, with the rating library. Stores nothing. |
| Subscriptions | `POST /subscriptions` | Assign a plan version to a customer. |
| Usage | `GET /customers/{id}/usage?meter=&from=&to=&granularity=` | Rollup-based usage. |
| Invoices | `POST /invoices/draft` | Create or refresh a draft. |
| Invoices | `POST /invoices/{id}/finalize` | Finalize (idempotent). |
| Invoices | `POST /invoices/{id}/void` | Void. |
| Invoices | `GET /invoices/{id}`, `/pdf`, `/json` | Read and export. |
| Explain | `GET /invoices/{id}/lines/{line_id}/explain` | Steps and events. |
| Simulator | `POST /simulations`, `GET /simulations`, `GET /simulations/{id}` | Queue (`202`), list, and read a simulation with its per-customer results (paged). |
| Entitlements | `GET /customers/{id}/entitlements/{meter}` | Used, limits, and remaining this month. |
| Webhooks | `POST /webhooks/endpoints`, `GET /webhooks/endpoints`, `POST /webhooks/endpoints/{id}/disable` | Manage webhook endpoints. The signing secret is returned once. |
| Health | `GET /stats/ingest?granularity=&from=&to=`, `GET /stats/pipeline` | Ingest outcomes over time; rollup lag per meter and recent reconciliation checks. |

**Example: ingest request**

```json
POST /v1/events
{
  "events": [
    {
      "event_id": "req_8f31c2",
      "customer_id": "cus_acme",
      "event_type": "llm.completion",
      "occurred_at": "2026-10-22T09:14:03Z",
      "properties": { "model": "large", "input_tokens": 812, "output_tokens": 390 }
    }
  ]
}
```

**Example: ingest response**

```json
{
  "results": [
    { "event_id": "req_8f31c2", "status": "accepted" }
  ]
}
```

---

## 12. Non-functional requirements

| ID | Area | Requirement |
|---|---|---|
| NFR-01 | Throughput | One node sustains **at least 5,000 events/s** ingest with dedup. (Measure and publish the real number.) |
| NFR-02 | Latency | Ingest p99 under 100 ms for a batch of 100 events at normal load. |
| NFR-03 | Draft invoice | A draft for one customer with 10 million events in the period builds in under 5 seconds. |
| NFR-04 | Durability | After the `200 OK` response, an accepted event is not lost, even if the process crashes. (Postgres commit before response.) |
| NFR-05 | Determinism | Replay test: finalized invoices re-rate to the **same hash**. |
| NFR-06 | Security | API key hashes only. TLS in production. No secrets in logs. |
| NFR-07 | Observability | Structured logs, Prometheus metrics, and traces (OpenTelemetry). |
| NFR-08 | Operability | One `docker compose up` starts everything locally. |
| NFR-09 | Migrations | Versioned SQL migrations. Forward only. |
| NFR-10 | Code quality | Lint and tests run in CI. Rating package has 90%+ coverage. |

**Key metrics to expose:** `events_ingested_total`, `events_duplicate_total`, `events_conflict_total`, `events_late_total`, `ingest_latency_seconds`, `rollup_lag_seconds`, `reconciliation_failures_total`.

---

## 13. Technology and repository

### 13.1 Stack

| Layer | Choice | Reason |
|---|---|---|
| Backend | Go | Strong concurrency, simple deploys, fits the team's skills. |
| Database | PostgreSQL 16 | Transactions, partitioning, JSONB, `SKIP LOCKED`. |
| DB access | `pgx` + `sqlc` | Type-safe SQL, no heavy ORM. |
| Migrations | `goose` or `golang-migrate` | Versioned SQL. |
| Decimal math | `shopspring/decimal` | Correct decimals. |
| PDF | `chromedp` (HTML to PDF) or a Go PDF library | Simple templates. |
| Frontend | Next.js + TypeScript + Tailwind | Fast to build, good charts. |
| Charts | Recharts or visx | Usage and diff charts. |
| Testing | `testing`, `testify`, `rapid` (property tests), `testcontainers-go` | Real Postgres in tests. |
| Local run | Docker Compose | One command. |

**Not in v1:** Kafka, Redis, ClickHouse, Kubernetes. Add them only if a benchmark in `docs/benchmarks.md` proves the need.

### 13.2 Repository layout

```
metra/
├─ cmd/
│  ├─ metra/                 # main binary (api + workers, flags select roles)
│  ├─ metrabench/            # load tests and benchmarks
│  └─ metrademo/             # the docs/demo.md script
├─ internal/
│  ├─ auth/                  # api keys, tenant context
│  ├─ ingest/                # event validation, dedup, append
│  ├─ meter/                 # meter definitions + aggregation SQL
│  ├─ plan/                  # plans, versions, subscriptions
│  ├─ rating/                # PURE library. No I/O. No database. No time.Now()
│  ├─ aggregate/             # rollup worker
│  ├─ invoice/               # draft, finalize, void, canonical JSON, hash
│  ├─ explain/               # line steps + lineage queries
│  ├─ simulate/              # replay under candidate plan
│  ├─ health/                # health view reads: ingest stats, lag, reconciliation
│  ├─ demo/                  # the demo script, shared by metrademo and its test
│  ├─ outbox/                # outbox writer + webhook worker
│  ├─ limit/                 # limits, entitlements, threshold alerts
│  ├─ httpapi/               # handlers, middleware, error shape
│  └─ platform/              # config, db, logging, metrics
├─ migrations/               # SQL migrations
├─ web/                      # Next.js dashboard and its API proxy
├─ testdata/
│  ├─ golden/                # golden invoices (JSON)
│  └─ scenarios/             # event + plan fixtures
├─ docs/
│  ├─ requirements.md        # this file
│  ├─ decisions/             # ADRs
│  ├─ demo.md
│  └─ benchmarks.md
├─ docker-compose.yml
├─ Makefile
└─ CLAUDE.md
```

**Rule:** `internal/rating` must not import anything from `ingest`, `invoice`, or the database packages. A CI check enforces this.

---

## 14. Build phases

Build in order. Each phase ends with **acceptance checks**. Do not skip them.

```mermaid
flowchart LR
    P0[Phase 0<br/>Foundation] --> P1[Phase 1<br/>Ingest + Meters]
    P1 --> P2[Phase 2<br/>Plans + Rating]
    P2 --> P3[Phase 3<br/>Invoices + Explain]
    P3 --> P4[Phase 4<br/>Late data, Rollups,<br/>Webhooks, Limits]
    P4 --> P5[Phase 5<br/>Simulator + Dashboard polish]
    P5 --> P6[Phase 6<br/>Benchmarks + Hardening]
```

### Phase 0 — Foundation

**Build:** repo layout (move this file to `docs/requirements.md` and add `CLAUDE.md`, see 15.4), Docker Compose with Postgres, config, logging, migration runner, health endpoint, CI, tenant and API key tables, auth middleware.

**Accept when:**
- `docker compose up` starts the service and Postgres.
- `GET /healthz` returns `200`.
- A request without a valid key returns `401`.
- A test proves two tenants cannot see each other's data (FR-AUTH-04).

### Phase 1 — Ingest and meters

**Build:** customers (with `external_id`), `event_keys` table, events table (partitioned, partitions created ahead plus a `DEFAULT` partition), `POST /v1/events`, per-event statuses, payload hash, meters CRUD, meter aggregation SQL (`count`, `sum`, `max`, `unique_count` with filters).

**Accept when:**
- Sending the same batch twice gives `accepted` then `duplicate`. Neither `event_keys` nor `events` has extra rows. (FR-ING-03)
- Two concurrent requests with the same `event_id` give exactly one `accepted`. (INV-1)
- The same `event_id` with a different `occurred_at` (a different month partition) gives `conflict`, not a second row. (FR-ING-10)
- Same `event_id` with a different payload gives `conflict`. (FR-ING-04)
- A batch with one bad event still accepts the good events. (FR-ING-05)
- A property-based test: random batches with random duplicates and retries always give a count equal to the number of unique events.
- A load test reports events/s. Save the result in `docs/benchmarks.md`.
- **Early NFR-03 check:** meter aggregation over 10 million events for one customer and one month is measured and saved in `docs/benchmarks.md`. If it takes over 5 seconds, write an ADR with the fix (for example, a covering index or a typed value column filled at ingest) **before** Phase 3.

### Phase 2 — Plans and rating engine

**Build:** plans, versions, price components, subscriptions, and the **pure rating library**: `flat`, `per_unit`, `graduated`, `volume`, allowance, minimum commit, proration, banker's rounding.

**Accept when:**
- The worked examples in sections 8.3 and 8.4 pass as unit tests.
- Property tests: graduated total never decreases when usage increases; usage 0 gives 0 (or only flat and minimum lines); splitting a period at any point and summing prorated flat fees equals the full fee (within 1 minor unit).
- The package has no forbidden imports.
- Coverage of `internal/rating` is at least 90%.

### Phase 3 — Invoices and explainability

**Build:** draft creation (usage from raw events → rating → lines), finalize with `cutoff_at`, canonical JSON and `content_hash`, void, PDF export, `explain` endpoint with lineage, mid-period plan change.

**Accept when:**
- A finalized invoice has a stable hash. Re-running the draft for the same cutoff gives the identical hash. (INV-6)
- Finalize twice returns the same invoice. (FR-INV-06)
- A direct SQL `UPDATE` on a finalized invoice or its lines is blocked by a database trigger. (INV-2)
- Void leaves the invoice row and its hash unchanged, and a replacement invoice for the same period can then be finalized. (FR-INV-05, FR-INV-11)
- For every usage line, the meter's aggregation over the events from `explain` equals the line quantity, tested with `sum`, `max`, and `unique_count` meters. (INV-4)
- Changing the order of rows returned by queries does not change the hash. (CJ-4)
- Golden-file tests cover at least 10 scenarios (tiers, allowance, minimum commit, mid-period plan change).

### Phase 4 — Late data, rollups, webhooks, limits

**Build:** aggregator worker with hourly rollups, reconciliation check at finalize (INV-3), late-event detection and adjustment lines (section 9.3), outbox and signed webhooks, entitlement endpoint.

**Accept when:**
- A test sends an event for a finalized period. The next invoice has a correct adjustment line using the original plan version. (TL-1, TL-3)
- A late event that raises a `max` meter gives an adjustment with the right `prior_quantity`. One that does not raise it gives no line. INV-8 holds after both. (TL-3a)
- Killing the aggregator mid-run and restarting gives correct rollups with no double count. (FR-AGG-02)
- Finalize with a stopped aggregator fails with `rollups_behind` and no alert. (INV-3a)
- A deliberately corrupted rollup makes finalize fail with an alert. (INV-3b)
- A webhook receiver that returns `500` twice then `200` gets the message delivered, and deduplication by message ID works.
- *(Added in v1.2.)* An event ingested after an invoice's cutoff, or by a transaction that commits after the invoice was computed, is adjusted on the next invoice, once. (TL-5, TL-6, INV-8)

### Phase 5 — Simulator and dashboard

**Build:** simulator endpoint and UI, plan editor with live price preview, usage charts, invoice and explain views, health view.

**Accept when:**
- The simulator changes no rows in invoice tables (check with a test).
- Simulating the **current** plan version reproduces the current totals exactly.
- The demo script in `docs/demo.md` runs end to end: seed data → draft → explain a line → simulate a new plan → finalize.

### Phase 6 — Benchmarks and hardening

**Build:** load tests, query tuning, partition maintenance job, rate limiting on the ingest API, chaos tests (kill DB connection mid-batch), documentation, architecture decision records.

**Accept when:**
- NFR-01 to NFR-03 are measured and published in `docs/benchmarks.md`, on representative hardware.
- If NFR-03 still misses 5 s for any aggregation, the ADR-0005 fallback (option C: drafts read rollups, finalize recomputes from raw) is designed in a new ADR, which includes the FR-AGG-04 change.
- A chaos test shows no lost and no duplicated events after random failures.
- README has a 2-minute quick start and an architecture diagram.

---

## 15. Rules for Claude Code

### 15.1 Working method

1. Work on **one phase** at a time. Name the phase at the start of each session.
2. Before you write code for a phase, write a short plan: files to create, tables to add, tests to write. Wait for approval if the plan changes the design.
3. Write the **tests first** for the rating library and for idempotency.
4. Make small commits. Put the requirement IDs in the commit message, for example `feat(ingest): dedup by tenant+event_id (FR-ING-03)`.
5. After each phase, run all acceptance checks and show the results.

### 15.2 Hard rules

- Never use `float32` or `float64` for money or prices.
- Never call `time.Now()` inside `internal/rating`. Pass time in as data.
- Never update or delete rows in `events` or finalized invoice tables.
- Every SQL query on tenant data must include `tenant_id`.
- Do not add Kafka, Redis, ClickHouse, Kubernetes, or a message bus without a benchmark and an ADR in `docs/decisions/`.
- Do not add a second rating implementation. The simulator and invoices use the same package.
- If a requirement is unclear, ask. Do not guess.

### 15.3 Definition of done (for any task)

- Code compiles. Lint passes. Tests pass.
- New behavior has tests.
- The related requirement IDs are cited.
- No TODO is left without an issue note in `docs/decisions/` or a code comment with an owner.

### 15.4 Suggested first prompt for Claude Code

> Read `docs/requirements.md` fully. Then start **Phase 0**. First, write your plan (files, tables, tests). Do not write code until I approve the plan. Follow section 15 strictly.

Also create a short `CLAUDE.md` in the repo root that says: "The source of truth is `docs/requirements.md`. Follow section 15. Work one phase at a time."

---

## 16. Risks and open questions

| # | Item | Note |
|---|---|---|
| R-1 | Cutoff and in-flight transactions | **Resolved in Phase 4.** The aggregator and the late-event marks use transaction IDs, which no commit order can skip (ADR-0008, ADR-0009). The settle delay (TL-4) now only keeps adjustments rare. Remaining risk: one long-open transaction stops the rollups, so finalize answers `rollups_behind` until it ends; the worker warns about it. |
| R-2 | Hot partitions and large tables | Monthly partitions help. Review the index plan in Phase 6. `event_keys` is unpartitioned and grows without limit. Review its size and an archival plan in Phase 6. |
| R-3 | Rollup contention on hot customers | **Measured in Phase 4:** with all load on one customer (21,500 events/s), the aggregator caught up within 0.5 s. A meter has one cursor and one batch at a time, so rollup rows have a single writer. Still open: concurrent ingests of one customer's previous-month events serialize on its late mark (ADR-0009). |
| R-4 | Proration rules differ by business | Keep proration in one function with tests. Make it configurable later. The v1 defaults are in FR-PLN-08 (allowance and commit prorated, tier thresholds not). Confirm them before Phase 2. |
| R-5 | Tax and legal invoice formats | Out of scope. Provide hooks only. |
| R-6 | Draft speed from raw events (NFR-03) | Invoices may not read rollups, so 10M jsonb rows must be scanned in under 5 seconds. Measured in Phase 1: `count` and `unique_count` meet it, `sum` and `max` do not yet. Decided in ADR-0005: tune parallel workers now (option A), re-measure in Phase 6, and fall back to option C if needed. |
| R-7 | Entitlement latency under ingest load (FR-LIM-03) | Measured in Phase 4 on the laptop: p99 14–24 ms idle, 67 ms during 5,400 events/s of ingest. The queries take about 2 ms; the tail is round trips under CPU contention. Re-measure in Phase 6 on separate hardware, and fold the transaction's statements if needed (docs/benchmarks.md). |
| Q-1 | Billing period: calendar month only, or anniversary billing? | v1 uses calendar month (UTC). Anniversary billing is a later feature. |
| Q-2 | Currency: one per tenant | Confirm. Multi-currency is a later feature. |

---

## 17. Optional extension: AI-cost wedge

After Phase 6, add features for AI companies:

- A built-in meter template for **LLM tokens** (input and output priced separately, per model).
- A **margin view**: revenue per customer minus provider cost per customer.
- A connector that accepts usage from an **inference gateway** (the earlier project idea), which gives a full chain: LLM traffic → metering → rating → invoice.

This extension is optional. It must not delay the core engine.

---

## 18. Change log

### v1.1 — spec gaps resolved

| # | Gap in v1.0 | Resolution | Where |
|---|---|---|---|
| 1 | A unique `(tenant_id, event_id)` is impossible on a table partitioned by `occurred_at`. | Unpartitioned `event_keys` table holds the dedup key. It is written in the same transaction as `events`. Partitions are created ahead, with a `DEFAULT` partition. | FR-ING-03, 04, 10, 11, 9.4, INV-1 |
| 2 | "Sum of events = line quantity" is false for `max` and `unique_count` meters. | Re-run the meter's own aggregation. Adjustments store `prior_quantity` and a delta. Split periods aggregate per part. | FR-PLN-08, FR-EXP-03, TL-3a, INV-4, INV-8 |
| 3 | Moving to `void` is an update, but finalized invoices block updates. | Void is a row in `invoice_voids`. Status is derived. At most one live invoice per customer and period. | FR-INV-05, 11, ER diagram |
| 4 | The rollup check could fail falsely (lag, events after cutoff). Marking events with `rolled_up_at` broke append-only. | Per-tenant aggregator cursor. Lag gives the retryable error `rollups_behind`. The comparison uses `rolled_up_through` in one snapshot. `unique_count` is excluded. | FR-AGG-02, 05, INV-3 |
| 5 | Tier ranges had an off-by-one. | `up_to` with half-open ranges `(prev, up_to]`. | 8.1, 8.3 |
| 6 | Unclear whether a graduated component is one line or one line per tier. | One line per component per part, rounded once. Tiers appear in explain. | 8.1 |
| 7 | Unclear whether flat fees count toward the minimum commit. | Only usage lines count. Rounded amounts. Per part in split periods. | 8.5 |
| 8 | "Byte-identical invoice" was undefined, since IDs and timestamps vary. | Canonical JSON rules: fields included and excluded, encoding, line order. | 7.6.1 |
| 9 | Events used `customer_id: "cus_acme"`, but the schema had a UUID. | Events carry the tenant's `external_id`. Unknown customers are accepted. | FR-ING-02, ER diagram |
| 10 | NFR-03 risk found only in Phase 6. | Measured in Phase 1, with an ADR before Phase 3 if it is too slow. | Phase 1, R-6 |

### v1.2 — Phase 4 decisions

| # | Issue | Resolution | Where |
|---|---|---|---|
| 1 | A time-based aggregator cursor could skip an ingest transaction that committed late (R-1). | Events record `ingest_xid`. One cursor per meter, by transaction ID, below the oldest running transaction. | FR-AGG-02, INV-3, ADR-0008 |
| 2 | Marking only months that were already finalized missed events ingested between an invoice's cutoff and its finalize commit. | Ingest marks every ended month. A month is settled only when a finalized invoice saw all its marks, by time and transaction ID. | FR-INV-10, 9.3 (TL-4..6), ADR-0009 |
| 3 | Voiding an invoice that a later invoice adjusts, then replacing it, would bill late events twice. | Void answers `409 has_adjustments` until the adjusting invoice is voided. | FR-INV-05, ADR-0009 |
| 4 | Where limits live, and for which meters, was open. | Limits are part of a plan version, per `count`, `sum` or `max` meter, per calendar month, never enforced. | FR-LIM-01, 02, ADR-0010 |
| 5 | Tenant-supplied webhook URLs could reach private networks. | `https` only, connect-time address check, no redirects. | FR-WHK-05, ADR-0010 |

### v1.3 — Phase 5 decisions

| # | Issue | Resolution | Where |
|---|---|---|---|
| 1 | Re-rating every customer could outlast an HTTP request. | Simulations are queued and run by the worker, with a lease, a fixed cutoff and results stored at once. | FR-SIM-05, ADR-0011 |
| 2 | "Current total" was undefined for months already finalized. | The finalized invoice's total, compared at that invoice's cutoff. | FR-SIM-06, ADR-0011 |
| 3 | A live price preview in the browser would be a second rating implementation. | `POST /v1/price-preview` prices with the rating library on the server. | FR-UI-02, section 11, ADR-0011 |
| 4 | The dashboard needs a key to call the API, and keys in browser JavaScript can be stolen. | The dashboard's server seals the key into an encrypted `httpOnly` cookie and proxies an allowlist of calls. | FR-UI-07, ADR-0012 |
| 5 | Counting ingest outcomes in the ingest transaction would make concurrent ingests wait on shared rows. | Counted in memory per process, flushed every 5 s with additive upserts. Reconciliation outcomes are recorded at finalize. | FR-UI-06, ADR-0012 |
| 6 | The dashboard needed list endpoints and health reads. | `GET /customers`, `GET /plans`, `GET /simulations`, `GET /stats/*`. Validation errors are `400 invalid_request`. | Section 11 |
