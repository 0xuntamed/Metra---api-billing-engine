"use client";

import Link from "next/link";
import { useMemo } from "react";
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { axisProps, color, compact, Legend, TooltipBox } from "@/components/chart";
import { Badge, Card, ErrorNote, Field, inputClass, linkClass, Muted, PageTitle, Stat, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { useClock, windowEnding } from "@/components/use-clock";
import { useQueryState } from "@/components/use-query-state";
import { dateTime, formatDuration, percent, rates, shortTime } from "@/lib/format";
import type { IngestStats, Pipeline } from "@/lib/types";

const MINUTE = 60_000;

const ranges: Record<string, { label: string; minutes: number; granularity: "minute" | "hour" | "day" }> = {
  "1h": { label: "Last hour", minutes: 60, granularity: "minute" },
  "24h": { label: "Last 24 hours", minutes: 24 * 60, granularity: "hour" },
  "30d": { label: "Last 30 days", minutes: 30 * 24 * 60, granularity: "day" },
};

const steps = { minute: MINUTE, hour: 60 * MINUTE, day: 24 * 60 * MINUTE };

const POLL_MS = 10_000;

// Lag thresholds for the rollup status badge.
const LAG_WARN_SECONDS = 60;
const LAG_CRITICAL_SECONDS = 600;

type Row = { start: string; accepted: number; duplicate: number; rejected: number; late: number; conflict: number; invalid: number };

const series = [
  { key: "accepted", label: "Accepted", swatch: color.series1 },
  { key: "duplicate", label: "Duplicate", swatch: color.series2 },
  { key: "rejected", label: "Invalid or conflict", swatch: color.series3 },
] as const;

export function HealthView({ range }: { range: string }) {
  const set = useQueryState({ range });
  const r = ranges[range] ?? ranges["24h"];
  const now = useClock(POLL_MS);
  const { from, to, step } = windowEnding(now, r.minutes * MINUTE, steps[r.granularity]);
  const bounds = useMemo(() => ({ from, to, step }), [from, to, step]);
  const stats = useApi<IngestStats>(
    `v1/stats/ingest?granularity=${r.granularity}&from=${new Date(bounds.from).toISOString()}&to=${new Date(bounds.to).toISOString()}`,
    POLL_MS,
  );
  const pipeline = useApi<Pipeline>("v1/stats/pipeline", POLL_MS);

  const rows = useMemo<Row[]>(() => {
    const byStart = new Map((stats.data?.data ?? []).map((b) => [new Date(b.start).getTime(), b]));
    const out: Row[] = [];
    for (let t = bounds.from; t < bounds.to; t += bounds.step) {
      const b = byStart.get(t);
      out.push({
        start: new Date(t).toISOString(),
        accepted: b?.accepted ?? 0,
        duplicate: b?.duplicate ?? 0,
        rejected: (b?.invalid ?? 0) + (b?.conflict ?? 0),
        late: b?.late ?? 0,
        conflict: b?.conflict ?? 0,
        invalid: b?.invalid ?? 0,
      });
    }
    return out;
  }, [stats.data, bounds]);

  const totals = stats.data?.totals;
  const share = totals ? rates(totals) : null;

  return (
    <>
      <PageTitle
        actions={
          <Field label="Range">
            <select className={inputClass} value={range} onChange={(e) => set({ range: e.target.value })}>
              {Object.entries(ranges).map(([k, v]) => (
                <option key={k} value={k}>
                  {v.label}
                </option>
              ))}
            </select>
          </Field>
        }
      >
        Health
      </PageTitle>

      <ErrorNote error={stats.error} />
      <div className="mb-4 grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Stat
          label="Ingest rate"
          value={share ? `${compact(share.received / r.minutes)}/min` : "—"}
          note={share ? `Average over the range · ${share.received.toLocaleString("en")} events received` : undefined}
        />
        <Stat label="Dedup rate" value={share ? percent(share.dedup) : "—"} note="Duplicates of events already stored" />
        <Stat label="Late-event rate" value={share ? percent(share.late) : "—"} note="Accepted for a month that had ended" />
        <Stat
          label="Rejected"
          value={share ? percent(share.rejected) : "—"}
          note={totals ? `${totals.invalid.toLocaleString("en")} invalid, ${totals.conflict.toLocaleString("en")} conflicts` : undefined}
        />
      </div>

      <Card title={`Ingest outcomes per ${r.granularity}`} actions={<Legend items={series.map((s) => ({ label: s.label, swatch: s.swatch }))} />}>
        <div className="h-64">
          <ResponsiveContainer width="100%" height="100%">
            <BarChart data={rows} margin={{ top: 8, right: 8, bottom: 0, left: 0 }} barCategoryGap={2}>
              <CartesianGrid vertical={false} stroke={color.grid} />
              <XAxis dataKey="start" {...axisProps} minTickGap={24} tickFormatter={(v: string) => shortTime(v, r.granularity)} />
              <YAxis {...axisProps} width={48} allowDecimals={false} tickFormatter={(v: number) => compact(v)} />
              <Tooltip
                cursor={{ fill: color.grid, opacity: 0.5 }}
                content={({ active, payload }) => {
                  const row = active ? (payload?.[0]?.payload as Row | undefined) : undefined;
                  return row ? (
                    <TooltipBox
                      title={dateTime(row.start)}
                      rows={[
                        { key: "a", label: "Accepted", value: row.accepted.toLocaleString("en"), swatch: color.series1 },
                        { key: "l", label: "of which late", value: row.late.toLocaleString("en") },
                        { key: "d", label: "Duplicate", value: row.duplicate.toLocaleString("en"), swatch: color.series2 },
                        { key: "i", label: "Invalid", value: row.invalid.toLocaleString("en"), swatch: color.series3 },
                        { key: "c", label: "Conflict", value: row.conflict.toLocaleString("en"), swatch: color.series3 },
                      ]}
                    />
                  ) : null;
                }}
              />
              {series.map((s, i) => (
                <Bar
                  key={s.key}
                  dataKey={s.key}
                  stackId="outcomes"
                  fill={s.swatch}
                  stroke="var(--chart-surface)"
                  strokeWidth={1}
                  radius={i === series.length - 1 ? [4, 4, 0, 0] : 0}
                  isAnimationActive={false}
                />
              ))}
            </BarChart>
          </ResponsiveContainer>
        </div>
      </Card>

      <div className="mt-4 grid items-start gap-4 xl:grid-cols-2">
        <Card title="Rollups">
          <ErrorNote error={pipeline.error} />
          {!pipeline.data ? (
            !pipeline.error && <Muted>Loading…</Muted>
          ) : pipeline.data.meters.length === 0 ? (
            <Muted>No meters yet.</Muted>
          ) : (
            <Table head={["Meter", "Status", "Pending events", "Oldest pending", "Caught up"]}>
              {pipeline.data.meters.map((m) => (
                <tr key={m.meter}>
                  <td className="font-mono text-xs">{m.meter}</td>
                  <td>
                    {m.pending_events === 0 ? (
                      <Badge tone="good">Current</Badge>
                    ) : m.lag_seconds >= LAG_CRITICAL_SECONDS ? (
                      <Badge tone="critical">Behind</Badge>
                    ) : m.lag_seconds >= LAG_WARN_SECONDS ? (
                      <Badge tone="warning">Lagging</Badge>
                    ) : (
                      <Badge tone="info">Catching up</Badge>
                    )}
                  </td>
                  <td className="num">{m.pending_events > 10_000 ? "10,000+" : m.pending_events.toLocaleString("en")}</td>
                  <td className="num">{m.pending_events ? formatDuration(m.lag_seconds) : "—"}</td>
                  <td className="whitespace-nowrap text-xs text-zinc-500">{m.rolled_up_through ? dateTime(m.rolled_up_through) : "Never"}</td>
                </tr>
              ))}
            </Table>
          )}
        </Card>

        <Card title="Reconciliation at finalize">
          {pipeline.data && (
            <>
              <div className="mb-3 flex flex-wrap gap-2 text-sm">
                <Badge tone="good">{pipeline.data.reconciliation.ok_last_30_days} passed</Badge>
                <Badge tone={pipeline.data.reconciliation.mismatch_last_30_days ? "critical" : "neutral"}>
                  {pipeline.data.reconciliation.mismatch_last_30_days} mismatched
                </Badge>
                <span className="text-xs text-zinc-500">in the last 30 days</span>
              </div>
              {pipeline.data.reconciliation.recent.length === 0 ? (
                <Muted>No invoices finalized yet.</Muted>
              ) : (
                <Table head={["Checked", "Customer", "Period", "Outcome"]}>
                  {pipeline.data.reconciliation.recent.map((c) => (
                    <tr key={`${c.invoice_id}-${c.checked_at}`}>
                      <td className="whitespace-nowrap text-xs">{dateTime(c.checked_at)}</td>
                      <td className="font-mono text-xs">{c.customer_id}</td>
                      <td className="num">
                        <Link className={linkClass} href={`/invoices/${c.invoice_id}`}>
                          {c.period}
                        </Link>
                      </td>
                      <td>
                        {c.outcome === "ok" ? <Badge tone="good">Rollups match raw events</Badge> : <Badge tone="critical">Mismatch</Badge>}
                        {c.detail && <div className="mt-1 text-xs text-zinc-500">{c.detail}</div>}
                      </td>
                    </tr>
                  ))}
                </Table>
              )}
            </>
          )}
        </Card>
      </div>
      {pipeline.data && <p className="mt-3 text-xs text-zinc-500">Updated every {POLL_MS / 1000} s · as of {dateTime(pipeline.data.as_of)}</p>}
    </>
  );
}
