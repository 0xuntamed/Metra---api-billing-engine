import type { Metadata } from "next";
import { param } from "@/lib/params";
import { SimulationList } from "./simulation-list";

export const metadata: Metadata = { title: "Simulations" };

export default async function SimulationsPage({ searchParams }: PageProps<"/simulations">) {
  const q = await searchParams;
  return <SimulationList plan={param(q.plan)} version={param(q.version)} />;
}
