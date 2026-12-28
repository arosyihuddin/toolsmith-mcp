/**
 * Every process on the machine, read from /proc, and stopping one on request.
 *
 * Read cost is bounded: one pass over /proc per request (cached two seconds),
 * CPU taken from the difference with the previous pass. Stopping is a Server
 * Mode action: off until the instance allows it, never for PID 1, kernel
 * threads, systemd or Toolsmith itself, and checked against the process start
 * time so a recycled PID is never hit.
 */
import { readdir, readFile } from "node:fs/promises";
import { availableParallelism } from "node:os";
import { executeRootCommand, getRootCommandConfig } from "../../control-plane/root-commands";
import { ActionError, getActionSettings, recordAction } from "./actions";
import { dockerAvailable, dockerRequest } from "./docker";
import { cached } from "./util";

export interface SystemProcess {
  pid: number;
  ppid: number;
  name: string;
  command: string;
  user: string;
  uid: number;
  state: string;
  threads: number;
  cpuPercent?: number;
  memoryBytes: number;
  memoryPercent: number;
  /** Seconds since boot when it started; with the pid it identifies the process. */
  startTicks: number;
  startedAt?: string;
  /** systemd unit or Docker container it belongs to. */
  unit?: string;
  container?: string;
  kernel: boolean;
  /** Why it can't be stopped from the console, if it can't. */
  protectedReason?: string;
  /** Stopping it needs a typed confirmation. */
  critical: boolean;
}

export interface ProcessList {
  supported: boolean;
  processes: SystemProcess[];
  memoryTotalBytes: number;
  cpuCount: number;
  canSignalOthers: boolean;
  /** The user Toolsmith runs as; its own processes need no sudo. */
  selfUid: number;
  takenAt: string;
}

const PAGE = 4096;
const HZ = 100;

let users: Map<number, string> | undefined;
async function userName(uid: number): Promise<string> {
  if (!users) {
    users = new Map();
    try {
      for (const line of (await readFile("/etc/passwd", "utf8")).split("\n")) {
        const [name, , id] = line.split(":");
        if (name && id) users.set(Number(id), name);
      }
    } catch {}
  }
  return users.get(uid) ?? String(uid);
}

let boot: number | undefined;
async function bootTimeMs() {
  if (boot === undefined) {
    const stat = await readFile("/proc/stat", "utf8").catch(() => "");
    boot = Number(/^btime\s+(\d+)/m.exec(stat)?.[1] ?? 0) * 1000;
  }
  return boot;
}

/** Fields of /proc/<pid>/stat after the "(comm)" part, which may itself hold spaces and parens. */
export function parseStat(text: string) {
  const open = text.indexOf("("), close = text.lastIndexOf(")");
  const f = text.slice(close + 2).split(" ");
  return {
    name: text.slice(open + 1, close),
    state: f[0]!,
    ppid: Number(f[1]),
    flags: Number(f[6]),
    ticks: Number(f[11]) + Number(f[12]),
    threads: Number(f[17]),
    startTicks: Number(f[19]),
    rssPages: Number(f[21]),
  };
}

/** Last path segment of the cgroup: the unit (nginx.service) or a Docker scope. */
export function unitFromCgroup(text: string): { unit?: string; containerId?: string } {
  const path = text.split("\n").find((line) => line.startsWith("0::"))?.slice(3).trim() ?? "";
  const last = path.split("/").filter(Boolean).pop() ?? "";
  const docker = /^docker-([0-9a-f]{12,64})\.scope$/.exec(last) ?? /\/docker\/([0-9a-f]{12,64})$/.exec(path);
  if (docker) return { containerId: docker[1]!.slice(0, 12) };
  if (/\.(service|scope)$/.test(last) && last !== "init.scope") return { unit: last };
  return {};
}

const BLOCKED_NAMES = /^(systemd|systemd-.+|init|kthreadd|dbus-daemon|dbus-broker|dbus-broker-lau)$/;
const CRITICAL_NAMES = /^(sshd|sshd-session|Xorg|Xwayland|gnome-shell|kwin_.*|plasmashell|sddm|gdm|gdm-.+|lightdm|dockerd|containerd|containerd-shim.*|postgres|postmaster|mysqld|mariadbd|mongod|redis-server|nginx|NetworkManager|wpa_supplicant|pipewire|wireplumber|pulseaudio)$/;

const samples = new Map<number, { ticks: number; at: number; start: number }>();

async function containerNames(): Promise<Map<string, string>> {
  return cached("process:containers", 15_000, async () => {
    const names = new Map<string, string>();
    if (!(await dockerAvailable()).available) return names;
    try {
      const response = await dockerRequest("/containers/json", { timeoutMs: 3_000 });
      if (response.ok) for (const c of (await response.json()) as { Id: string; Names?: string[] }[]) names.set(c.Id.slice(0, 12), (c.Names?.[0] ?? c.Id).replace(/^\//, ""));
    } catch {}
    return names;
  });
}

async function readProcess(pid: number, ownPid: number, memTotal: number, now: number, bootMs: number, docker: Map<string, string>): Promise<SystemProcess | undefined> {
  const base = `/proc/${pid}`;
  const [statText, statusText, cmdline, cgroup] = await Promise.all([
    readFile(`${base}/stat`, "utf8").catch(() => ""),
    readFile(`${base}/status`, "utf8").catch(() => ""),
    readFile(`${base}/cmdline`, "utf8").catch(() => ""),
    readFile(`${base}/cgroup`, "utf8").catch(() => ""),
  ]);
  if (!statText) return undefined;
  const stat = parseStat(statText);
  const uid = Number(/^Uid:\s+(\d+)/m.exec(statusText)?.[1] ?? -1);
  // Kernel threads: children of kthreadd (PID 2) or flagged PF_KTHREAD.
  const kernel = pid === 2 || stat.ppid === 2 || (stat.flags & 0x00200000) !== 0;
  const previous = samples.get(pid);
  let cpuPercent: number | undefined;
  if (previous && previous.start === stat.startTicks && now > previous.at) cpuPercent = Math.max(0, ((stat.ticks - previous.ticks) / HZ / ((now - previous.at) / 1000)) * 100);
  samples.set(pid, { ticks: stat.ticks, at: now, start: stat.startTicks });
  const memoryBytes = stat.rssPages * PAGE;
  const { unit, containerId } = unitFromCgroup(cgroup);
  const command = cmdline.split("\0").filter(Boolean).join(" ");
  const protectedReason = pid <= 1 ? "PID 1 tidak bisa dihentikan"
    : kernel ? "Thread kernel tidak bisa dihentikan"
    : pid === ownPid ? "Toolsmith tidak bisa menghentikan dirinya sendiri dari console"
    : BLOCKED_NAMES.test(stat.name) ? "Proses inti sistem tidak bisa dihentikan dari console"
    : undefined;
  return {
    pid, ppid: stat.ppid, name: stat.name,
    command: command.length > 600 ? command.slice(0, 597) + "…" : command || `[${stat.name}]`,
    user: uid >= 0 ? await userName(uid) : "?", uid,
    state: stat.state, threads: stat.threads,
    ...(cpuPercent !== undefined ? { cpuPercent: Math.round(cpuPercent * 10) / 10 } : {}),
    memoryBytes, memoryPercent: memTotal ? Math.round((memoryBytes / memTotal) * 1000) / 10 : 0,
    startTicks: stat.startTicks,
    ...(bootMs ? { startedAt: new Date(bootMs + (stat.startTicks / HZ) * 1000).toISOString() } : {}),
    ...(unit ? { unit } : {}),
    ...(containerId ? { container: docker.get(containerId) ?? containerId } : {}),
    kernel,
    ...(protectedReason ? { protectedReason } : {}),
    critical: CRITICAL_NAMES.test(stat.name),
  };
}

async function snapshot(): Promise<ProcessList> {
  if (process.platform !== "linux") return { supported: false, processes: [], memoryTotalBytes: 0, cpuCount: 0, canSignalOthers: false, selfUid: -1, takenAt: new Date().toISOString() };
  const meminfo = await readFile("/proc/meminfo", "utf8").catch(() => "");
  const memTotal = Number(/^MemTotal:\s+(\d+)/m.exec(meminfo)?.[1] ?? 0) * 1024;
  const [pids, bootMs, docker] = await Promise.all([
    readdir("/proc").then((names) => names.filter((name) => /^\d+$/.test(name)).map(Number)),
    bootTimeMs(),
    containerNames(),
  ]);
  const now = Date.now();
  const list: SystemProcess[] = [];
  // In batches: a few hundred open files at once is plenty.
  for (let i = 0; i < pids.length; i += 64) {
    const batch = await Promise.all(pids.slice(i, i + 64).map((pid) => readProcess(pid, process.pid, memTotal, now, bootMs, docker)));
    for (const item of batch) if (item) list.push(item);
  }
  // Forget processes that are gone so the sample map stays as small as the list.
  const alive = new Set(list.map((item) => item.pid));
  for (const pid of samples.keys()) if (!alive.has(pid)) samples.delete(pid);
  const isRoot = typeof process.getuid === "function" && process.getuid() === 0;
  return {
    supported: true,
    processes: list,
    memoryTotalBytes: memTotal,
    cpuCount: availableParallelism(),
    canSignalOthers: isRoot || getRootCommandConfig().passwordConfigured,
    selfUid: typeof process.getuid === "function" ? process.getuid() : -1,
    takenAt: new Date(now).toISOString(),
  };
}

/** First call takes two passes half a second apart, so CPU is known right away. */
export async function listSystemProcesses(): Promise<ProcessList> {
  return cached("system-processes", 2_000, async () => {
    if (samples.size === 0) { await snapshot(); await new Promise((resolve) => setTimeout(resolve, 500)); }
    return snapshot();
  });
}

/* ---------------------------------- stop ----------------------------------- */

export interface StopProcessInput { pid: number; startTicks: number; signal: "TERM" | "KILL"; confirm?: string; actor: string }

/** Still running? A zombie (exited, waiting for its parent) counts as stopped. */
async function alive(pid: number) {
  const stat = await readFile(`/proc/${pid}/stat`, "utf8").catch(() => "");
  return stat !== "" && parseStat(stat).state !== "Z";
}

export async function stopSystemProcess(input: StopProcessInput) {
  if (!getActionSettings().enabled) throw new ActionError("Aksi server belum diizinkan untuk instance ini. Aktifkan di Pengaturan.", 403, "ACTIONS_DISABLED");
  if (!Number.isInteger(input.pid) || input.pid <= 0) throw new ActionError("PID tidak valid", 400, "INVALID_INPUT");
  if (input.signal !== "TERM" && input.signal !== "KILL") throw new ActionError("Sinyal tidak valid", 400, "INVALID_INPUT");
  const ownPid = process.pid;
  const memTotal = 0;
  const target = await readProcess(input.pid, ownPid, memTotal, Date.now(), await bootTimeMs(), new Map());
  // Same pid, different start time: the process we were shown is gone and the PID was reused.
  if (!target || target.startTicks !== input.startTicks) throw new ActionError("Proses itu sudah tidak ada", 404, "NOT_FOUND");
  if (target.protectedReason) throw new ActionError(target.protectedReason, 403, "PROCESS_BLOCKED");
  if (target.critical && input.confirm?.trim() !== target.name) throw new ActionError(`Ketik "${target.name}" untuk konfirmasi`, 400, "CONFIRM_MISMATCH");

  const label = `${target.name} (PID ${target.pid})`;
  const action = input.signal === "KILL" ? "kill" : "terminate";
  const started = Date.now();
  const own = typeof process.getuid === "function" && target.uid === process.getuid();
  let message: string;
  try {
    if (own) process.kill(target.pid, input.signal === "KILL" ? "SIGKILL" : "SIGTERM");
    else {
      if (!getRootCommandConfig().passwordConfigured && !(typeof process.getuid === "function" && process.getuid() === 0))
        throw new ActionError("Proses milik user lain butuh password sudo. Atur di Pengaturan, bagian Sudo.", 409, "SUDO_REQUIRED");
      const result = await executeRootCommand("kill", ["-s", input.signal, String(target.pid)]);
      if (result.exitCode !== 0) throw new Error(`${result.stderr || result.stdout}`.trim() || "kill gagal");
    }
    // Give it a moment to exit so the console can say whether it really stopped.
    const deadline = Date.now() + (input.signal === "KILL" ? 1_000 : 3_000);
    while (Date.now() < deadline && (await alive(target.pid))) await new Promise((resolve) => setTimeout(resolve, 150));
    const stillThere = await alive(target.pid);
    message = stillThere ? (input.signal === "TERM" ? "Sinyal terkirim, proses masih berjalan. Paksa berhenti kalau perlu." : "Sinyal terkirim, proses masih ada") : "Proses berhenti";
    const record = recordAction({ actor: input.actor, serviceId: `process:${target.pid}`, serviceName: label, action, ok: true, message, durationMs: Date.now() - started });
    return { record, exited: !stillThere };
  } catch (error) {
    if (error instanceof ActionError) throw error;
    const record = recordAction({ actor: input.actor, serviceId: `process:${target.pid}`, serviceName: label, action, ok: false, message: error instanceof Error ? error.message : String(error), durationMs: Date.now() - started });
    return { record, exited: false };
  }
}
