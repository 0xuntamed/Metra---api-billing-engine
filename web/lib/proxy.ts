// The dashboard's browser code talks only to /api/metra/..., and this
// forwards each call to the Metra API with the session's key (D5). The
// browser never sees the key, so the proxy decides what a session can reach:
// only the routes the dashboard uses. Key management, webhook endpoints
// (their secrets), event ingest, and void are not on the list, so a script
// injected into a page cannot mint a key, read a secret, or destroy data.

import { cookieValue, openSession, SESSION_COOKIE, sessionCookie } from "./session";

export type ProxyConfig = {
  // apiURL is the Metra API's base URL, such as http://metra:8080.
  apiURL: string;
  secret: string;
  // publicOrigin is the dashboard's origin as the browser sees it, when a
  // TLS proxy sits in front; otherwise it is taken from the request.
  publicOrigin?: string;
  fetch?: typeof fetch;
  now?: () => Date;
};

export const MAX_BODY_BYTES = 1024 * 1024;
const UPSTREAM_TIMEOUT_MS = 30_000;

// routes are the API calls the dashboard makes; "*" is one path segment.
const routes: Record<string, string[]> = {
  GET: [
    "v1/customers",
    "v1/customers/*",
    "v1/customers/*/subscriptions",
    "v1/customers/*/invoices",
    "v1/customers/*/usage",
    "v1/customers/*/entitlements/*",
    "v1/meters",
    "v1/meters/*",
    "v1/plans",
    "v1/plans/*",
    "v1/plans/*/versions/*",
    "v1/invoices/*",
    "v1/invoices/*/json",
    "v1/invoices/*/pdf",
    "v1/invoices/*/lines/*/explain",
    "v1/simulations",
    "v1/simulations/*",
    "v1/stats/ingest",
    "v1/stats/pipeline",
  ],
  POST: [
    "v1/price-preview",
    "v1/plans/*/versions",
    "v1/plans/*/versions/*/publish",
    "v1/invoices/draft",
    "v1/invoices/*/finalize",
    "v1/simulations",
  ],
};

// A path segment must be a plain name: not empty, not "." or "..", and with
// no slash, backslash, percent sign, or control character.
function plainSegment(s: string): boolean {
  return s !== "" && s !== "." && s !== ".." && !/[/\\%\u0000-\u001f\u007f]/.test(s);
}

// allowed reports whether the dashboard may make this call.
export function allowed(method: string, segments: string[]): boolean {
  if (!segments.every(plainSegment)) {
    return false;
  }
  return (routes[method] ?? []).some((route) => {
    const parts = route.split("/");
    return parts.length === segments.length && parts.every((p, i) => p === "*" || p === segments[i]);
  });
}

function expectedOrigin(req: Request, publicOrigin?: string): string {
  return publicOrigin ?? `${new URL(req.url).protocol}//${req.headers.get("host") ?? new URL(req.url).host}`;
}

// sameOrigin reports whether a state-changing request came from the
// dashboard's own pages. SameSite=Strict already keeps the cookie off
// cross-site requests; this is the second lock.
export function sameOrigin(req: Request, publicOrigin?: string): boolean {
  const site = req.headers.get("sec-fetch-site");
  if (site !== null && site !== "same-origin") {
    return false;
  }
  return req.headers.get("origin") === expectedOrigin(req, publicOrigin);
}

// secureCookies reports whether the dashboard is served over HTTPS, so its
// cookie should be Secure.
export function secureCookies(req: Request, publicOrigin?: string): boolean {
  return expectedOrigin(req, publicOrigin).startsWith("https:");
}

export function errorResponse(status: number, code: string, message: string, headers?: HeadersInit): Response {
  const res = Response.json({ error: { code, message, details: {} } }, { status, headers });
  res.headers.set("cache-control", "no-store");
  return res;
}

// sessionKey returns the API key sealed in the request's session cookie.
export function sessionKey(req: Request, cfg: ProxyConfig): string | null {
  const value = cookieValue(req.headers.get("cookie"), SESSION_COOKIE);
  return value ? openSession(value, cfg.secret, (cfg.now ?? (() => new Date()))()) : null;
}

// readLimited reads the request body, or returns null once it passes limit.
async function readLimited(req: Request, limit: number): Promise<Uint8Array | null> {
  const declared = Number(req.headers.get("content-length") ?? "0");
  if (declared > limit || !req.body) {
    return declared > limit ? null : new Uint8Array();
  }
  const chunks: Uint8Array[] = [];
  let size = 0;
  const reader = req.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) {
      break;
    }
    size += value.byteLength;
    if (size > limit) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  const out = new Uint8Array(size);
  let at = 0;
  for (const c of chunks) {
    out.set(c, at);
    at += c.byteLength;
  }
  return out;
}

// passed are the response headers the browser gets back.
const passed = ["content-type", "content-disposition", "retry-after", "x-request-id"];

// forward makes one dashboard call to the API.
export async function forward(req: Request, segments: string[], cfg: ProxyConfig): Promise<Response> {
  const method = req.method;
  if (!allowed(method, segments)) {
    return errorResponse(404, "not_found", "No such dashboard route.");
  }
  if (method !== "GET" && !sameOrigin(req, cfg.publicOrigin)) {
    return errorResponse(403, "forbidden", "Cross-origin requests are not allowed.");
  }
  const key = sessionKey(req, cfg);
  if (key === null) {
    return errorResponse(401, "unauthorized", "Sign in with an API key.");
  }

  const headers = new Headers({ authorization: `Bearer ${key}`, accept: req.headers.get("accept") ?? "application/json" });
  let body: Uint8Array | undefined;
  if (method === "POST") {
    const read = await readLimited(req, MAX_BODY_BYTES);
    if (read === null) {
      return errorResponse(413, "payload_too_large", "The request body is over 1 MiB.");
    }
    body = read;
    headers.set("content-type", req.headers.get("content-type") ?? "application/json");
  }

  const url = `${cfg.apiURL.replace(/\/+$/, "")}/${segments.map(encodeURIComponent).join("/")}${new URL(req.url).search}`;
  let upstream: Response;
  try {
    upstream = await (cfg.fetch ?? fetch)(url, {
      method,
      headers,
      body: body as BodyInit | undefined,
      redirect: "manual",
      signal: AbortSignal.timeout(UPSTREAM_TIMEOUT_MS),
    });
  } catch {
    return errorResponse(502, "api_unavailable", "The Metra API could not be reached.");
  }

  const out = new Headers({ "cache-control": "no-store" });
  for (const name of passed) {
    const v = upstream.headers.get(name);
    if (v !== null) {
      out.set(name, v);
    }
  }
  if (upstream.status === 401) {
    // The key was revoked or the tenant is gone: end the session.
    out.append("set-cookie", sessionCookie(null, secureCookies(req, cfg.publicOrigin)));
  }
  return new Response(upstream.body, { status: upstream.status, headers: out });
}
