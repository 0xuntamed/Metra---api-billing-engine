// param reads one string search param; a missing or repeated one is "".
export function param(v: string | string[] | undefined): string {
  return typeof v === "string" ? v : "";
}
