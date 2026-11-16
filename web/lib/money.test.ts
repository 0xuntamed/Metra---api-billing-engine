import { describe, expect, it } from "vitest";
import { exponentOf, formatDecimal, formatMinor, parseMajor } from "./money";

describe("formatMinor", () => {
  it("uses the currency's minor unit", () => {
    expect(formatMinor(1_454_903, "USD")).toBe("$14,549.03");
    expect(formatMinor(5, "USD")).toBe("$0.05");
    expect(formatMinor(0, "EUR")).toBe("€0.00");
    expect(formatMinor(1_200, "JPY")).toBe("¥1,200");
    expect(formatMinor(1_234_567, "BHD")).toBe("BHD 1,234.567");
  });

  it("writes negatives with a minus sign, and signs a change on request", () => {
    expect(formatMinor(-249_000, "USD")).toBe("−$2,490.00");
    expect(formatMinor(-249_000, "USD", { signed: true })).toBe("−$2,490.00");
    expect(formatMinor(4_900, "USD", { signed: true })).toBe("+$49.00");
    expect(formatMinor(0, "USD", { signed: true })).toBe("$0.00");
  });

  it("is exact past 2^53 when given a bigint", () => {
    expect(formatMinor(9_223_372_036_854_775_807n, "USD")).toBe("$92,233,720,368,547,758.07");
    expect(formatMinor(-9_223_372_036_854_775_808n, "JPY")).toBe("−¥9,223,372,036,854,775,808");
  });

  it("refuses numbers that are not safe integers", () => {
    expect(() => formatMinor(1.5, "USD")).toThrow();
    expect(() => formatMinor(2 ** 53, "USD")).toThrow();
    expect(() => formatMinor(Number.NaN, "USD")).toThrow();
  });

  it("refuses an unknown currency", () => {
    expect(() => formatMinor(1, "XXX")).toThrow();
    expect(() => exponentOf("usd")).toThrow();
  });
});

describe("parseMajor", () => {
  it("parses exact decimal text into minor units", () => {
    expect(parseMajor("49", "USD")).toBe(4_900n);
    expect(parseMajor("49.9", "USD")).toBe(4_990n);
    expect(parseMajor("0.05", "USD")).toBe(5n);
    expect(parseMajor(" 1,200 ", "JPY")).toBe(1_200n);
    expect(parseMajor("-2.5", "USD")).toBe(-250n);
    expect(parseMajor("0.1", "USD")).toBe(10n);
  });

  it("rejects text that is not an amount in that currency", () => {
    for (const bad of ["", "abc", "1.234", "1e3", "1.", ".5x", "--1", "1,2.3.4"]) {
      expect(parseMajor(bad, "USD"), bad).toBeNull();
    }
    expect(parseMajor("1.5", "JPY")).toBeNull();
  });
});

describe("formatDecimal", () => {
  it("groups the integer part of a decimal string and keeps every digit", () => {
    expect(formatDecimal("1450000")).toBe("1,450,000");
    expect(formatDecimal("1450000.000000000001")).toBe("1,450,000.000000000001");
    expect(formatDecimal("-12345.5")).toBe("−12,345.5");
    expect(formatDecimal("0")).toBe("0");
  });

  it("returns text that is not a decimal unchanged", () => {
    expect(formatDecimal("n/a")).toBe("n/a");
  });
});
