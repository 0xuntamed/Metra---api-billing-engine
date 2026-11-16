"use client";

import { useEffect, useState } from "react";
import { api, ApiError } from "@/lib/api";

type Customer = { external_id: string; name: string; created_at: string };
type Page = { data: Customer[]; next_cursor: string | null };

export function CustomerList() {
  const [page, setPage] = useState<Page | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const ctl = new AbortController();
    api<Page>("v1/customers?limit=100", { signal: ctl.signal })
      .then(setPage)
      .catch((e: unknown) => {
        if (!ctl.signal.aborted) {
          setError(e instanceof ApiError ? e.message : "The customers could not be loaded.");
        }
      });
    return () => ctl.abort();
  }, []);

  if (error) {
    return (
      <p role="alert" className="mt-4 text-sm text-red-700 dark:text-red-400">
        {error}
      </p>
    );
  }
  if (!page) {
    return <p className="mt-4 text-sm text-zinc-500">Loading…</p>;
  }
  if (page.data.length === 0) {
    return <p className="mt-4 text-sm text-zinc-500">No customers yet.</p>;
  }
  return (
    <table className="mt-4 w-full text-left text-sm">
      <thead className="border-b border-zinc-200 text-zinc-500 dark:border-zinc-800">
        <tr>
          <th className="py-2 font-medium">ID</th>
          <th className="py-2 font-medium">Name</th>
          <th className="py-2 font-medium">Created</th>
        </tr>
      </thead>
      <tbody>
        {page.data.map((c) => (
          <tr key={c.external_id} className="border-b border-zinc-100 dark:border-zinc-900">
            <td className="py-2 font-mono">{c.external_id}</td>
            <td className="py-2">{c.name || "—"}</td>
            <td className="num py-2 text-zinc-500">{c.created_at.slice(0, 10)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
