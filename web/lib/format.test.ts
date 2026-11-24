import { describe, expect, it } from "vitest";
import { changePercent, formatDuration, months, percent, rates, shortTime } from "./format";

describe("months", () => {
  it("lists the current month first, then earlier ones, in UTC", () => {
    expect(months(new Date("2026-01-31T23:30:00-05:00"), 4)).toEqual(["2026-02", "2026-01", "2025-12", "2025-11"]);
  });
});

describe("rates", () => {
  it("shares out the outcomes of every event received", () => {
    const r = rates({ accepted: 90, duplicate: 6, conflict: 1, invalid: 3, late: 9 });
    expect(r.received).toBe(100);
    expect(r.dedup).toBeCloseTo(0.06);
    expect(r.rejected).toBeCloseTo(0.04);
    expect(r.late).toBeCloseTo(0.1, 5);
  });

  it("is zero, not NaN, with no traffic", () => {
    expect(rates({ accepted: 0, duplicate: 0, conflict: 0, invalid: 0, late: 0 })).toEqual({ received: 0, dedup: 0, rejected: 0, late: 0 });
  });
});

describe("percent", () => {
  it("keeps small rates visible", () => {
    expect(percent(0)).toBe("0%");
    expect(percent(0.0004)).toBe("<0.1%");
    expect(percent(0.0612)).toBe("6.1%");
    expect(percent(1)).toBe("100%");
  });
});

describe("formatDuration", () => {
  it("writes the largest unit that fits", () => {
    expect(formatDuration(0)).toBe("0 s");
    expect(formatDuration(42)).toBe("42 s");
    expect(formatDuration(125)).toBe("2 min");
    expect(formatDuration(7_300)).toBe("2 h");
  });
});

describe("shortTime", () => {
  it("labels by the granularity, in UTC", () => {
    expect(shortTime("2026-11-16T09:05:00Z", "minute")).toBe("09:05");
    expect(shortTime("2026-11-16T09:00:00Z", "hour")).toBe("16 Nov 09:00");
    expect(shortTime("2026-11-16T00:00:00Z", "day")).toBe("16 Nov");
  });
});

describe("changePercent", () => {
  it("rounds half away from zero on both sides", () => {
    expect(changePercent(-249_000, 1_454_900)).toBe("−17.1%");
    expect(changePercent(249_000, 1_454_900)).toBe("+17.1%");
    expect(changePercent(5, 1_000)).toBe("+0.5%");
    expect(changePercent(-5, 10_000)).toBe("−0.1%");
    expect(changePercent(-4, 10_000)).toBe("0.0%");
    expect(changePercent(0, 100)).toBe("0.0%");
  });

  it("is empty with nothing billed before", () => {
    expect(changePercent(100, 0)).toBe("");
  });
});
