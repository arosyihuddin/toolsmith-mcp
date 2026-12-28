/** PM2 through `pm2 jlist`: one JSON call for every app. */
import type { ServiceInfo, ServiceStatus } from "./types";
import { run, which } from "./util";

export interface Pm2Process {
  name: string;
  pm_id: number;
  pid?: number;
  monit?: { cpu?: number; memory?: number };
  pm2_env?: {
    status?: string;
    pm_uptime?: number;
    restart_time?: number;
    unstable_restarts?: number;
    exec_mode?: string;
    namespace?: string;
    pm_out_log_path?: string;
    pm_err_log_path?: string;
    pm_exec_path?: string;
    pm_cwd?: string;
    exec_interpreter?: string;
    instances?: number;
    node_version?: string;
    version?: string;
    autorestart?: boolean;
    watch?: boolean;
    env?: Record<string, unknown>;
    PORT?: string | number;
  };
}

export function pm2Available(): { available: boolean; error?: string } {
  return which("pm2") ? { available: true } : { available: false, error: "PM2 tidak terpasang" };
}

/** `pm2 jlist` can print warnings before the JSON; take the array that starts the output. */
export function parsePm2List(stdout: string): Pm2Process[] {
  const start = stdout.indexOf("[");
  if (start < 0) return [];
  try {
    const parsed = JSON.parse(stdout.slice(start)) as unknown;
    return Array.isArray(parsed) ? (parsed as Pm2Process[]) : [];
  } catch {
    return [];
  }
}

export async function listPm2Processes(): Promise<Pm2Process[]> {
  // PM2 starts its daemon if none is running; "jlist" with no daemon just returns [].
  const result = await run("pm2", ["jlist"], { timeoutMs: 8_000, maxBytes: 16 * 1024 * 1024 });
  if (result.code !== 0) throw new Error(result.stderr.trim().split("\n").at(-1) || "pm2 jlist gagal");
  return parsePm2List(result.stdout);
}

function pm2Status(status: string | undefined): ServiceStatus {
  switch (status) {
    case "online": return "running";
    case "stopped": return "stopped";
    case "errored": return "failed";
    case "launching":
    case "waiting restart":
    case "stopping": return "restarting";
    default: return "unknown";
  }
}

export function pm2ToService(p: Pm2Process): ServiceInfo {
  const env = p.pm2_env ?? {};
  const status = pm2Status(env.status);
  const port = Number(env.PORT ?? env.env?.PORT);
  return {
    id: "pm2:" + p.pm_id,
    source: "pm2",
    name: p.name,
    description: env.pm_exec_path,
    status,
    state: env.status ?? "unknown",
    group: env.namespace && env.namespace !== "default" ? env.namespace : undefined,
    startedAt: status === "running" && env.pm_uptime ? new Date(env.pm_uptime).toISOString() : undefined,
    cpuPercent: status === "running" ? p.monit?.cpu : undefined,
    memoryBytes: status === "running" ? p.monit?.memory : undefined,
    restarts: env.restart_time,
    pid: p.pid && p.pid > 0 ? p.pid : undefined,
    ports: Number.isInteger(port) && port > 0 ? [{ port, protocol: "tcp" }] : [],
    hasLogs: Boolean(env.pm_out_log_path || env.pm_err_log_path),
  };
}

export async function listPm2Services(): Promise<ServiceInfo[]> {
  return (await listPm2Processes()).map(pm2ToService);
}

export async function pm2Find(id: string): Promise<Pm2Process | undefined> {
  return (await listPm2Processes()).find((p) => String(p.pm_id) === id);
}

export function pm2Detail(p: Pm2Process) {
  const env = p.pm2_env ?? {};
  return {
    pmId: p.pm_id,
    script: env.pm_exec_path,
    cwd: env.pm_cwd,
    interpreter: env.exec_interpreter,
    mode: env.exec_mode,
    instances: env.instances,
    version: env.version,
    nodeVersion: env.node_version,
    autorestart: env.autorestart,
    watch: env.watch,
    restarts: env.restart_time,
    unstableRestarts: env.unstable_restarts,
    startedAt: env.pm_uptime ? new Date(env.pm_uptime).toISOString() : undefined,
    outLog: env.pm_out_log_path,
    errLog: env.pm_err_log_path,
    // Values can be secrets: only names leave the server.
    envKeys: Object.keys(env.env ?? {}).filter((key) => !key.startsWith("pm_") && key !== "PM2_HOME").sort().slice(0, 200),
  };
}
