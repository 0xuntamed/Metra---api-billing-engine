"use client";

import { useMemo } from "react";
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { axisProps, color, compact, TooltipBox } from "@/components/chart";
import { CustomerPicker } from "@/components/customer-picker";
import { Badge, Card, ErrorNote, Field, inputClass, Muted, PageTitle, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { useClock, windowEnding } from "@/components/use-clock";
import { useQueryState } from "@/components/use-query-state";
import { dateTime, shortTime } from "@/lib/format";
import { formatDecimal } from "@/lib/money";
import type { Entitlement, Meter, Page, UsagePoint } from "@/lib/types";

const HOUR = 3_600_000;

const ranges: Record<string, { label: string; hours: number; granularity: "hour" | "day" }> = {
  "24h": { label: "Last 24 hours", hours: 24, granularity: "hour" },
  "7d": { label: "Last 7 days", hours: 7 * 24, granularity: "hour" },
  "30d": { label: "Last 30 days", hours: 30 * 24, granularity: "day" },
  "90d": { label: "Last 90 days", hours: 90 * 24, granularity: "day" },
};

// LIVE_MS is how often the view reloads, so new events show up as they are
// rolled up (FR-UI-01).
const LIVE_MS = 5_000;

type Row = { start: string; value: number; text: string; events: number };

export function UsageView({ customer, meter, range }: { customer: string; meter: string; range: string }) {
  const set = useQueryState({ customer, meter, range });
  const r = ranges[range] ?? ranges["24h"];
  const meters = useApi<Page<Meter>>("v1/meters");
  const now = useClock(LIVE_MS);
  const { from, to, step } = windowEnding(now, r.hours * HOUR, r.granularity === "hour" ? HOUR : 24 * HOUR);
  const bounds = useMemo(() => ({ from, to, step }), [from, to, step]);

  const ready = customer !== "" && meter !== "";
  const base = `v1/customers/${encodeURIComponent(customer)}`;
  const series = useApi<{ data: UsagePoint[] }>(
    ready
      ? `${base}/usage?meter=${encodeURIComponent(meter)}&granularity=${r.granularity}&from=${new Date(bounds.from).toISOString()}&to=${new Date(bounds.to).toISOString()}`
      : null,
    LIVE_MS,
  );
  const entitlement = useApi<Entitlement>(ready ? `${base}/entitlements/${encodeURIComponent(meter)}` : null, LIVE_MS);

  // Buckets with no events are absent from the API's series; the chart
  // shows them as zero so time stays evenly spaced.
  const rows = useMemo<Row[]>(() => {
    const byStart = new Map((series.data?.data ?? []).map((p) => [new Date(p.start).getTime(), p]));
    const out: Row[] = [];
    for (let t = bounds.from; t < bounds.to; t += bounds.step) {
      const p = byStart.get(t);
      out.push({ start: new Date(t).toISOString(), value: p ? Number(p.value) : 0, text: p ? p.value : "0", events: p?.events ?? 0 });
    }
    return out;
  }, [series.data, bounds]);

  const total = series.data?.data.reduce((n, p) => n + p.events, 0) ?? 0;

  return (
    <>
      <PageTitle
        actions={
          <>
            <CustomerPicker value={customer} onChange={(id) => set({ customer: id })} />
            <Field label="Meter">
              <select className={inputClass} value={meter} onChange={(e) => set({ meter: e.target.value })}>
                <option value="">Choose a meter</option>
                {meters.data?.data.map((m) => (
                  <option key={m.key} value={m.key}>
                    {m.key} ({m.aggregation})
                  </option>
                ))}
              </select>
            </Field>
            <Field label="Range">
              <select className={inputClass} value={range} onChange={(e) => set({ range: e.target.value })}>
                {Object.entries(ranges).map(([k, v]) => (
                  <option key={k} value={k}>
                    {v.label}
                  </option>
                ))}
              </select>
            </Field>
          </>
        }
      >
        Usage
      </PageTitle>

      {!ready ? (
        <Muted>Choose a customer and a meter to see their usage.</Muted>
      ) : (
        <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_18rem]">
          <Card
            title={`${meter} per ${r.granularity}`}
            actions={
              <span className="flex items-center gap-2 text-xs text-zinc-500">
                <span className="relative flex size-2" aria-hidden="true">
                  <span className="absolute inline-flex size-full animate-ping rounded-full bg-green-500 opacity-60 motion-reduce:animate-none" />
                  <span className="relative inline-flex size-2 rounded-full bg-green-600" />
                </span>
                Live, every {LIVE_MS / 1000} s · {total.toLocaleString("en")} events
              </span>
            }
          >
            <ErrorNote error={series.error} />
            <div className="h-72">
              <ResponsiveContainer width="100%" height="100%">
                <BarChart data={rows} margin={{ top: 8, right: 8, bottom: 0, left: 0 }} barCategoryGap={2}>
                  <CartesianGrid vertical={false} stroke={color.grid} />
                  <XAxis dataKey="start" {...axisProps} minTickGap={24} tickFormatter={(v: string) => shortTime(v, r.granularity)} />
                  <YAxis {...axisProps} width={48} tickFormatter={(v: number) => compact(v)} allowDecimals={false} />
                  <Tooltip
                    cursor={{ fill: color.grid, opacity: 0.5 }}
                    content={({ active, payload }) => {
                      const row = active ? (payload?.[0]?.payload as Row | undefined) : undefined;
                      return row ? (
                        <TooltipBox
                          title={dateTime(row.start)}
                          rows={[
                            { key: "v", label: meter, value: formatDecimal(row.text), swatch: color.series1 },
                            { key: "e", label: "Events", value: row.events.toLocaleString("en") },
                          ]}
                        />
                      ) : null;
                    }}
                  />
                  <Bar dataKey="value" fill={color.series1} radius={[4, 4, 0, 0]} isAnimationActive={false} />
                </BarChart>
              </ResponsiveContainer>
            </div>
            <details className="mt-3 text-sm">
              <summary className="cursor-pointer text-xs text-zinc-500">Show as a table</summary>
              <div className="mt-2 max-h-64 overflow-y-auto">
                <Table head={["Start (UTC)", meter, "Events"]}>
                  {rows
                    .filter((row) => row.events > 0)
                    .map((row) => (
                      <tr key={row.start}>
                        <td>{dateTime(row.start)}</td>
                        <td className="num">{formatDecimal(row.text)}</td>
                        <td className="num">{row.events.toLocaleString("en")}</td>
                      </tr>
                    ))}
                </Table>
              </div>
            </details>
          </Card>
          <EntitlementCard data={entitlement.data} error={entitlement.error} />
        </div>
      )}
    </>
  );
}

function EntitlementCard({ data, error }: { data?: Entitlement; error?: Error }) {
  if (error) {
    return (
      <Card title="This month">
        <ErrorNote error={error} />
      </Card>
    );
  }
  if (!data) {
    return (
      <Card title="This month">
        <Muted>Loading…</Muted>
      </Card>
    );
  }
  const limit = data.hard_limit ?? data.soft_limit;
  // The bar is a picture of used/limit; the numbers beside it are exact.
  const share = limit && Number(limit) > 0 ? Math.min(1, Number(data.used) / Number(limit)) : null;
  return (
    <Card title="This month">
      <div className="text-xs text-zinc-500">Used</div>
      <div className="num text-2xl font-semibold tracking-tight">{formatDecimal(data.used)}</div>
      {share !== null && (
        <div className="mt-3 h-2 overflow-hidden rounded-full bg-zinc-200 dark:bg-zinc-800" role="img" aria-label={`${Math.round(share * 100)}% of the limit`}>
          <div className="h-full rounded-full" style={{ width: `${share * 100}%`, background: color.series1 }} />
        </div>
      )}
      <dl className="mt-3 grid grid-cols-2 gap-y-1 text-sm">
        <dt className="text-zinc-500">Soft limit</dt>
        <dd className="num text-right">{data.soft_limit ? formatDecimal(data.soft_limit) : "None"}</dd>
        <dt className="text-zinc-500">Hard limit</dt>
        <dd className="num text-right">{data.hard_limit ? formatDecimal(data.hard_limit) : "None"}</dd>
        <dt className="text-zinc-500">Remaining</dt>
        <dd className="num text-right">{data.remaining ? formatDecimal(data.remaining) : "Unlimited"}</dd>
      </dl>
      <div className="mt-3 flex flex-wrap gap-2">
        {data.hard_reached ? (
          <Badge tone="critical">Hard limit reached</Badge>
        ) : data.soft_reached ? (
          <Badge tone="warning">Soft limit reached</Badge>
        ) : (
          <Badge tone="good">Within limits</Badge>
        )}
      </div>
      <p className="mt-3 text-xs text-zinc-500">As of {dateTime(data.as_of)}</p>
    </Card>
  );
}
