import { describe, expect, it } from "vitest";
import { openSession, sealSession, SESSION_TTL_SECONDS } from "./session";

const secret = "a-test-secret-that-is-long-enough-0123456789";
const now = new Date("2026-11-16T10:00:00Z");

describe("session sealing", () => {
  it("round trips the API key", () => {
    const sealed = sealSession("mk_test_123", secret, now);
    expect(sealed).not.toContain("mk_test_123");
    expect(openSession(sealed, secret, now)).toBe("mk_test_123");
  });

  it("uses a fresh nonce each time", () => {
    expect(sealSession("k", secret, now)).not.toBe(sealSession("k", secret, now));
  });

  it("rejects a cookie sealed with another secret", () => {
    const sealed = sealSession("k", secret, now);
    expect(openSession(sealed, "another-secret-that-is-long-enough-01234567", now)).toBeNull();
  });

  it("rejects a tampered cookie", () => {
    const sealed = sealSession("k", secret, now);
    const bytes = Buffer.from(sealed, "base64url");
    bytes[bytes.length - 20] ^= 1;
    expect(openSession(bytes.toString("base64url"), secret, now)).toBeNull();
    expect(openSession(sealed.slice(0, -2), secret, now)).toBeNull();
    expect(openSession("", secret, now)).toBeNull();
    expect(openSession("not base64 !!", secret, now)).toBeNull();
  });

  it("expires", () => {
    const sealed = sealSession("k", secret, now);
    const almost = new Date(now.getTime() + (SESSION_TTL_SECONDS - 1) * 1000);
    const after = new Date(now.getTime() + SESSION_TTL_SECONDS * 1000);
    expect(openSession(sealed, secret, almost)).toBe("k");
    expect(openSession(sealed, secret, after)).toBeNull();
  });

  it("refuses a short secret", () => {
    expect(() => sealSession("k", "short", now)).toThrow(/METRA_UI_SECRET/);
    expect(() => openSession("x", "short", now)).toThrow(/METRA_UI_SECRET/);
  });
});
