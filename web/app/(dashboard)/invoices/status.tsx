import { Badge } from "@/components/ui";

export function InvoiceStatus({ status, voided }: { status: string; voided: boolean }) {
  if (voided) {
    return <Badge tone="critical">Voided</Badge>;
  }
  return status === "finalized" ? <Badge tone="good">Finalized</Badge> : <Badge tone="info">Draft</Badge>;
}
