"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useState } from "react";
import { buttonClass, Card, ErrorNote, Field, inputClass, linkClass, Muted, PageTitle, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { api } from "@/lib/api";
import { dateTime, months } from "@/lib/format";
import { formatMinor } from "@/lib/money";
import type { Customer, Page, Plan, Simulation } from "@/lib/types";
import { SimulationStatus } from "./simulation-status";

// The list reloads while any simulation is still queued or running.
const POLL_MS = 3_000;

export function SimulationList({ plan, version }: { plan: string; version: string }) {
  const sims = useApi<Page<Simulation>>("v1/simulations?limit=50", POLL_MS);
  return (
    <>
      <PageTitle>Simulations</PageTitle>
      <div className="grid items-start gap-4 lg:grid-cols-[22rem_minmax(0,1fr)]">
        <CreateForm initialPlan={plan} initialVersion={version} />
        <Card title="Recent simulations">
          <ErrorNote error={sims.error} />
          {!sims.data ? (
            !sims.error && <Muted>Loading…</Muted>
          ) : sims.data.data.length === 0 ? (
            <Muted>No simulations yet.</Muted>
          ) : (
            <Table head={["Candidate", "Period", "Status", "Customers", "Change", "Created"]}>
              {sims.data.data.map((s) => (
                <tr key={s.id}>
                  <td>
                    <Link className={linkClass} href={`/simulations/${s.id}`}>
                      {s.plan} v{s.version}
                    </Link>
                  </td>
                  <td className="num">{s.period}</td>
                  <td>
                    <SimulationStatus status={s.status} errorCode={s.error_code} />
                  </td>
                  <td className="num">{s.customers ?? (s.customer_ids ? s.customer_ids.length : "All")}</td>
                  <td className="num">{s.change_minor !== null ? formatMinor(s.change_minor, s.currency, { signed: true }) : "—"}</td>
                  <td className="whitespace-nowrap text-zinc-500">{dateTime(s.created_at)}</td>
                </tr>
              ))}
            </Table>
          )}
        </Card>
      </div>
    </>
  );
}

function CreateForm({ initialPlan, initialVersion }: { initialPlan: string; initialVersion: string }) {
  const router = useRouter();
  const plans = useApi<{ data: Plan[] }>("v1/plans");
  const customers = useApi<Page<Customer>>("v1/customers?limit=1000");
  const [periods] = useState(() => months(new Date(), 13));
  const [period, setPeriod] = useState(periods[1]);
  const [planKey, setPlanKey] = useState(initialPlan);
  const [version, setVersion] = useState(initialVersion);
  const [scope, setScope] = useState<"all" | "some">("all");
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const selectedPlan = plans.data?.data.find((p) => p.key === planKey);

  async function create() {
    setBusy(true);
    setError(null);
    try {
      const sim = await api<Simulation>("v1/simulations", {
        method: "POST",
        body: { period, plan: planKey, version: Number(version), ...(scope === "some" ? { customer_ids: [...chosen] } : {}) },
      });
      router.push(`/simulations/${sim.id}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setBusy(false);
    }
  }

  return (
    <Card title="Simulate a candidate plan">
      <div className="space-y-3">
        <Field label="Plan">
          <select
            className={inputClass}
            value={planKey}
            onChange={(e) => {
              setPlanKey(e.target.value);
              setVersion("");
            }}
          >
            <option value="">Choose a plan</option>
            {plans.data?.data.map((p) => (
              <option key={p.key} value={p.key}>
                {p.name} ({p.key})
              </option>
            ))}
          </select>
        </Field>
        <Field label="Candidate version">
          <select className={inputClass} value={version} onChange={(e) => setVersion(e.target.value)} disabled={!selectedPlan}>
            <option value="">Choose a version</option>
            {selectedPlan?.versions.map((v) => (
              <option key={v.id} value={v.version}>
                v{v.version} ({v.status})
              </option>
            ))}
          </select>
        </Field>
        <Field label="Period">
          <select className={inputClass} value={period} onChange={(e) => setPeriod(e.target.value)}>
            {periods.map((m) => (
              <option key={m} value={m}>
                {m}
              </option>
            ))}
          </select>
        </Field>
        <fieldset className="space-y-1 text-sm">
          <legend className="mb-1 text-xs font-medium text-zinc-600 dark:text-zinc-400">Customers</legend>
          <label className="flex items-center gap-2">
            <input type="radio" name="scope" checked={scope === "all"} onChange={() => setScope("all")} />
            Everyone with a subscription in the period
          </label>
          <label className="flex items-center gap-2">
            <input type="radio" name="scope" checked={scope === "some"} onChange={() => setScope("some")} />
            Only these:
          </label>
          {scope === "some" && (
            <div className="ml-6 max-h-40 space-y-1 overflow-y-auto">
              {customers.data?.data.map((c) => (
                <label key={c.external_id} className="flex items-center gap-2">
                  <input
                    type="checkbox"
                    checked={chosen.has(c.external_id)}
                    onChange={(e) =>
                      setChosen((s) => {
                        const next = new Set(s);
                        if (e.target.checked) {
                          next.add(c.external_id);
                        } else {
                          next.delete(c.external_id);
                        }
                        return next;
                      })
                    }
                  />
                  <span className="font-mono text-xs">{c.external_id}</span>
                  {c.name && <span className="text-xs text-zinc-500">{c.name}</span>}
                </label>
              ))}
            </div>
          )}
        </fieldset>
        <button
          type="button"
          className={buttonClass}
          disabled={busy || !planKey || !version || (scope === "some" && chosen.size === 0)}
          onClick={create}
        >
          {busy ? "Queuing…" : "Run simulation"}
        </button>
        <ErrorNote error={error} />
        <p className="text-xs text-zinc-500">Re-rates the period&apos;s usage under the candidate. Nothing is billed or changed.</p>
      </div>
    </Card>
  );
}
