# ADR-0003: Canonical payload hash for event dedup

**Status:** accepted (Phase 1)
**Requirements:** FR-ING-03, FR-ING-04, CJ-3

## Context

An event's `(tenant_id, event_id)` is its idempotency key. When the same key arrives again, FR-ING-04 needs to know if the payload is the same (`duplicate`) or different (`conflict`). Clients retry through different code paths, libraries, and serializers, so the same event can arrive as different bytes: other key order or whitespace, `1.0` instead of `1`, `1e3` instead of `1000`, or the same instant in another time zone. Comparing raw bytes would turn honest retries into conflicts.

## Decision

`payload_hash` is SHA-256 of the canonical JSON (package `internal/canonjson`) of:

```json
{"customer_id": "...", "event_type": "...", "occurred_at": "...", "properties": {...}}
```

The `event_id` is the key, so it is not part of the hash. Canonical form:

- Object keys sorted by UTF-8 bytes. No insignificant whitespace. With duplicate keys the last wins, as in Postgres `jsonb`.
- Numbers are exact decimals in shortest fixed-point form: `1.0` → `1`, `1e3` → `1000`, `-0` → `0`. No floats anywhere. Exponents beyond ±1000 are rejected, so every accepted number fits Postgres `numeric`.
- `occurred_at` is RFC 3339 in UTC with exactly 6 fraction digits. Finer precision is dropped, because Postgres stores microseconds.
- Strings containing U+0000 are rejected, because Postgres `text` and `jsonb` cannot store them. Without this check, one such event would fail the whole batch's transaction.

Events are stored with these canonical properties, so the stored event and its hash always agree.

## Consequences

- Retries that only reformat an event count as `duplicate`.
- `1` and `1.0` are the same value, both in the hash and in meter filters (Postgres compares `jsonb` numbers by value). The string `"1"` is different from the number `1`.
- Two events that differ only below a microsecond are the same event.
- Phase 3 reuses `canonjson` for the invoice `content_hash` (section 7.6.1).
