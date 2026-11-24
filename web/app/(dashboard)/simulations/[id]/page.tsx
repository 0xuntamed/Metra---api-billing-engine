import type { Metadata } from "next";
import { SimulationView } from "./simulation-view";

export const metadata: Metadata = { title: "Simulation" };

export default async function SimulationPage({ params }: PageProps<"/simulations/[id]">) {
  return <SimulationView id={(await params).id} />;
}
