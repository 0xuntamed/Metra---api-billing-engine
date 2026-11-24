"use client";

import Link from "next/link";
import { ErrorNote, linkClass, Muted, Table } from "@/components/ui";
import { useApi } from "@/components/use-api";
import type { Customer, Page } from "@/lib/types";

export function CustomerList() {
  const { data, error } = useApi<Page<Customer>>("v1/customers?limit=1000");

  if (error) {
    return <ErrorNote error={error} />;
  }
  if (!data) {
    return <Muted>Loading…</Muted>;
  }
  if (data.data.length === 0) {
    return <Muted>No customers yet.</Muted>;
  }
  return (
    <Table head={["ID", "Name", "Created", ""]}>
      {data.data.map((c) => {
        const q = `?customer=${encodeURIComponent(c.external_id)}`;
        return (
          <tr key={c.external_id}>
            <td className="font-mono">{c.external_id}</td>
            <td>{c.name || "—"}</td>
            <td className="num text-zinc-500">{c.created_at.slice(0, 10)}</td>
            <td className="space-x-3 text-right whitespace-nowrap">
              <Link className={linkClass} href={`/usage${q}`}>
                Usage
              </Link>
              <Link className={linkClass} href={`/invoices${q}`}>
                Invoices
              </Link>
            </td>
          </tr>
        );
      })}
    </Table>
  );
}
