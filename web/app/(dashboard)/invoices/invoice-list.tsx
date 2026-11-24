"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState } from "react";
import { CustomerPicker } from "@/components/customer-picker";
import { buttonClass, Card, ErrorNote, Field, inputClass, linkClass, Muted, PageTitle, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { useQueryState } from "@/components/use-query-state";
import { api } from "@/lib/api";
import { dateTime, months, period } from "@/lib/format";
import { formatMinor } from "@/lib/money";
import type { Invoice, InvoiceSummary } from "@/lib/types";
import { InvoiceStatus } from "./status";

export function InvoiceList({ customer }: { customer: string }) {
  const router = useRouter();
  const set = useQueryState({ customer });
  const list = useApi<{ data: InvoiceSummary[] }>(customer ? `v1/customers/${encodeURIComponent(customer)}/invoices` : null);
  const [choices] = useState(() => months(new Date(), 13));
  const [month, setMonth] = useState(choices[1]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function draft() {
    setBusy(true);
    setError(null);
    try {
      const inv = await api<Invoice>("v1/invoices/draft", { method: "POST", body: { customer_id: customer, period: month } });
      router.push(`/invoices/${inv.id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setBusy(false);
    }
  }

  return (
    <>
      <PageTitle actions={<CustomerPicker value={customer} onChange={(id) => set({ customer: id })} />}>Invoices</PageTitle>
      {!customer ? (
        <Muted>Choose a customer to see their invoices.</Muted>
      ) : (
        <div className="space-y-4">
          <Card title="Draft an invoice">
            <div className="flex flex-wrap items-end gap-3">
              <Field label="Period">
                <select className={inputClass} value={month} onChange={(e) => setMonth(e.target.value)}>
                  {choices.map((m) => (
                    <option key={m} value={m}>
                      {m}
                    </option>
                  ))}
                </select>
              </Field>
              <button type="button" className={buttonClass} disabled={busy} onClick={draft}>
                {busy ? "Drafting…" : "Create or refresh draft"}
              </button>
              <ErrorNote error={error} />
            </div>
            <p className="mt-2 text-xs text-zinc-500">A draft can be refreshed any time; finalizing it fixes it for good.</p>
          </Card>

          <Card title="Invoices">
            <ErrorNote error={list.error} />
            {!list.data ? (
              !list.error && <Muted>Loading…</Muted>
            ) : list.data.data.length === 0 ? (
              <Muted>No invoices for this customer yet.</Muted>
            ) : (
              <Table head={["Period", "Status", "Total", "Created", "Finalized"]}>
                {list.data.data.map((inv) => (
                  <tr key={inv.id}>
                    <td>
                      <Link className={linkClass} href={`/invoices/${inv.id}`}>
                        {period(inv.period_start)}
                      </Link>
                    </td>
                    <td>
                      <InvoiceStatus status={inv.status} voided={inv.voided} />
                    </td>
                    <td className="num">{formatMinor(inv.total_minor, inv.currency)}</td>
                    <td className="whitespace-nowrap text-zinc-500">{dateTime(inv.created_at)}</td>
                    <td className="whitespace-nowrap text-zinc-500">{inv.finalized_at ? dateTime(inv.finalized_at) : "—"}</td>
                  </tr>
                ))}
              </Table>
            )}
          </Card>
        </div>
      )}
    </>
  );
}
