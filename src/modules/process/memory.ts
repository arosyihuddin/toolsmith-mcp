/**
 * Where Toolsmith's memory goes, as systemd counts it.
 *
 * systemd charges a service for every process in its cgroup plus the page
 * cache those processes touched. A daemon that an agent command leaves behind
 * (a Gradle daemon after a build, an adb server) stays in that cgroup after it
 * detaches, so a ~100 MB runtime can show up as several GB. This module reads
 * the cgroup directly and splits the figure into: the runtime itself, its
 * attached children (upstream MCP servers, running commands), detached
 * leftovers, and cache. Commands run in their own `toolsmith-cmd-*` scopes
 * (see lib/command-scope) are listed here too, so survivors there are visible.
 */
import { readdir, readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { spawn } from "node:child_process";
import { SCOPE_PREFIX } from "../../lib/command-scope";
import { listProcesses } from "./manager";

const CGROUP_ROOT = "/sys/fs/cgroup";
const SCOPE_NAME = /^toolsmith-cmd-[a-z0-9-]+\.scope$/;

export interface CgroupProcess {
  pid: number;
  /** Internal: first argv entry, used to match upstream commands. Not sent to clients. */
  argv0?: string;
  ppid: number;
  name: string;
  command: string;
  memoryRssBytes: number;
  startedAt?: string;
  /** "self" is the runtime; "attached" descends from it; "detached" was re-parented away. */
  relation: "self" | "attached" | "detached";
  /** Registered in Toolsmith's process monitor (a running command or terminal). */
  managed: boolean;
}

export interface MemoryGroup {
  /** systemd unit name, e.g. toolsmith.service or toolsmith-cmd-….scope */
  unit: string;
  kind: "service" | "scope";
  description?: string;
  totalBytes: number;
  anonBytes: number;
  fileBytes: number;
  kernelBytes: number;
  shmemBytes: number;
  processes: CgroupProcess[];
}

export interface MemoryBreakdown {
  supported: boolean;
  reason?: string;
  service?: MemoryGroup;
  scopes: MemoryGroup[];
  /** Sums over service + scopes, in bytes. */
  totals?: { runtime: number; attached: number; detached: number; cache: number; other: number; all: number };
}

async function readText(path: string) {
  try { return await readFile(path, "utf8"); } catch { return undefined; }
}

async function ownCgroup(): Promise<string | undefined> {
  const text = await readText("/proc/self/cgroup");
  const line = text?.split("\n").find((entry) => entry.startsWith("0::"));
  const path = line?.slice(3).trim();
  return path && path !== "/" ? path : undefined;
}

let bootTimeMs: number | undefined;
let clockTicks = 100;
async function startTime(fields: string[]): Promise<string | undefined> {
  if (bootTimeMs === undefined) {
    const stat = await readText("/proc/stat");
    const btime = stat?.match(/^btime\s+(\d+)/m);
    bootTimeMs = btime ? Number(btime[1]) * 1000 : 0;
  }
  const ticks = Number(fields[19]);
  if (!bootTimeMs || !Number.isFinite(ticks)) return undefined;
  return new Date(bootTimeMs + (ticks / clockTicks) * 1000).toISOString();
}

interface ProcInfo { pid: number; ppid: number; name: string; command: string; argv0: string; rss: number; startedAt?: string }

async function procInfo(pid: number): Promise<ProcInfo | undefined> {
  const [stat, status, cmdline] = await Promise.all([readText(`/proc/${pid}/stat`), readText(`/proc/${pid}/status`), readText(`/proc/${pid}/cmdline`)]);
  if (!stat) return undefined;
  const close = stat.lastIndexOf(")");
  const name = stat.slice(stat.indexOf("(") + 1, close);
  const fields = stat.slice(close + 2).split(/\s+/);
  const rss = status?.match(/^VmRSS:\s+(\d+)\s+kB/m);
  const command = (cmdline ?? "").split("\0").filter(Boolean).join(" ");
  const argv0 = (cmdline ?? "").split("\0")[0] ?? "";
  return { pid, ppid: Number(fields[1]), name, argv0, command: command.length > 400 ? command.slice(0, 397) + "…" : command || `[${name}]`, rss: rss ? Number(rss[1]) * 1024 : 0, startedAt: await startTime(fields) };
}

function statValue(stat: string | undefined, key: string): number {
  const match = stat?.match(new RegExp(`^${key}\\s+(\\d+)`, "m"));
  return match ? Number(match[1]) : 0;
}

async function readGroup(path: string, unit: string, kind: MemoryGroup["kind"], related: (info: ProcInfo) => CgroupProcess["relation"], managedPids: Set<number>): Promise<MemoryGroup | undefined> {
  const dir = join(CGROUP_ROOT, path);
  const [current, stat, procs] = await Promise.all([readText(join(dir, "memory.current")), readText(join(dir, "memory.stat")), readText(join(dir, "cgroup.procs"))]);
  if (current === undefined) return undefined;
  const pids = (procs ?? "").split("\n").map(Number).filter((pid) => pid > 0);
  const infos = (await Promise.all(pids.map(procInfo))).filter((info): info is ProcInfo => Boolean(info));
  const processes = infos
    .map((info) => ({ argv0: info.argv0, pid: info.pid, ppid: info.ppid, name: info.name, command: info.command, memoryRssBytes: info.rss, ...(info.startedAt ? { startedAt: info.startedAt } : {}), relation: related(info), managed: managedPids.has(info.pid) }))
    .sort((a, b) => b.memoryRssBytes - a.memoryRssBytes);
  return {
    unit,
    kind,
    totalBytes: Number(current.trim()) || 0,
    anonBytes: statValue(stat, "anon"),
    fileBytes: statValue(stat, "file"),
    kernelBytes: statValue(stat, "kernel"),
    shmemBytes: statValue(stat, "shmem"),
    processes,
  };
}

async function scopeDescription(unit: string): Promise<string | undefined> {
  return new Promise((resolve) => {
    const child = spawn("systemctl", ["--user", "show", "-p", "Description", "--value", unit], { stdio: ["ignore", "pipe", "ignore"] });
    let out = "";
    child.stdout.on("data", (chunk: Buffer) => { out += chunk; });
    child.on("error", () => resolve(undefined));
    child.on("close", () => resolve(out.trim() || undefined));
    setTimeout(() => { child.kill(); resolve(undefined); }, 3_000).unref?.();
  });
}

/**
 * Memory and processes of any cgroup (e.g. a systemd unit's ControlGroup),
 * for Server Mode's service detail. Processes are capped at `limit`, largest first.
 */
export async function readCgroupMemory(path: string, limit = 20): Promise<{ totalBytes: number; anonBytes: number; fileBytes: number; processes: { pid: number; name: string; command: string; memoryRssBytes: number }[]; processCount: number } | undefined> {
  if (process.platform !== "linux" || !path.startsWith("/") || path.includes("..")) return undefined;
  const group = await readGroup(path, path.split("/").pop() ?? path, "service", () => "attached", new Set());
  if (!group) return undefined;
  return {
    totalBytes: group.totalBytes,
    anonBytes: group.anonBytes,
    fileBytes: group.fileBytes,
    processCount: group.processes.length,
    processes: group.processes.slice(0, limit).map(({ pid, name, command, memoryRssBytes }) => ({ pid, name, command, memoryRssBytes })),
  };
}

async function upstreamCommands(): Promise<Set<string>> {
  try {
    const { listServerConfigs } = await import("../mcp/upstream/store");
    const { resolveCommand } = await import("../mcp/upstream/types");
    const out = new Set<string>();
    for (const config of listServerConfigs()) {
      if (config.transport !== "stdio" || !config.command) continue;
      out.add(config.command);
      try { out.add(resolveCommand(config.command)); } catch {}
    }
    return out;
  } catch {
    return new Set();
  }
}

/** `inspect` reads another service's cgroup (used by tests and diagnostics); default is our own. */
export async function getMemoryBreakdown(inspect?: { cgroup: string; selfPid: number }): Promise<MemoryBreakdown> {
  if (process.platform !== "linux") return { supported: false, reason: "not_linux", scopes: [] };
  const path = inspect?.cgroup ?? (await ownCgroup());
  if (!path || !path.endsWith(".service")) return { supported: false, reason: "not_a_service", scopes: [] };

  const self = inspect?.selfPid ?? process.pid;
  const managedPids = new Set(listProcesses().filter((item) => item.status === "running" || item.status === "stopping").map((item) => item.pid));
  const serviceUnit = path.split("/").pop()!;

  // First pass to learn parent links, so "attached" means "descends from the runtime".
  const service = await readGroup(path, serviceUnit, "service", () => "attached", managedPids);
  if (!service) return { supported: false, reason: "no_memory_controller", scopes: [] };
  const parents = new Map(service.processes.map((item) => [item.pid, item.ppid]));
  const descends = (pid: number) => {
    for (let current = pid, guard = 0; current > 1 && guard < 64; guard += 1) {
      if (current === self) return true;
      const parent = parents.get(current);
      if (parent === undefined) return false;
      current = parent;
    }
    return false;
  };
  // Some upstream MCP servers detach on purpose (an AppImage keeps its mount
  // helper in a session of its own); those are still in use, not leftovers.
  const upstream = await upstreamCommands();
  const argv0 = new Map(service.processes.map((item) => [item.pid, item.argv0]));
  for (const item of service.processes) {
    item.relation = item.pid === self ? "self" : descends(item.pid) || upstream.has(argv0.get(item.pid) ?? "") ? "attached" : "detached";
  }

  const parentDir = dirname(path);
  let entries: string[] = [];
  try { entries = await readdir(join(CGROUP_ROOT, parentDir)); } catch {}
  const scopes = (await Promise.all(entries.filter((name) => name.startsWith(SCOPE_PREFIX) && SCOPE_NAME.test(name)).map(async (unit) => {
    const group = await readGroup(`${parentDir}/${unit}`, unit, "scope", (info) => (managedPids.has(info.pid) ? "attached" : "detached"), managedPids);
    if (!group) return undefined;
    // A scope whose command is still running is in use; anything else in it outlived its command.
    const description = await scopeDescription(unit);
    return { ...group, ...(description ? { description } : {}) };
  }))).filter((group): group is MemoryGroup => Boolean(group)).sort((a, b) => b.totalBytes - a.totalBytes);

  let runtime = 0, attached = 0, detached = 0, cache = 0, all = 0;
  for (const group of [service, ...scopes]) {
    all += group.totalBytes;
    cache += group.fileBytes;
    for (const item of group.processes) {
      if (item.relation === "self") runtime += item.memoryRssBytes;
      else if (item.relation === "attached") attached += item.memoryRssBytes;
      else detached += item.memoryRssBytes;
    }
  }
  // RSS counts shared and file-mapped pages (the bun binary, libraries) that the
  // cgroup files under cache instead, so raw RSS can add up to more than the total.
  // Split what the cgroup charges outside the cache by each part's share of RSS,
  // so the parts always add up to the total.
  const charged = Math.max(0, all - cache);
  const rss = runtime + attached + detached;
  const scale = rss > 0 ? charged / rss : 0;
  [runtime, attached, detached] = [runtime, attached, detached].map((value) => Math.round(value * scale));
  const other = rss > 0 ? 0 : charged;
  for (const group of [service, ...scopes]) for (const item of group.processes) delete item.argv0;
  return { supported: true, service, scopes, totals: { runtime, attached, detached, cache, other, all } };
}

/** Is this pid a detached leftover that Toolsmith may stop? Re-checked at stop time. */
async function findDetached(pid: number): Promise<"service" | string | undefined> {
  const breakdown = await getMemoryBreakdown();
  if (!breakdown.supported) return undefined;
  const inService = breakdown.service?.processes.find((item) => item.pid === pid);
  if (inService) return inService.relation === "detached" && !inService.managed ? "service" : undefined;
  for (const scope of breakdown.scopes) {
    const item = scope.processes.find((entry) => entry.pid === pid);
    if (item) return item.relation === "detached" && !item.managed ? scope.unit : undefined;
  }
  return undefined;
}

function alive(pid: number) {
  try { process.kill(pid, 0); return true; } catch { return false; }
}

export type StopLeftoverResult = { ok: true; forced: boolean } | { ok: false; reason: "not_found" | "not_detached" | "invalid" };

/** SIGTERM a detached leftover, SIGKILL after a grace period if it ignores that. */
export async function stopDetachedProcess(pid: number, graceMs = 5_000): Promise<StopLeftoverResult> {
  if (!Number.isInteger(pid) || pid <= 1 || pid === process.pid) return { ok: false, reason: "invalid" };
  if (!alive(pid)) return { ok: false, reason: "not_found" };
  if (!(await findDetached(pid))) return { ok: false, reason: "not_detached" };
  try { process.kill(pid, "SIGTERM"); } catch { return { ok: false, reason: "not_found" }; }
  const deadline = Date.now() + graceMs;
  while (Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 200));
    if (!alive(pid)) return { ok: true, forced: false };
  }
  try { process.kill(pid, "SIGKILL"); } catch {}
  return { ok: true, forced: true };
}

/** Stop a whole leftover command scope, only if nothing registered is still running in it. */
export async function stopCommandScope(unit: string): Promise<StopLeftoverResult> {
  if (!SCOPE_NAME.test(unit)) return { ok: false, reason: "invalid" };
  const breakdown = await getMemoryBreakdown();
  const scope = breakdown.scopes.find((group) => group.unit === unit);
  if (!scope) return { ok: false, reason: "not_found" };
  if (scope.processes.some((item) => item.managed)) return { ok: false, reason: "not_detached" };
  await new Promise<void>((resolve) => {
    const child = spawn("systemctl", ["--user", "stop", unit], { stdio: "ignore" });
    child.on("error", () => resolve());
    child.on("close", () => resolve());
  });
  return { ok: true, forced: false };
}
