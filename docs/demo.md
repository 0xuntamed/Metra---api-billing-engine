# Demo: from usage to a finalized invoice

This runs the whole billing loop on a fresh local stack in about a minute:

1. **Seed:** meters, a plan with two versions, three customers, and a month of usage.
2. **Draft:** each customer's invoice for that month.
3. **Explain:** how one line was priced, re-checked against the raw events.
4. **Simulate:** what the same month would have cost under the draft plan version.
5. **Finalize:** freeze one invoice, pinned to the draft you reviewed.

`cmd/metrademo` runs these steps against the API and prints what each one returned. Every step has a matching view in the dashboard. `internal/httpapi/demo_test.go` runs the same script in CI.

Requires Docker and Go 1.26.

## 1. Start the stack

```bash
docker compose up --build -d
```

This starts Postgres, runs the migrations, and starts the API on http://localhost:8080, a worker, and the dashboard on http://localhost:3000.

## 2. Create a tenant

The demo needs a tenant of its own: it refuses to run where its plan already exists.

```bash
docker compose run --rm metra tenant create -name "Demo" -currency USD
```

Keep the printed `api_key`; it is shown only once. The commands below read it from `METRA_KEY`:

```bash
export METRA_KEY=mtr_...        # PowerShell: $env:METRA_KEY = "mtr_..."
```

## 3. Run the demo

```bash
go run ./cmd/metrademo
```

The demo bills **last month**, so its numbers depend on the month's length. Run it from the 2nd of a month onwards: an invoice can be finalized only 24 hours after its period ends (FR-INV-09).

Output from a run on 24 November 2026, which billed October. IDs and hashes differ on every run; the amounts do not:

```text
1/5 Seed meters, a plan, customers and a month of usage
    meters tokens (sum) and calls (count)
    plan pro: v1 published (flat $49, graduated tokens, $100 commit); v2 a draft candidate
    3 customers subscribed from 1 Oct 2026; 3,014 events for 2026-10
    waiting 6s for the events to settle

2/5 Draft each customer's invoice
    cus_acme     1,385.40 USD  draft, 3 lines, hash df2c430938d3
    cus_globex     491.17 USD  draft, 3 lines, hash 105f25a1785a
    cus_initech    149.00 USD  draft, 4 lines, hash f4865fa92385

3/5 Explain a line
    cus_acme's "Tokens" line, 1,334.16 USD:
      1. usage     metered quantity                                        12441607
      2. included  free allowance for this part                            100000
      3. billable  max(0, usage - included)                                12341607
      4. tier 1    1000000 units x 0.0002                                  200
      5. tier 2    11341607 units x 0.0001                                 1134.1607
      6. amount    exact amount in USD                                     1334.1607
      7. rounded   minor units, rounded half to even once per line (MR-3)  133416
    check: billed 12,441,607, recomputed from the raw events with sum: 12,441,607, matches

4/5 Simulate a new plan version
    queued simulation 01a20ded-2cee-7268-855b-3d685f6dd9c3 of pro v2 for 2026-10; the worker runs it
    customer          current       pro v2       change
    cus_acme     1,385.40 USD 1,068.01 USD  -317.39 USD
    cus_globex     491.17 USD   352.63 USD  -138.54 USD
    cus_initech    149.00 USD   131.35 USD   -17.65 USD
    total        2,025.57 USD 1,551.99 USD  -473.58 USD
    nothing was billed: simulations write no invoice rows
    dashboard: http://localhost:3010/simulations/01a20ded-2cee-7268-855b-3d685f6dd9c3

5/5 Finalize an invoice
    finalizing cus_acme's draft, pinned to hash df2c430938d3
    finalized: 1,385.40 USD, hash df2c430938d3
    PDF: http://localhost:8090/v1/invoices/01a20ded-2c9a-7417-b90f-e26f56a5cd81/pdf
    dashboard: http://localhost:3010/invoices/01a20ded-2c9a-7417-b90f-e26f56a5cd81
    explained line, finalized: http://localhost:3010/invoices/01a20ded-2c9a-7417-b90f-e26f56a5cd81/lines/01a20ded-3110-7975-afa6-6511cb44c693

Done.
```

What happened, step by step:

- **Seed.** Two meters: `tokens` sums the `tokens` property of `llm.completion` events, and `calls` counts them. Plan `pro` v1 is published: a $49 monthly fee, the first 100,000 tokens included, then graduated tiers, $0.002 a call, and a $100 minimum commit. v2 is a draft: a $79 fee, volume tiers and cheaper calls. Three customers, one large, one medium and one small, are subscribed to v1 from the 1st and send the month's events. The events are generated from a fixed seed, so every run sends the same usage.
- **Draft.** `POST /v1/invoices/draft` prices each customer's month under v1. Each draft gets a `content_hash`, the SHA-256 of its canonical JSON.
- **Explain.** `GET /v1/invoices/{id}/lines/{line}/explain` lists the steps behind the tokens line: the quantity, the included units, each tier, and rounding. It recomputes the quantity from the raw events, not the rollups, and reports whether the two agree.
- **Simulate.** `POST /v1/simulations` queues a run of v2 against the same month; the worker runs it through the same rating code that prices invoices. The current column matches the drafts exactly. A simulation writes no invoice rows.
- **Finalize.** `POST /v1/invoices/{id}/finalize` with `expected_content_hash` freezes Acme's invoice only if it still matches the draft you reviewed. If a late event had changed the draft, the call fails with `hash_mismatch` and nothing is frozen. Finalizing also checks the rollups against the raw events and records the result.

## 4. See it in the dashboard

Open http://localhost:3000 and paste the same API key. The dashboard keeps it in an encrypted, httpOnly session cookie and never shows it again.

| Demo step | Dashboard view |
|---|---|
| Seed | **Usage**: usage per meter over time. **Plans**: both versions of `pro`; open v2 to edit a copy with a live price preview. |
| Draft | **Invoices**: the three drafts, and each one's lines. |
| Explain | Click the tokens line on Acme's invoice: the steps, the check, and the events. |
| Simulate | **Simulations**: the run, with each customer's change. |
| Finalize | Acme's invoice, now finalized, with its PDF. **Health**: the reconciliation check from finalizing. The late-event rate is 100 %: every demo event belongs to last month, which had ended when it arrived. |

The demo prints dashboard links to the simulation, the finalized invoice, and its explained line. Pass `-dashboard ""` to leave them out.

## Options

| Flag | Default | Meaning |
|---|---|---|
| `-url` | `http://localhost:8080` | The API. |
| `-key` | `$METRA_KEY` | The new tenant's API key. |
| `-settle` | `6s` | How long to wait after sending events before drafting. A draft counts events ingested up to 5 seconds ago (the settle delay), so this must be longer. |
| `-timeout` | `2m` | The longest the demo waits for the worker: for the simulation, and for rollups to catch up before finalizing. |
| `-dashboard` | `http://localhost:3000` | Base URL for the dashboard links. |

To run it again, create another tenant. To start from nothing, `docker compose down -v` removes the database.
