import type { LogLine } from "./types";

export interface RunResult {
  code: number;
  stdout: string;
  stderr: string;
  timedOut: boolean;
}

/**
 * Run a command and capture its output with hard limits on time and size, so a
 * slow or chatty tool can never hold memory or a request for long.
 */
export async function run(command: string, args: string[], options: { timeoutMs?: number; maxBytes?: number; env?: Record<string, string | undefined> } = {}): Promise<RunResult> {
  const timeoutMs = options.timeoutMs ?? 5_000;
  const maxBytes = options.maxBytes ?? 4 * 1024 * 1024;
  let proc: ReturnType<typeof Bun.spawn>;
  try {
    proc = Bun.spawn([command, ...args], { stdout: "pipe", stderr: "pipe", stdin: "ignore", env: options.env ? { ...process.env, ...options.env } : undefined });
  } catch (error) {
    return { code: 127, stdout: "", stderr: error instanceof Error ? error.message : String(error), timedOut: false };
  }
  let timedOut = false;
  const timer = setTimeout(() => { timedOut = true; proc.kill("SIGKILL"); }, timeoutMs);
  const read = async (stream: ReadableStream<Uint8Array> | null | undefined | number) => {
    if (!stream || typeof stream === "number") return "";
    const chunks: Uint8Array[] = [];
    let size = 0;
    for await (const chunk of stream) {
      if (size >= maxBytes) continue;
      chunks.push(size + chunk.byteLength > maxBytes ? chunk.subarray(0, maxBytes - size) : chunk);
      size += chunk.byteLength;
    }
    return Buffer.concat(chunks).toString("utf8");
  };
  const [stdout, stderr, code] = await Promise.all([read(proc.stdout as ReadableStream<Uint8Array>), read(proc.stderr as ReadableStream<Uint8Array>), proc.exited]);
  clearTimeout(timer);
  return { code, stdout, stderr, timedOut };
}

const whichCache = new Map<string, string | null>();
/** Resolve a binary on PATH once; the answer rarely changes while Toolsmith runs. */
export function which(command: string): string | null {
  if (!whichCache.has(command)) whichCache.set(command, Bun.which(command) ?? null);
  return whichCache.get(command)!;
}

/**
 * Short-lived memo with in-flight sharing: several console tabs polling at once
 * cause one collection, and nothing is kept once the TTL passes.
 */
const memo = new Map<string, { at: number; value: Promise<unknown> }>();
/** Drop cached entries whose key starts with `prefix` (after an action changed the state). */
export function forget(prefix: string) {
  for (const key of memo.keys()) if (key.startsWith(prefix)) memo.delete(key);
}

export function cached<T>(key: string, ttlMs: number, load: () => Promise<T>): Promise<T> {
  const now = Date.now();
  const hit = memo.get(key);
  if (hit && now - hit.at < ttlMs) return hit.value as Promise<T>;
  const value = load();
  memo.set(key, { at: now, value });
  value.catch(() => memo.delete(key));
  // Drop stale entries so the map never grows with unused keys.
  for (const [k, entry] of memo) if (now - entry.at > 60_000) memo.delete(k);
  return value;
}

const LEVEL_PATTERNS: [NonNullable<LogLine["level"]>, RegExp][] = [
  ["error", /\b(error|err|erro|ftl|fatal|panic|crit(ical)?|emerg|alert|exception|traceback|failed|failure)\b|level=(error|fatal)|"level":\s*"?(error|fatal|50|60)\b/i],
  ["warn", /\b(warn(ing)?|wrn|deprecated)\b|level=warn|"level":\s*"?(warn|40)\b/i],
  ["debug", /\b(debug|dbg|trace|trc|verbose)\b|level=(debug|trace)/i],
];

// eslint-disable-next-line no-control-regex
const ANSI = /\u001b\[[0-9;?]*[ -/]*[@-~]|\u001b\][^\u0007]*(\u0007|\u001b\\)/g;
/** Terminal colour codes are noise in a web log view. */
export function stripAnsi(text: string): string {
  return text.includes("\u001b") ? text.replace(ANSI, "") : text;
}

const SEVERITY: Record<NonNullable<LogLine["level"]>, number> = { debug: 0, info: 1, warn: 2, error: 3 };
/** The more severe of two levels (journald tags every stdout line as info). */
export function worstLevel(a: LogLine["level"], b: LogLine["level"]): LogLine["level"] {
  if (!a) return b;
  if (!b) return a;
  return SEVERITY[a] >= SEVERITY[b] ? a : b;
}

const EXPLICIT_LEVEL = [
  /\blevel[=:]\s*"?([a-z]+)/i,                         // level=info, level: warn, "level":"error"
  /"(?:level|severity|lvl)"\s*:\s*"?([a-z]+|\d{2})/i,   // JSON loggers (pino uses numbers)
  // Upper-case level within the first few fields: "WRN msg", "<date> <time> INFO msg", "[ERROR] msg".
  /^(?:\S+\s+){0,3}\[?(TRACE|TRC|DEBUG|DBG|INFO|INF|NOTICE|WARN|WARNING|WRN|ERROR|ERR|ERRO|FATAL|FTL|CRIT|PANIC)\]?[\s:]/,
  /\[(trace|debug|info|notice|warn|warning|error|crit|alert|emerg)\]/i, // nginx error log, many others
];

function namedLevel(name: string): LogLine["level"] | undefined {
  const value = name.toLowerCase();
  if (/^\d+$/.test(value)) { const n = Number(value); return n >= 50 ? "error" : n >= 40 ? "warn" : n >= 30 ? "info" : "debug"; }
  if (/^(err|erro|error|fatal|ftl|crit|critical|panic|alert|emerg)$/.test(value)) return "error";
  if (/^(warn|warning|wrn)$/.test(value)) return "warn";
  if (/^(debug|dbg|trace|trc|verbose)$/.test(value)) return "debug";
  if (/^(info|inf|notice|information)$/.test(value)) return "info";
  return undefined;
}

/**
 * Guess a log level, cheap enough for every line. A level the line states
 * itself wins; words like "failed" only count when there is none.
 */
export function detectLevel(text: string): LogLine["level"] {
  const head = text.length > 400 ? text.slice(0, 400) : text;
  for (const pattern of EXPLICIT_LEVEL) {
    const match = pattern.exec(head);
    const level = match?.[1] ? namedLevel(match[1]) : undefined;
    if (level) return level;
  }
  for (const [level, pattern] of LEVEL_PATTERNS) if (pattern.test(head)) return level;
  return "info";
}

/** journald / syslog priority (0 emerg .. 7 debug) to a level. */
export function priorityLevel(priority: unknown): LogLine["level"] | undefined {
  const value = Number(priority);
  if (!Number.isFinite(value)) return undefined;
  if (value <= 3) return "error";
  if (value === 4) return "warn";
  if (value === 7) return "debug";
  return "info";
}

/** CPU percentage from two cumulative nanosecond samples, kept per key between polls. */
const cpuSamples = new Map<string, { at: number; ns: number }>();
export function cpuPercentFromSample(key: string, usageNs: number | undefined): number | undefined {
  if (usageNs === undefined || !Number.isFinite(usageNs)) return undefined;
  const now = performance.now();
  const previous = cpuSamples.get(key);
  cpuSamples.set(key, { at: now, ns: usageNs });
  if (cpuSamples.size > 2_000) cpuSamples.clear();
  if (!previous || now <= previous.at || usageNs < previous.ns) return undefined;
  const elapsedNs = (now - previous.at) * 1e6;
  return Math.round(((usageNs - previous.ns) / elapsedNs) * 1000) / 10;
}

/** Read roughly the last `lines` lines of a file without loading all of it. */
export async function tailFile(path: string, lines: number, maxBytes = 512 * 1024): Promise<string[]> {
  const file = Bun.file(path);
  const size = file.size;
  const start = Math.max(0, size - maxBytes);
  const text = await file.slice(start, size).text();
  const all = text.split("\n");
  if (start > 0) all.shift(); // first line is probably cut
  if (all.length && all[all.length - 1] === "") all.pop();
  return all.slice(-lines);
}

export function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}
