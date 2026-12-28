/**
 * Server Mode actions: a short, fixed list of things the console may do to a
 * service (start, stop, restart, reload, nginx test + reload, Docker cleanup).
 *
 * Guard rails, in order:
 *  - Off by default, per instance: nothing runs until "Izinkan aksi server" is on.
 *  - No arbitrary commands: every action maps to one fixed Docker API call or
 *    one fixed command with the unit/app id as its only variable argument.
 *  - Blocked units (Toolsmith itself, the system bus, systemd internals, the
 *    login and network stack) get no actions at all.
 *  - Stopping or restarting a critical or user-protected service needs its name
 *    typed back; every other action needs a confirmation in the console.
 *  - One action per service at a time, each with a timeout, and every attempt
 *    is written to the action history with who asked for it.
 */
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { eq } from "drizzle-orm";
import { db } from "../../control-plane/db";
import { workspacePrefs } from "../../control-plane/db/schema";
import { executeRootCommand, getRootCommandConfig } from "../../control-plane/root-commands";
import { dockerRequest } from "./docker";
import { userBusEnv } from "./systemd";
import { pm2Available } from "./pm2";
import type { ServiceInfo } from "./types";
import { errorText, run } from "./util";

export type ServerAction = "start" | "stop" | "restart" | "reload" | "compose-restart" | "nginx-test" | "nginx-reload" | "docker-prune" | "terminate" | "kill";

export interface ActionInfo {
  action: ServerAction;
  /** Shown on the button; the console translates it. */
  label: string;
  /** Stops or restarts something that is running. */
  danger: boolean;
  /** "typed": the service name must be typed back to confirm. */
  confirm: "simple" | "typed";
  /** Runs through the stored sudo password. */
  sudo: boolean;
  /** Why the action can't run right now (shown disabled). */
  disabledReason?: string;
}

export interface ActionSettings { enabled: boolean; protected: string[] }

export interface ActionRecord {
  id: string;
  at: string;
  actor: string;
  serviceId: string;
  serviceName: string;
  action: ServerAction;
  ok: boolean;
  message: string;
  durationMs: number;
}

const SETTINGS_KEY = "server-actions";
const HISTORY_KEY = "server-action-history";
const HISTORY_LIMIT = 100;

/* --------------------------------- settings -------------------------------- */

function readPref<T>(key: string, fallback: T): T {
  const row = db.select().from(workspacePrefs).where(eq(workspacePrefs.key, key)).get();
  if (!row) return fallback;
  try { return JSON.parse(row.value) as T; } catch { return fallback; }
}

function writePref(key: string, value: unknown) {
  const now = new Date().toISOString();
  const text = JSON.stringify(value);
  db.insert(workspacePrefs).values({ key, value: text, updatedAt: now }).onConflictDoUpdate({ target: workspacePrefs.key, set: { value: text, updatedAt: now } }).run();
}

export function getActionSettings(): ActionSettings {
  const raw = readPref<Partial<ActionSettings>>(SETTINGS_KEY, {});
  return {
    enabled: raw.enabled === true,
    protected: Array.isArray(raw.protected) ? raw.protected.filter((name): name is string => typeof name === "string") : [],
  };
}

export function saveActionSettings(input: unknown): ActionSettings {
  const body = (input && typeof input === "object" ? input : {}) as { enabled?: unknown; protected?: unknown };
  const current = getActionSettings();
  if (body.enabled !== undefined && typeof body.enabled !== "boolean") throw new Error("enabled harus boolean");
  let names = current.protected;
  if (body.protected !== undefined) {
    if (!Array.isArray(body.protected) || body.protected.length > 100) throw new Error("Daftar service dilindungi harus array (maksimal 100)");
    names = [...new Set(body.protected.map((name) => (typeof name === "string" ? name.trim() : "")).filter((name) => name && name.length <= 200))];
  }
  const next = { enabled: body.enabled === undefined ? current.enabled : body.enabled, protected: names };
  writePref(SETTINGS_KEY, next);
  return next;
}

export function getActionHistory(): ActionRecord[] {
  const list = readPref<ActionRecord[]>(HISTORY_KEY, []);
  return Array.isArray(list) ? list : [];
}

export function recordAction(entry: Omit<ActionRecord, "id" | "at">): ActionRecord {
  const full = { id: randomUUID(), at: new Date().toISOString(), ...entry, message: entry.message.slice(0, 600) };
  writePref(HISTORY_KEY, [full, ...getActionHistory()].slice(0, HISTORY_LIMIT));
  return full;
}

/* ------------------------------- protections ------------------------------- */

/** systemd units that get no actions from the console at all. */
const BLOCKED_UNITS: RegExp[] = [
  /^toolsmith(\.service)?$/,
  /^dbus(-broker)?(\.service)?$/,
  /^systemd-[a-z0-9-]+(\.service)?$/,
  /^(ssh|sshd)(\.service)?$/,
  /^(NetworkManager|networking|systemd-networkd|wpa_supplicant)(\.service)?$/,
  /^(gdm|gdm3|sddm|lightdm|display-manager)(\.service)?$/,
  /^(polkit|accounts-daemon|user@\d+)(\.service)?$/,
];

/** Services whose stop or restart needs the name typed back, besides the user's own list. */
const CRITICAL: RegExp[] = [
  /^(docker|containerd)(\.service)?$/,
  /^nginx(\.service)?$/,
  /(postgres|mysql|mariadb|mongo|redis|valkey|elasticsearch|clickhouse|rabbitmq|kafka)/i,
];

/**
 * The built-in lists above in words, for the settings page. `match: "contains"`
 * means any service whose name contains it (postgresql@16-main, redis-server).
 */
export function builtInProtections() {
  return {
    protected: [
      ...["docker", "containerd", "nginx"].map((name) => ({ name, match: "exact" as const })),
      ...["postgres", "mysql", "mariadb", "mongo", "redis", "valkey", "elasticsearch", "clickhouse", "rabbitmq", "kafka"].map((name) => ({ name, match: "contains" as const })),
    ],
    blocked: [
      ...[selfUnit() ?? "toolsmith", "dbus", "ssh", "sshd", "NetworkManager", "networking", "systemd-networkd", "wpa_supplicant", "gdm", "sddm", "lightdm", "display-manager", "polkit", "accounts-daemon", "user@<uid>"]
        .filter((name, index, all) => all.indexOf(name) === index)
        .map((name) => ({ name, match: "exact" as const })),
      { name: "systemd-*", match: "prefix" as const },
    ],
  };
}

function unitOf(service: ServiceInfo): { scope: "system" | "user"; unit: string } | undefined {
  const match = /^systemd:(system|user):(.+)$/.exec(service.id);
  return match ? { scope: match[1] as "system" | "user", unit: match[2]! } : undefined;
}

/** The unit this runtime runs as (from its cgroup), whatever it is named. */
let ownUnit: string | null | undefined;
function selfUnit(): string | null {
  if (ownUnit !== undefined) return ownUnit;
  try {
    const line = readFileSync("/proc/self/cgroup", "utf8").split("\n").find((entry) => entry.startsWith("0::"));
    ownUnit = line?.trim().split("/").pop()?.match(/^[^/]+\.service$/)?.[0] ?? null;
  } catch { ownUnit = null; }
  return ownUnit;
}

export function blockedReason(service: ServiceInfo): string | undefined {
  const unit = unitOf(service);
  if (unit && unit.unit === selfUnit()) return "Toolsmith tidak bisa menghentikan dirinya sendiri dari console";
  if (unit && BLOCKED_UNITS.some((pattern) => pattern.test(unit.unit))) {
    return unit.unit.startsWith("toolsmith") ? "Toolsmith tidak bisa menghentikan dirinya sendiri dari console" : "Service inti sistem tidak bisa diubah dari console";
  }
  return undefined;
}

export function isCritical(service: ServiceInfo, settings: ActionSettings): boolean {
  const names = [service.name, unitOf(service)?.unit].filter((name): name is string => Boolean(name));
  if (settings.protected.some((name) => names.includes(name))) return true;
  return names.some((name) => CRITICAL.some((pattern) => pattern.test(name)));
}

/* ------------------------------ available list ----------------------------- */

const LABEL: Record<ServerAction, string> = {
  start: "Start", stop: "Stop", restart: "Restart", reload: "Reload",
  "compose-restart": "Restart project Compose", "nginx-test": "Tes config", "nginx-reload": "Reload nginx", "docker-prune": "Bersihkan",
  terminate: "Hentikan proses", kill: "Paksa berhenti",
};

function isRoot() { return typeof process.getuid === "function" && process.getuid() === 0; }

export function availableActions(service: ServiceInfo, settings = getActionSettings()): ActionInfo[] {
  if (blockedReason(service)) return [];
  const running = service.status === "running" || service.status === "restarting";
  const critical = isCritical(service, settings);
  const sudoConfigured = getRootCommandConfig().passwordConfigured;
  const off = settings.enabled ? undefined : "Aksi server belum diizinkan untuk instance ini";
  const make = (action: ServerAction, options: { danger?: boolean; typed?: boolean; sudo?: boolean; reason?: string } = {}): ActionInfo => {
    const sudoMissing = options.sudo && !sudoConfigured ? "Password sudo belum diatur di Pengaturan, bagian Sudo" : undefined;
    const reason = off ?? options.reason ?? sudoMissing;
    return { action, label: LABEL[action], danger: Boolean(options.danger), confirm: options.typed ? "typed" : "simple", sudo: Boolean(options.sudo), ...(reason ? { disabledReason: reason } : {}) };
  };
  const lifecycle = (sudo: boolean) => running
    ? [make("restart", { danger: true, typed: critical, sudo }), make("stop", { danger: true, typed: critical, sudo })]
    : [make("start", { sudo })];

  if (service.source === "docker") {
    return [...lifecycle(false), ...(service.group ? [make("compose-restart", { danger: true, typed: critical })] : [])];
  }
  if (service.source === "systemd") {
    const unit = unitOf(service);
    if (!unit) return [];
    return lifecycle(unit.scope === "system" && !isRoot());
  }
  if (service.source === "pm2") {
    const reason = pm2Available().available ? undefined : "PM2 tidak terpasang";
    return (running
      ? [make("restart", { danger: true, typed: critical, reason }), make("reload", { reason }), make("stop", { danger: true, typed: critical, reason })]
      : [make("start", { reason })]);
  }
  if (service.id === "nginx:server") {
    const sudo = !isRoot();
    return [make("nginx-test", { sudo }), make("nginx-reload", { sudo })];
  }
  return [];
}

/* --------------------------------- running --------------------------------- */

export class ActionError extends Error {
  constructor(message: string, readonly status: number, readonly code: string) { super(message); }
}

const inFlight = new Set<string>();

async function dockerPost(path: string, timeoutMs: number) {
  const response = await dockerRequest(path, { method: "POST", timeoutMs });
  // 304: already in the requested state.
  if (response.status === 304) return "Sudah dalam kondisi itu";
  if (!response.ok) throw new Error(`Docker API ${response.status}: ${(await response.text()).slice(0, 300)}`);
  await response.arrayBuffer();
  return "Selesai";
}

async function composeRestart(project: string) {
  const filters = encodeURIComponent(JSON.stringify({ label: [`com.docker.compose.project=${project}`] }));
  const response = await dockerRequest(`/containers/json?all=1&filters=${filters}`, { timeoutMs: 5_000 });
  if (!response.ok) throw new Error(`Docker API ${response.status}`);
  const containers = (await response.json()) as { Id: string }[];
  if (containers.length === 0) throw new Error("Project Compose tidak punya container");
  for (const container of containers) await dockerPost(`/containers/${container.Id}/restart?t=10`, 40_000);
  return `${containers.length} container di-restart`;
}

function outputOf(result: { stdout: string; stderr: string }) {
  return `${result.stdout}\n${result.stderr}`.trim();
}

async function systemctl(scope: "system" | "user", verb: string, unit: string) {
  if (!/^[A-Za-z0-9@._:\\-]+\.service$/.test(unit)) throw new Error("Nama unit tidak valid");
  if (scope === "user") {
    const result = await run("systemctl", ["--user", verb, unit], { timeoutMs: 60_000, env: userBusEnv() });
    if (result.code !== 0) throw new Error(outputOf(result) || `systemctl ${verb} gagal`);
    return "Selesai";
  }
  const result = isRoot()
    ? await run("systemctl", [verb, unit], { timeoutMs: 60_000 }).then((r) => ({ exitCode: r.code, stdout: r.stdout, stderr: r.stderr }))
    : await executeRootCommand("systemctl", [verb, unit]);
  if (result.exitCode !== 0) throw new Error(outputOf(result) || `systemctl ${verb} gagal`);
  return "Selesai";
}

async function pm2(verb: string, id: string) {
  if (!/^\d+$/.test(id)) throw new Error("ID PM2 tidak valid");
  const result = await run("pm2", [verb, id], { timeoutMs: 60_000 });
  if (result.code !== 0) throw new Error(outputOf(result).split("\n").slice(-3).join("\n") || `pm2 ${verb} gagal`);
  return "Selesai";
}

async function nginxTest(): Promise<{ ok: boolean; output: string }> {
  const result = isRoot()
    ? await run("nginx", ["-t"], { timeoutMs: 15_000 }).then((r) => ({ exitCode: r.code, stdout: r.stdout, stderr: r.stderr }))
    : await executeRootCommand("nginx", ["-t"]);
  return { ok: result.exitCode === 0, output: outputOf(result) };
}

async function perform(service: ServiceInfo, action: ServerAction): Promise<{ message: string; output?: string }> {
  if (service.source === "docker") {
    const id = service.id.slice("docker:".length);
    if (!/^[0-9a-f]{12}$/.test(id)) throw new Error("ID container tidak valid");
    if (action === "start") return { message: await dockerPost(`/containers/${id}/start`, 30_000) };
    if (action === "stop") return { message: await dockerPost(`/containers/${id}/stop?t=10`, 40_000) };
    if (action === "restart") return { message: await dockerPost(`/containers/${id}/restart?t=10`, 40_000) };
    if (action === "compose-restart" && service.group) return { message: await composeRestart(service.group) };
  }
  if (service.source === "systemd") {
    const unit = unitOf(service)!;
    if (action === "start" || action === "stop" || action === "restart") return { message: await systemctl(unit.scope, action, unit.unit) };
  }
  if (service.source === "pm2") {
    const id = service.id.slice("pm2:".length);
    if (action === "start" || action === "stop" || action === "restart" || action === "reload") return { message: await pm2(action, id) };
  }
  if (service.id === "nginx:server") {
    const test = await nginxTest();
    if (action === "nginx-test") {
      if (!test.ok) throw Object.assign(new Error("Config nginx bermasalah"), { output: test.output });
      return { message: "Config nginx valid", output: test.output };
    }
    if (action === "nginx-reload") {
      // Never reload a config that doesn't pass the test: nginx would keep the old one
      // at best, or fail to come back on the next restart.
      if (!test.ok) throw Object.assign(new Error("Reload dibatalkan: tes config nginx gagal"), { output: test.output });
      await systemctl("system", "reload", "nginx.service");
      return { message: "Config valid, nginx di-reload", output: test.output };
    }
  }
  throw new ActionError("Aksi ini tidak tersedia untuk service ini", 400, "ACTION_UNAVAILABLE");
}

export interface RunInput { action: ServerAction; confirm?: string; actor: string }

export async function runServiceAction(service: ServiceInfo, input: RunInput): Promise<{ record: ActionRecord; output?: string }> {
  const settings = getActionSettings();
  if (!settings.enabled) throw new ActionError("Aksi server belum diizinkan untuk instance ini. Aktifkan di Pengaturan.", 403, "ACTIONS_DISABLED");
  const blocked = blockedReason(service);
  if (blocked) throw new ActionError(blocked, 403, "SERVICE_BLOCKED");
  const info = availableActions(service, settings).find((item) => item.action === input.action);
  if (!info) throw new ActionError("Aksi ini tidak tersedia untuk service ini", 400, "ACTION_UNAVAILABLE");
  if (info.disabledReason) throw new ActionError(info.disabledReason, 409, "ACTION_NOT_READY");
  if (info.confirm === "typed" && input.confirm?.trim() !== service.name) throw new ActionError(`Ketik "${service.name}" untuk konfirmasi`, 400, "CONFIRM_MISMATCH");
  if (inFlight.has(service.id)) throw new ActionError("Masih ada aksi lain yang berjalan untuk service ini", 409, "ACTION_IN_PROGRESS");

  inFlight.add(service.id);
  const started = Date.now();
  try {
    const result = await perform(service, input.action);
    const entry = recordAction({ actor: input.actor, serviceId: service.id, serviceName: service.name, action: input.action, ok: true, message: result.message, durationMs: Date.now() - started });
    return { record: entry, ...(result.output ? { output: result.output } : {}) };
  } catch (error) {
    if (error instanceof ActionError) throw error;
    const output = (error as { output?: string }).output;
    const entry = recordAction({ actor: input.actor, serviceId: service.id, serviceName: service.name, action: input.action, ok: false, message: errorText(error), durationMs: Date.now() - started });
    return { record: entry, ...(output ? { output } : {}) };
  } finally {
    inFlight.delete(service.id);
  }
}

/* ------------------------------- docker prune ------------------------------ */

interface DiskUsage {
  Images?: { Id: string; RepoTags?: string[] | null; Containers: number; Size: number; SharedSize?: number }[];
  BuildCache?: { InUse: boolean; Shared?: boolean; Size: number }[];
}

/** What a cleanup would remove: dangling images (no tag, no container) and unused build cache. */
export async function dockerPrunePreview() {
  const response = await dockerRequest("/system/df", { timeoutMs: 20_000 });
  if (!response.ok) throw new Error(`Docker API ${response.status}`);
  const usage = (await response.json()) as DiskUsage;
  const dangling = (usage.Images ?? []).filter((image) => (!image.RepoTags?.length || image.RepoTags.every((tag) => tag === "<none>:<none>")) && image.Containers <= 0);
  const cache = (usage.BuildCache ?? []).filter((entry) => !entry.InUse);
  return {
    danglingImages: dangling.length,
    danglingImageBytes: dangling.reduce((sum, image) => sum + Math.max(0, image.Size - (image.SharedSize ?? 0)), 0),
    buildCacheEntries: cache.length,
    buildCacheBytes: cache.filter((entry) => !entry.Shared).reduce((sum, entry) => sum + entry.Size, 0),
  };
}

export async function runDockerPrune(actor: string): Promise<{ record: ActionRecord }> {
  const settings = getActionSettings();
  if (!settings.enabled) throw new ActionError("Aksi server belum diizinkan untuk instance ini. Aktifkan di Pengaturan.", 403, "ACTIONS_DISABLED");
  const key = "docker:system";
  if (inFlight.has(key)) throw new ActionError("Pembersihan Docker masih berjalan", 409, "ACTION_IN_PROGRESS");
  inFlight.add(key);
  const started = Date.now();
  try {
    const images = await dockerRequest(`/images/prune?filters=${encodeURIComponent(JSON.stringify({ dangling: ["true"] }))}`, { method: "POST", timeoutMs: 120_000 });
    if (!images.ok) throw new Error(`Docker API ${images.status}: ${(await images.text()).slice(0, 200)}`);
    const imageResult = (await images.json()) as { ImagesDeleted?: unknown[] | null; SpaceReclaimed?: number };
    const cache = await dockerRequest("/build/prune", { method: "POST", timeoutMs: 120_000 });
    if (!cache.ok) throw new Error(`Docker API ${cache.status}: ${(await cache.text()).slice(0, 200)}`);
    const cacheResult = (await cache.json()) as { SpaceReclaimed?: number };
    const reclaimed = (imageResult.SpaceReclaimed ?? 0) + (cacheResult.SpaceReclaimed ?? 0);
    const message = `${imageResult.ImagesDeleted?.length ?? 0} image dihapus, ${(reclaimed / 1048576).toFixed(1)} MB dibebaskan`;
    return { record: recordAction({ actor, serviceId: key, serviceName: "Docker", action: "docker-prune", ok: true, message, durationMs: Date.now() - started }) };
  } catch (error) {
    return { record: recordAction({ actor, serviceId: key, serviceName: "Docker", action: "docker-prune", ok: false, message: errorText(error), durationMs: Date.now() - started }) };
  } finally {
    inFlight.delete(key);
  }
}
