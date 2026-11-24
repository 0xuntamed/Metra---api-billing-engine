# ADR-0011: The pricing simulator

**Status:** accepted (Phase 5)
**Requirements:** FR-SIM-01..04, FR-UI-05, TL-4

## Context

A tenant wants to know what last month would have cost under a new plan version before publishing it (FR-SIM-01). The simulator must use the real events, must not change any invoice (FR-SIM-02), and must price exactly as invoices do (FR-SIM-04). A second rating path would sooner or later disagree with invoices, and a simulator people cannot trust is worse than none. A simulation can cover every customer with a subscription, so it can take longer than an HTTP request should.

## Decision

### One pricing path

`invoice.Service.Price` prices a customer's period at a cutoff, once for each *alternative* it is given, from **one read of the raw events**. Invoices and the simulator both price through the same internal `rate` function:
- A `nil` alternative prices each subscription part with its own subscribed version. This is what a draft invoice computes.
- A candidate version prices **every** part with that version, and keeps each part's bounds. So a mid-month plan change still prorates the flat fee the same way, and only the prices change.

Adjustments for earlier periods (ADR-0009) are left out: they bill old usage under old versions, and a candidate plan has nothing to say about them. `Price` only reads.

### Asynchronous runs

`POST /v1/simulations` takes `{period, plan, version, customer_ids?}`, checks it, and stores a `queued` row. It returns `202`.
- The period must not be in the future.
- The candidate may be a draft or a published version.
- `customer_ids` is at most 1,000 IDs. Leaving it out means every customer with a subscription in the period.

The worker runs simulations next to the aggregator and the webhook dispatcher:
- **Claim:** the oldest due row (`FOR UPDATE SKIP LOCKED`), with a 10-minute lease that is renewed while it works through a long customer list.
- **Cutoff:** fixed at the first claim, as `now() - settle delay` (TL-4), and kept on retries. A retry computes the same results.
- **Results:** priced one customer at a time, then written with the totals **in one transaction**, only if the runner still holds the lease (its attempt count fences out a runner whose lease ran out). A reader sees no results or all of them.
- **Failure:** an error returns the row to the queue, up to 3 attempts, then it fails with `internal_error`. A total that overflows `int64` fails at once with `amount_overflow`.

The dashboard polls `GET /v1/simulations/{id}` until the status is `succeeded` or `failed`.

### What "current" means

For each customer, the result compares the candidate with what they pay now:
- **Finalized period:** the current total is the **finalized invoice's total**. The candidate prices at that invoice's `cutoff_at`, so both sides count the same events. The result links the invoice (`basis: "finalized"`).
- **Otherwise:** both sides are priced at the simulation's cutoff (`basis: "draft"`). The current side is what a draft created at that cutoff would total.

So simulating the version a customer already has gives a difference of exactly zero (Phase 5 acceptance).

### Writes nothing to invoice tables

The simulator writes only `simulations` and `simulation_results`. `simulation_results.invoice_id` has **no foreign key on purpose**: checking one would take a lock on the invoice row, and the simulator must not touch invoice tables (FR-SIM-02). A test runs a simulation and compares the invoice tables before and after.

### The price preview

The plan editor shows a live price as the tenant edits a version (FR-UI-02). The browser does not compute it: it calls `POST /v1/price-preview` with the draft components and sample usage. The server prices them with the same rating library. The preview stores nothing.

## Consequences

- There is one rating implementation. A fix to pricing reaches invoices, simulations and the preview together.
- A simulation's numbers are fixed once it succeeds. Running it again later, with more late events, is a new simulation.
- A simulation of every customer runs one customer at a time inside one worker. That is fine for the current scale. If simulations of tens of thousands of customers get slow, they can be split across workers by customer range. That needs a benchmark first.
- Results are kept until the tenant's data is deleted. There is no cleanup job yet.
