// The plan editor's state: every field is the text the user typed, so
// prices stay exact decimal strings from the input box to the API. The API
// validates; this only shapes the body.

import type { Component, Limit, Model, Tier, Version } from "./types";

export type TierDraft = { up_to: string; unit_price: string };

export type ComponentDraft = {
  name: string;
  model: Model;
  meter: string;
  amount: string;
  unit_price: string;
  included: string;
  tiers: TierDraft[];
};

export type PlanForm = { minimum_commit: string; components: ComponentDraft[]; limits: Limit[] };

export type VersionBody = { minimum_commit: string | null; components: Component[]; limits: Limit[] };

export function blankComponent(model: Model): ComponentDraft {
  return {
    name: "",
    model,
    meter: "",
    amount: "",
    unit_price: "",
    included: "",
    tiers: [
      { up_to: "1000", unit_price: "" },
      { up_to: "", unit_price: "" },
    ],
  };
}

export function fromVersion(v: Version): PlanForm {
  return {
    minimum_commit: v.minimum_commit ?? "",
    components: v.components.map((c) => ({
      name: c.name,
      model: c.model,
      meter: c.meter ?? "",
      amount: c.amount ?? "",
      unit_price: c.unit_price ?? "",
      included: c.included ?? "",
      tiers: (c.tiers ?? []).map((t) => ({ up_to: t.up_to ?? "", unit_price: t.unit_price })),
    })),
    limits: v.limits,
  };
}

const metered = (m: Model) => m !== "flat";

// toBody is the request body for POST /v1/plans/{key}/versions; with usage
// added, it is also the body for POST /v1/price-preview.
export function toBody(f: PlanForm): VersionBody {
  return {
    minimum_commit: f.minimum_commit.trim() || null,
    components: f.components.map((c) => {
      const out: Component = { name: c.name.trim(), model: c.model };
      if (c.model === "flat") {
        out.amount = c.amount.trim();
        return out;
      }
      out.meter = c.meter.trim();
      if (c.included.trim()) {
        out.included = c.included.trim();
      }
      if (c.model === "per_unit") {
        out.unit_price = c.unit_price.trim();
      } else {
        out.tiers = c.tiers.map((t): Tier => ({ up_to: t.up_to.trim() || null, unit_price: t.unit_price.trim() }));
      }
      return out;
    }),
    limits: f.limits,
  };
}

// meteredKeys are the meters the form prices, each once, for the preview's
// usage sliders.
export function meteredKeys(f: PlanForm): string[] {
  return [...new Set(f.components.filter((c) => metered(c.model) && c.meter.trim()).map((c) => c.meter.trim()))];
}
