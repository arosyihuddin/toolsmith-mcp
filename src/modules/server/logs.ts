/** Logs for any service, read straight from its source; nothing is stored or indexed. */
import { workspacePrefs } from "../../control-plane/db/schema";
import { db } from "../../control-plane/db";
import { eq } from "drizzle-orm";
import { dockerLogs, followDockerLogs } from "./docker";
import { journalFollowCommand, journalLogs, type SystemdScope } from "./systemd";
import { pm2Find } from "./pm2";
import { readNginxState, siteLogFiles } from "./nginx";
import type { LogLine } from "./types";
import { cached, detectLevel, stripAnsi, tailFile } from "./util";

export interface LogQuery { lines: number; since?: string; until?: string }

/* ----------------------------- custom log files ----------------------------- */

const LOG_FILES_KEY = "server-log-files";
export interface CustomLogFile { path: string; label?: string }

export function getCustomLogFiles(): CustomLogFile[] {
  const row = db.select().from(workspacePrefs).where(eq(workspacePrefs.key, LOG_FILES_KEY)).get();
  if (!row) return [];
  try {
    const parsed = JSON.parse(row.value) as unknown;
    return Array.isArray(parsed) ? parsed.filter((f): f is CustomLogFile => !!f && typeof (f as CustomLogFile).path === "string") : [];
  } catch {
    return [];
  }
}

export function setCustomLogFiles(input: unknown): CustomLogFile[] {
  if (!Array.isArray(input) || input.length > 50) throw new Error("Daftar file log harus array (maksimal 50)");
  const files: CustomLogFile[] = [];
  for (const item of input) {
    const path = typeof item?.path === "string" ? item.path.trim() : "";
    if (!path.startsWith("/") || path.includes("\0") || path.length > 1024) throw new Error("Path file log harus absolut: " + path);
    const label = typeof item?.label === "string" && item.label.trim() ? item.label.trim().slice(0, 80) : undefined;
    if (!files.some((f) => f.path === path)) files.push({ path, ...(label ? { label } : {}) });
  }
  const now = new Date().toISOString();
  const value = JSON.stringify(files);
  db.insert(workspacePrefs).values({ key: LOG_FILES_KEY, value, updatedAt: now }).onConflictDoUpdate({ target: workspacePrefs.key, set: { value, updatedAt: now } }).run();
  return files;
}

/* ------------------------------ timestamps ------------------------------ */

const MONTHS: Record<string, string> = { Jan: "01", Feb: "02", Mar: "03", Apr: "04", May: "05", Jun: "06", Jul: "07", Aug: "08", Sep: "09", Oct: "10", Nov: "11", Dec: "12" };

/** Find a timestamp in a plain log line: ISO, nginx access "[28/Dec/2026:10:00:00 +0700]" or nginx error "2026/12/28 10:00:00". */
export function lineTime(text: string): string | undefined {
  const head = text.slice(0, 120);
  let m = /(\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?)/.exec(head);
  if (m) { const d = new Date(m[1]!.replace(" ", "T").replace(",", ".")); if (!Number.isNaN(d.getTime())) return d.toISOString(); }
  m = /\[(\d\d)\/(\w{3})\/(\d{4}):(\d\d:\d\d:\d\d) ([+-]\d\d)(\d\d)\]/.exec(head);
  if (m && MONTHS[m[2]!]) { const d = new Date(`${m[3]}-${MONTHS[m[2]!]}-${m[1]}T${m[4]}${m[5]}:${m[6]}`); if (!Number.isNaN(d.getTime())) return d.toISOString(); }
  m = /^(\d{4})\/(\d\d)\/(\d\d) (\d\d:\d\d:\d\d)/.exec(head);
  if (m) { const d = new Date(`${m[1]}-${m[2]}-${m[3]}T${m[4]}`); if (!Number.isNaN(d.getTime())) return d.toISOString(); }
  return undefined;
}

/** nginx access lines: the status code decides the level, not words in the URL. */
function accessLevel(text: string): LogLine["level"] | undefined {
  const m = /" (\d{3}) /.exec(text);
  if (!m) return undefined;
  const status = Number(m[1]);
  return status >= 500 ? "error" : status >= 400 ? "warn" : "info";
}

function fileLine(raw: string, kind?: "access"): LogLine {
  const text = stripAnsi(raw);
  return { t: lineTime(text), text, level: (kind === "access" ? accessLevel(text) : undefined) ?? detectLevel(text) };
}

function inRange(line: LogLine, query: LogQuery): boolean {
  if (!line.t || (!query.since && !query.until)) return true;
  if (query.since && line.t < new Date(query.since).toISOString()) return false;
  if (query.until && line.t > new Date(query.until).toISOString()) return false;
  return true;
}

async function readFileLines(path: string, query: LogQuery, kind?: "access"): Promise<LogLine[]> {
  if (!(await Bun.file(path).exists())) throw new Error(`File log tidak ditemukan: ${path}`);
  try {
    const lines = (await tailFile(path, query.since || query.until ? Math.max(query.lines, 5_000) : query.lines)).map((t) => fileLine(t, kind));
    return lines.filter((l) => inRange(l, query)).slice(-query.lines);
  } catch (error) {
    if (/EACCES|permission/i.test(String(error))) throw new Error(`Tidak ada izin membaca ${path}`);
    throw error;
  }
}

/** Merge lines from several files by time (lines without a time keep their order). */
function mergeByTime(groups: LogLine[][], limit: number): LogLine[] {
  const merged = groups.flat();
  if (groups.length > 1) merged.sort((a, b) => (a.t && b.t ? a.t.localeCompare(b.t) : 0));
  return merged.slice(-limit);
}

/* ------------------------------ resolution ------------------------------ */

type Target =
  | { kind: "docker"; key: string }
  | { kind: "journal"; scope: SystemdScope; unit: string }
  | { kind: "files"; files: { path: string; kind?: "access"; stream?: "stdout" | "stderr" }[] };

async function resolveTarget(id: string): Promise<Target> {
  const [source, ...rest] = id.split(":");
  const key = rest.join(":");
  if (source === "docker" && /^[a-f0-9]{6,64}$/.test(key)) return { kind: "docker", key };
  if (source === "systemd") {
    const [scope, ...unit] = rest;
    if ((scope === "system" || scope === "user") && unit.length) return { kind: "journal", scope, unit: unit.join(":") };
  }
  if (source === "pm2") {
    const p = await pm2Find(key);
    if (!p) throw new Error("Aplikasi PM2 tidak ditemukan");
    const files: { path: string; stream: "stdout" | "stderr" }[] = [];
    if (p.pm2_env?.pm_out_log_path) files.push({ path: p.pm2_env.pm_out_log_path, stream: "stdout" });
    if (p.pm2_env?.pm_err_log_path && p.pm2_env.pm_err_log_path !== p.pm2_env.pm_out_log_path) files.push({ path: p.pm2_env.pm_err_log_path, stream: "stderr" });
    return { kind: "files", files };
  }
  if (source === "nginx") {
    const state = await cached("nginx-state", 10_000, readNginxState);
    const site = key.startsWith("site:") ? state.sites.find((s) => s.key === key.slice(5)) : undefined;
    if (key.startsWith("site:") && !site) throw new Error("Site nginx tidak ditemukan");
    const logs = siteLogFiles(state, site);
    // A site's traffic is its access log; nginx itself is mostly its error log.
    const files: { path: string; kind?: "access" }[] = [];
    if (logs.error) files.push({ path: logs.error });
    if (logs.access) files.push({ path: logs.access, kind: "access" });
    return { kind: "files", files: site ? files.reverse() : files };
  }
  if (source === "file") {
    const path = key;
    if (!getCustomLogFiles().some((f) => f.path === path)) throw new Error("File log belum didaftarkan");
    return { kind: "files", files: [{ path }] };
  }
  throw new Error("ID service tidak dikenal: " + id);
}

export async function readLogs(id: string, query: LogQuery): Promise<{ lines: LogLine[]; warnings: string[] }> {
  const target = await resolveTarget(id);
  if (target.kind === "docker") return { lines: await dockerLogs(target.key, query).then((lines) => lines.filter((l) => inRange(l, query))), warnings: [] };
  if (target.kind === "journal") return { lines: (await journalLogs(target.scope, target.unit, query)).filter((l) => inRange(l, query)), warnings: [] };
  const warnings: string[] = [];
  const groups: LogLine[][] = [];
  for (const file of target.files) {
    try {
      groups.push((await readFileLines(file.path, query, file.kind)).map((l) => (file.stream ? { ...l, stream: file.stream } : l)));
    } catch (error) {
      warnings.push(error instanceof Error ? error.message : String(error));
    }
  }
  if (groups.length === 0 && warnings.length) throw new Error(warnings.join("; "));
  return { lines: mergeByTime(groups, query.lines), warnings };
}

/* ------------------------------- following ------------------------------- */

async function followProcess(command: string[], signal: AbortSignal, toLine: (raw: string) => LogLine | null, emit: (lines: LogLine[]) => void, env?: Record<string, string | undefined>): Promise<void> {
  if (signal.aborted) return;
  const proc = Bun.spawn(command, { stdout: "pipe", stderr: "ignore", stdin: "ignore", env: env ? { ...process.env, ...env } : undefined });
  const stop = () => proc.kill();
  signal.addEventListener("abort", stop, { once: true });
  try {
    const decoder = new TextDecoder();
    let partial = "";
    for await (const chunk of proc.stdout as ReadableStream<Uint8Array>) {
      const parts = (partial + decoder.decode(chunk, { stream: true })).split("\n");
      partial = parts.pop() ?? "";
      // Never let one giant unterminated line grow without bound.
      if (partial.length > 64 * 1024) partial = "";
      const lines = parts.map(toLine).filter((l): l is LogLine => l !== null);
      if (lines.length) emit(lines);
    }
  } finally {
    signal.removeEventListener("abort", stop);
    proc.kill();
  }
}

/** Follow new lines of one service until the signal aborts. */
export async function followLogs(id: string, signal: AbortSignal, emit: (lines: LogLine[]) => void): Promise<void> {
  const target = await resolveTarget(id);
  if (target.kind === "docker") return followDockerLogs(target.key, signal, emit);
  if (target.kind === "journal") {
    const { journalLine, userBusEnv } = await import("./systemd");
    return followProcess(journalFollowCommand(target.scope, target.unit), signal, journalLine, emit, target.scope === "user" ? userBusEnv() : undefined);
  }
  await Promise.all(target.files.map((file) => followProcess(["tail", "-n", "0", "-F", file.path], signal, (raw) => (raw ? { ...fileLine(raw, file.kind), ...(file.stream ? { stream: file.stream } : {}) } : null), emit)));
}

/* --------------------------- nginx access summary --------------------------- */

const ACCESS_LINE = /^(\S+) \S+ \S+ \[([^\]]+)\] "(\S+) (\S+)[^"]*" (\d{3}) (\d+|-)/;

export interface AccessSummary {
  file: string;
  lines: number;
  from?: string;
  to?: string;
  requests: number;
  status: Record<"2xx" | "3xx" | "4xx" | "5xx" | "other", number>;
  topPaths: { path: string; count: number }[];
  topErrorPaths: { path: string; status: number; count: number }[];
  topIps: { ip: string; count: number }[];
  bytes: number;
}

function top<K>(map: Map<K, number>, limit: number): [K, number][] {
  return [...map.entries()].sort((a, b) => b[1] - a[1]).slice(0, limit);
}

export function summarizeAccess(lines: string[], file: string): AccessSummary {
  const status = { "2xx": 0, "3xx": 0, "4xx": 0, "5xx": 0, other: 0 };
  const paths = new Map<string, number>();
  const errorPaths = new Map<string, number>();
  const ips = new Map<string, number>();
  let requests = 0; let bytes = 0; let from: string | undefined; let to: string | undefined;
  for (const line of lines) {
    const m = ACCESS_LINE.exec(line);
    if (!m) continue;
    requests++;
    const code = Number(m[5]);
    const bucket = code >= 200 && code < 300 ? "2xx" : code < 400 && code >= 300 ? "3xx" : code < 500 && code >= 400 ? "4xx" : code >= 500 && code < 600 ? "5xx" : "other";
    status[bucket]++;
    const path = m[4]!.split("?")[0]!.slice(0, 200);
    paths.set(path, (paths.get(path) ?? 0) + 1);
    if (code >= 400) errorPaths.set(`${code} ${path}`, (errorPaths.get(`${code} ${path}`) ?? 0) + 1);
    ips.set(m[1]!, (ips.get(m[1]!) ?? 0) + 1);
    if (m[6] !== "-") bytes += Number(m[6]);
    const t = lineTime(line);
    if (t) { from ??= t; to = t; }
  }
  return {
    file, lines: lines.length, from, to, requests, status, bytes,
    topPaths: top(paths, 10).map(([path, count]) => ({ path, count })),
    topErrorPaths: top(errorPaths, 10).map(([key, count]) => ({ status: Number(key.slice(0, 3)), path: key.slice(4), count })),
    topIps: top(ips, 10).map(([ip, count]) => ({ ip, count })),
  };
}

export async function nginxAccessSummary(id: string, maxLines = 5_000): Promise<AccessSummary> {
  const target = await resolveTarget(id);
  const access = target.kind === "files" ? target.files.find((f) => f.kind === "access") : undefined;
  if (!access) throw new Error("Service ini tidak punya access log nginx");
  if (!(await Bun.file(access.path).exists())) throw new Error(`File log tidak ditemukan: ${access.path}`);
  try {
    return summarizeAccess(await tailFile(access.path, maxLines, 2 * 1024 * 1024), access.path);
  } catch (error) {
    if (/EACCES|permission/i.test(String(error))) throw new Error(`Tidak ada izin membaca ${access.path}`);
    throw error;
  }
}
