"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";

const links = [
  { href: "/", label: "Customers" },
  { href: "/usage", label: "Usage" },
  { href: "/plans", label: "Plans" },
  { href: "/invoices", label: "Invoices" },
  { href: "/simulations", label: "Simulations" },
  { href: "/health", label: "Health" },
] as const;

export function Nav() {
  const pathname = usePathname();
  return (
    <nav className="flex flex-1 flex-wrap gap-x-4 gap-y-1 text-sm">
      {links.map((l) => {
        const active = l.href === "/" ? pathname === "/" : pathname.startsWith(l.href);
        return (
          <Link
            key={l.href}
            href={l.href}
            aria-current={active ? "page" : undefined}
            className={active ? "font-medium text-zinc-900 dark:text-zinc-100" : "text-zinc-500 hover:text-zinc-900 dark:hover:text-zinc-100"}
          >
            {l.label}
          </Link>
        );
      })}
    </nav>
  );
}
