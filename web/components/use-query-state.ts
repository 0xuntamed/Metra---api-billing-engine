"use client";

import { usePathname, useRouter } from "next/navigation";
import { useCallback } from "react";

// useQueryState keeps a view's choices (customer, meter, range) in the URL,
// so a view can be reloaded or shared as it is.
export function useQueryState(current: Record<string, string>) {
  const router = useRouter();
  const pathname = usePathname();
  return useCallback(
    (changes: Record<string, string>) => {
      const q = new URLSearchParams({ ...current, ...changes });
      for (const [k, v] of [...q.entries()]) {
        if (v === "") {
          q.delete(k);
        }
      }
      const s = q.toString();
      router.replace(s ? `${pathname}?${s}` : pathname, { scroll: false });
    },
    [current, pathname, router],
  );
}
