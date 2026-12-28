/** Listening sockets from `ss`, matched to the services that own them. */
import type { ServiceInfo } from "./types";
import { run, which } from "./util";

export interface ListeningPort {
  protocol: "tcp" | "udp";
  address: string;
  port: number;
  process?: string;
  pid?: number;
  /** Service id from the Services list, when the owner is known. */
  service?: string;
  serviceName?: string;
  /** Loopback only, or reachable from other machines. */
  exposure: "local" | "public";
}

/** Split "0.0.0.0:80", "[::]:22", "*:443", "127.0.0.53%lo:53" into address and port. */
export function splitAddress(value: string): { address: string; port: number } | null {
  const index = value.lastIndexOf(":");
  if (index < 0) return null;
  const port = Number(value.slice(index + 1));
  if (!Number.isInteger(port)) return null;
  // Drop the interface suffix first ("[fe80::1]%eth0", "127.0.0.53%lo"), then the brackets.
  const address = value.slice(0, index).replace(/%[^\]]*$/, "").replace(/^\[|\]$/g, "");
  return { address: address || "*", port };
}

export function parseSs(stdout: string): ListeningPort[] {
  const ports: ListeningPort[] = [];
  for (const line of stdout.split("\n")) {
    const cols = line.trim().split(/\s+/);
    if (cols.length < 5) continue;
    const protocol = cols[0] === "udp" ? "udp" : cols[0] === "tcp" ? "tcp" : null;
    if (!protocol) continue;
    const local = splitAddress(cols[4]!);
    if (!local) continue;
    const users = /users:\(\("([^"]+)",pid=(\d+)/.exec(line);
    const loopback = local.address === "::1" || local.address.startsWith("127.") || local.address === "localhost";
    ports.push({ protocol, address: local.address, port: local.port, process: users?.[1], pid: users ? Number(users[2]) : undefined, exposure: loopback ? "local" : "public" });
  }
  return ports;
}

export async function listListeningPorts(services: ServiceInfo[]): Promise<{ available: boolean; error?: string; ports: ListeningPort[]; conflicts: number[] }> {
  if (!which("ss")) return { available: false, error: "Perintah ss (iproute2) tidak tersedia", ports: [], conflicts: [] };
  const result = await run("ss", ["-tulpnH"], { timeoutMs: 5_000 });
  if (result.code !== 0) return { available: false, error: result.stderr.trim() || "ss gagal", ports: [], conflicts: [] };
  const raw = parseSs(result.stdout);

  const byPid = new Map<number, ServiceInfo>();
  const byPort = new Map<string, ServiceInfo>();
  for (const service of services) {
    if (service.pid) byPid.set(service.pid, service);
    // nginx sites share the nginx process; prefer the container/app that publishes the port.
    if (service.source !== "nginx" || service.id === "nginx:server") {
      for (const p of service.ports) if (!byPort.has(`${p.protocol}/${p.port}`) || service.source === "docker") byPort.set(`${p.protocol}/${p.port}`, service);
    }
  }

  // The same socket appears once per worker process and per address family: keep one row.
  const seen = new Map<string, ListeningPort>();
  for (const entry of raw) {
    const owner = (entry.pid ? byPid.get(entry.pid) : undefined) ?? byPort.get(`${entry.protocol}/${entry.port}`);
    if (owner) { entry.service = owner.id; entry.serviceName = owner.name; }
    const key = `${entry.protocol}/${entry.address}/${entry.port}`;
    if (!seen.has(key)) seen.set(key, entry);
  }
  const ports = [...seen.values()].sort((a, b) => a.port - b.port || a.protocol.localeCompare(b.protocol));

  // Two different owners on one port number (e.g. on separate addresses) is worth a look.
  const owners = new Map<string, Set<string>>();
  for (const p of ports) {
    // UDP sockets share ports on purpose (mDNS, SO_REUSEPORT); only TCP listeners can clash.
    if (p.protocol !== "tcp") continue;
    const who = p.service ?? (p.pid ? `pid:${p.pid}` : p.process ?? "?");
    const key = `${p.protocol}/${p.port}`;
    if (!owners.has(key)) owners.set(key, new Set());
    owners.get(key)!.add(who);
  }
  const conflicts = [...owners.entries()].filter(([, set]) => set.size > 1).map(([key]) => Number(key.split("/")[1]));
  return { available: true, ports, conflicts: [...new Set(conflicts)] };
}
