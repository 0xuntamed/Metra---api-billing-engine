import type { Metadata } from "next";
import { InvoiceView } from "./invoice-view";

export const metadata: Metadata = { title: "Invoice" };

export default async function InvoicePage({ params }: PageProps<"/invoices/[id]">) {
  return <InvoiceView id={(await params).id} />;
}
