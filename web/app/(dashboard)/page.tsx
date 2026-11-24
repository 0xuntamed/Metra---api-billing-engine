import type { Metadata } from "next";
import { PageTitle } from "@/components/ui";
import { CustomerList } from "./customer-list";

export const metadata: Metadata = { title: "Customers" };

export default function Home() {
  return (
    <>
      <PageTitle>Customers</PageTitle>
      <CustomerList />
    </>
  );
}
