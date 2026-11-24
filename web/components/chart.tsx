"use client";

import type { ReactNode } from "react";

// Chart roles as CSS variables (see globals.css), so light and dark each use
// their own validated steps.
export const color = {
  series1: "var(--series-1)",
  series2: "var(--series-2)",
  series3: "var(--series-3)",
  up: "var(--diverging-up)",
  down: "var(--diverging-down)",
  grid: "var(--chart-grid)",
  axis: "var(--chart-axis)",
};

export const axisProps = {
  stroke: color.axis,
  tick: { fill: color.axis, fontSize: 11 },
  tickLine: false,
  axisLine: false,
} as const;

// TooltipBox is the hover card every chart uses: a title and label/value
// rows, text in ink colors with a colored key beside each.
export function TooltipBox({ title, rows }: { title: ReactNode; rows: { key: string; label: string; value: ReactNode; swatch?: string }[] }) {
  return (
    <div className="rounded-md border border-zinc-200 bg-white px-3 py-2 text-xs shadow-sm dark:border-zinc-700 dark:bg-zinc-900">
      <div className="mb-1 font-medium">{title}</div>
      {rows.map((r) => (
        <div key={r.key} className="flex items-center gap-2">
          {r.swatch && <span className="inline-block size-2 rounded-sm" style={{ background: r.swatch }} aria-hidden="true" />}
          <span className="text-zinc-500">{r.label}</span>
          <span className="num ml-auto pl-3 font-medium">{r.value}</span>
        </div>
      ))}
    </div>
  );
}

export function Legend({ items }: { items: { label: string; swatch: string }[] }) {
  return (
    <ul className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-zinc-600 dark:text-zinc-400">
      {items.map((i) => (
        <li key={i.label} className="flex items-center gap-1.5">
          <span className="inline-block size-2.5 rounded-sm" style={{ background: i.swatch }} aria-hidden="true" />
          {i.label}
        </li>
      ))}
    </ul>
  );
}

// compact shortens an axis number: 1,450,000 is "1.45M".
export function compact(n: number): string {
  return new Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 2 }).format(n);
}
