// The Metra API's JSON, as the dashboard reads it. Money is integer minor
// units; quantities and prices are exact decimal strings.

export type Page<T> = { data: T[]; next_cursor?: string | null };

export type Customer = { id: string; external_id: string; name: string; created_at: string };

export type Meter = {
  id: string;
  key: string;
  event_type: string;
  aggregation: "count" | "sum" | "max" | "unique_count";
  value_property: string | null;
  created_at: string;
};

export type Model = "flat" | "per_unit" | "graduated" | "volume";

export type Tier = { up_to: string | null; unit_price: string };

export type Component = {
  id?: string;
  name: string;
  model: Model;
  meter?: string;
  amount?: string;
  unit_price?: string;
  included?: string;
  tiers?: Tier[];
};

export type Limit = { meter: string; soft_limit: string | null; hard_limit: string | null };

export type Version = {
  id: string;
  plan: string;
  version: number;
  status: "draft" | "published";
  minimum_commit: string | null;
  created_at: string;
  published_at: string | null;
  components: Component[];
  limits: Limit[];
};

export type Plan = { id: string; key: string; name: string; created_at: string; versions: Version[] };

export type Step = { name: string; detail: string; value: string };

export type PreviewLine = {
  component_id: string | null;
  kind: "usage" | "flat" | "minimum";
  description: string;
  meter_key: string | null;
  quantity: string;
  amount_minor: number;
  steps: Step[];
};

export type Preview = { currency: string; total_minor: number; lines: PreviewLine[] };

export type UsagePoint = { start: string; value: string; events: number };

export type Entitlement = {
  meter: string;
  aggregation: string;
  period_start: string;
  period_end: string;
  used: string;
  soft_limit: string | null;
  hard_limit: string | null;
  remaining: string | null;
  soft_reached: boolean;
  hard_reached: boolean;
  as_of: string;
};

export type InvoiceSummary = {
  id: string;
  period_start: string;
  period_end: string;
  status: "draft" | "finalized";
  voided: boolean;
  currency: string;
  total_minor: number;
  content_hash: string;
  created_at: string;
  finalized_at: string | null;
};

export type InvoiceLine = {
  id: string;
  position: number;
  kind: string;
  description: string;
  part_start: string;
  part_end: string;
  plan_version_id: string;
  component_id: string | null;
  meter_key: string | null;
  quantity: string;
  prior_quantity: string | null;
  amount_minor: number;
  adjusts_invoice_id: string | null;
};

export type Invoice = InvoiceSummary & {
  customer_id: string;
  cutoff_at: string;
  updated_at: string;
  void: { voided_at: string; reason: string } | null;
  lines: InvoiceLine[];
};

export type ExplainEvent = {
  id: string;
  event_id: string;
  event_type: string;
  occurred_at: string;
  ingested_at: string;
  properties: Record<string, unknown>;
};

export type Explain = {
  line: InvoiceLine;
  steps: Step[];
  check: { aggregation: string; quantity: string; recomputed: string; matches: boolean } | null;
  events: ExplainEvent[];
  next_cursor: string | null;
};

export type Simulation = {
  id: string;
  period: string;
  plan: string;
  version: number;
  candidate_version_id: string;
  currency: string;
  customer_ids: string[] | null;
  status: "queued" | "running" | "succeeded" | "failed";
  attempts: number;
  cutoff_at: string | null;
  error_code: string | null;
  customers: number | null;
  skipped: number | null;
  current_total_minor: number | null;
  simulated_total_minor: number | null;
  change_minor: number | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
};

export type SimulationResult = {
  customer_id: string;
  basis: "finalized" | "draft";
  invoice_id: string | null;
  cutoff_at: string;
  current_total_minor: number;
  simulated_total_minor: number;
  diff_minor: number;
};

export type SimulationDetail = Simulation & { results: SimulationResult[]; next_cursor: string | null };

export type IngestBucket = {
  start: string;
  accepted: number;
  duplicate: number;
  conflict: number;
  invalid: number;
  late: number;
};

export type IngestStats = {
  granularity: string;
  from: string;
  to: string;
  data: IngestBucket[];
  totals: Omit<IngestBucket, "start">;
};

export type MeterLag = { meter: string; rolled_up_through: string | null; pending_events: number; lag_seconds: number };

export type Check = {
  invoice_id: string;
  customer_id: string;
  period: string;
  cutoff_at: string;
  outcome: "ok" | "mismatch";
  detail: string | null;
  checked_at: string;
};

export type Pipeline = {
  as_of: string;
  meters: MeterLag[];
  reconciliation: { ok_last_30_days: number; mismatch_last_30_days: number; recent: Check[] };
};
