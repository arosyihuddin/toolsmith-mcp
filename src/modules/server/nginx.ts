/**
 * Nginx sites read from the config files themselves. `nginx -T` needs root on
 * most servers, so the parser follows `include` directives on its own and skips
 * files it cannot read.
 */
import { X509Certificate } from "node:crypto";
import { dirname, isAbsolute, join } from "node:path";
import { Glob } from "bun";
import type { ServiceInfo, ServicePort, ServiceStatus } from "./types";
import { errorText, run, which } from "./util";

export interface NginxDirective { name: string; args: string[]; block?: NginxDirective[]; file: string; line: number }

/** Tokenise and parse nginx config text into nested directives. */
export function parseNginxConfig(text: string, file = "nginx.conf"): NginxDirective[] {
  const root: NginxDirective[] = [];
  const stack: NginxDirective[][] = [root];
  let words: string[] = [];
  let wordLine = 1;
  let line = 1;
  let i = 0;
  const push = (directive: NginxDirective) => stack[stack.length - 1]!.push(directive);
  while (i < text.length) {
    const ch = text[i]!;
    if (ch === "\n") { line++; i++; continue; }
    if (ch === " " || ch === "\t" || ch === "\r") { i++; continue; }
    if (ch === "#") { while (i < text.length && text[i] !== "\n") i++; continue; }
    if (ch === ";") {
      if (words.length) push({ name: words[0]!, args: words.slice(1), file, line: wordLine });
      words = []; i++; continue;
    }
    if (ch === "{") {
      const directive: NginxDirective = { name: words[0] ?? "", args: words.slice(1), block: [], file, line: wordLine };
      push(directive);
      stack.push(directive.block!);
      words = []; i++; continue;
    }
    if (ch === "}") {
      if (stack.length > 1) stack.pop();
      words = []; i++; continue;
    }
    if (!words.length) wordLine = line;
    if (ch === '"' || ch === "'") {
      let j = i + 1; let value = "";
      while (j < text.length && text[j] !== ch) { if (text[j] === "\\" && j + 1 < text.length) j++; if (text[j] === "\n") line++; value += text[j]; j++; }
      words.push(value); i = j + 1; continue;
    }
    let j = i;
    while (j < text.length && !/[\s;{}#]/.test(text[j]!)) j++;
    words.push(text.slice(i, j)); i = j;
  }
  return root;
}

const MAX_FILES = 200;

/** Load nginx.conf and every file it includes, expanding globs, depth first. */
async function loadConfigTree(path: string, prefix: string, seen: Set<string>, errors: string[]): Promise<NginxDirective[]> {
  if (seen.has(path) || seen.size >= MAX_FILES) return [];
  seen.add(path);
  let text: string;
  try { text = await Bun.file(path).text(); } catch (error) { errors.push(`${path}: ${/EACCES/.test(errorText(error)) ? "tidak ada izin baca" : errorText(error)}`); return []; }
  const expand = async (directives: NginxDirective[]): Promise<NginxDirective[]> => {
    const out: NginxDirective[] = [];
    for (const d of directives) {
      if (d.name === "include" && d.args[0]) {
        const pattern = isAbsolute(d.args[0]) ? d.args[0] : join(prefix, d.args[0]);
        const files = pattern.includes("*") ? await globFiles(pattern) : [pattern];
        for (const file of files) out.push(...(await loadConfigTree(file, prefix, seen, errors)));
        continue;
      }
      if (d.block) d.block = await expand(d.block);
      out.push(d);
    }
    return out;
  };
  return expand(parseNginxConfig(text, path));
}

async function globFiles(pattern: string): Promise<string[]> {
  const star = pattern.indexOf("*");
  const base = pattern.slice(0, pattern.lastIndexOf("/", star) + 1) || "/";
  const files: string[] = [];
  try {
    for await (const file of new Glob(pattern.slice(base.length)).scan({ cwd: base, absolute: true, onlyFiles: true })) files.push(file);
  } catch {}
  return files.sort();
}

export interface NginxSite {
  key: string;
  serverNames: string[];
  listen: { port: number; ssl: boolean; address?: string }[];
  root?: string;
  upstreams: { location: string; target: string }[];
  certificate?: string;
  accessLog?: string;
  errorLog?: string;
  file: string;
  line: number;
}

function directiveArg(block: NginxDirective[] | undefined, name: string): string | undefined {
  return block?.find((d) => d.name === name)?.args[0];
}

export function extractSites(directives: NginxDirective[]): { sites: NginxSite[]; accessLog?: string; errorLog?: string } {
  const http = directives.find((d) => d.name === "http");
  const httpBlock = http?.block ?? directives;
  const httpAccess = directiveArg(httpBlock, "access_log");
  const httpError = directiveArg(httpBlock, "error_log") ?? directiveArg(directives, "error_log");
  const sites: NginxSite[] = [];
  for (const server of httpBlock.filter((d) => d.name === "server" && d.block)) {
    const block = server.block!;
    const serverNames = block.filter((d) => d.name === "server_name").flatMap((d) => d.args).filter((n) => n && n !== "_");
    const listen = block.filter((d) => d.name === "listen").map((d) => {
      const raw = d.args[0] ?? "80";
      const match = /^(?:\[?([^\]]*?)\]?:)?(\d+)$/.exec(raw);
      return { port: Number(match?.[2] ?? 80), address: match?.[1] || undefined, ssl: d.args.includes("ssl") || d.args.includes("quic") };
    });
    const upstreams: NginxSite["upstreams"] = [];
    const proxy = directiveArg(block, "proxy_pass");
    if (proxy) upstreams.push({ location: "/", target: proxy });
    for (const location of block.filter((d) => d.name === "location" && d.block)) {
      const target = directiveArg(location.block, "proxy_pass") ?? directiveArg(location.block, "fastcgi_pass") ?? directiveArg(location.block, "uwsgi_pass") ?? directiveArg(location.block, "grpc_pass");
      if (target) upstreams.push({ location: location.args.join(" "), target });
    }
    const certificate = directiveArg(block, "ssl_certificate");
    if (certificate && !listen.some((l) => l.ssl)) listen.forEach((l) => { if (l.port === 443) l.ssl = true; });
    const accessLog = directiveArg(block, "access_log") ?? httpAccess;
    const errorLog = directiveArg(block, "error_log") ?? httpError;
    const label = serverNames[0] ?? `:${listen[0]?.port ?? 80}`;
    sites.push({
      key: `${label}@${listen.map((l) => l.port).join(",") || 80}`,
      serverNames,
      listen: listen.length ? listen : [{ port: 80, ssl: false }],
      root: directiveArg(block, "root"),
      upstreams,
      certificate,
      accessLog: accessLog === "off" ? undefined : accessLog,
      errorLog,
      file: server.file,
      line: server.line,
    });
  }
  return { sites, accessLog: httpAccess === "off" ? undefined : httpAccess, errorLog: httpError };
}

export interface NginxState {
  installed: boolean;
  configPath?: string;
  status: ServiceStatus;
  state: string;
  sites: NginxSite[];
  accessLog?: string;
  errorLog?: string;
  errors: string[];
}

const CONFIG_CANDIDATES = ["/etc/nginx/nginx.conf", "/usr/local/nginx/conf/nginx.conf", "/usr/local/etc/nginx/nginx.conf", "/opt/homebrew/etc/nginx/nginx.conf"];

async function findConfig(): Promise<string | undefined> {
  // TOOLSMITH_NGINX_CONF points at a config in a non-standard place.
  const override = process.env.TOOLSMITH_NGINX_CONF;
  for (const candidate of override ? [override, ...CONFIG_CANDIDATES] : CONFIG_CANDIDATES) if (await Bun.file(candidate).exists()) return candidate;
  return undefined;
}

async function nginxRunning(): Promise<{ status: ServiceStatus; state: string }> {
  if (which("systemctl")) {
    const result = await run("systemctl", ["is-active", "nginx.service"], { timeoutMs: 3_000 });
    const state = result.stdout.trim();
    if (state === "active") return { status: "running", state: "active" };
    if (state === "failed") return { status: "failed", state };
    if (state === "activating" || state === "reloading") return { status: "restarting", state };
    if (state === "inactive") return { status: "stopped", state };
  }
  const pid = await run("pgrep", ["-x", "nginx"], { timeoutMs: 2_000 });
  return pid.code === 0 ? { status: "running", state: "running" } : { status: "stopped", state: "not running" };
}

export async function readNginxState(): Promise<NginxState> {
  const configPath = await findConfig();
  if (!configPath && !which("nginx")) return { installed: false, status: "unknown", state: "not installed", sites: [], errors: [] };
  const running = await nginxRunning();
  if (!configPath) return { installed: true, ...running, sites: [], errors: ["nginx.conf tidak ditemukan"] };
  const errors: string[] = [];
  const directives = await loadConfigTree(configPath, dirname(configPath), new Set(), errors);
  const { sites, accessLog, errorLog } = extractSites(directives);
  return { installed: true, configPath, ...running, sites, accessLog, errorLog, errors };
}

const certCache = new Map<string, { at: number; validTo?: string; error?: string }>();

/** Certificate expiry from the PEM file; Let's Encrypt keys are root-only but the certs often are not. */
export async function certificateExpiry(path: string): Promise<{ validTo?: string; error?: string }> {
  const hit = certCache.get(path);
  if (hit && Date.now() - hit.at < 10 * 60_000) return hit;
  let result: { validTo?: string; error?: string };
  try {
    const pem = await Bun.file(path).text();
    result = { validTo: new Date(new X509Certificate(pem).validTo).toISOString() };
  } catch (error) {
    result = { error: /EACCES/.test(errorText(error)) ? "tidak ada izin baca" : "tidak bisa dibaca" };
  }
  certCache.set(path, { at: Date.now(), ...result });
  return result;
}

export async function listNginxServices(state: NginxState): Promise<ServiceInfo[]> {
  if (!state.installed) return [];
  const ports = new Map<string, ServicePort>();
  for (const site of state.sites) for (const l of site.listen) ports.set(String(l.port), { port: l.port, protocol: "tcp", address: l.address });
  const services: ServiceInfo[] = [{
    id: "nginx:server",
    source: "nginx",
    name: "nginx",
    description: state.configPath,
    status: state.status,
    state: state.state,
    ports: [...ports.values()].sort((a, b) => a.port - b.port),
    hasLogs: Boolean(state.errorLog || state.accessLog) || (await Bun.file("/var/log/nginx/error.log").exists()),
  }];
  for (const site of state.sites) {
    services.push({
      id: "nginx:site:" + site.key,
      source: "nginx",
      name: site.serverNames[0] ?? `default :${site.listen[0]?.port}`,
      description: site.upstreams.length ? site.upstreams.map((u) => `${u.location} → ${u.target}`).join(", ") : site.root,
      status: state.status,
      state: site.listen.some((l) => l.ssl) ? "https" : "http",
      group: "sites",
      ports: site.listen.map((l) => ({ port: l.port, protocol: "tcp", address: l.address })),
      hasLogs: Boolean(site.accessLog || site.errorLog || state.accessLog),
    });
  }
  return services;
}

export function siteLogFiles(state: NginxState, site?: NginxSite): { access?: string; error?: string } {
  const pick = (value: string | undefined, fallback: string) => {
    const file = value?.split(/\s+/)[0];
    if (!file || file === "off" || file.startsWith("syslog:") || file === "stderr") return fallback;
    return isAbsolute(file) ? file : join(dirname(state.configPath ?? "/etc/nginx/nginx.conf"), file);
  };
  return {
    access: pick(site?.accessLog ?? state.accessLog, "/var/log/nginx/access.log"),
    error: pick(site?.errorLog ?? state.errorLog, "/var/log/nginx/error.log"),
  };
}
