import type { Metadata } from "next";
import { param } from "@/lib/params";
import { VersionEditor } from "./version-editor";

export const metadata: Metadata = { title: "New plan version" };

export default async function NewVersionPage({ params, searchParams }: PageProps<"/plans/[key]/new">) {
  const { key } = await params;
  const from = Number.parseInt(param((await searchParams).from), 10);
  return <VersionEditor planKey={decodeURIComponent(key)} from={Number.isSafeInteger(from) && from > 0 ? from : null} />;
}
