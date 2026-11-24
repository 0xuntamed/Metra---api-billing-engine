"use client";

import Link from "next/link";
import { useState } from "react";
import { Badge, Card, ErrorNote, linkClass, Muted, PageTitle, secondaryButtonClass, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { api, ApiError } from "@/lib/api";
import { dateTime } from "@/lib/format";
import { formatDecimal, formatMinor } from "@/lib/money";
import type { Explain, ExplainEvent, Invoice } from "@/lib/types";

const PAGE = 50;

// ExplainView shows how one line was priced (FR-EXP-01) and the events that
// make up its quantity (FR-EXP-02, FR-UI-04).
export function ExplainView({ invoiceId, lineId }: { invoiceId: string; lineId: string }) {
  const base = `v1/invoices/${encodeURIComponent(invoiceId)}/lines/${encodeURIComponent(lineId)}/explain`;
  const { data, error } = useApi<Explain>(`${base}?limit=${PAGE}`);
  const invoice = useApi<Invoice>(`v1/invoices/${encodeURIComponent(invoiceId)}`);
  const [more, setMore] = useState<{ events: ExplainEvent[]; cursor: string | null } | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [moreError, setMoreError] = useState<string | null>(null);

  if (!data) {
    return (
      <>
        <PageTitle>Explain a line</PageTitle>
        {error instanceof ApiError && error.status === 404 ? (
          <Muted>
            This line is no longer on the invoice: a draft gets new lines each time it is recomputed, and again when it is finalized.{" "}
            <Link className={linkClass} href={`/invoices/${invoiceId}`}>
              Open the invoice
            </Link>
          </Muted>
        ) : error ? (
          <ErrorNote error={error} />
        ) : (
          <Muted>Loading…</Muted>
        )}
      </>
    );
  }

  const events = [...data.events, ...(more?.events ?? [])];
  const cursor = more ? more.cursor : data.next_cursor;
  const currency = invoice.data?.currency;

  async function loadMore() {
    if (!cursor) {
      return;
    }
    setLoadingMore(true);
    setMoreError(null);
    try {
      const page = await api<Explain>(`${base}?limit=${PAGE}&cursor=${encodeURIComponent(cursor)}`);
      setMore((m) => ({ events: [...(m?.events ?? []), ...page.events], cursor: page.next_cursor }));
    } catch (e) {
      setMoreError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoadingMore(false);
    }
  }

  const l = data.line;
  return (
    <>
      <PageTitle>
        <Link className={linkClass} href={`/invoices/${invoiceId}`}>
          Invoice
        </Link>{" "}
        · {l.description}
      </PageTitle>

      <div className="grid items-start gap-4 lg:grid-cols-2">
        <Card title="How it was priced">
          <div className="mb-3 flex items-baseline justify-between">
            <span className="text-sm text-zinc-500">{l.meter_key ? `${formatDecimal(l.quantity)} ${l.meter_key}` : l.kind}</span>
            <span className="num text-xl font-semibold">{currency ? formatMinor(l.amount_minor, currency) : "…"}</span>
          </div>
          {data.steps.length === 0 ? (
            <Muted>This line has no pricing steps.</Muted>
          ) : (
            <ol className="space-y-2">
              {data.steps.map((s, i) => (
                <li key={i} className="flex gap-3 text-sm">
                  <span className="num mt-0.5 flex size-5 shrink-0 items-center justify-center rounded-full bg-zinc-100 text-xs dark:bg-zinc-800">{i + 1}</span>
                  <div className="min-w-0 flex-1">
                    <div className="font-medium">{s.name}</div>
                    <div className="text-zinc-500">{s.detail}</div>
                  </div>
                  <span className="num shrink-0 font-medium">{formatDecimal(s.value)}</span>
                </li>
              ))}
            </ol>
          )}
        </Card>

        <Card title="Check against raw events">
          {data.check ? (
            <>
              <p className="mb-3 text-sm text-zinc-500">The quantity, recomputed from the events below with the meter&apos;s {data.check.aggregation} aggregation.</p>
              <dl className="grid grid-cols-2 gap-y-1 text-sm">
                <dt className="text-zinc-500">Billed quantity</dt>
                <dd className="num text-right">{formatDecimal(data.check.quantity)}</dd>
                <dt className="text-zinc-500">Recomputed</dt>
                <dd className="num text-right">{formatDecimal(data.check.recomputed)}</dd>
              </dl>
              <div className="mt-3">{data.check.matches ? <Badge tone="good">Matches</Badge> : <Badge tone="critical">Does not match</Badge>}</div>
            </>
          ) : (
            <Muted>This line is not metered, so there are no events to check.</Muted>
          )}
          {l.prior_quantity && (
            <p className="mt-3 text-sm text-zinc-500">
              Adjustment: {formatDecimal(l.prior_quantity)} was billed before; this line bills the difference.
            </p>
          )}
        </Card>
      </div>

      {l.meter_key && (
        <Card title={`Events (${events.length}${cursor ? "+" : ""})`} className="mt-4">
          {events.length === 0 ? (
            <Muted>No events.</Muted>
          ) : (
            <Table head={["Event ID", "Type", "Occurred (UTC)", "Ingested (UTC)", "Properties"]}>
              {events.map((e) => (
                <tr key={e.id}>
                  <td className="font-mono text-xs">{e.event_id}</td>
                  <td className="text-xs">{e.event_type}</td>
                  <td className="whitespace-nowrap text-xs">{dateTime(e.occurred_at)}</td>
                  <td className="whitespace-nowrap text-xs text-zinc-500">{dateTime(e.ingested_at)}</td>
                  <td className="max-w-xs truncate font-mono text-xs" title={JSON.stringify(e.properties)}>
                    {JSON.stringify(e.properties)}
                  </td>
                </tr>
              ))}
            </Table>
          )}
          {cursor && (
            <button type="button" className={`${secondaryButtonClass} mt-3`} disabled={loadingMore} onClick={loadMore}>
              {loadingMore ? "Loading…" : "Load more events"}
            </button>
          )}
          <ErrorNote error={moreError} />
        </Card>
      )}
    </>
  );
}
