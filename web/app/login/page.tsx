import type { Metadata } from "next";
import { redirect } from "next/navigation";
import { signedIn } from "@/lib/server-session";

export const metadata: Metadata = { title: "Sign in" };

const reasons: Record<string, string> = {
  missing: "Paste an API key to sign in.",
  invalid: "The API did not accept that key.",
  unavailable: "The Metra API could not be reached. Try again in a moment.",
  expired: "Your session ended. Sign in again.",
};

export default async function LoginPage({ searchParams }: PageProps<"/login">) {
  if (await signedIn()) {
    redirect("/");
  }
  const { error } = await searchParams;
  const reason = typeof error === "string" ? reasons[error] : undefined;

  return (
    <main className="mx-auto flex min-h-screen max-w-sm flex-col justify-center px-4">
      <h1 className="text-xl font-semibold">Metra</h1>
      <p className="mt-1 text-sm text-zinc-600 dark:text-zinc-400">Sign in with a tenant API key.</p>
      <form method="post" action="/api/session" className="mt-6 space-y-3">
        <label className="block text-sm font-medium" htmlFor="api_key">
          API key
        </label>
        <input
          id="api_key"
          name="api_key"
          type="password"
          required
          autoComplete="off"
          spellCheck={false}
          className="w-full rounded-md border border-zinc-300 bg-white px-3 py-2 font-mono text-sm outline-none focus:border-zinc-500 focus:ring-2 focus:ring-zinc-300 dark:border-zinc-700 dark:bg-zinc-900 dark:focus:ring-zinc-700"
        />
        {reason && (
          <p role="alert" className="text-sm text-red-700 dark:text-red-400">
            {reason}
          </p>
        )}
        <button
          type="submit"
          className="w-full rounded-md bg-zinc-900 px-3 py-2 text-sm font-medium text-white hover:bg-zinc-700 dark:bg-zinc-100 dark:text-zinc-900 dark:hover:bg-zinc-300"
        >
          Sign in
        </button>
      </form>
      <p className="mt-6 text-xs text-zinc-500">
        The key is sealed into an HttpOnly cookie on this server. The browser never sees it.
      </p>
    </main>
  );
}
