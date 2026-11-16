// Sign-in and sign-out for the dashboard (D5). Both are plain form posts that
// answer with a redirect, so they work before any script has loaded.

import { errorResponse, sameOrigin, secureCookies, type ProxyConfig } from "./proxy";
import { sealSession, sessionCookie } from "./session";

const MAX_KEY_LENGTH = 512;

function redirect(location: string, cookie?: string): Response {
  const headers = new Headers({ location, "cache-control": "no-store" });
  if (cookie) {
    headers.set("set-cookie", cookie);
  }
  return new Response(null, { status: 303, headers });
}

// login checks the posted api_key against the API and, if the API accepts
// it, seals it into the session cookie.
export async function login(req: Request, cfg: ProxyConfig): Promise<Response> {
  if (!sameOrigin(req, cfg.publicOrigin)) {
    return errorResponse(403, "forbidden", "Cross-origin requests are not allowed.");
  }
  let key = "";
  try {
    const value = (await req.formData()).get("api_key");
    key = typeof value === "string" ? value.trim() : "";
  } catch {
    // Not a form: treated as no key.
  }
  if (key === "") {
    return redirect("/login?error=missing");
  }
  if (key.length > MAX_KEY_LENGTH) {
    return redirect("/login?error=invalid");
  }

  let status: number;
  try {
    const res = await (cfg.fetch ?? fetch)(`${cfg.apiURL.replace(/\/+$/, "")}/v1/customers?limit=1`, {
      headers: { authorization: `Bearer ${key}`, accept: "application/json" },
      redirect: "manual",
      signal: AbortSignal.timeout(10_000),
    });
    status = res.status;
    await res.body?.cancel();
  } catch {
    return redirect("/login?error=unavailable");
  }
  if (status === 401 || status === 403) {
    return redirect("/login?error=invalid");
  }
  if (status !== 200) {
    return redirect("/login?error=unavailable");
  }
  const sealed = sealSession(key, cfg.secret, (cfg.now ?? (() => new Date()))());
  return redirect("/", sessionCookie(sealed, secureCookies(req, cfg.publicOrigin)));
}

// logout clears the session cookie.
export function logout(req: Request, cfg: ProxyConfig): Response {
  if (!sameOrigin(req, cfg.publicOrigin)) {
    return errorResponse(403, "forbidden", "Cross-origin requests are not allowed.");
  }
  return redirect("/login", sessionCookie(null, secureCookies(req, cfg.publicOrigin)));
}
