// The dashboard has no accounts (D5): a user pastes a tenant API key, and it
// lives only in a cookie sealed with AES-256-GCM under METRA_UI_SECRET. The
// browser holds the sealed bytes but cannot read the key, and page scripts
// cannot read the cookie at all (HttpOnly).

import { createCipheriv, createDecipheriv, hkdfSync, randomBytes } from "node:crypto";

export const SESSION_COOKIE = "metra_session";
export const SESSION_TTL_SECONDS = 8 * 60 * 60;

const MIN_SECRET_LENGTH = 32;
const NONCE_BYTES = 12;
const TAG_BYTES = 16;
const VERSION = 1;

type Payload = { v: number; key: string; exp: number };

function keyFrom(secret: string): Buffer {
  if (secret.length < MIN_SECRET_LENGTH) {
    throw new Error(`METRA_UI_SECRET must be at least ${MIN_SECRET_LENGTH} characters`);
  }
  return Buffer.from(hkdfSync("sha256", secret, "", "metra-ui-session-v1", 32));
}

// sealSession returns the cookie value for an API key, good for
// SESSION_TTL_SECONDS from now.
export function sealSession(apiKey: string, secret: string, now: Date): string {
  const payload: Payload = { v: VERSION, key: apiKey, exp: Math.floor(now.getTime() / 1000) + SESSION_TTL_SECONDS };
  const nonce = randomBytes(NONCE_BYTES);
  const cipher = createCipheriv("aes-256-gcm", keyFrom(secret), nonce);
  const sealed = Buffer.concat([cipher.update(JSON.stringify(payload), "utf8"), cipher.final()]);
  return Buffer.concat([nonce, sealed, cipher.getAuthTag()]).toString("base64url");
}

// openSession returns the API key in a cookie value, or null if the value
// was not sealed under this secret, was changed, or has expired.
export function openSession(value: string, secret: string, now: Date): string | null {
  const key = keyFrom(secret);
  const raw = Buffer.from(value, "base64url");
  if (raw.length <= NONCE_BYTES + TAG_BYTES || raw.toString("base64url") !== value) {
    return null;
  }
  try {
    const decipher = createDecipheriv("aes-256-gcm", key, raw.subarray(0, NONCE_BYTES));
    decipher.setAuthTag(raw.subarray(raw.length - TAG_BYTES));
    const plain = Buffer.concat([decipher.update(raw.subarray(NONCE_BYTES, raw.length - TAG_BYTES)), decipher.final()]);
    const p = JSON.parse(plain.toString("utf8")) as Payload;
    if (p.v !== VERSION || typeof p.key !== "string" || now.getTime() / 1000 >= p.exp) {
      return null;
    }
    return p.key;
  } catch {
    return null;
  }
}

// cookieValue returns the named cookie from a Cookie header.
export function cookieValue(header: string | null, name: string): string | null {
  for (const part of (header ?? "").split(";")) {
    const [k, ...v] = part.trim().split("=");
    if (k === name) {
      return v.join("=");
    }
  }
  return null;
}

// sessionCookie is the Set-Cookie header for a sealed session, or, with
// value null, the one that clears it.
export function sessionCookie(value: string | null, secure: boolean): string {
  const attrs = ["Path=/", "HttpOnly", "SameSite=Strict"];
  if (secure) {
    attrs.push("Secure");
  }
  return value === null
    ? [`${SESSION_COOKIE}=`, "Max-Age=0", ...attrs].join("; ")
    : [`${SESSION_COOKIE}=${value}`, `Max-Age=${SESSION_TTL_SECONDS}`, ...attrs].join("; ");
}

// uiSecret reads METRA_UI_SECRET.
export function uiSecret(): string {
  const secret = process.env.METRA_UI_SECRET ?? "";
  if (secret.length < MIN_SECRET_LENGTH) {
    throw new Error(`METRA_UI_SECRET must be at least ${MIN_SECRET_LENGTH} characters`);
  }
  return secret;
}
