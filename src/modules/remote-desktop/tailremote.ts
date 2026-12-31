/**
 * TailRemote (https://github.com/LewisOrton/tailremote) integration via its
 * CLI. TailRemote offers no library or SDK; the CLI is its supported
 * interface for other programs. Toolsmith never modifies TailRemote: it
 * reads `tailremote status`, starts/stops the host, and exchanges the Direct
 * Network pairing code for a session cookie so the viewer proxy can
 * authenticate server-side.
 */
import { existsSync } from "node:fs";

export interface TailRemoteDisplay {
  name: string;
  detail: string;
  primary: boolean;
}

/**
 * Oldest TailRemote this integration works with. Older releases print the
 * Direct Network token in another form, so the viewer proxy cannot sign in.
 */
export const MIN_TAILREMOTE_VERSION = "2.5.1";

/** Compares dotted numeric versions ("2.5.1" vs "2.10"); a missing part counts as 0. */
export function compareVersions(a: string, b: string): number {
  const pa = a.split(/[.+-]/).map((n) => Number.parseInt(n, 10));
  const pb = b.split(/[.+-]/).map((n) => Number.parseInt(n, 10));
  for (let i = 0; i < Math.max(pa.length, pb.length, 3); i++) {
    const x = Number.isFinite(pa[i]) ? pa[i]! : 0;
    const y = Number.isFinite(pb[i]) ? pb[i]! : 0;
    if (x !== y) return x < y ? -1 : 1;
  }
  return 0;
}

export function isSupportedVersion(version: string): boolean {
  return /^\d+(\.\d+)*/.test(version) && compareVersions(version, MIN_TAILREMOTE_VERSION) >= 0;
}

export function unsupportedVersionMessage(version: string): string {
  return `TailRemote ${version || "versi tidak dikenal"} terlalu lama. Toolsmith butuh TailRemote ${MIN_TAILREMOTE_VERSION} atau lebih baru; perbarui TailRemote, lalu muat ulang.`;
}

export interface TailRemoteStatus {
  installed: boolean;
  version: string;
  /** The oldest version Toolsmith supports, and whether this one is at least that. */
  minVersion: string;
  supported: boolean;
  running: boolean;
  url: string;
  direct: { enabled: boolean; port: number | null };
  displays: TailRemoteDisplay[];
  sessions: string;
  system: string;
  encoder: string;
  error?: string;
}

const CANDIDATES = [
  "/usr/bin/tailremote",
  "/usr/local/bin/tailremote",
  "/opt/homebrew/bin/tailremote",
  "/Applications/TailRemote.app/Contents/MacOS/tailremote",
];

let binaryOverride: string | null = null;
/** Tests point this at a fake CLI. */
export function setTailRemoteBinary(path: string | null) {
  binaryOverride = path;
  cachedToken = null;
  cachedAuthCookie = null;
  authCookieInFlight = null;
}

export function tailRemoteBinary(): string | null {
  if (binaryOverride) return binaryOverride;
  const found = Bun.which("tailremote");
  if (found) return found;
  return CANDIDATES.find((path) => existsSync(path)) ?? null;
}

async function run(args: string[], timeoutMs = 15_000): Promise<{ code: number; out: string; err: string }> {
  const bin = tailRemoteBinary();
  if (!bin) throw new TailRemoteError("TailRemote belum terpasang di server ini.", 404);
  const child = Bun.spawn([bin, ...args], { stdout: "pipe", stderr: "pipe", stdin: "ignore" });
  const timer = setTimeout(() => child.kill(), timeoutMs);
  try {
    const [out, err, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    return { code, out, err };
  } finally {
    clearTimeout(timer);
  }
}

export class TailRemoteError extends Error {
  constructor(message: string, readonly status = 502) {
    super(message);
  }
}

/** Parse the human-readable `tailremote status` output. */
export function parseStatus(text: string): Omit<TailRemoteStatus, "installed"> {
  const lines = text.split(/\r?\n/);
  const field = (name: string) => {
    const line = lines.find((l) => new RegExp("^" + name + ":\\s*", "i").test(l));
    return line ? line.replace(new RegExp("^" + name + ":\\s*", "i"), "").trim() : "";
  };
  const version = (/TailRemote\s+([0-9][\w.+-]*)/.exec(lines[0] ?? "") ?? [])[1] ?? "";
  const status = field("Status");
  const direct = field("Direct");
  const port = /port\s+(\d{1,5})/i.exec(direct);
  const displays: TailRemoteDisplay[] = [];
  const start = lines.findIndex((l) => /^Displays:/i.test(l));
  if (start >= 0) {
    for (const line of lines.slice(start + 1)) {
      const m = /^\s+-\s+(.*)$/.exec(line);
      if (!m) break;
      const text = m[1]!.trim();
      const detail = (/\(([^)]*)\)\s*$/.exec(text) ?? [])[1] ?? "";
      displays.push({
        name: text.replace(/\s*\([^)]*\)\s*$/, ""),
        detail: detail.replace(/,?\s*primary\s*$/i, "").trim(),
        primary: /primary/i.test(detail),
      });
    }
  }
  return {
    version,
    minVersion: MIN_TAILREMOTE_VERSION,
    supported: isSupportedVersion(version),
    running: /^running/i.test(status),
    url: /^https?:\/\//.test(field("URL")) ? field("URL") : "",
    direct: { enabled: /^enabled/i.test(direct), port: port ? Number(port[1]) : null },
    displays,
    sessions: field("Sessions"),
    system: field("System"),
    encoder: (/encoder=([^,\s]+)/.exec(field("GPU/Enc")) ?? [])[1] ?? "",
  };
}

const EMPTY: Omit<TailRemoteStatus, "installed"> = {
  version: "", minVersion: MIN_TAILREMOTE_VERSION, supported: false, running: false, url: "",
  direct: { enabled: false, port: null }, displays: [], sessions: "", system: "", encoder: "",
};

export async function tailRemoteStatus(): Promise<TailRemoteStatus> {
  if (!tailRemoteBinary()) return { installed: false, ...EMPTY };
  try {
    const { out, err } = await run(["status"]);
    const parsed = parseStatus(out || err);
    if (!parsed.version) {
      // Some releases leave the version out of `status`; ask for it directly.
      const reported = await run(["--version"], 5_000).catch(() => null);
      const version = (/tailremote\s+([0-9][\w.+-]*)/i.exec(reported?.out ?? "") ?? [])[1] ?? "";
      if (version) Object.assign(parsed, { version, supported: isSupportedVersion(version) });
    }
    return { installed: true, ...parsed };
  } catch (error) {
    return { installed: true, ...EMPTY, error: error instanceof Error ? error.message : String(error) };
  }
}

export async function tailRemoteControl(action: "start" | "stop"): Promise<TailRemoteStatus> {
  const { code, out, err } = await run([action], 30_000);
  if (code !== 0) {
    throw new TailRemoteError(`tailremote ${action} gagal: ${(err || out).trim().slice(0, 300) || "kode " + code}`);
  }
  cachedToken = null;
  cachedAuthCookie = null;
  return tailRemoteStatus();
}

// ---- Direct Network auth (never sent to the browser) --------------------
// TailRemote 2.6 changed Direct Network auth: `tailremote direct token` now
// prints a short pairing code, not a cookie value. Opening /T/<code> once
// exchanges it for a trusted-device session cookie (`tr_sess`), which is
// what authenticated requests carry. Older releases printed a long token
// that was itself the `tr_auth` cookie; that form is kept as a fallback
// when the exchange yields no session cookie.
let cachedToken: { value: string; at: number } | null = null;
const TOKEN_TTL_MS = 60_000;
let cachedAuthCookie: string | null = null;
let authCookieInFlight: Promise<string> | null = null;

export async function directToken(fresh = false): Promise<string> {
  if (!fresh && cachedToken && Date.now() - cachedToken.at < TOKEN_TTL_MS) return cachedToken.value;
  const status = await tailRemoteStatus();
  if (status.installed && !status.supported) throw new TailRemoteError(unsupportedVersionMessage(status.version), 409);
  const { code, out } = await run(["direct", "token"]);
  const token = out.trim().split(/\s+/).pop() ?? "";
  if (code !== 0 || !/^[A-Za-z0-9_-]{4,128}$/.test(token)) {
    throw new TailRemoteError("Token Direct Network TailRemote tidak bisa dibaca. Jalankan: tailremote direct on", 409);
  }
  cachedToken = { value: token, at: Date.now() };
  return token;
}

function sessionCookieFrom(headers: Headers): string | null {
  const values = typeof headers.getSetCookie === "function"
    ? headers.getSetCookie()
    : [headers.get("set-cookie") ?? ""];
  for (const value of values) {
    const pair = value.split(";")[0]?.trim() ?? "";
    if (/^tr_sess=[A-Za-z0-9_-]+$/.test(pair)) return pair;
  }
  return null;
}

async function exchangePairingCode(origin: string, fresh: boolean): Promise<string> {
  const token = await directToken(fresh);
  try {
    const res = await fetch(`${origin}/T/${encodeURIComponent(token)}`, {
      redirect: "manual",
      headers: { "user-agent": "Toolsmith Remote Desktop" },
      signal: AbortSignal.timeout(15_000),
    });
    const cookie = sessionCookieFrom(res.headers);
    await res.body?.cancel().catch(() => {});
    if (cookie) return cookie;
  } catch {
    // Fall through to the legacy cookie form below; the proxied request
    // itself reports an unreachable host with a clearer error.
  }
  return "tr_auth=" + token;
}

/**
 * Cookie header that authenticates to TailRemote Direct Network at
 * `origin`, e.g. "tr_sess=...". The exchanged session cookie is cached
 * until a request is refused (401), so pairing does not mint a new
 * trusted-device credential per request. Concurrent callers share one
 * exchange. `fresh` forces a new pairing-code read and exchange.
 */
export async function directAuthCookie(origin: string, fresh = false): Promise<string> {
  if (!fresh && cachedAuthCookie) return cachedAuthCookie;
  if (!fresh && authCookieInFlight) return authCookieInFlight;
  const pending = exchangePairingCode(origin, fresh).then((cookie) => {
    cachedAuthCookie = cookie;
    return cookie;
  }).finally(() => {
    if (authCookieInFlight === pending) authCookieInFlight = null;
  });
  authCookieInFlight = pending;
  return pending;
}

export function forgetDirectToken() {
  cachedToken = null;
  cachedAuthCookie = null;
}
