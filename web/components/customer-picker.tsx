"use client";

import type { Customer, Page } from "@/lib/types";
import { Field, inputClass } from "./ui";
import { useApi } from "./use-api";

export function CustomerPicker({ value, onChange }: { value: string; onChange: (id: string) => void }) {
  const { data } = useApi<Page<Customer>>("v1/customers?limit=1000");
  return (
    <Field label="Customer">
      <select className={inputClass} value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Choose a customer</option>
        {data?.data.map((c) => (
          <option key={c.external_id} value={c.external_id}>
            {c.name ? `${c.name} (${c.external_id})` : c.external_id}
          </option>
        ))}
      </select>
    </Field>
  );
}
