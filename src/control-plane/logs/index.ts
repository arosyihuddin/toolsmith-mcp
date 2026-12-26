import { and, count, desc, eq, gte, like, lt, or, sql, type SQL } from "drizzle-orm";
import { db } from "../db";
import { toolCallLogs, type NewToolCallLog, type ToolCallLog } from "../db/schema";
import { emitDashboardEvent } from "../../modules/dashboard/events";

export type ToolCallLogInput = Omit<NewToolCallLog, "id">;

export function recordToolCallLog(input: ToolCallLogInput): ToolCallLog {
  const row = {
    ...input,
    id: crypto.randomUUID(),
  };
  db.insert(toolCallLogs).values(row).run();
  const saved = db.select().from(toolCallLogs).where(eq(toolCallLogs.id, row.id)).get()!;
  emitDashboardEvent({ type: "tool_call.created", data: saved });
  return saved;
}

export function updateToolCallLog(id: string, patch: Partial<Omit<ToolCallLogInput, "timestamp" | "requestId" | "sessionId" | "toolName">>): ToolCallLog | undefined {
  db.update(toolCallLogs).set(patch).where(eq(toolCallLogs.id, id)).run();
  const saved = db.select().from(toolCallLogs).where(eq(toolCallLogs.id, id)).get();
  if (saved) emitDashboardEvent({ type: "tool_call.updated", data: saved });
  return saved;
}

export const LOG_STATUSES = ["waiting_approval", "running", "success", "error"] as const;
export interface ToolCallLogPageQuery { page?: number; pageSize?: number; status?: string; query?: string }
export interface ToolCallLogPage { logs: ToolCallLog[]; total: number; page: number; pageSize: number; pages: number }

/**
 * One page of tool calls, newest first, with the total matching count so the
 * console can paginate. Filtering (status, tool name / session / request id)
 * runs in SQLite over every stored call, not just the rows already loaded.
 */
export function listToolCallLogPage(input: ToolCallLogPageQuery = {}): ToolCallLogPage {
  const pageSize = Math.min(Math.max(Math.trunc(input.pageSize ?? 50) || 50, 1), 200);
  const conditions: SQL[] = [];
  if (input.status && (LOG_STATUSES as readonly string[]).includes(input.status)) conditions.push(eq(toolCallLogs.status, input.status));
  const query = input.query?.trim().slice(0, 200);
  if (query) {
    // Escape LIKE wildcards so a search for "a_b" matches literally.
    const pattern = "%" + query.replace(/[\\%_]/g, (c) => "\\" + c) + "%";
    const match = (column: typeof toolCallLogs.toolName | typeof toolCallLogs.sessionId | typeof toolCallLogs.requestId) => like(column, pattern).append(sql` ESCAPE '\\'`);
    conditions.push(or(match(toolCallLogs.toolName), match(toolCallLogs.sessionId), match(toolCallLogs.requestId))!);
  }
  const where = conditions.length ? and(...conditions) : undefined;
  const total = db.select({ total: count() }).from(toolCallLogs).where(where).get()?.total ?? 0;
  const pages = Math.max(1, Math.ceil(total / pageSize));
  const page = Math.min(Math.max(Math.trunc(input.page ?? 1) || 1, 1), pages);
  const logs = db.select().from(toolCallLogs).where(where)
    .orderBy(desc(toolCallLogs.timestamp), desc(toolCallLogs.id))
    .limit(pageSize).offset((page - 1) * pageSize).all();
  return { logs, total, page, pageSize, pages };
}

export function listToolCallLogs(limit = 100): ToolCallLog[] {
  return db.select().from(toolCallLogs).orderBy(desc(toolCallLogs.timestamp)).limit(Math.min(Math.max(Math.trunc(limit), 1), 100_000)).all();
}


/** Count persisted tool calls for the current calendar day in Jakarta time (WIB). */
export function countToolCallsToday(now = new Date()): number {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone: "Asia/Jakarta",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  }).formatToParts(now);
  const part = (type: string) => Number(parts.find((item) => item.type === type)?.value);
  // Jakarta uses UTC+07:00 year-round. Convert local midnight to UTC for ISO timestamp comparisons.
  const start = new Date(Date.UTC(part("year"), part("month") - 1, part("day")) - 7 * 60 * 60 * 1000);
  const end = new Date(start.getTime() + 24 * 60 * 60 * 1000);
  const result = db.select({ total: count() }).from(toolCallLogs).where(
    and(gte(toolCallLogs.timestamp, start.toISOString()), lt(toolCallLogs.timestamp, end.toISOString())),
  ).get();
  return result?.total ?? 0;
}
