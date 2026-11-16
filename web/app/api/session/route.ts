import { proxyConfig } from "@/lib/config";
import { login } from "@/lib/login";

export const dynamic = "force-dynamic";

export function POST(req: Request): Promise<Response> {
  return login(req, proxyConfig());
}
