/**
 * TailRemote (https://github.com/LewisOrton/tailremote) integration via its
 * CLI. TailRemote offers no library or SDK; the CLI is its supported
 * interface for other programs. Toolsmith never modifies TailRemote: it
 * reads `tailremote status`, starts/stops the host, and reads the Direct
 * Network token so the viewer proxy can authenticate server-side.
 */
import { existsSync } from "node:fs";

export interface TailRemoteDisplay {
  name: string;
  detail: string;
  primary: boolean;
}

export interface TailRemoteStatus {
  installed: boolean;
  version: string;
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
  version: "", running: false, url: "", direct: { enabled: false, port: null },
  displays: [], sessions: "", system: "", encoder: "",
};

export async function tailRemoteStatus(): Promise<TailRemoteStatus> {
  if (!tailRemoteBinary()) return { installed: false, ...EMPTY };
  try {
    const { out, err } = await run(["status"]);
    const parsed = parseStatus(out || err);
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
  return tailRemoteStatus();
}

// ---- Direct Network token (never sent to the browser) -------------------
let cachedToken: { value: string; at: number } | null = null;
const TOKEN_TTL_MS = 60_000;

export async function directToken(fresh = false): Promise<string> {
  if (!fresh && cachedToken && Date.now() - cachedToken.at < TOKEN_TTL_MS) return cachedToken.value;
  const { code, out } = await run(["direct", "token"]);
  const token = out.trim().split(/\s+/).pop() ?? "";
  if (code !== 0 || !/^[A-Za-z0-9_-]{4,128}$/.test(token)) {
    throw new TailRemoteError("Token Direct Network TailRemote tidak bisa dibaca. Jalankan: tailremote direct on", 409);
  }
  cachedToken = { value: token, at: Date.now() };
  return token;
}

export function forgetDirectToken() {
  cachedToken = null;
}
