"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useMemo, useState } from "react";
import { Badge, buttonClass, Card, ErrorNote, Field, inputClass, linkClass, Muted, PageTitle, secondaryButtonClass } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { api, ApiError } from "@/lib/api";
import { formatDecimal, formatMinor } from "@/lib/money";
import { blankComponent, type ComponentDraft, fromVersion, meteredKeys, type PlanForm, toBody } from "@/lib/plan-form";
import type { Meter, Model, Page, Preview, Version } from "@/lib/types";

const models: { value: Model; label: string }[] = [
  { value: "flat", label: "Flat fee" },
  { value: "per_unit", label: "Per unit" },
  { value: "graduated", label: "Graduated tiers" },
  { value: "volume", label: "Volume tiers" },
];

const scales = [1_000, 10_000, 100_000, 1_000_000, 10_000_000, 100_000_000];

// PREVIEW_DELAY_MS waits for the slider to settle before asking the API.
const PREVIEW_DELAY_MS = 250;

export function VersionEditor({ planKey, from }: { planKey: string; from: number | null }) {
  const base = useApi<Version>(from ? `v1/plans/${encodeURIComponent(planKey)}/versions/${from}` : null);
  if (from && !base.data) {
    return (
      <>
        <PageTitle>New version of {planKey}</PageTitle>
        {base.error ? <ErrorNote error={base.error} /> : <Muted>Loading v{from}…</Muted>}
      </>
    );
  }
  const start: PlanForm = base.data ? fromVersion(base.data) : { minimum_commit: "", components: [blankComponent("flat")], limits: [] };
  return <Editor key={base.data?.id ?? "blank"} planKey={planKey} from={from} start={start} />;
}

function Editor({ planKey, from, start }: { planKey: string; from: number | null; start: PlanForm }) {
  const router = useRouter();
  const meters = useApi<Page<Meter>>("v1/meters");
  const [form, setForm] = useState<PlanForm>(start);
  const [usage, setUsage] = useState<Record<string, string>>({});
  const [scale, setScale] = useState<Record<string, number>>({});
  const [preview, setPreview] = useState<{ data?: Preview; error?: string }>({});
  const [saved, setSaved] = useState<Version | null>(null);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);

  const keys = meteredKeys(form);
  const body = useMemo(() => toBody(form), [form]);
  const usageBody = useMemo(() => Object.fromEntries(keys.map((k) => [k, usage[k] || "0"])), [keys, usage]);
  const request = JSON.stringify({ minimum_commit: body.minimum_commit, components: body.components, usage: usageBody });

  // The live preview: the API prices the edited version with the rating
  // library, so the number shown is the number an invoice would show
  // (FR-UI-02, FR-SIM-04).
  useEffect(() => {
    const ctl = new AbortController();
    const timer = setTimeout(() => {
      api<Preview>("v1/price-preview", { method: "POST", body: JSON.parse(request), signal: ctl.signal })
        .then((data) => setPreview({ data }))
        .catch((e: unknown) => {
          if (!ctl.signal.aborted) {
            setPreview((p) => ({ data: p.data, error: e instanceof Error ? e.message : String(e) }));
          }
        });
    }, PREVIEW_DELAY_MS);
    return () => {
      clearTimeout(timer);
      ctl.abort();
    };
  }, [request]);

  const update = (i: number, change: Partial<ComponentDraft>) =>
    setForm((f) => ({ ...f, components: f.components.map((c, j) => (j === i ? { ...c, ...change } : c)) }));

  async function save() {
    setSaving(true);
    setSaveError(null);
    try {
      setSaved(await api<Version>(`v1/plans/${encodeURIComponent(planKey)}/versions`, { method: "POST", body }));
    } catch (e) {
      setSaveError(e instanceof ApiError ? e.message : String(e));
    } finally {
      setSaving(false);
    }
  }

  async function publish(v: Version) {
    setSaving(true);
    setSaveError(null);
    try {
      await api(`v1/plans/${encodeURIComponent(planKey)}/versions/${v.version}/publish`, { method: "POST" });
      router.push("/plans");
    } catch (e) {
      setSaveError(e instanceof ApiError ? e.message : String(e));
      setSaving(false);
    }
  }

  return (
    <>
      <PageTitle>
        New version of <span className="font-mono">{planKey}</span>
        {from && <span className="ml-2 text-sm font-normal text-zinc-500">starting from v{from}</span>}
      </PageTitle>

      <div className="grid items-start gap-4 lg:grid-cols-[minmax(0,1fr)_24rem]">
        <div className="space-y-4">
          {form.components.map((c, i) => (
            <Card
              key={i}
              title={`Component ${i + 1}`}
              actions={
                form.components.length > 1 && (
                  <button type="button" className={linkClass} onClick={() => setForm((f) => ({ ...f, components: f.components.filter((_, j) => j !== i) }))}>
                    Remove
                  </button>
                )
              }
            >
              <div className="grid gap-3 sm:grid-cols-3">
                <Field label="Name">
                  <input className={inputClass} value={c.name} onChange={(e) => update(i, { name: e.target.value })} />
                </Field>
                <Field label="Model">
                  <select className={inputClass} value={c.model} onChange={(e) => update(i, { model: e.target.value as Model })}>
                    {models.map((m) => (
                      <option key={m.value} value={m.value}>
                        {m.label}
                      </option>
                    ))}
                  </select>
                </Field>
                {c.model !== "flat" && (
                  <Field label="Meter">
                    <select className={inputClass} value={c.meter} onChange={(e) => update(i, { meter: e.target.value })}>
                      <option value="">Choose a meter</option>
                      {meters.data?.data.map((m) => (
                        <option key={m.key} value={m.key}>
                          {m.key}
                        </option>
                      ))}
                    </select>
                  </Field>
                )}
                {c.model === "flat" && (
                  <Field label="Amount per month">
                    <input className={`${inputClass} num`} inputMode="decimal" value={c.amount} onChange={(e) => update(i, { amount: e.target.value })} />
                  </Field>
                )}
                {c.model === "per_unit" && (
                  <Field label="Unit price">
                    <input className={`${inputClass} num`} inputMode="decimal" value={c.unit_price} onChange={(e) => update(i, { unit_price: e.target.value })} />
                  </Field>
                )}
                {c.model !== "flat" && (
                  <Field label="Included per month">
                    <input className={`${inputClass} num`} inputMode="decimal" placeholder="0" value={c.included} onChange={(e) => update(i, { included: e.target.value })} />
                  </Field>
                )}
              </div>
              {(c.model === "graduated" || c.model === "volume") && (
                <TierEditor component={c} onChange={(tiers) => update(i, { tiers })} />
              )}
            </Card>
          ))}

          <div className="flex flex-wrap items-end gap-3">
            <button type="button" className={secondaryButtonClass} onClick={() => setForm((f) => ({ ...f, components: [...f.components, blankComponent("per_unit")] }))}>
              Add component
            </button>
            <Field label="Minimum commit per month">
              <input
                className={`${inputClass} num w-40`}
                inputMode="decimal"
                placeholder="None"
                value={form.minimum_commit}
                onChange={(e) => setForm((f) => ({ ...f, minimum_commit: e.target.value }))}
              />
            </Field>
          </div>

          {form.limits.length > 0 && (
            <p className="text-xs text-zinc-500">
              Limits carried over from v{from}: {form.limits.map((l) => `${l.meter} (soft ${l.soft_limit ?? "none"}, hard ${l.hard_limit ?? "none"})`).join("; ")}.
            </p>
          )}

          <div className="flex flex-wrap items-center gap-3 border-t border-zinc-200 pt-4 dark:border-zinc-800">
            {saved ? (
              <>
                <Badge tone="good">Saved as v{saved.version}, a draft</Badge>
                <button type="button" className={buttonClass} disabled={saving} onClick={() => publish(saved)}>
                  Publish v{saved.version}
                </button>
                <Link className={secondaryButtonClass} href={`/simulations?plan=${encodeURIComponent(planKey)}&version=${saved.version}`}>
                  Simulate v{saved.version}
                </Link>
              </>
            ) : (
              <button type="button" className={buttonClass} disabled={saving} onClick={save}>
                {saving ? "Saving…" : "Save as a draft version"}
              </button>
            )}
            <Link className={linkClass} href="/plans">
              Back to plans
            </Link>
            <ErrorNote error={saveError} />
          </div>
        </div>

        <div className="lg:sticky lg:top-4">
          <Card title="Live price preview">
            <p className="mb-3 text-xs text-zinc-500">One full month at this usage, priced by the API.</p>
            {keys.length === 0 && <Muted>Add a metered component to set usage.</Muted>}
            <div className="space-y-4">
              {keys.map((k) => {
                const max = scale[k] ?? 1_000_000;
                const value = usage[k] ?? "0";
                return (
                  <div key={k}>
                    <div className="flex items-baseline justify-between gap-2">
                      <label htmlFor={`usage-${k}`} className="font-mono text-xs">
                        {k}
                      </label>
                      <select
                        aria-label={`Slider range for ${k}`}
                        className="rounded border-0 bg-transparent text-xs text-zinc-500"
                        value={max}
                        onChange={(e) => setScale((s) => ({ ...s, [k]: Number(e.target.value) }))}
                      >
                        {scales.map((s) => (
                          <option key={s} value={s}>
                            up to {s.toLocaleString("en")}
                          </option>
                        ))}
                      </select>
                    </div>
                    <input
                      id={`usage-${k}`}
                      type="range"
                      min={0}
                      max={max}
                      step={max / 1000}
                      value={Math.min(Number(value) || 0, max)}
                      onChange={(e) => setUsage((u) => ({ ...u, [k]: e.target.value }))}
                      className="w-full accent-blue-600"
                    />
                    <input
                      aria-label={`Usage of ${k}`}
                      className={`${inputClass} num w-full`}
                      inputMode="decimal"
                      value={value}
                      onChange={(e) => setUsage((u) => ({ ...u, [k]: e.target.value }))}
                    />
                  </div>
                );
              })}
            </div>
            <div className="mt-5 border-t border-zinc-200 pt-4 dark:border-zinc-800" aria-live="polite">
              <div className="text-xs text-zinc-500">Total for the month</div>
              <div className="num text-3xl font-semibold tracking-tight">
                {preview.data ? formatMinor(preview.data.total_minor, preview.data.currency) : "—"}
              </div>
              <ErrorNote error={preview.error} />
              {preview.data && (
                <ul className="mt-3 space-y-2 text-sm">
                  {preview.data.lines.map((l, i) => (
                    <li key={i}>
                      <div className="flex justify-between gap-3">
                        <span>{l.description}</span>
                        <span className="num">{formatMinor(l.amount_minor, preview.data!.currency)}</span>
                      </div>
                      {l.meter_key && <div className="num text-xs text-zinc-500">{formatDecimal(l.quantity)} {l.meter_key} used</div>}
                      {l.steps.length > 0 && (
                        <details className="text-xs text-zinc-500">
                          <summary className="cursor-pointer">How this was priced</summary>
                          <ol className="mt-1 space-y-0.5">
                            {l.steps.map((s, j) => (
                              <li key={j}>
                                {s.name}: {s.detail} = <span className="num">{s.value}</span>
                              </li>
                            ))}
                          </ol>
                        </details>
                      )}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </Card>
        </div>
      </div>
    </>
  );
}

function TierEditor({ component, onChange }: { component: ComponentDraft; onChange: (tiers: ComponentDraft["tiers"]) => void }) {
  const tiers = component.tiers;
  const set = (i: number, change: Partial<ComponentDraft["tiers"][number]>) => onChange(tiers.map((t, j) => (j === i ? { ...t, ...change } : t)));
  return (
    <div className="mt-4">
      <div className="mb-1 text-xs font-medium text-zinc-600 dark:text-zinc-400">
        Tiers ({component.model === "volume" ? "all units at the price of the tier the total lands in" : "each unit at the price of its own tier"})
      </div>
      <div className="space-y-2">
        {tiers.map((t, i) => (
          <div key={i} className="flex flex-wrap items-center gap-2 text-sm">
            <span className="w-16 text-xs text-zinc-500">Tier {i + 1}</span>
            <input
              aria-label={`Tier ${i + 1} up to`}
              className={`${inputClass} num w-36`}
              inputMode="decimal"
              placeholder={i === tiers.length - 1 ? "and above" : "up to"}
              value={t.up_to}
              onChange={(e) => set(i, { up_to: e.target.value })}
            />
            <input
              aria-label={`Tier ${i + 1} unit price`}
              className={`${inputClass} num w-32`}
              inputMode="decimal"
              placeholder="unit price"
              value={t.unit_price}
              onChange={(e) => set(i, { unit_price: e.target.value })}
            />
            {tiers.length > 1 && (
              <button type="button" className={linkClass} onClick={() => onChange(tiers.filter((_, j) => j !== i))}>
                Remove
              </button>
            )}
          </div>
        ))}
      </div>
      <button type="button" className={`${linkClass} mt-2 text-sm`} onClick={() => onChange([...tiers.slice(0, -1), { up_to: "", unit_price: "" }, ...tiers.slice(-1)])}>
        Add a tier
      </button>
      <p className="mt-1 text-xs text-zinc-500">Leave the last tier&apos;s limit empty: it is open-ended.</p>
    </div>
  );
}
