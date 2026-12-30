/**
 * Run agent and terminal commands in their own systemd scope.
 *
 * Without it, every process an agent starts (and every daemon it leaves behind,
 * like a Gradle or Kotlin daemon after a build) lives in the Toolsmith
 * service's cgroup: systemd then reports all of their memory as Toolsmith's,
 * and nothing shows where it went. In a scope, the command keeps its PID (the
 * wrapper exec()s it), so output, timeouts and process-group signals work as
 * before, but its memory is counted separately and anything left behind stays
 * visible as a `toolsmith-cmd-*.scope` unit that can be stopped.
 *
 * Only on Linux with a reachable systemd user manager; elsewhere, or with
 * TOOLSMITH_SCOPE_COMMANDS=0, commands run directly as before.
 */
import { randomBytes } from "node:crypto";
import { spawnSync } from "node:child_process";

export const SCOPE_PREFIX = "toolsmith-cmd-";

let available: boolean | undefined;

function userBusEnv(): NodeJS.ProcessEnv {
  if (process.env.XDG_RUNTIME_DIR && process.env.DBUS_SESSION_BUS_ADDRESS) return process.env;
  const runtime = process.env.XDG_RUNTIME_DIR ?? (typeof process.getuid === "function" ? `/run/user/${process.getuid()}` : undefined);
  if (!runtime) return process.env;
  return { ...process.env, XDG_RUNTIME_DIR: runtime, DBUS_SESSION_BUS_ADDRESS: process.env.DBUS_SESSION_BUS_ADDRESS ?? `unix:path=${runtime}/bus` };
}

/** Checked once: systemd-run exists and the user manager accepts a scope. */
export function scopesAvailable(): boolean {
  if (available !== undefined) return available;
  if (process.platform !== "linux" || process.env.TOOLSMITH_SCOPE_COMMANDS === "0" || process.env.NODE_ENV === "test") return (available = false);
  try {
    const probe = spawnSync("systemd-run", ["--user", "--scope", "--quiet", "--collect", "--", "true"], { env: userBusEnv(), timeout: 5_000, stdio: "ignore" });
    available = probe.status === 0;
  } catch {
    available = false;
  }
  return available;
}

/** Short, readable description: the first line of the command, trimmed. */
function describe(label: string, argv: string[]): string {
  const text = argv[argv.length - 1] ?? "";
  const first = text.split("\n")[0]!.trim();
  return `${label}: ${first.length > 120 ? first.slice(0, 117) + "…" : first}`;
}

export interface ScopedCommand {
  command: string;
  args: string[];
  env: NodeJS.ProcessEnv;
  /** systemd unit name, when the command runs in a scope. */
  unit?: string;
}

let literal: string[] | undefined;
/** systemd 254+ rewrites $VAR and  in scope arguments, which mangles shell commands. */
function literalArgs() {
  literal ??= spawnSync("systemd-run", ["--help"], { encoding: "utf8" }).stdout?.includes("--expand-environment") ? ["--expand-environment=no"] : [];
  return literal;
}

/**
 * Wrap a command so it starts in a new transient scope. Returns the original
 * command unchanged when scopes are not available.
 */
export function inScope(command: string, args: string[], label: string, env: NodeJS.ProcessEnv = process.env): ScopedCommand {
  if (!scopesAvailable()) return { command, args, env };
  const unit = `${SCOPE_PREFIX}${Date.now().toString(36)}-${randomBytes(3).toString("hex")}.scope`;
  const busEnv = { ...env, ...pick(userBusEnv(), ["XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"]) };
  return {
    command: "systemd-run",
    args: ["--user", "--scope", "--quiet", "--collect", ...literalArgs(), "--unit", unit, "--description", describe(label, [command, ...args]), "--", command, ...args],
    env: busEnv,
    unit,
  };
}

function pick(env: NodeJS.ProcessEnv, keys: string[]): NodeJS.ProcessEnv {
  const out: NodeJS.ProcessEnv = {};
  for (const key of keys) if (env[key] !== undefined) out[key] = env[key];
  return out;
}
