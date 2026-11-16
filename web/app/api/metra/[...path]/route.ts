import { proxyConfig } from "@/lib/config";
import { forward } from "@/lib/proxy";

export const dynamic = "force-dynamic";

async function handle(req: Request, ctx: RouteContext<"/api/metra/[...path]">): Promise<Response> {
  const { path } = await ctx.params;
  return forward(req, path, proxyConfig());
}

export const GET = handle;
export const POST = handle;
