import type { Metadata } from "next";
import { ExplainView } from "./explain-view";

export const metadata: Metadata = { title: "Explain a line" };

export default async function ExplainPage({ params }: PageProps<"/invoices/[id]/lines/[lineId]">) {
  const { id, lineId } = await params;
  return <ExplainView invoiceId={id} lineId={lineId} />;
}
