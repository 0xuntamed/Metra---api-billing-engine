import type { Metadata } from "next";
import { param } from "@/lib/params";
import { InvoiceList } from "./invoice-list";

export const metadata: Metadata = { title: "Invoices" };

export default async function InvoicesPage({ searchParams }: PageProps<"/invoices">) {
  return <InvoiceList customer={param((await searchParams).customer)} />;
}
