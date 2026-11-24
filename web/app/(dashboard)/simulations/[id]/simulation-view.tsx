"use client";

import Link from "next/link";
import { useState } from "react";
import { Bar, BarChart, CartesianGrid, Cell, ReferenceLine, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { axisProps, color, Legend, TooltipBox } from "@/components/chart";
import { Card, ErrorNote, linkClass, Muted, PageTitle, secondaryButtonClass, Stat, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { api } from "@/lib/api";
import { changePercent, dateTime } from "@/lib/format";
import { exponentOf, formatMinor } from "@/lib/money";
import type { SimulationDetail, SimulationResult } from "@/lib/types";
import { SimulationStatus } from "../simulation-status";

const POLL_MS = 2_000;
const CHART_MAX = 30;

export function SimulationView({ id }: { id: string }) {
  const [done, setDone] = useState(false);
  const { data, error } = useApi<SimulationDetail>(`v1/simulations/${encodeURIComponent(id)}?limit=200`, done ? undefined : POLL_MS);
  const [more, setMore] = useState<{ results: SimulationResult[]; cursor: string | null } | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);

  const finished = data?.status === "succeeded" || data?.status === "failed";
  if (finished && !done) {
    setDone(true);
  }

  if (!data) {
    return (
      <>
        <PageTitle>Simulation</PageTitle>
        {error ? <ErrorNote error={error} /> : <Muted>Loading…</Muted>}
      </>
    );
  }

  const results = [...data.results, ...(more?.results ?? [])];
  const cursor = more ? more.cursor : data.next_cursor;

  async function loadMore() {
    if (!cursor) {
      return;
    }
    setLoadingMore(true);
    try {
      const page = await api<SimulationDetail>(`v1/simulations/${encodeURIComponent(id)}?limit=200&cursor=${encodeURIComponent(cursor)}`);
      setMore((m) => ({ results: [...(m?.results ?? []), ...page.results], cursor: page.next_cursor }));
    } finally {
      setLoadingMore(false);
    }
  }

  return (
    <>
      <PageTitle>
        <Link className={linkClass} href="/simulations">
          Simulations
        </Link>{" "}
        · {data.plan} v{data.version} for {data.period}
      </PageTitle>

      <div className="mb-4 flex flex-wrap items-center gap-3 text-sm text-zinc-500">
        <SimulationStatus status={data.status} errorCode={data.error_code} />
        <span>{data.customer_ids ? `${data.customer_ids.length} chosen customers` : "Everyone with a subscription"}</span>
        {data.cutoff_at && <span>Usage up to {dateTime(data.cutoff_at)}</span>}
        {!finished && <span>Checking every {POLL_MS / 1000} s…</span>}
      </div>

      {data.status === "failed" && (
        <ErrorNote error={`The simulation failed (${data.error_code ?? "unknown error"}) after ${data.attempts} attempts.`} />
      )}

      {data.status === "succeeded" && data.current_total_minor !== null && data.simulated_total_minor !== null && data.change_minor !== null && (
        <>
          <div className="mb-4 grid gap-4 sm:grid-cols-3">
            <Stat label="Current revenue" value={formatMinor(data.current_total_minor, data.currency)} note={`${data.customers ?? 0} customers`} />
            <Stat label={`Under ${data.plan} v${data.version}`} value={formatMinor(data.simulated_total_minor, data.currency)} />
            <Stat
              label="Change"
              value={formatMinor(data.change_minor, data.currency, { signed: true })}
              note={data.current_total_minor !== 0 ? `${changePercent(data.change_minor, data.current_total_minor)} vs current` : undefined}
            />
          </div>
          {results.length > 0 && <DiffChart results={results} currency={data.currency} />}
          <Card title="Per customer" className="mt-4">
            <Table head={["Customer", "Basis", "Current", "Simulated", "Change"]}>
              {results.map((r) => (
                <tr key={r.customer_id}>
                  <td className="font-mono text-xs">{r.customer_id}</td>
                  <td className="text-xs text-zinc-500">
                    {r.basis === "finalized" && r.invoice_id ? (
                      <Link className={linkClass} href={`/invoices/${r.invoice_id}`}>
                        finalized invoice
                      </Link>
                    ) : (
                      "draft prices"
                    )}
                  </td>
                  <td className="num">{formatMinor(r.current_total_minor, data.currency)}</td>
                  <td className="num">{formatMinor(r.simulated_total_minor, data.currency)}</td>
                  <td className="num font-medium">{formatMinor(r.diff_minor, data.currency, { signed: true })}</td>
                </tr>
              ))}
            </Table>
            {cursor && (
              <button type="button" className={`${secondaryButtonClass} mt-3`} disabled={loadingMore} onClick={loadMore}>
                {loadingMore ? "Loading…" : "Load more customers"}
              </button>
            )}
          </Card>
        </>
      )}
    </>
  );
}

type Row = { customer: string; diff: number; result: SimulationResult };

// DiffChart shows each customer's change as a bar either side of zero:
// polarity, so a diverging pair with nothing at the midpoint.
function DiffChart({ results, currency }: { results: SimulationResult[]; currency: string }) {
  const scale = 10 ** exponentOf(currency);
  const rows: Row[] = [...results]
    .sort((a, b) => Math.abs(b.diff_minor) - Math.abs(a.diff_minor))
    .slice(0, CHART_MAX)
    .map((r) => ({ customer: r.customer_id, diff: r.diff_minor / scale, result: r }));
  return (
    <Card
      title={results.length > CHART_MAX ? `The ${CHART_MAX} largest changes` : "Change per customer"}
      actions={
        <Legend
          items={[
            { label: "Pays more", swatch: color.up },
            { label: "Pays less", swatch: color.down },
          ]}
        />
      }
    >
      <div style={{ height: Math.max(120, rows.length * 28 + 40) }}>
        <ResponsiveContainer width="100%" height="100%">
          <BarChart data={rows} layout="vertical" margin={{ top: 4, right: 16, bottom: 4, left: 8 }} barCategoryGap={4}>
            <CartesianGrid horizontal={false} stroke={color.grid} />
            {/* Axis numbers are only a guide; exact amounts are in the
                tooltip and the table, formatted from integer minor units. */}
            <XAxis type="number" {...axisProps} tickFormatter={(v: number) => v.toLocaleString("en").replace("-", "−")} />
            <YAxis type="category" dataKey="customer" {...axisProps} width={110} tick={{ fill: color.axis, fontSize: 11, fontFamily: "var(--font-mono)" }} />
            <ReferenceLine x={0} stroke={color.axis} />
            <Tooltip
              cursor={{ fill: color.grid, opacity: 0.5 }}
              content={({ active, payload }) => {
                const row = active ? (payload?.[0]?.payload as Row | undefined) : undefined;
                return row ? (
                  <TooltipBox
                    title={row.customer}
                    rows={[
                      { key: "c", label: "Current", value: formatMinor(row.result.current_total_minor, currency) },
                      { key: "s", label: "Simulated", value: formatMinor(row.result.simulated_total_minor, currency) },
                      {
                        key: "d",
                        label: "Change",
                        value: formatMinor(row.result.diff_minor, currency, { signed: true }),
                        swatch: row.diff >= 0 ? color.up : color.down,
                      },
                    ]}
                  />
                ) : null;
              }}
            />
            <Bar dataKey="diff" radius={4} isAnimationActive={false}>
              {rows.map((r) => (
                <Cell key={r.customer} fill={r.diff >= 0 ? color.up : color.down} />
              ))}
            </Bar>
          </BarChart>
        </ResponsiveContainer>
      </div>
    </Card>
  );
}
