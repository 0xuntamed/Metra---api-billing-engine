import Link from "next/link";
import { redirect } from "next/navigation";
import { signedIn } from "@/lib/server-session";

export const dynamic = "force-dynamic";

export default async function DashboardLayout({ children }: LayoutProps<"/">) {
  if (!(await signedIn())) {
    redirect("/login");
  }
  return (
    <div className="min-h-screen">
      <header className="border-b border-zinc-200 bg-white dark:border-zinc-800 dark:bg-zinc-900">
        <div className="mx-auto flex max-w-6xl items-center gap-6 px-4 py-3">
          <Link href="/" className="font-semibold">
            Metra
          </Link>
          <nav className="flex flex-1 gap-4 text-sm text-zinc-600 dark:text-zinc-400" />
          <form method="post" action="/api/session/logout">
            <button type="submit" className="text-sm text-zinc-600 hover:text-zinc-900 dark:text-zinc-400 dark:hover:text-zinc-100">
              Sign out
            </button>
          </form>
        </div>
      </header>
      <main className="mx-auto max-w-6xl px-4 py-6">{children}</main>
    </div>
  );
}
