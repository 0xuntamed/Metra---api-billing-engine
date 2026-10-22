# ADR-0001: Hash API keys with SHA-256

**Status:** accepted (Phase 0)
**Requirements:** FR-AUTH-01, FR-AUTH-03, NFR-06

## Context

FR-AUTH-01 says only a hash of each API key is stored. Every API request has to authenticate, so the check must be cheap. Password hashes (bcrypt, argon2) are slow on purpose, because passwords have little entropy and must resist offline guessing.

## Decision

- A key is `mtr_` followed by 32 bytes from `crypto/rand`, base64url-encoded (47 characters, 256 bits of entropy).
- The database stores `SHA-256(key)` in `api_keys.key_hash` with a unique index, and looks keys up by that hash.
- The first 8 characters (`mtr_` plus 4) are stored as `key_prefix` so people can tell keys apart.
- The plain key is returned once, at creation. It is never stored or logged.
- There is no cache in front of the lookup, so revocation takes effect on the next request (FR-AUTH-03).

## Consequences

- Brute force against a leaked hash is not feasible with 256 bits of entropy, so a slow hash adds cost without adding safety.
- The unique hash index makes authentication one indexed read.
- If authentication load ever needs a cache, revocation must invalidate it, or FR-AUTH-03 breaks. That would need a new ADR.
