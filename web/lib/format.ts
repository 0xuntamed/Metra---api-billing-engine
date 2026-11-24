// Small display helpers. Billing periods and buckets are UTC (section 8), so
// every date shown here is UTC.

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

const pad = (n: number) => String(n).padStart(2, "0");

// months returns n billing periods ("2026-11"), the current UTC month first.
export function months(now: Date, n: number): string[] {
  const out: string[] = [];
  for (let i = 0; i < n; i++) {
    const d = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - i, 1));
    out.push(`${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}`);
  }
  return out;
}

export type Outcomes = { accepted: number; duplicate: number; conflict: number; invalid: number; late: number };

// rates are the health view's shares: dedup and rejected (invalid or
// conflict) of all events received, and late of those accepted.
export function rates(o: Outcomes): { received: number; dedup: number; rejected: number; late: number } {
  const received = o.accepted + o.duplicate + o.conflict + o.invalid;
  return {
    received,
    dedup: received ? o.duplicate / received : 0,
    rejected: received ? (o.conflict + o.invalid) / received : 0,
    late: o.accepted ? o.late / o.accepted : 0,
  };
}

export function percent(r: number): string {
  if (r === 0) {
    return "0%";
  }
  if (r < 0.001) {
    return "<0.1%";
  }
  return `${Number((r * 100).toFixed(1))}%`;
}

export function formatDuration(seconds: number): string {
  if (seconds < 60) {
    return `${seconds} s`;
  }
  if (seconds < 3600) {
    return `${Math.floor(seconds / 60)} min`;
  }
  return `${Math.floor(seconds / 3600)} h`;
}

// shortTime labels a bucket start for its granularity.
export function shortTime(iso: string, granularity: "minute" | "hour" | "day"): string {
  const d = new Date(iso);
  const day = `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}`;
  const clock = `${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;
  return granularity === "minute" ? clock : granularity === "hour" ? `${day} ${clock}` : day;
}

// dateTime writes an instant as "16 Nov 2026, 09:05 UTC".
export function dateTime(iso: string): string {
  const d = new Date(iso);
  return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]} ${d.getUTCFullYear()}, ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())} UTC`;
}

// period writes a period start as "Sep 2026".
export function period(iso: string): string {
  const d = new Date(iso);
  return `${MONTHS[d.getUTCMonth()]} ${d.getUTCFullYear()}`;
}

// changePercent is a change in minor units as a share of the current total,
// to one decimal place, rounded half away from zero in integer math: "+4.9%".
export function changePercent(change: number, current: number): string {
  if (current === 0) {
    return "";
  }
  const abs = (n: bigint) => (n < 0n ? -n : n);
  const c = abs(BigInt(current));
  const permille = (abs(BigInt(change)) * 2000n + c) / (2n * c);
  const sign = permille === 0n ? "" : change > 0 ? "+" : "−";
  return `${sign}${permille / 10n}.${permille % 10n}%`;
}
