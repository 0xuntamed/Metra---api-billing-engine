import type { Metadata } from "next";
import { param } from "@/lib/params";
import { UsageView } from "./usage-view";

export const metadata: Metadata = { title: "Usage" };

export default async function UsagePage({ searchParams }: PageProps<"/usage">) {
  const q = await searchParams;
  return <UsageView customer={param(q.customer)} meter={param(q.meter)} range={param(q.range) || "24h"} />;
}
