// Money in the dashboard is integer minor units, as the API sends it, and
// every calculation here is integer math on bigint (D7). Nothing converts an
// amount to a float, so what the page shows is exactly what was billed.

import exponents from "./currencies.json";

const table: Record<string, number> = exponents;

// Symbols for the common currencies; the rest show their ISO code.
const symbols: Record<string, string> = { USD: "$", EUR: "€", GBP: "£", JPY: "¥" };

const MINUS = "−";

// exponentOf returns the digits of the currency's minor unit: 2 for USD, 0
// for JPY. The table is a copy of internal/money's, kept equal by
// TestWebCurrencyTableMatches.
export function exponentOf(currency: string): number {
  const exp = table[currency];
  if (exp === undefined) {
    throw new Error(`unknown currency ${currency}`);
  }
  return exp;
}

function toBigInt(minor: number | bigint): bigint {
  if (typeof minor === "bigint") {
    return minor;
  }
  if (!Number.isSafeInteger(minor)) {
    throw new Error(`amount ${minor} is not a safe integer number of minor units`);
  }
  return BigInt(minor);
}

function group(digits: string): string {
  return digits.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

// formatMinor writes an amount in minor units in its currency: 1454903 USD is
// "$14,549.03". With signed, a positive amount gets a "+" (for changes).
export function formatMinor(minor: number | bigint, currency: string, opts: { signed?: boolean } = {}): string {
  const exp = exponentOf(currency);
  const v = toBigInt(minor);
  const digits = (v < 0n ? -v : v).toString().padStart(exp + 1, "0");
  const whole = group(digits.slice(0, digits.length - exp));
  const amount = exp > 0 ? `${whole}.${digits.slice(digits.length - exp)}` : whole;
  const symbol = symbols[currency];
  const body = symbol ? `${symbol}${amount}` : `${currency} ${amount}`;
  if (v < 0n) {
    return MINUS + body;
  }
  return opts.signed && v > 0n ? `+${body}` : body;
}

// parseMajor reads typed text such as "49.90" or "1,200" as minor units, or
// returns null if it is not an exact amount in the currency.
export function parseMajor(text: string, currency: string): bigint | null {
  const exp = exponentOf(currency);
  const m = /^(-?)(\d{1,3}(?:,\d{3})+|\d+)(?:\.(\d+))?$/.exec(text.trim());
  if (!m || (m[3] ?? "").length > exp) {
    return null;
  }
  const [, sign, whole, frac = ""] = m;
  const minor = BigInt(whole.replaceAll(",", "") + frac.padEnd(exp, "0"));
  return sign ? -minor : minor;
}

// formatDecimal groups the integer part of an exact decimal string, such as
// a quantity, and keeps every digit after the point.
export function formatDecimal(value: string): string {
  const m = /^(-?)(\d+)(\.\d+)?$/.exec(value);
  if (!m) {
    return value;
  }
  const [, sign, whole, frac = ""] = m;
  return (sign ? MINUS : "") + group(whole) + frac;
}
