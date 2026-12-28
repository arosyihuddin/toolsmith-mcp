/**
 * Server Mode API: what runs on this machine (Docker, systemd, PM2, nginx), its
 * logs and its ports. Read-only, collected only when the console asks, with a
 * few seconds of caching and no background polling.
 */
import { dockerAvailable, dockerDetail, listDockerServices } from "./docker";
import { listSystemdServices, systemdAvailable, systemdDetail, systemdLookup } from "./systemd";
import { listPm2Services, pm2Available, pm2Detail, pm2Find } from "./pm2";
import { certificateExpiry, listNginxServices, readNginxState } from "./nginx";
import { listListeningPorts } from "./ports";
import { followLogs, getCustomLogFiles, nginxAccessSummary, readLogs, setCustomLogFiles } from "./logs";
import type { LogLine, ServiceInfo, ServiceSource, SourceStatus } from "./types";
import { cached, errorText, forget } from "./util";
import { ActionError, availableActions, blockedReason, dockerPrunePreview, builtInProtections, getActionHistory, getActionSettings, runDockerPrune, runServiceAction, saveActionSettings, type ServerAction } from "./actions";
import { getRootCommandConfig } from "../../control-plane/root-commands";
import { getSchedule } from "./schedule";
import { dockerDisk, largestFolders, listFilesystems } from "./disk";
import { firewallStatus, listCertificates } from "./security";
import { listSystemProcesses, stopSystemProcess } from "./processes";

const noStore = { "cache-control": "no-store" };
const json = (body: unknown, status = 200) => Response.json(body, { status, headers: noStore });
const fail = (error: unknown, status = 500) => json({ error: errorText(error) }, status);

interface Overview {
  generatedAt: string;
  sources: Record<ServiceSource, SourceStatus>;
  services: ServiceInfo[];
}

async function collect<T>(available: () => Promise<{ available: boolean; error?: string }> | { available: boolean; error?: string }, load: () => Promise<T[]>): Promise<{ status: SourceStatus; items: T[] }> {
  const check = await available();
  if (!check.available) return { status: { available: false, error: check.error, count: 0 }, items: [] };
  try {
    const items = await load();
    return { status: { available: true, count: items.length }, items };
  } catch (error) {
    return { status: { available: true, error: errorText(error), count: 0 }, items: [] };
  }
}

async function buildOverview(allUnits: boolean): Promise<Overview> {
  const nginxState = await cached("nginx-state", 10_000, readNginxState).catch(() => null);
  const [docker, systemSystemd, userSystemd, pm2, nginx] = await Promise.all([
    collect(dockerAvailable, listDockerServices),
    collect(systemdAvailable, () => listSystemdServices("system", allUnits)),
    collect(systemdAvailable, () => listSystemdServices("user", allUnits)),
    collect(pm2Available, listPm2Services),
    collect(() => (nginxState?.installed ? { available: true } : { available: false, error: "Nginx tidak terpasang" }), () => listNginxServices(nginxState!)),
  ]);
  const systemdError = systemSystemd.status.error ?? userSystemd.status.error;
  return {
    generatedAt: new Date().toISOString(),
    sources: {
      docker: docker.status,
      systemd: { available: systemSystemd.status.available, ...(systemdError ? { error: systemdError } : {}), count: systemSystemd.items.length + userSystemd.items.length },
      pm2: pm2.status,
      nginx: { ...nginx.status, ...(nginxState?.errors.length ? { error: nginxState.errors.join("; ") } : {}) },
    },
    services: [...docker.items, ...pm2.items, ...nginx.items, ...systemSystemd.items, ...userSystemd.items],
  };
}

function getOverview(allUnits: boolean): Promise<Overview> {
  return cached(allUnits ? "overview:all" : "overview", 3_000, () => buildOverview(allUnits));
}

async function serviceDetail(id: string): Promise<unknown> {
  const [source, ...rest] = id.split(":");
  if (source === "docker") return dockerDetail(rest.join(":"));
  if (source === "systemd") {
    const [scope, ...unit] = rest;
    if (scope !== "system" && scope !== "user") throw new Error("Scope systemd tidak valid");
    return systemdDetail(scope, unit.join(":"));
  }
  if (source === "pm2") {
    const p = await pm2Find(rest.join(":"));
    if (!p) throw new Error("Aplikasi PM2 tidak ditemukan");
    return pm2Detail(p);
  }
  if (source === "nginx") {
    const state = await cached("nginx-state", 10_000, readNginxState);
    const key = rest.join(":");
    if (key === "server") {
      return { configPath: state.configPath, sites: state.sites.length, accessLog: state.accessLog, errorLog: state.errorLog, errors: state.errors };
    }
    const site = state.sites.find((s) => "site:" + s.key === key);
    if (!site) throw new Error("Site nginx tidak ditemukan");
    const certificate = site.certificate ? { path: site.certificate, ...(await certificateExpiry(site.certificate)) } : undefined;
    return { ...site, certificate };
  }
  throw new Error("ID service tidak dikenal");
}

/* ------------------------------ log streaming ------------------------------ */

const MAX_STREAMS = 6;          // concurrent SSE connections
const MAX_SERVICES_PER_STREAM = 6;
const MAX_LINES_PER_FLUSH = 400; // excess lines in one flush are counted, not sent
let activeStreams = 0;

function streamLogs(request: Request, ids: string[]): Response {
  if (ids.length === 0) return json({ error: "Parameter id wajib" }, 400);
  if (ids.length > MAX_SERVICES_PER_STREAM) return json({ error: `Maksimal ${MAX_SERVICES_PER_STREAM} service per stream` }, 400);
  if (activeStreams >= MAX_STREAMS) return json({ error: "Terlalu banyak stream log yang aktif. Tutup tab log lain dulu." }, 429);
  activeStreams++;

  const controller = new AbortController();
  const encoder = new TextEncoder();
  let pending: LogLine[] = [];
  let dropped = 0;
  let closed = false;
  let flushTimer: ReturnType<typeof setInterval> | undefined;
  let pingTimer: ReturnType<typeof setInterval> | undefined;

  const stop = () => {
    if (closed) return;
    closed = true;
    activeStreams--;
    clearInterval(flushTimer);
    clearInterval(pingTimer);
    controller.abort();
    pending = [];
  };
  request.signal.addEventListener("abort", stop, { once: true });

  const body = new ReadableStream<Uint8Array>({
    start(sink) {
      const send = (event: string, data: unknown) => {
        if (closed) return;
        try { sink.enqueue(encoder.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)); } catch { stop(); }
      };
      flushTimer = setInterval(() => {
        if (!pending.length && !dropped) return;
        send("lines", { lines: pending, dropped });
        pending = [];
        dropped = 0;
      }, 250);
      pingTimer = setInterval(() => { if (!closed) try { sink.enqueue(encoder.encode(": ping\n\n")); } catch { stop(); } }, 15_000);
      send("ready", { ids });
      for (const id of ids) {
        followLogs(id, controller.signal, (lines) => {
          for (const line of lines) {
            if (pending.length >= MAX_LINES_PER_FLUSH) { dropped++; continue; }
            line.service = id;
            if (line.text.length > 8_000) line.text = line.text.slice(0, 8_000) + "…";
            pending.push(line);
          }
        }).then(
          () => send("end", { id }),
          (error) => send("source-error", { id, error: errorText(error) }),
        );
      }
    },
    cancel: stop,
  });
  return new Response(body, { headers: { "content-type": "text/event-stream", "cache-control": "no-store", connection: "keep-alive", "x-accel-buffering": "no" } });
}

/* --------------------------------- actions --------------------------------- */

/** Who asked, as the console reports it; the runtime API itself is token-protected. */
function actorOf(request: Request): string {
  let name = request.headers.get("x-toolsmith-actor-name") ?? "";
  try { name = decodeURIComponent(name); } catch {}
  name = name.replace(/[\u0000-\u001f]/g, "").trim().slice(0, 120);
  return name ? `Console (${name})` : "Console";
}

async function findService(id: string): Promise<ServiceInfo> {
  const overview = await getOverview(true);
  let service = overview.services.find((item) => item.id === id);
  const unit = /^systemd:(system|user):(.+)$/.exec(id);
  if (!service && unit) service = await systemdLookup(unit[1] as "system" | "user", unit[2]!);
  if (!service) throw new ActionError("Service tidak ditemukan", 404, "NOT_FOUND");
  return service;
}

const ACTIONS: ServerAction[] = ["start", "stop", "restart", "reload", "compose-restart", "nginx-test", "nginx-reload"];

async function handleActions(request: Request, url: URL, route: string): Promise<Response> {
  try {
    if (route === "settings") {
      if (request.method === "GET") {
        const root = getRootCommandConfig();
        return json({ ...getActionSettings(), sudoConfigured: root.passwordConfigured, builtIn: builtInProtections() });
      }
      if (request.method === "PUT") {
        const body = await request.json().catch(() => null);
        try { return json(saveActionSettings(body)); } catch (error) { return fail(error, 400); }
      }
    }
    if (route === "history" && request.method === "GET") return json({ history: getActionHistory() });
    if (route === "available" && request.method === "GET") {
      const service = await findService(url.searchParams.get("id") ?? "");
      return json({ id: service.id, name: service.name, blockedReason: blockedReason(service), actions: availableActions(service) });
    }
    if (route === "run" && request.method === "POST") {
      const body = (await request.json().catch(() => null)) as { id?: unknown; action?: unknown; confirm?: unknown } | null;
      if (typeof body?.id !== "string" || typeof body.action !== "string" || !ACTIONS.includes(body.action as ServerAction))
        return json({ error: "id dan action wajib diisi", code: "INVALID_INPUT" }, 400);
      const service = await findService(body.id);
      const result = await runServiceAction(service, { action: body.action as ServerAction, confirm: typeof body.confirm === "string" ? body.confirm : undefined, actor: actorOf(request) });
      forget("overview");
      return json(result);
    }
    if (route === "docker-prune") {
      if (request.method === "GET") return json(await dockerPrunePreview());
      if (request.method === "POST") {
        const result = await runDockerPrune(actorOf(request));
        return json(result);
      }
    }
  } catch (error) {
    if (error instanceof ActionError) return json({ error: error.message, code: error.code }, error.status);
    return fail(error);
  }
  return json({ error: "Not found" }, 404);
}

/* --------------------------------- router --------------------------------- */

export async function handleServerApi(request: Request, url: URL): Promise<Response | null> {
  const path = url.pathname;
  if (!path.startsWith("/api/server/")) return null;
  const route = path.slice("/api/server/".length);
  const id = url.searchParams.get("id") ?? "";

  try {
    if (request.method === "GET" && route === "overview") {
      return json(await getOverview(url.searchParams.get("all") === "1"));
    }
    if (request.method === "GET" && route === "service") {
      if (!id) return json({ error: "Parameter id wajib" }, 400);
      return json({ id, detail: await serviceDetail(id) });
    }
    if (request.method === "GET" && route === "logs") {
      if (!id) return json({ error: "Parameter id wajib" }, 400);
      const lines = Math.min(5_000, Math.max(1, Number(url.searchParams.get("lines") ?? 300) || 300));
      const since = url.searchParams.get("since") || undefined;
      const until = url.searchParams.get("until") || undefined;
      for (const value of [since, until]) if (value && Number.isNaN(Date.parse(value))) return json({ error: "Format waktu tidak valid" }, 400);
      const result = await readLogs(id, { lines, since, until });
      return json({ id, ...result });
    }
    if (request.method === "GET" && route === "logs/stream") {
      return streamLogs(request, url.searchParams.getAll("id").filter(Boolean));
    }
    if (request.method === "GET" && route === "ports") {
      const overview = await getOverview(false);
      return json(await cached("ports", 3_000, () => listListeningPorts(overview.services)));
    }
    if (request.method === "GET" && route === "nginx/summary") {
      if (!id) return json({ error: "Parameter id wajib" }, 400);
      return json(await nginxAccessSummary(id));
    }
    if (request.method === "GET" && route === "schedule") return json(await cached("schedule", 15_000, getSchedule));
    if (request.method === "GET" && route === "disk") {
      const [filesystems, docker] = await Promise.all([cached("disk:fs", 10_000, listFilesystems), cached("disk:docker", 30_000, dockerDisk).catch(() => undefined)]);
      return json({ filesystems, docker: docker ?? null });
    }
    if (request.method === "GET" && route === "disk/folders") {
      const path = url.searchParams.get("path") || "/";
      try { return json(await cached("disk:du:" + path, 60_000, () => largestFolders(path))); } catch (error) { return fail(error, 400); }
    }
    if (request.method === "GET" && route === "security/firewall") {
      const withRules = url.searchParams.get("rules") === "1";
      return json(await cached(withRules ? "firewall:rules" : "firewall", withRules ? 30_000 : 10_000, () => firewallStatus(withRules)));
    }
    if (request.method === "GET" && route === "security/certificates") return json(await cached("certificates", 60_000, listCertificates));
    if (request.method === "GET" && route === "processes") return json(await listSystemProcesses());
    if (request.method === "POST" && route === "processes/stop") {
      const body = (await request.json().catch(() => null)) as { pid?: unknown; startTicks?: unknown; signal?: unknown; confirm?: unknown } | null;
      if (typeof body?.pid !== "number" || typeof body.startTicks !== "number") return json({ error: "pid dan startTicks wajib diisi", code: "INVALID_INPUT" }, 400);
      try {
        const result = await stopSystemProcess({ pid: body.pid, startTicks: body.startTicks, signal: body.signal === "KILL" ? "KILL" : "TERM", confirm: typeof body.confirm === "string" ? body.confirm : undefined, actor: actorOf(request) });
        forget("system-processes");
        return json(result);
      } catch (error) {
        if (error instanceof ActionError) return json({ error: error.message, code: error.code }, error.status);
        throw error;
      }
    }
    if (route.startsWith("actions/")) return await handleActions(request, url, route.slice("actions/".length));
    if (route === "log-files") {
      if (request.method === "GET") return json({ files: getCustomLogFiles() });
      if (request.method === "PUT") {
        const body = (await request.json().catch(() => null)) as { files?: unknown } | null;
        try { return json({ files: setCustomLogFiles(body?.files) }); } catch (error) { return fail(error, 400); }
      }
    }
  } catch (error) {
    return fail(error, /tidak ditemukan|not found|No such/i.test(errorText(error)) ? 404 : 500);
  }
  return json({ error: "Not found" }, 404);
}
