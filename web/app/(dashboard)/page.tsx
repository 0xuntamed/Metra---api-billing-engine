import type { Metadata } from "next";
import { CustomerList } from "./customer-list";

export const metadata: Metadata = { title: "Customers" };

export default function Home() {
  return (
    <>
      <h1 className="text-lg font-semibold">Customers</h1>
      <CustomerList />
    </>
  );
}
