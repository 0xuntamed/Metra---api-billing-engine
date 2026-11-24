"use client";

import Link from "next/link";
import { useState } from "react";
import { Badge, Card, ErrorNote, linkClass, Muted, PageTitle, secondaryButtonClass, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import { api } from "@/lib/api";
import { dateTime } from "@/lib/format";
import type { Component, Plan, Version } from "@/lib/types";

function describe(c: Component): string {
  switch (c.model) {
    case "flat":
      return `${c.name}: ${c.amount} flat`;
    case "per_unit":
      return `${c.name}: ${c.unit_price} per ${c.meter}`;
    default:
      return `${c.name}: ${c.model}, ${c.tiers?.length ?? 0} tiers on ${c.meter}`;
  }
}

export function PlanList() {
  const { data, error, reload } = useApi<{ data: Plan[] }>("v1/plans");
  const [busy, setBusy] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  async function publish(v: Version) {
    setBusy(v.id);
    setActionError(null);
    try {
      await api(`v1/plans/${encodeURIComponent(v.plan)}/versions/${v.version}/publish`, { method: "POST" });
      reload();
    } catch (e) {
      setActionError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(null);
    }
  }

  return (
    <>
      <PageTitle>Plans</PageTitle>
      <ErrorNote error={error ?? actionError} />
      {!data ? (
        !error && <Muted>Loading…</Muted>
      ) : data.data.length === 0 ? (
        <Muted>No plans yet. Create one with POST /v1/plans.</Muted>
      ) : (
        <div className="space-y-4">
          {data.data.map((p) => {
            const latest = p.versions.at(-1);
            return (
              <Card
                key={p.key}
                title={
                  <>
                    {p.name} <span className="font-mono text-xs font-normal text-zinc-500">{p.key}</span>
                  </>
                }
                actions={
                  <Link className={secondaryButtonClass} href={`/plans/${encodeURIComponent(p.key)}/new${latest ? `?from=${latest.version}` : ""}`}>
                    New version
                  </Link>
                }
              >
                {p.versions.length === 0 ? (
                  <Muted>No versions yet.</Muted>
                ) : (
                  <Table head={["Version", "Status", "Components", "Minimum commit", "Created", ""]}>
                    {[...p.versions].reverse().map((v) => (
                      <tr key={v.id}>
                        <td className="num">v{v.version}</td>
                        <td>{v.status === "published" ? <Badge tone="good">Published</Badge> : <Badge>Draft</Badge>}</td>
                        <td className="text-zinc-600 dark:text-zinc-400">
                          {v.components.map((c) => (
                            <div key={c.id ?? c.name}>{describe(c)}</div>
                          ))}
                        </td>
                        <td className="num">{v.minimum_commit ?? "—"}</td>
                        <td className="whitespace-nowrap text-zinc-500">{dateTime(v.created_at)}</td>
                        <td className="space-x-3 text-right whitespace-nowrap">
                          <Link className={linkClass} href={`/plans/${encodeURIComponent(p.key)}/new?from=${v.version}`}>
                            Copy
                          </Link>
                          <Link className={linkClass} href={`/simulations?plan=${encodeURIComponent(p.key)}&version=${v.version}`}>
                            Simulate
                          </Link>
                          {v.status === "draft" && (
                            <button type="button" className={linkClass} disabled={busy === v.id} onClick={() => publish(v)}>
                              {busy === v.id ? "Publishing…" : "Publish"}
                            </button>
                          )}
                        </td>
                      </tr>
                    ))}
                  </Table>
                )}
              </Card>
            );
          })}
        </div>
      )}
    </>
  );
}
