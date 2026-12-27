/**
 * History of MCP client connections: one row per session, from initialize
 * to disconnect. Shown in Toolsmith Console under Logs > Connections.
 */
import { sqlite } from "./db";

const KEEP_ROWS = 2000;
const TOUCH_INTERVAL_MS = 30_000;
const now = () => new Date().toISOString();
const clip = (value: string | null | undefined, max = 300) => (value ? value.slice(0, max) : null);

export interface ConnectionStart {
  id: string;
  transport: "http" | "stdio";
  clientName?: string | null;
  clientVersion?: string | null;
  protocolVersion?: string | null;
  userAgent?: string | null;
  origin?: string | null;
  remoteAddress?: string | null;
  oauthClientId?: string | null;
}

export interface ConnectionRow {
  id: string;
  transport: string;
  clientName: string | null;
  clientVersion: string | null;
  protocolVersion: string | null;
  userAgent: string | null;
  origin: string | null;
  remoteAddress: string | null;
  auth: "oauth" | "token" | "local";
  oauthClientId: string | null;
  oauthClientName: string | null;
  connectedAt: string;
  lastActivityAt: string;
  disconnectedAt: string | null;
  closeReason: string | null;
  toolCalls: number;
  active: boolean;
}

const touched = new Map<string, number>();

function safely(action: () => void) {
  // Connection history must never break an MCP session.
  try { action(); } catch (error) { console.warn("[toolsmith] MCP connection history:", error instanceof Error ? error.message : error); }
}

export function recordConnect(start: ConnectionStart) {
  safely(() => {
    const at = now();
    sqlite.run(
      `INSERT OR REPLACE INTO mcp_connections(id,transport,client_name,client_version,protocol_version,user_agent,origin,remote_address,auth,oauth_client_id,connected_at,last_activity_at)
       VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
      [
        start.id, start.transport, clip(start.clientName, 200), clip(start.clientVersion, 100), clip(start.protocolVersion, 40),
        clip(start.userAgent), clip(start.origin, 200), clip(start.remoteAddress, 100),
        start.transport === "stdio" ? "local" : start.oauthClientId ? "oauth" : "token",
        clip(start.oauthClientId, 200), at, at,
      ],
    );
    touched.set(start.id, Date.now());
    // Keep the newest rows only.
    sqlite.run(
      `DELETE FROM mcp_connections WHERE id IN (
         SELECT id FROM mcp_connections WHERE disconnected_at IS NOT NULL ORDER BY connected_at DESC LIMIT -1 OFFSET ?)`,
      [KEEP_ROWS],
    );
  });
}

/** Activity on a session; written at most every 30 seconds per session. */
export function recordActivity(id: string) {
  const last = touched.get(id) ?? 0;
  if (Date.now() - last < TOUCH_INTERVAL_MS) return;
  touched.set(id, Date.now());
  safely(() => sqlite.run("UPDATE mcp_connections SET last_activity_at=? WHERE id=? AND disconnected_at IS NULL", [now(), id]));
}

export function recordDisconnect(id: string, reason: string) {
  touched.delete(id);
  safely(() =>
    sqlite.run("UPDATE mcp_connections SET disconnected_at=?, close_reason=? WHERE id=? AND disconnected_at IS NULL", [now(), clip(reason, 100), id]),
  );
}

/** Sessions still marked open from a previous run were ended by the restart. */
export function closeStaleConnections(reason = "server_restart") {
  touched.clear();
  safely(() => sqlite.run("UPDATE mcp_connections SET disconnected_at=last_activity_at, close_reason=? WHERE disconnected_at IS NULL", [reason]));
}

export function listConnections(input: { page: number; pageSize: number; active?: boolean; query?: string }, activeIds: Set<string>) {
  const where: string[] = [];
  const params: (string | number)[] = [];
  if (input.active === true) where.push("c.disconnected_at IS NULL");
  if (input.query) {
    where.push("(lower(coalesce(c.client_name,'')||' '||coalesce(c.user_agent,'')||' '||coalesce(o.client_name,'')||' '||coalesce(c.remote_address,'')) LIKE ?)");
    params.push("%" + input.query.toLowerCase() + "%");
  }
  const clause = where.length ? "WHERE " + where.join(" AND ") : "";
  const from = "FROM mcp_connections c LEFT JOIN oauth_clients o ON o.client_id = c.oauth_client_id";
  const total = sqlite.query<{ total: number }, (string | number)[]>(`SELECT count(*) total ${from} ${clause}`).get(...params)!.total;
  const pageSize = Math.min(Math.max(1, input.pageSize), 200);
  const page = Math.max(1, input.page);
  const rows = sqlite
    .query<Record<string, string | number | null>, (string | number)[]>(
      `SELECT c.*, o.client_name AS oauth_client_name,
         (SELECT count(*) FROM tool_call_logs l WHERE l.session_id = c.id) AS tool_calls
       ${from} ${clause} ORDER BY c.connected_at DESC LIMIT ? OFFSET ?`,
    )
    .all(...params, pageSize, (page - 1) * pageSize);
  const connections: ConnectionRow[] = rows.map((r) => ({
    id: String(r.id),
    transport: String(r.transport),
    clientName: (r.client_name as string | null) ?? null,
    clientVersion: (r.client_version as string | null) ?? null,
    protocolVersion: (r.protocol_version as string | null) ?? null,
    userAgent: (r.user_agent as string | null) ?? null,
    origin: (r.origin as string | null) ?? null,
    remoteAddress: (r.remote_address as string | null) ?? null,
    auth: r.auth as ConnectionRow["auth"],
    oauthClientId: (r.oauth_client_id as string | null) ?? null,
    oauthClientName: (r.oauth_client_name as string | null) ?? null,
    connectedAt: String(r.connected_at),
    lastActivityAt: String(r.last_activity_at),
    disconnectedAt: (r.disconnected_at as string | null) ?? null,
    closeReason: (r.close_reason as string | null) ?? null,
    toolCalls: Number(r.tool_calls ?? 0),
    active: !r.disconnected_at && (r.transport === "stdio" || activeIds.has(String(r.id))),
  }));
  return { connections, total, page, pageSize, pages: Math.max(1, Math.ceil(total / pageSize)), active: activeIds.size };
}
