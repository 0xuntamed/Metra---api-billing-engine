import { describe, expect, it, vi } from "vitest";
import { login, logout } from "./login";
import type { ProxyConfig } from "./proxy";
import { cookieValue, openSession, SESSION_COOKIE } from "./session";

const secret = "a-test-secret-that-is-long-enough-0123456789";
const origin = "http://localhost:3000";

function config(fetchImpl: typeof fetch): ProxyConfig {
  return { apiURL: "http://metra:8080/", secret, fetch: fetchImpl };
}

function form(fields: Record<string, string>, from: string | null = origin) {
  const headers = new Headers({ host: "localhost:3000" });
  if (from !== null) {
    headers.set("origin", from);
  }
  return new Request(`${origin}/api/session`, { method: "POST", headers, body: new URLSearchParams(fields) });
}

describe("login", () => {
  it("checks the key against the API, then seals it into the cookie", async () => {
    const upstream = vi.fn<typeof fetch>(async () => Response.json({ data: [] }));
    const res = await login(form({ api_key: "  mk_live_abc \n" }), config(upstream));

    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe("/");
    const [url, init] = upstream.mock.calls[0];
    expect(String(url)).toBe("http://metra:8080/v1/customers?limit=1");
    expect(new Headers(init?.headers).get("authorization")).toBe("Bearer mk_live_abc");

    const setCookie = res.headers.get("set-cookie") ?? "";
    expect(setCookie).toContain("HttpOnly");
    expect(setCookie).toContain("SameSite=Strict");
    expect(setCookie).not.toContain("Secure");
    expect(setCookie).not.toContain("mk_live_abc");
    expect(openSession(cookieValue(setCookie.split(";")[0], SESSION_COOKIE) ?? "", secret, new Date())).toBe("mk_live_abc");
  });

  it("marks the cookie Secure when served over HTTPS", async () => {
    const upstream = vi.fn<typeof fetch>(async () => Response.json({ data: [] }));
    const res = await login(form({ api_key: "k" }, "https://billing.example.com"), {
      ...config(upstream),
      publicOrigin: "https://billing.example.com",
    });
    expect(res.headers.get("set-cookie")).toContain("Secure");
  });

  it("sends the user back with a reason when the key is missing, wrong, or the API is down", async () => {
    const rejected = vi.fn<typeof fetch>(async () => Response.json({}, { status: 401 }));
    const down = vi.fn<typeof fetch>(async () => {
      throw new Error("ECONNREFUSED");
    });
    const cases: [Request, typeof fetch, string][] = [
      [form({}), rejected, "/login?error=missing"],
      [form({ api_key: "   " }), rejected, "/login?error=missing"],
      [form({ api_key: "x".repeat(513) }), rejected, "/login?error=invalid"],
      [form({ api_key: "wrong" }), rejected, "/login?error=invalid"],
      [form({ api_key: "k" }), down, "/login?error=unavailable"],
    ];
    for (const [req, f, location] of cases) {
      const res = await login(req, config(f));
      expect(res.status).toBe(303);
      expect(res.headers.get("location")).toBe(location);
      expect(res.headers.get("set-cookie")).toBeNull();
    }
  });

  it("refuses a sign-in posted from another site", async () => {
    const upstream = vi.fn<typeof fetch>();
    const res = await login(form({ api_key: "k" }, "http://evil.test"), config(upstream));
    expect(res.status).toBe(403);
    expect(upstream).not.toHaveBeenCalled();
  });
});

describe("logout", () => {
  it("clears the cookie", async () => {
    const res = logout(form({}), config(vi.fn<typeof fetch>()));
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe("/login");
    expect(res.headers.get("set-cookie")).toMatch(new RegExp(`^${SESSION_COOKIE}=;.*Max-Age=0`));
  });

  it("refuses a sign-out posted from another site", () => {
    expect(logout(form({}, "http://evil.test"), config(vi.fn<typeof fetch>())).status).toBe(403);
  });
});
