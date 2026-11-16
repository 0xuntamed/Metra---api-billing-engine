import { describe, expect, it, vi } from "vitest";
import { allowed, forward, sameOrigin, type ProxyConfig } from "./proxy";
import { sealSession, SESSION_COOKIE } from "./session";

const secret = "a-test-secret-that-is-long-enough-0123456789";
const origin = "http://localhost:3000";

function config(fetchImpl: typeof fetch): ProxyConfig {
  return { apiURL: "http://metra:8080", secret, fetch: fetchImpl };
}

type Init = { key?: string | null; origin?: string | null; body?: string; headers?: Record<string, string> };

function request(method: string, path: string, init: Init = {}) {
  const headers = new Headers(init.headers);
  headers.set("host", "localhost:3000");
  if (init.key !== null) {
    headers.set("cookie", `other=1; ${SESSION_COOKIE}=${sealSession(init.key ?? "mk_secret", secret, new Date())}`);
  }
  if (init.origin !== null && method !== "GET") {
    headers.set("origin", init.origin ?? origin);
  }
  return new Request(`${origin}/api/metra/${path}`, { method, headers, body: init.body });
}

function segments(path: string) {
  return path.split("?")[0].split("/");
}

describe("allowed", () => {
  it("lets through the dashboard's reads and actions", () => {
    for (const [method, path] of [
      ["GET", "v1/customers"],
      ["GET", "v1/customers/cus_1/usage"],
      ["GET", "v1/customers/cus_1/entitlements/tokens"],
      ["GET", "v1/customers/cus_1/invoices"],
      ["GET", "v1/plans/pro/versions/2"],
      ["GET", "v1/invoices/0b7c/pdf"],
      ["GET", "v1/invoices/0b7c/lines/9/explain"],
      ["GET", "v1/stats/ingest"],
      ["GET", "v1/stats/pipeline"],
      ["GET", "v1/simulations/abc"],
      ["POST", "v1/price-preview"],
      ["POST", "v1/plans/pro/versions"],
      ["POST", "v1/plans/pro/versions/2/publish"],
      ["POST", "v1/invoices/draft"],
      ["POST", "v1/invoices/0b7c/finalize"],
      ["POST", "v1/simulations"],
    ]) {
      expect(allowed(method, segments(path)), `${method} ${path}`).toBe(true);
    }
  });

  it("keeps out key management, webhooks, ingest, and anything unknown", () => {
    for (const [method, path] of [
      ["GET", "v1/api-keys"],
      ["POST", "v1/api-keys"],
      ["POST", "v1/api-keys/1/revoke"],
      ["GET", "v1/webhooks/endpoints"],
      ["POST", "v1/webhooks/endpoints"],
      ["POST", "v1/events"],
      ["POST", "v1/invoices/0b7c/void"],
      ["POST", "v1/subscriptions"],
      ["DELETE", "v1/customers/cus_1"],
      ["POST", "v1/customers"],
      ["GET", "healthz"],
      ["GET", "v1/customers/cus_1/usage/extra"],
      ["GET", "v1/customers/../api-keys"],
      ["GET", "v1/customers/."],
      ["GET", "v1/customers/a%2Fb"],
      ["GET", "v1/customers/"],
    ]) {
      expect(allowed(method, segments(path)), `${method} ${path}`).toBe(false);
    }
  });
});

describe("sameOrigin", () => {
  it("accepts the dashboard's own origin", () => {
    expect(sameOrigin(request("POST", "v1/simulations"))).toBe(true);
  });

  it("rejects another origin, a missing Origin, and a cross-site fetch", () => {
    expect(sameOrigin(request("POST", "v1/simulations", { origin: "http://evil.test" }))).toBe(false);
    expect(sameOrigin(request("POST", "v1/simulations", { origin: null }))).toBe(false);
    expect(sameOrigin(request("POST", "v1/simulations", { headers: { "sec-fetch-site": "cross-site" } }))).toBe(false);
  });

  it("honours a configured public origin behind a TLS proxy", () => {
    const req = request("POST", "v1/simulations", { origin: "https://billing.example.com" });
    expect(sameOrigin(req)).toBe(false);
    expect(sameOrigin(req, "https://billing.example.com")).toBe(true);
  });
});

describe("forward", () => {
  it("sends the sealed key as a bearer token, with the query and body, and nothing else", async () => {
    const upstream = vi.fn<typeof fetch>(async () => Response.json({ ok: true }, { status: 202, headers: { "x-internal": "1" } }));
    const req = request("POST", "v1/simulations?x=1", {
      body: `{"period":"2026-09"}`,
      headers: { "content-type": "application/json", "x-forwarded-for": "1.2.3.4" },
    });
    const res = await forward(req, segments("v1/simulations"), config(upstream));

    expect(res.status).toBe(202);
    expect(await res.json()).toEqual({ ok: true });
    expect(res.headers.get("cache-control")).toBe("no-store");
    expect(res.headers.get("x-internal")).toBeNull();

    const [url, init] = upstream.mock.calls[0];
    expect(String(url)).toBe("http://metra:8080/v1/simulations?x=1");
    const sent = new Headers(init?.headers);
    expect(sent.get("authorization")).toBe("Bearer mk_secret");
    expect(sent.get("content-type")).toBe("application/json");
    expect(sent.get("cookie")).toBeNull();
    expect(sent.get("x-forwarded-for")).toBeNull();
    expect(init?.method).toBe("POST");
    expect(await new Response(init?.body).text()).toBe(`{"period":"2026-09"}`);
  });

  it("passes a PDF through with its download name", async () => {
    const upstream = vi.fn<typeof fetch>(async () => new Response("%PDF-1.7", {
      headers: { "content-type": "application/pdf", "content-disposition": `attachment; filename="inv.pdf"` },
    }));
    const res = await forward(request("GET", "v1/invoices/1/pdf"), segments("v1/invoices/1/pdf"), config(upstream));
    expect(res.headers.get("content-type")).toBe("application/pdf");
    expect(res.headers.get("content-disposition")).toBe(`attachment; filename="inv.pdf"`);
    expect(await res.text()).toBe("%PDF-1.7");
  });

  it("answers 401 without a session, and clears a session the API no longer accepts", async () => {
    const upstream = vi.fn<typeof fetch>(async () => Response.json({ error: { code: "unauthorized" } }, { status: 401 }));
    let res = await forward(request("GET", "v1/customers", { key: null }), segments("v1/customers"), config(upstream));
    expect(res.status).toBe(401);
    expect(upstream).not.toHaveBeenCalled();

    res = await forward(request("GET", "v1/customers"), segments("v1/customers"), config(upstream));
    expect(res.status).toBe(401);
    expect(res.headers.get("set-cookie")).toMatch(new RegExp(`^${SESSION_COOKIE}=;.*Max-Age=0`));
  });

  it("answers 404 for a path off the allowlist and 403 for a cross-origin write", async () => {
    const upstream = vi.fn<typeof fetch>();
    let res = await forward(request("POST", "v1/api-keys"), segments("v1/api-keys"), config(upstream));
    expect(res.status).toBe(404);
    res = await forward(request("POST", "v1/simulations", { origin: "http://evil.test" }), segments("v1/simulations"), config(upstream));
    expect(res.status).toBe(403);
    expect(upstream).not.toHaveBeenCalled();
    expect((await res.json()).error.code).toBe("forbidden");
  });

  it("refuses a body over the limit", async () => {
    const upstream = vi.fn<typeof fetch>();
    const req = request("POST", "v1/price-preview", { body: "x".repeat(1024 * 1024 + 1) });
    const res = await forward(req, segments("v1/price-preview"), config(upstream));
    expect(res.status).toBe(413);
    expect(upstream).not.toHaveBeenCalled();
  });

  it("answers 502 when the API cannot be reached, without the reason", async () => {
    const upstream = vi.fn<typeof fetch>(async () => {
      throw new Error("connect ECONNREFUSED metra:8080");
    });
    const res = await forward(request("GET", "v1/customers"), segments("v1/customers"), config(upstream));
    expect(res.status).toBe(502);
    expect(await res.text()).not.toContain("ECONNREFUSED");
  });
});
