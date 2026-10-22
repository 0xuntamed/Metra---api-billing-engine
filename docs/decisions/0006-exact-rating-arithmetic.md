# ADR-0006: Exact rating arithmetic and currency precision

**Status:** accepted (Phase 2)
**Requirements:** MR-1, MR-2, MR-3, MR-4, FR-PLN-07, FR-PLN-08, INV-6

## Context

Rating multiplies prices with up to 12 decimal places by quantities, and prorates fees, allowances, and commits by seconds, for example 1,234,567 / 2,678,400 of a month. That ratio usually has no finite decimal form. A decimal library would need a chosen precision for every division, and two implementations with different precisions could produce different invoices. MR-3 requires one rounding per line, after the whole calculation.

The spec also does not say how many minor units a currency has. USD has 2 (cents), JPY 0, BHD 3.

## Decision

- **Inside `internal/rating`, all arithmetic uses `math/big.Rat`.** Rationals are exact under +, −, × and ÷, so proration, prorated allowances, and tier sums carry no rounding error at all. MR-2 allows `math/big`.
- **One rounding per line**, at the very end, half to even (`money.Currency.ToMinor`). The minimum-commit top-up rounds the prorated commit once and subtracts the rounded usage lines, so it is an exact integer (section 8.5).
- **Inputs and outputs stay decimal:** prices, amounts, and quantities come in as `shopspring/decimal` (stored as decimal strings), and amounts go out as `int64` minor units. Overflow of `int64` is an error, never a wrap-around.
- **Explain steps show exact values:** a decimal when it terminates, otherwise a fraction such as `1000000/3`. They are never approximated.
- **Currency precision comes from an ISO 4217 table** in `internal/money` (pure package). Tenant creation accepts only codes in that table. Funds and metals without a minor unit (XAU, XDR, ...) are excluded.
- **Plan limits** keep the rationals small and the results in range: at most 50 components, 100 tiers, 12 decimal places, and values below 10^15.

## Consequences

- The same input gives the same output on any machine, with no precision setting to keep in sync (INV-6). The simulator reuses the same package (FR-SIM-04).
- `big.Rat` is slower than fixed-point math. Rating does a few hundred operations per invoice, so this does not matter. Aggregation over millions of events happens in Postgres, not here.
- Changing a currency's exponent (rare, decided by ISO) would change how future invoices round. Finalized invoices are unaffected because they store minor units.
