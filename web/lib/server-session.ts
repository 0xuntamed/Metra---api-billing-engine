import { cookies } from "next/headers";
import { openSession, SESSION_COOKIE, uiSecret } from "./session";

// signedIn reports whether the request carries a valid session, for pages
// that send a signed-out user to /login. The key itself stays on the server.
export async function signedIn(): Promise<boolean> {
  const value = (await cookies()).get(SESSION_COOKIE)?.value;
  return value !== undefined && openSession(value, uiSecret(), new Date()) !== null;
}
