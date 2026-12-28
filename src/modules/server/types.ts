/** Shared shapes for Server Mode: what runs on this machine, whatever deployed it. */

export type ServiceSource = "docker" | "systemd" | "pm2" | "nginx";

/** Normalised state, so the console can colour every source the same way. */
export type ServiceStatus = "running" | "stopped" | "failed" | "restarting" | "exited" | "unknown";

export interface ServicePort {
  /** Port reachable from outside the service (host side). */
  port: number;
  /** Port inside the container or app, when it differs. */
  targetPort?: number;
  protocol: "tcp" | "udp";
  address?: string;
}

export interface ServiceInfo {
  /** Stable id: `<source>:<key>`, used by the detail and log endpoints. */
  id: string;
  source: ServiceSource;
  name: string;
  description?: string;
  status: ServiceStatus;
  /** Raw state from the source (e.g. "Up 3 hours", "active/running", "online"). */
  state: string;
  /** Compose project, pm2 namespace, "system"/"user" for systemd, "sites" for nginx. */
  group?: string;
  startedAt?: string;
  cpuPercent?: number;
  memoryBytes?: number;
  restarts?: number;
  pid?: number;
  ports: ServicePort[];
  /** Whether logs can be read for this service. */
  hasLogs: boolean;
}

export interface SourceStatus {
  available: boolean;
  /** Why the source is missing or failed (not installed, permission denied, ...). */
  error?: string;
  count: number;
}

export interface LogLine {
  /** ISO timestamp, when the source has one. */
  t?: string;
  text: string;
  stream?: "stdout" | "stderr";
  level?: "error" | "warn" | "info" | "debug";
  /** Service id the line came from (set in combined streams). */
  service?: string;
}
