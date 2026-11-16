import { proxyConfig } from "@/lib/config";
import { logout } from "@/lib/login";

export const dynamic = "force-dynamic";

export function POST(req: Request): Response {
  return logout(req, proxyConfig());
}
