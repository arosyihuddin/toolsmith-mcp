/**
 * Viewer sessions for clients that cannot send the API token on every
 * request, such as the TailRemote viewer inside the mobile app's WebView:
 * the viewer's own fetches, scripts and media requests carry no
 * Authorization header.
 *
 *   1. POST /api/remote-desktop/view-ticket (Bearer, like every /api)
 *      returns a one-time ticket that expires in 60 seconds.
 *   2. The client opens /api/remote-desktop/view/?ticket=<ticket>. The
 *      ticket is used up, an HttpOnly cookie scoped to the viewer path is
 *      set, and the browser is sent to the same address without it.
 *   3. Requests under /api/remote-desktop/view/ with that cookie reach the
 *      viewer proxy without the token.
 *
 * The cookie opens the viewer and nothing else: every other /api route
 * still needs the token. Tickets and sessions live in memory, so a restart
 * ends them; the client asks for a new ticket.
 */
import { randomBytes, timingSafeEqual } from "node:crypto";
import { VIEW_PREFIX } from "./proxy";

export const VIEW_TICKET_TTL_MS = 60_000;
export const VIEW_SESSION_TTL_MS = 12 * 60 * 60_000;
export const VIEW_COOKIE = "toolsmith_rd_view";
const MAX_TICKETS = 20;
const MAX_SESSIONS = 50;

const tickets = new Map<string, number>(); // ticket -> expires at
const sessions = new Map<string, number>(); // session id -> expires at

function token(): string {
  return randomBytes(32).toString("base64url");
}

function prune(map: Map<string, number>, max: number) {
  const now = Date.now();
  for (const [key, expires] of map) if (expires <= now) map.delete(key);
  while (map.size > max) map.delete(map.keys().next().value as string);
}

// Constant-time lookup, so the time taken does not hint at a valid value.
function take(map: Map<string, number>, value: string, consume: boolean): boolean {
  const now = Date.now();
  const wanted = Buffer.from(value);
  for (const [key, expires] of map) {
    const candidate = Buffer.from(key);
    if (candidate.length !== wanted.length || !timingSafeEqual(candidate, wanted)) continue;
    if (consume) map.delete(key);
    return expires > now;
  }
  return false;
}

export function isViewPath(pathname: string): boolean {
  return pathname === VIEW_PREFIX || pathname.startsWith(VIEW_PREFIX + "/");
}

export function createViewTicket(): { ticket: string; path: string; expiresInSeconds: number } {
  prune(tickets, MAX_TICKETS - 1);
  const ticket = token();
  tickets.set(ticket, Date.now() + VIEW_TICKET_TTL_MS);
  return { ticket, path: `${VIEW_PREFIX}/?ticket=${ticket}`, expiresInSeconds: VIEW_TICKET_TTL_MS / 1000 };
}

function cookieValue(request: Request): string | null {
  const header = request.headers.get("cookie") ?? "";
  for (const part of header.split(";")) {
    const [name, ...rest] = part.trim().split("=");
    if (name === VIEW_COOKIE) return rest.join("=") || null;
  }
  return null;
}

function usesHttps(request: Request, url: URL): boolean {
  if (url.protocol === "https:") return true;
  return (request.headers.get("x-forwarded-proto") ?? "").split(",")[0]?.trim() === "https";
}

/**
 * For a request under the viewer path:
 * - a response to send (ticket exchanged, or a bad ticket), or
 * - "session" when its cookie opens the viewer, or
 * - null when it carries neither, so the usual token check applies.
 */
export function authorizeViewRequest(request: Request, url: URL): Response | "session" | null {
  if (!isViewPath(url.pathname)) return null;
  const ticket = url.searchParams.get("ticket");
  if (ticket !== null) {
    if (!/^[A-Za-z0-9_-]{20,100}$/.test(ticket) || !take(tickets, ticket, true)) {
      return new Response("Tiket viewer tidak valid atau sudah kedaluwarsa. Buka Remote Desktop lagi dari app.", {
        status: 403,
        headers: { "content-type": "text/plain; charset=utf-8", "cache-control": "no-store" },
      });
    }
    prune(sessions, MAX_SESSIONS - 1);
    const session = token();
    sessions.set(session, Date.now() + VIEW_SESSION_TTL_MS);
    const clean = new URL(url);
    clean.searchParams.delete("ticket");
    const cookie = [
      `${VIEW_COOKIE}=${session}`,
      `Path=${VIEW_PREFIX}`,
      `Max-Age=${VIEW_SESSION_TTL_MS / 1000}`,
      "HttpOnly",
      "SameSite=Lax",
      ...(usesHttps(request, url) ? ["Secure"] : []),
    ].join("; ");
    return new Response(null, {
      status: 303,
      headers: { location: clean.pathname + clean.search, "set-cookie": cookie, "cache-control": "no-store" },
    });
  }
  const session = cookieValue(request);
  if (session && /^[A-Za-z0-9_-]{20,100}$/.test(session) && take(sessions, session, false)) return "session";
  return null;
}

/** For tests and for "sign out everywhere" style resets. */
export function clearViewSessions() {
  tickets.clear();
  sessions.clear();
}
