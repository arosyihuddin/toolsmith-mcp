/**
 * Docker through its Unix socket: plain HTTP requests, no CLI process per
 * container and no SDK dependency.
 */
import { statSync } from "node:fs";
import type { LogLine, ServiceInfo, ServicePort, ServiceStatus } from "./types";
import { cpuPercentFromSample, detectLevel, errorText, stripAnsi } from "./util";

function socketPath(): string {
  const host = process.env.DOCKER_HOST;
  if (host?.startsWith("unix://")) return host.slice("unix://".length);
  return "/var/run/docker.sock";
}

export async function dockerRequest(path: string, init: RequestInit & { timeoutMs?: number } = {}): Promise<Response> {
  const signal = init.signal ?? AbortSignal.timeout(init.timeoutMs ?? 5_000);
  return fetch("http://docker" + path, { ...init, signal, unix: socketPath() } as RequestInit);
}

async function dockerJson<T>(path: string): Promise<T> {
  const response = await dockerRequest(path);
  if (!response.ok) throw new Error(`Docker API ${response.status}: ${(await response.text()).slice(0, 200)}`);
  return response.json() as Promise<T>;
}

export async function dockerAvailable(): Promise<{ available: boolean; error?: string }> {
  let isSocket = false;
  try { isSocket = statSync(socketPath()).isSocket(); } catch {}
  if (!isSocket) return { available: false, error: "Docker tidak terpasang (socket tidak ditemukan)" };
  try {
    const response = await dockerRequest("/_ping", { timeoutMs: 2_000 });
    return response.ok ? { available: true } : { available: false, error: `Docker API ${response.status}` };
  } catch (error) {
    const message = errorText(error);
    return { available: false, error: /EACCES|permission/i.test(message) ? "Tidak ada izin ke socket Docker (tambahkan user ke grup docker)" : message };
  }
}

interface DockerContainer {
  Id: string;
  Names: string[];
  Image: string;
  State: string;
  Status: string;
  Created: number;
  Ports: { IP?: string; PrivatePort: number; PublicPort?: number; Type: string }[];
  Labels: Record<string, string>;
}

function containerStatus(c: DockerContainer): ServiceStatus {
  switch (c.State) {
    case "running": return /\(unhealthy\)/.test(c.Status) ? "failed" : "running";
    case "restarting": return "restarting";
    case "dead": return "failed";
    case "exited": return /Exited \((?!0\))\d+\)/.test(c.Status) ? "failed" : "stopped";
    case "created":
    case "paused": return "stopped";
    default: return "unknown";
  }
}

function containerPorts(c: DockerContainer): ServicePort[] {
  const seen = new Set<string>();
  const ports: ServicePort[] = [];
  for (const p of c.Ports ?? []) {
    if (!p.PublicPort) continue; // only published ports are reachable from the host
    const key = `${p.PublicPort}/${p.Type}`;
    if (seen.has(key)) continue; // same port on IPv4 and IPv6
    seen.add(key);
    ports.push({ port: p.PublicPort, targetPort: p.PrivatePort, protocol: p.Type === "udp" ? "udp" : "tcp", address: p.IP || undefined });
  }
  return ports.sort((a, b) => a.port - b.port);
}

interface DockerStats {
  cpu_stats?: { cpu_usage?: { total_usage?: number } };
  memory_stats?: { usage?: number; stats?: { inactive_file?: number; total_inactive_file?: number; cache?: number } };
}

async function containerStats(id: string): Promise<{ cpu?: number; memory?: number }> {
  try {
    const stats = await dockerJson<DockerStats>(`/containers/${id}/stats?stream=false&one-shot=true`);
    const usage = stats.memory_stats?.usage;
    const cache = stats.memory_stats?.stats?.inactive_file ?? stats.memory_stats?.stats?.total_inactive_file ?? 0;
    return {
      cpu: cpuPercentFromSample("docker:" + id, stats.cpu_stats?.cpu_usage?.total_usage),
      memory: usage !== undefined ? Math.max(0, usage - cache) : undefined,
    };
  } catch {
    return {};
  }
}

/**
 * StartedAt and RestartCount are only in the inspect output. They change only
 * when a container (re)starts, so one inspect per container per minute is enough.
 */
const inspectCache = new Map<string, { at: number; startedAt?: string; restarts?: number }>();
async function startInfo(id: string): Promise<{ startedAt?: string; restarts?: number }> {
  const hit = inspectCache.get(id);
  if (hit && Date.now() - hit.at < 60_000) return hit;
  try {
    const info = await dockerJson<{ RestartCount: number; State: { StartedAt: string } }>(`/containers/${id}/json`);
    const value = { at: Date.now(), startedAt: info.State.StartedAt?.startsWith("0001") ? undefined : info.State.StartedAt, restarts: info.RestartCount };
    inspectCache.set(id, value);
    return value;
  } catch {
    return {};
  }
}

export async function listDockerServices(): Promise<ServiceInfo[]> {
  const containers = await dockerJson<DockerContainer[]>("/containers/json?all=1");
  const running = containers.filter((c) => c.State === "running");
  // One-shot stats are cheap; a few at a time keeps sockets and memory bounded.
  const stats = new Map<string, { cpu?: number; memory?: number; startedAt?: string; restarts?: number }>();
  for (let i = 0; i < running.length; i += 6) {
    const batch = running.slice(i, i + 6);
    const results = await Promise.all(batch.map(async (c) => ({ ...(await containerStats(c.Id)), ...(await startInfo(c.Id)) })));
    batch.forEach((c, index) => stats.set(c.Id, results[index]!));
  }
  // Forget containers that are gone so the cache stays as small as the list.
  const ids = new Set(containers.map((c) => c.Id));
  for (const id of inspectCache.keys()) if (!ids.has(id)) inspectCache.delete(id);
  return containers.map((c) => {
    const name = (c.Names?.[0] ?? c.Id.slice(0, 12)).replace(/^\//, "");
    const s = stats.get(c.Id);
    return {
      id: "docker:" + c.Id.slice(0, 12),
      source: "docker",
      name,
      description: c.Image,
      status: containerStatus(c),
      state: c.Status,
      group: c.Labels?.["com.docker.compose.project"],
      startedAt: s?.startedAt,
      restarts: s?.restarts,
      cpuPercent: s?.cpu,
      memoryBytes: s?.memory,
      ports: containerPorts(c),
      hasLogs: true,
    } satisfies ServiceInfo;
  });
}

interface DockerInspect {
  Id: string;
  Name: string;
  RestartCount: number;
  Created: string;
  Config: { Image: string; Cmd?: string[] | null; Entrypoint?: string[] | null; Env?: string[] | null; WorkingDir?: string; Tty?: boolean; Labels?: Record<string, string> };
  State: { Status: string; StartedAt: string; FinishedAt: string; ExitCode: number; Error: string; Health?: { Status: string; FailingStreak: number; Log?: { Output: string; ExitCode: number; End: string }[] } };
  HostConfig: { RestartPolicy?: { Name: string; MaximumRetryCount?: number }; Memory?: number; NanoCpus?: number };
  Mounts?: { Type: string; Source: string; Destination: string; RW: boolean }[];
  NetworkSettings?: { Networks?: Record<string, { IPAddress?: string }> };
}

export async function dockerDetail(key: string) {
  const info = await dockerJson<DockerInspect>(`/containers/${encodeURIComponent(key)}/json`);
  const labels = info.Config.Labels ?? {};
  return {
    containerId: info.Id.slice(0, 12),
    image: info.Config.Image,
    command: [...(info.Config.Entrypoint ?? []), ...(info.Config.Cmd ?? [])].join(" "),
    workingDir: info.Config.WorkingDir || undefined,
    createdAt: info.Created,
    startedAt: info.State.StartedAt?.startsWith("0001") ? undefined : info.State.StartedAt,
    finishedAt: info.State.FinishedAt?.startsWith("0001") ? undefined : info.State.FinishedAt,
    exitCode: info.State.ExitCode,
    error: info.State.Error || undefined,
    restarts: info.RestartCount,
    restartPolicy: info.HostConfig.RestartPolicy?.Name || "no",
    health: info.State.Health ? { status: info.State.Health.Status, failingStreak: info.State.Health.FailingStreak, last: info.State.Health.Log?.at(-1)?.Output?.trim().slice(0, 500) } : undefined,
    compose: labels["com.docker.compose.project"] ? { project: labels["com.docker.compose.project"], service: labels["com.docker.compose.service"], workingDir: labels["com.docker.compose.project.working_dir"], configFiles: labels["com.docker.compose.project.config_files"] } : undefined,
    // Values can be secrets: only names leave the server.
    envKeys: (info.Config.Env ?? []).map((entry) => entry.split("=", 1)[0]!).sort(),
    mounts: (info.Mounts ?? []).map((m) => ({ type: m.Type, source: m.Source, target: m.Destination, readOnly: !m.RW })),
    networks: Object.entries(info.NetworkSettings?.Networks ?? {}).map(([name, n]) => ({ name, ip: n.IPAddress || undefined })),
    tty: Boolean(info.Config.Tty),
  };
}

/**
 * Docker log streams without a TTY are multiplexed: an 8-byte header (stream
 * type, 3 zero bytes, big-endian length) before each frame.
 */
export class DockerLogDecoder {
  private buffer = new Uint8Array(0);
  private partial: Record<"stdout" | "stderr", string> = { stdout: "", stderr: "" };
  private readonly text = new TextDecoder();
  private multiplexed: boolean | undefined;

  push(chunk: Uint8Array): LogLine[] {
    const merged = new Uint8Array(this.buffer.length + chunk.length);
    merged.set(this.buffer);
    merged.set(chunk, this.buffer.length);
    this.buffer = merged;
    if (this.multiplexed === undefined && this.buffer.length >= 8) {
      const b = this.buffer;
      this.multiplexed = b[0]! <= 2 && b[1] === 0 && b[2] === 0 && b[3] === 0;
    }
    const lines: LogLine[] = [];
    if (this.multiplexed === false) {
      lines.push(...this.split("stdout", this.text.decode(this.buffer, { stream: true })));
      this.buffer = new Uint8Array(0);
      return lines;
    }
    let offset = 0;
    while (this.buffer.length - offset >= 8) {
      const view = new DataView(this.buffer.buffer, this.buffer.byteOffset + offset, 8);
      const stream = this.buffer[offset] === 2 ? "stderr" : "stdout";
      const length = view.getUint32(4);
      if (this.buffer.length - offset - 8 < length) break;
      const payload = this.buffer.subarray(offset + 8, offset + 8 + length);
      lines.push(...this.split(stream, new TextDecoder().decode(payload)));
      offset += 8 + length;
    }
    this.buffer = this.buffer.slice(offset);
    return lines;
  }

  flush(): LogLine[] {
    const lines: LogLine[] = [];
    for (const stream of ["stdout", "stderr"] as const) {
      if (this.partial[stream]) lines.push(toLine(this.partial[stream], stream));
      this.partial[stream] = "";
    }
    return lines;
  }

  private split(stream: "stdout" | "stderr", text: string): LogLine[] {
    const parts = (this.partial[stream] + text).split("\n");
    this.partial[stream] = parts.pop() ?? "";
    return parts.filter((part) => part.length > 0).map((part) => toLine(part, stream));
  }
}

/** `timestamps=1` puts an RFC3339Nano timestamp and a space before each line. */
function toLine(raw: string, stream: "stdout" | "stderr"): LogLine {
  const line = raw.endsWith("\r") ? raw.slice(0, -1) : raw;
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)) (.*)$/s.exec(line);
  const text = stripAnsi(match ? match[2]! : line);
  let t: string | undefined;
  if (match) { const date = new Date(match[1]!); if (!Number.isNaN(date.getTime())) t = date.toISOString(); }
  return { t, text, stream, level: detectLevel(text) };
}

function logQuery(options: { lines: number; since?: string; follow?: boolean }): string {
  const params = new URLSearchParams({ stdout: "1", stderr: "1", timestamps: "1", tail: String(options.lines) });
  if (options.follow) params.set("follow", "1");
  if (options.since) { const since = Date.parse(options.since); if (!Number.isNaN(since)) params.set("since", String(Math.floor(since / 1000))); }
  return params.toString();
}

export async function dockerLogs(key: string, options: { lines: number; since?: string }): Promise<LogLine[]> {
  const response = await dockerRequest(`/containers/${encodeURIComponent(key)}/logs?${logQuery(options)}`, { timeoutMs: 10_000 });
  if (!response.ok) throw new Error(`Docker API ${response.status}: ${(await response.text()).slice(0, 200)}`);
  const decoder = new DockerLogDecoder();
  const lines = decoder.push(new Uint8Array(await response.arrayBuffer()));
  return [...lines, ...decoder.flush()];
}

/** Follow a container's log; resolves when the signal aborts or the container stops. */
export async function followDockerLogs(key: string, signal: AbortSignal, emit: (lines: LogLine[]) => void): Promise<void> {
  const response = await dockerRequest(`/containers/${encodeURIComponent(key)}/logs?${logQuery({ lines: 0, follow: true })}`, { signal });
  if (!response.ok || !response.body) throw new Error(`Docker API ${response.status}`);
  const decoder = new DockerLogDecoder();
  try {
    for await (const chunk of response.body) {
      const lines = decoder.push(chunk);
      if (lines.length) emit(lines);
    }
  } catch (error) {
    if (!signal.aborted) throw error;
  }
}
