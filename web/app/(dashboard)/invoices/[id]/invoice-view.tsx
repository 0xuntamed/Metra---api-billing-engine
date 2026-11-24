"use client";

import Link from "next/link";
import { useState } from "react";
import { buttonClass, Card, ErrorNote, linkClass, Muted, PageTitle, secondaryButtonClass, Stat, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { api, ApiError } from "@/lib/api";
import { dateTime, period } from "@/lib/format";
import { formatDecimal, formatMinor } from "@/lib/money";
import type { Invoice } from "@/lib/types";
import { InvoiceStatus } from "../status";

// Finalize conflicts the user can act on, in their words.
const finalizeErrors: Record<string, string> = {
  hash_mismatch: "The draft changed since this page loaded it. Refresh the draft, check it, and finalize again.",
  draft_stale: "Usage arrived since this draft was computed. Refresh the draft, check it, and finalize again.",
  rollups_behind: "Usage rollups are still catching up. Try again in a few seconds.",
  not_eligible: "This period cannot be finalized yet: it has not ended plus the grace period.",
  period_finalized: "This period was already finalized.",
};

function monthOf(iso: string): string {
  return iso.slice(0, 7);
}

export function InvoiceView({ id }: { id: string }) {
  const { data: inv, error, reload } = useApi<Invoice>(`v1/invoices/${encodeURIComponent(id)}`);
  const [busy, setBusy] = useState<"refresh" | "finalize" | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);

  async function refresh(i: Invoice) {
    setBusy("refresh");
    setActionError(null);
    try {
      await api("v1/invoices/draft", { method: "POST", body: { customer_id: i.customer_id, period: monthOf(i.period_start) } });
      reload();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(null);
    }
  }

  // finalize pins the content the user is looking at: if the draft changed
  // underneath, the API refuses instead of finalizing something unseen.
  async function finalize(i: Invoice) {
    setBusy("finalize");
    setActionError(null);
    try {
      await api(`v1/invoices/${i.id}/finalize`, { method: "POST", body: { expected_content_hash: i.content_hash } });
      setConfirming(false);
      reload();
    } catch (e) {
      setActionError(e instanceof ApiError ? (finalizeErrors[e.code] ?? e.message) : String(e));
    } finally {
      setBusy(null);
    }
  }

  if (!inv) {
    return (
      <>
        <PageTitle>Invoice</PageTitle>
        {error ? <ErrorNote error={error} /> : <Muted>Loading…</Muted>}
      </>
    );
  }

  const draft = inv.status === "draft" && !inv.voided;
  return (
    <>
      <PageTitle
        actions={
          <>
            {draft && (
              <>
                <button type="button" className={secondaryButtonClass} disabled={busy !== null} onClick={() => refresh(inv)}>
                  {busy === "refresh" ? "Refreshing…" : "Refresh draft"}
                </button>
                {confirming ? (
                  <span className="flex items-center gap-2 text-sm">
                    Finalize {formatMinor(inv.total_minor, inv.currency)}? This cannot be undone.
                    <button type="button" className={buttonClass} disabled={busy !== null} onClick={() => finalize(inv)}>
                      {busy === "finalize" ? "Finalizing…" : "Confirm"}
                    </button>
                    <button type="button" className={linkClass} onClick={() => setConfirming(false)}>
                      Cancel
                    </button>
                  </span>
                ) : (
                  <button type="button" className={buttonClass} disabled={busy !== null} onClick={() => setConfirming(true)}>
                    Finalize
                  </button>
                )}
              </>
            )}
            {inv.status === "finalized" && (
              <>
                <a className={secondaryButtonClass} href={`/api/metra/v1/invoices/${inv.id}/pdf`} target="_blank" rel="noopener">
                  PDF
                </a>
                <a className={secondaryButtonClass} href={`/api/metra/v1/invoices/${inv.id}/json`} target="_blank" rel="noopener">
                  JSON
                </a>
              </>
            )}
          </>
        }
      >
        <Link className={linkClass} href={`/invoices?customer=${encodeURIComponent(inv.customer_id)}`}>
          {inv.customer_id}
        </Link>{" "}
        · {period(inv.period_start)}
      </PageTitle>

      <div className="mb-4">
        <ErrorNote error={actionError} />
      </div>

      <div className="mb-4 grid gap-4 sm:grid-cols-3">
        <Stat label="Total" value={formatMinor(inv.total_minor, inv.currency)} note={<InvoiceStatus status={inv.status} voided={inv.voided} />} />
        <Stat label="Usage counted up to" value={<span className="text-base">{dateTime(inv.cutoff_at)}</span>} note="Events after this go to a later invoice" />
        <Stat
          label={inv.finalized_at ? "Finalized" : "Last computed"}
          value={<span className="text-base">{dateTime(inv.finalized_at ?? inv.updated_at)}</span>}
          note={<span className="font-mono">hash {inv.content_hash.slice(0, 12)}</span>}
        />
      </div>

      <Card title="Lines">
        {inv.lines.length === 0 ? (
          <Muted>No lines: nothing to bill for this period.</Muted>
        ) : (
          <Table head={["Description", "Quantity", "Amount", ""]}>
            {inv.lines.map((l) => (
              <tr key={l.id}>
                <td>
                  {l.description}
                  {l.adjusts_invoice_id && <span className="ml-2 text-xs text-zinc-500">adjusts an earlier invoice</span>}
                </td>
                <td className="num">
                  {l.meter_key ? (
                    <>
                      {formatDecimal(l.quantity)} <span className="text-xs text-zinc-500">{l.meter_key}</span>
                    </>
                  ) : (
                    "—"
                  )}
                </td>
                <td className="num">{formatMinor(l.amount_minor, inv.currency)}</td>
                <td className="text-right">
                  <Link className={linkClass} href={`/invoices/${inv.id}/lines/${l.id}`}>
                    Explain
                  </Link>
                </td>
              </tr>
            ))}
            <tr>
              <td className="font-medium" colSpan={2}>
                Total
              </td>
              <td className="num font-semibold">{formatMinor(inv.total_minor, inv.currency)}</td>
              <td />
            </tr>
          </Table>
        )}
      </Card>
    </>
  );
}
