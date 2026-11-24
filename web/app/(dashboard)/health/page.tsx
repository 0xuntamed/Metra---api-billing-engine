import type { Metadata } from "next";
import { param } from "@/lib/params";
import { HealthView } from "./health-view";

export const metadata: Metadata = { title: "Health" };

export default async function HealthPage({ searchParams }: PageProps<"/health">) {
  return <HealthView range={param((await searchParams).range) || "24h"} />;
}
