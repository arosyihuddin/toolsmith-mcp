import { createHash } from "node:crypto";
import { statSync } from "node:fs";
import { homedir } from "node:os";
import { resolve } from "node:path";
import { sqlite } from "../../../control-plane/db";

type Extra = { sessionId?: string; _meta?: object };

sqlite.run("CREATE TABLE IF NOT EXISTS session_folders (key TEXT PRIMARY KEY, cwd TEXT NOT NULL, updated_at TEXT NOT NULL)");

/**
 * One conversation. ChatGPT opens a new MCP session for almost every call but
 * sends a stable "openai/session"; other clients fall back to the MCP session.
 */
function conversationKey(extra: Extra) {
  const chat = (extra._meta as Record<string, unknown> | undefined)?.["openai/session"];
  if (typeof chat === "string" && chat) return "openai:" + createHash("sha256").update(chat).digest("hex");
  return extra.sessionId ? "mcp:" + extra.sessionId : undefined;
}

export function isFolder(path: string) {
  try { return statSync(path).isDirectory(); } catch { return false; }
}

export function expandFolder(path: string, base: string) {
  return resolve(base, path.replace(/^~(?=$|\/)/, homedir()));
}

export function getFolder(extra: Extra): string | undefined {
  const key = conversationKey(extra);
  if (!key) return;
  const row = sqlite.query<{ cwd: string }, [string]>("SELECT cwd FROM session_folders WHERE key=?").get(key);
  return row && isFolder(row.cwd) ? row.cwd : undefined;
}

export function setFolder(extra: Extra, cwd: string) {
  const key = conversationKey(extra);
  if (!key || !isFolder(cwd)) return;
  sqlite.query("DELETE FROM session_folders WHERE updated_at < ?").run(new Date(Date.now() - 30 * 86_400_000).toISOString());
  sqlite.query("INSERT INTO session_folders VALUES (?,?,?) ON CONFLICT(key) DO UPDATE SET cwd=excluded.cwd, updated_at=excluded.updated_at")
    .run(key, resolve(cwd), new Date().toISOString());
}

/** The folder a command changes into with a leading `cd`, if it is a plain existing path. */
export function leadingCd(command: string, base: string) {
  const match = /^\s*cd\s+(?:"([^"$`\\]*)"|'([^']*)'|([^\s;&|<>()$`"'\\*?]+))[ \t]*(?=$|&&|;|\n)/.exec(command);
  const path = match?.[1] ?? match?.[2] ?? match?.[3];
  if (!path || path === "-") return;
  const target = expandFolder(path, base);
  return isFolder(target) ? target : undefined;
}

/**
 * Where a command starts and which folder it works in: workdir, then a leading
 * `cd`, then the conversation's folder, then the default. A leading `cd` is
 * remembered; `workdir` applies to one call only.
 */
export function bashFolder(input: { command: string; workdir?: string }, extra: Extra, fallback: string) {
  const stored = getFolder(extra);
  const base = stored ?? fallback;
  const start = input.workdir ? expandFolder(input.workdir, base) : base;
  if (!isFolder(start)) throw new Error("workdir bukan folder: " + input.workdir);
  const moved = leadingCd(input.command, start);
  if (moved && !input.workdir) setFolder(extra, moved);
  return { start, effective: moved ?? start, chosen: Boolean(moved || input.workdir || stored) };
}
