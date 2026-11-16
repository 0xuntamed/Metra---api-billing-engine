import type { ProxyConfig } from "./proxy";
import { uiSecret } from "./session";

// proxyConfig reads the dashboard's settings from the environment:
// METRA_API_URL (default http://localhost:8080), METRA_UI_SECRET, and
// METRA_UI_ORIGIN when a TLS proxy sits in front.
export function proxyConfig(): ProxyConfig {
  return {
    apiURL: process.env.METRA_API_URL || "http://localhost:8080",
    secret: uiSecret(),
    publicOrigin: process.env.METRA_UI_ORIGIN || undefined,
  };
}
