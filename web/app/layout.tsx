import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: { default: "Metra", template: "%s · Metra" },
  description: "Usage metering and billing dashboard",
};

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en">
      <body className="min-h-screen font-sans">{children}</body>
    </html>
  );
}
