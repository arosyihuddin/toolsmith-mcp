/**
 * systemd services, system and user scope, collected with one list call and one
 * batched `systemctl show` per scope rather than a process per unit.
 */
import { readCgroupMemory } from "../process/memory";
import type { LogLine, ServiceInfo, ServiceStatus } from "./types";
import { cpuPercentFromSample, detectLevel, priorityLevel, run, stripAnsi, which, worstLevel } from "./util";

export type SystemdScope = "system" | "user";

interface ListedUnit { unit: string; load: string; active: string; sub: string; description: string }

const SHOW_PROPS = ["Id", "Description", "ActiveState", "SubState", "MainPID", "ActiveEnterTimestamp", "MemoryCurrent", "CPUUsageNSec", "NRestarts", "UnitFileState", "FragmentPath"];

export function systemdAvailable(): { available: boolean; error?: string } {
  if (!which("systemctl")) return { available: false, error: "systemd tidak tersedia" };
  return { available: true };
}

export function scopeArgs(scope: SystemdScope): string[] {
  return scope === "user" ? ["--user"] : [];
}

/**
 * `systemctl --user` needs the user's bus. A Toolsmith started outside a login
 * session (cron, a system unit, a container) may not have the variables set.
 */
export function userBusEnv(): Record<string, string | undefined> | undefined {
  if (process.env.XDG_RUNTIME_DIR && process.env.DBUS_SESSION_BUS_ADDRESS) return undefined;
  const runtime = process.env.XDG_RUNTIME_DIR ?? (typeof process.getuid === "function" ? `/run/user/${process.getuid()}` : undefined);
  if (!runtime) return undefined;
  return { XDG_RUNTIME_DIR: runtime, DBUS_SESSION_BUS_ADDRESS: process.env.DBUS_SESSION_BUS_ADDRESS ?? `unix:path=${runtime}/bus` };
}

export function envFor(scope: SystemdScope) {
  return scope === "user" ? userBusEnv() : undefined;
}

/** Parse `systemctl show` output: blocks of KEY=value separated by blank lines. */
export function parseShow(text: string): Record<string, string>[] {
  const blocks: Record<string, string>[] = [];
  let current: Record<string, string> = {};
  for (const line of text.split("\n")) {
    if (line === "") {
      if (Object.keys(current).length) blocks.push(current);
      current = {};
      continue;
    }
    const index = line.indexOf("=");
    if (index > 0) current[line.slice(0, index)] = line.slice(index + 1);
  }
  if (Object.keys(current).length) blocks.push(current);
  return blocks;
}

/** `systemctl show`, retried without `--timestamp=unix` on systemd older than 248. */
export async function showUnits(scope: SystemdScope, props: string[], units: string[]): Promise<Record<string, string>[]> {
  const base = [...scopeArgs(scope), "show", "--no-pager", "-p", props.join(",")];
  const env = envFor(scope);
  let result = await run("systemctl", [...base.slice(0, -2), "--timestamp=unix", ...base.slice(-2), ...units], { timeoutMs: 8_000, env });
  if (result.code !== 0 && /timestamp/i.test(result.stderr)) result = await run("systemctl", [...base, ...units], { timeoutMs: 8_000, env });
  return parseShow(result.stdout);
}

function unitStatus(active: string, sub: string): ServiceStatus {
  if (active === "failed" || sub === "failed") return "failed";
  if (active === "activating" || active === "reloading" || active === "deactivating" || sub === "auto-restart") return "restarting";
  if (active === "active") return sub === "exited" ? "exited" : "running";
  if (active === "inactive") return "stopped";
  return "unknown";
}

/** Unit names escape characters as \xNN ("app-foo\x2dbar"); show them readable. */
export function unescapeUnit(name: string): string {
  return name.replace(/\\x([0-9a-fA-F]{2})/g, (_, hex: string) => String.fromCharCode(parseInt(hex, 16)));
}

function numberOrUndefined(value: string | undefined): number | undefined {
  if (!value || value === "[not set]" || value === "infinity") return undefined;
  const n = Number(value);
  return Number.isFinite(n) && n < 2 ** 63 - 2 ? n : undefined;
}

/** systemd timestamps look like "Mon 2026-12-28 09:03:31 WIB"; keep them only if Date can read the core. */
export function systemdTime(value: string | undefined): string | undefined {
  if (!value) return undefined;
  // `--timestamp=unix` (systemd 248+) gives "@<seconds>", free of time zone guessing.
  const unix = /^@(\d+)$/.exec(value);
  if (unix) return Number(unix[1]) > 0 ? new Date(Number(unix[1]) * 1000).toISOString() : undefined;
  const match = /(\d{4}-\d\d-\d\d) (\d\d:\d\d:\d\d)/.exec(value);
  if (!match) return undefined;
  const date = new Date(`${match[1]}T${match[2]}`);
  return Number.isNaN(date.getTime()) ? undefined : date.toISOString();
}

/**
 * By default only units worth watching are returned (running, failed, starting,
 * or enabled but stopped); `all` adds every loaded service.
 */
export async function listSystemdServices(scope: SystemdScope, all: boolean): Promise<ServiceInfo[]> {
  const listed = await run("systemctl", [...scopeArgs(scope), "list-units", "--type=service", "--all", "--output=json", "--no-pager", "--plain"], { timeoutMs: 5_000, env: envFor(scope) });
  if (listed.code !== 0) {
    // No user bus (no login session for this user) just means no user services.
    if (scope === "user" && /bus|XDG_RUNTIME_DIR/i.test(listed.stderr)) return [];
    throw new Error(listed.stderr.trim() || "systemctl list-units gagal");
  }
  let units: ListedUnit[] = [];
  try { units = JSON.parse(listed.stdout) as ListedUnit[]; } catch { throw new Error("Output systemctl tidak bisa dibaca"); }
  units = units.filter((u) => u.load === "loaded" && !u.unit.includes("@.service"));
  // Finished one-shot units (active/exited) are mostly boot tasks: hidden unless asked.
  if (!all) units = units.filter((u) => u.sub === "failed" || (u.active !== "inactive" && u.sub !== "exited"));
  if (units.length === 0) return [];

  const props = new Map((await showUnits(scope, SHOW_PROPS, units.map((u) => u.unit))).map((block) => [block.Id ?? "", block]));
  return units.map((u) => {
    const p = props.get(u.unit) ?? {};
    const pid = numberOrUndefined(p.MainPID);
    const status = unitStatus(u.active, u.sub);
    return {
      id: `systemd:${scope}:${u.unit}`,
      source: "systemd",
      name: unescapeUnit(u.unit.replace(/\.service$/, "")),
      description: u.description || p.Description,
      status,
      state: `${u.active}/${u.sub}`,
      group: scope,
      startedAt: status === "running" ? systemdTime(p.ActiveEnterTimestamp) : undefined,
      cpuPercent: status === "running" ? cpuPercentFromSample(`systemd:${scope}:${u.unit}`, numberOrUndefined(p.CPUUsageNSec)) : undefined,
      memoryBytes: numberOrUndefined(p.MemoryCurrent),
      restarts: numberOrUndefined(p.NRestarts),
      pid: pid && pid > 0 ? pid : undefined,
      ports: [],
      hasLogs: true,
    } satisfies ServiceInfo;
  });
}

const DETAIL_PROPS = [...SHOW_PROPS, "ExecStart", "User", "Group", "WorkingDirectory", "Restart", "Type", "InactiveEnterTimestamp", "ExecMainStatus", "Result", "TasksCurrent", "MemoryPeak", "ControlGroup"];

export async function systemdDetail(scope: SystemdScope, unit: string) {
  const p = (await showUnits(scope, DETAIL_PROPS, [unit]))[0] ?? {};
  // ExecStart is "{ path=/usr/bin/x ; argv[]=/usr/bin/x --flag ; ... }".
  const argv = /argv\[\]=([^;]*)/.exec(p.ExecStart ?? "")?.[1]?.trim();
  // Split the unit's memory into process memory vs reclaimable cache, and list what runs in it.
  const cgroup = p.ControlGroup ? await readCgroupMemory(p.ControlGroup) : undefined;
  return {
    unit,
    scope,
    type: p.Type,
    command: argv || undefined,
    user: p.User || undefined,
    group: p.Group || undefined,
    workingDir: p.WorkingDirectory || undefined,
    restartPolicy: p.Restart,
    unitFile: p.FragmentPath || undefined,
    unitFileState: p.UnitFileState || undefined,
    startedAt: systemdTime(p.ActiveEnterTimestamp),
    stoppedAt: systemdTime(p.InactiveEnterTimestamp),
    result: p.Result,
    exitStatus: numberOrUndefined(p.ExecMainStatus),
    tasks: numberOrUndefined(p.TasksCurrent),
    memoryPeakBytes: numberOrUndefined(p.MemoryPeak),
    ...(cgroup ? { memory: { totalBytes: cgroup.totalBytes, processBytes: cgroup.anonBytes, cacheBytes: cgroup.fileBytes }, processes: cgroup.processes, processCount: cgroup.processCount } : {}),
    restarts: numberOrUndefined(p.NRestarts),
  };
}

interface JournalEntry { MESSAGE?: string | number[]; PRIORITY?: string; __REALTIME_TIMESTAMP?: string; _TRANSPORT?: string }

export function journalLine(raw: string): LogLine | null {
  let entry: JournalEntry;
  try { entry = JSON.parse(raw) as JournalEntry; } catch { return null; }
  // Binary or non-UTF-8 messages come as byte arrays.
  const text = stripAnsi(Array.isArray(entry.MESSAGE) ? Buffer.from(entry.MESSAGE).toString("utf8") : String(entry.MESSAGE ?? ""));
  const micros = Number(entry.__REALTIME_TIMESTAMP);
  return {
    t: Number.isFinite(micros) ? new Date(micros / 1000).toISOString() : undefined,
    text,
    // journald marks all stdout as priority 6, so the text decides unless the priority is worse.
    level: worstLevel(priorityLevel(entry.PRIORITY), detectLevel(text)),
  };
}

function journalArgs(scope: SystemdScope, unit: string): string[] {
  return [scope === "user" ? "--user-unit" : "--unit", unit, "--output=json", "--output-fields=MESSAGE,PRIORITY,__REALTIME_TIMESTAMP", "--no-pager"];
}

export async function journalLogs(scope: SystemdScope, unit: string, options: { lines: number; since?: string }): Promise<LogLine[]> {
  const args = [...journalArgs(scope, unit), "-n", String(options.lines)];
  if (options.since) args.push("--since", new Date(options.since).toISOString().replace("T", " ").slice(0, 19), "--utc");
  // A user unit's journal is the user's own; --user keeps it readable without root.
  const result = await run("journalctl", scope === "user" ? ["--user", ...args] : args, { timeoutMs: 10_000, maxBytes: 8 * 1024 * 1024, env: envFor(scope) });
  if (result.code !== 0 && !result.stdout) throw new Error(result.stderr.trim() || "journalctl gagal");
  const lines = result.stdout.split("\n").map(journalLine).filter((line): line is LogLine => line !== null);
  if (lines.length === 0 && /not seeing messages|permission|No journal files/i.test(result.stderr)) {
    throw new Error("Tidak ada izin membaca journal sistem (tambahkan user ke grup systemd-journal atau adm)");
  }
  return lines;
}

export function journalFollowCommand(scope: SystemdScope, unit: string): string[] {
  const args = [...journalArgs(scope, unit), "-n", "0", "--follow"];
  return ["journalctl", ...(scope === "user" ? ["--user", ...args] : args)];
}

/**
 * One unit by name, even when it is stopped and no longer in the loaded list
 * (a stopped static unit drops out of `list-units`, but can still be started).
 */
export async function systemdLookup(scope: SystemdScope, unit: string): Promise<ServiceInfo | undefined> {
  if (!/^[A-Za-z0-9@._:\\-]+\.service$/.test(unit)) return undefined;
  const p = (await showUnits(scope, [...SHOW_PROPS, "LoadState", "SubState"], [unit]))[0];
  if (!p || p.LoadState !== "loaded") return undefined;
  const status = unitStatus(p.ActiveState ?? "inactive", p.SubState ?? "dead");
  const pid = numberOrUndefined(p.MainPID);
  return {
    id: `systemd:${scope}:${unit}`,
    source: "systemd",
    name: unescapeUnit(unit.replace(/\.service$/, "")),
    description: p.Description,
    status,
    state: `${p.ActiveState}/${p.SubState}`,
    group: scope,
    startedAt: status === "running" ? systemdTime(p.ActiveEnterTimestamp) : undefined,
    memoryBytes: numberOrUndefined(p.MemoryCurrent),
    restarts: numberOrUndefined(p.NRestarts),
    pid: pid && pid > 0 ? pid : undefined,
    ports: [],
    hasLogs: true,
  };
}

