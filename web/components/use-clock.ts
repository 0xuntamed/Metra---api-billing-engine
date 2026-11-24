"use client";

import { useEffect, useState } from "react";

// useClock returns the time in ms, updated every intervalMs, so a live view's
// time window slides forward while the page is open.
export function useClock(intervalMs: number): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(t);
  }, [intervalMs]);
  return now;
}

// windowEnding returns [from, to) covering span ms and ending at the next
// whole step, so a request built from it only changes once per step.
export function windowEnding(now: number, span: number, step: number): { from: number; to: number; step: number } {
  const to = Math.ceil((now + 1) / step) * step;
  return { from: to - span, to, step };
}
