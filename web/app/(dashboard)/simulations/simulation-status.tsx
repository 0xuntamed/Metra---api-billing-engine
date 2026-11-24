import { Badge } from "@/components/ui";
import type { Simulation } from "@/lib/types";

export function SimulationStatus({ status, errorCode }: { status: Simulation["status"]; errorCode?: string | null }) {
  switch (status) {
    case "succeeded":
      return <Badge tone="good">Done</Badge>;
    case "failed":
      return <Badge tone="critical">Failed{errorCode ? `: ${errorCode}` : ""}</Badge>;
    case "running":
      return <Badge tone="info">Running</Badge>;
    default:
      return <Badge>Queued</Badge>;
  }
}
