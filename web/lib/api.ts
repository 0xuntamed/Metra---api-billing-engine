// api calls the Metra API through the dashboard's proxy, from the browser.

export type ApiErrorBody = { error: { code: string; message: string; details?: Record<string, unknown> } };

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly details: Record<string, unknown> = {},
  ) {
    super(message);
  }
}

// api sends one request and returns its JSON body. A 401 means the session
// has ended, so it goes back to sign-in.
export async function api<T>(path: string, init: { method?: "GET" | "POST"; body?: unknown; signal?: AbortSignal } = {}): Promise<T> {
  const res = await fetch(`/api/metra/${path.replace(/^\/+/, "")}`, {
    method: init.method ?? "GET",
    headers: init.body === undefined ? undefined : { "content-type": "application/json" },
    body: init.body === undefined ? undefined : JSON.stringify(init.body),
    signal: init.signal,
    cache: "no-store",
  });
  if (res.status === 401) {
    // A full load, so no state from the ended session stays in memory.
    // eslint-disable-next-line @next/next/no-location-assign-relative-destination
    window.location.assign("/login?error=expired");
    throw new ApiError(401, "unauthorized", "The session has ended.");
  }
  const text = await res.text();
  const body: unknown = text === "" ? null : JSON.parse(text);
  if (!res.ok) {
    const e = (body as ApiErrorBody | null)?.error;
    throw new ApiError(res.status, e?.code ?? "error", e?.message ?? `Request failed with status ${res.status}.`, e?.details);
  }
  return body as T;
}
