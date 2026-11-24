import { describe, expect, it } from "vitest";
import { blankComponent, fromVersion, meteredKeys, toBody } from "./plan-form";
import type { Version } from "./types";

const version: Version = {
  id: "v1",
  plan: "pro",
  version: 1,
  status: "published",
  minimum_commit: "100",
  created_at: "2026-08-01T00:00:00Z",
  published_at: "2026-08-01T00:00:00Z",
  components: [
    { id: "c1", name: "Platform fee", model: "flat", amount: "49" },
    {
      id: "c2",
      name: "Tokens",
      model: "graduated",
      meter: "tokens",
      included: "1000",
      tiers: [
        { up_to: "1000000", unit_price: "0.002" },
        { up_to: null, unit_price: "0.001" },
      ],
    },
    { id: "c3", name: "Calls", model: "per_unit", meter: "calls", unit_price: "0.01" },
  ],
  limits: [{ meter: "tokens", soft_limit: "5000000", hard_limit: null }],
};

describe("plan form", () => {
  it("round trips a version into the body that creates the next one", () => {
    expect(toBody(fromVersion(version))).toEqual({
      minimum_commit: "100",
      components: [
        { name: "Platform fee", model: "flat", amount: "49" },
        {
          name: "Tokens",
          model: "graduated",
          meter: "tokens",
          included: "1000",
          tiers: [
            { up_to: "1000000", unit_price: "0.002" },
            { up_to: null, unit_price: "0.001" },
          ],
        },
        { name: "Calls", model: "per_unit", meter: "calls", unit_price: "0.01" },
      ],
      limits: [{ meter: "tokens", soft_limit: "5000000", hard_limit: null }],
    });
  });

  it("sends only the fields of each model, trimmed, with no commit when blank", () => {
    const form = fromVersion(version);
    form.minimum_commit = "  ";
    form.components = [
      { ...blankComponent("volume"), name: " Seats ", meter: "seats", included: "", tiers: [{ up_to: " ", unit_price: " 5 " }], amount: "9" },
    ];
    expect(toBody(form)).toEqual({
      minimum_commit: null,
      components: [{ name: "Seats", model: "volume", meter: "seats", tiers: [{ up_to: null, unit_price: "5" }] }],
      limits: version.limits,
    });
  });

  it("lists each metered key once, in order", () => {
    const form = fromVersion(version);
    form.components.push({ ...blankComponent("per_unit"), meter: "tokens" });
    expect(meteredKeys(form)).toEqual(["tokens", "calls"]);
  });
});
