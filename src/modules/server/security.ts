/**
 * Firewall status and TLS certificates. Read-only.
 *
 * Reading firewall rules needs root. With a stored sudo password Toolsmith runs
 * one fixed read command (`ufw status verbose`, `nft list ruleset` or
 * `iptables -S`); without it, only whether the firewall service is active.
 */
import { X509Certificate } from "node:crypto";
import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { executeRootCommand, getRootCommandConfig } from "../../control-plane/root-commands";
import { readNginxState } from "./nginx";
import { cached, run, which } from "./util";

export type FirewallTool = "ufw" | "firewalld" | "nftables" | "iptables";

export interface UfwRule { to: string; action: string; from: string; comment?: string; v6: boolean }

export interface FirewallStatus {
  tool?: FirewallTool;
  /** Every tool found, in the order they are checked. */
  installed: FirewallTool[];
  /** From systemd, readable without root. */
  serviceActive?: boolean;
  /** Read with root: whether rules were read, and what they say. */
  read: boolean;
  needsSudo: boolean;
  active?: boolean;
  defaults?: string;
  rules?: UfwRule[];
  /** Raw output for tools without a parser here (nft, iptables, firewalld). */
  raw?: string;
  error?: string;
}

const TOOLS: { tool: FirewallTool; bin: string; unit: string }[] = [
  { tool: "ufw", bin: "ufw", unit: "ufw.service" },
  { tool: "firewalld", bin: "firewall-cmd", unit: "firewalld.service" },
  { tool: "nftables", bin: "nft", unit: "nftables.service" },
  { tool: "iptables", bin: "iptables", unit: "iptables.service" },
];

function present(bin: string) {
  return Boolean(which(bin)) || ["/usr/sbin/", "/sbin/", "/usr/bin/"].some((dir) => Bun.file(dir + bin).size > 0);
}

/** `ufw status verbose` -> active flag, default policy line and rules. */
export function parseUfw(text: string): { active: boolean; defaults?: string; rules: UfwRule[] } {
  const active = /^Status:\s*active/m.test(text);
  const defaults = /^Default:\s*(.+)$/m.exec(text)?.[1]?.trim();
  const rules: UfwRule[] = [];
  const lines = text.split("\n");
  const start = lines.findIndex((line) => /^-{2,}\s+-{2,}/.test(line.trim()));
  for (const line of start >= 0 ? lines.slice(start + 1) : []) {
    if (!line.trim()) continue;
    // Columns are separated by two or more spaces: To, Action, From [# comment].
    const [body, ...comment] = line.split(/\s+#\s*/);
    const cols = body!.trim().split(/\s{2,}/);
    if (cols.length < 3) continue;
    const to = cols[0]!, action = cols[1]!, from = cols.slice(2).join(" ");
    rules.push({ to, action, from, ...(comment.length ? { comment: comment.join(" # ").trim() } : {}), v6: /\(v6\)/.test(to) || /\(v6\)/.test(from) });
  }
  return { active, defaults, rules };
}

async function rootRead(command: string, args: string[]) {
  const isRoot = typeof process.getuid === "function" && process.getuid() === 0;
  if (isRoot) { const r = await run(command, args, { timeoutMs: 15_000 }); return { exitCode: r.code, stdout: r.stdout, stderr: r.stderr }; }
  return executeRootCommand(command, args);
}

/**
 * `withRules`: also read the rules (root). Without it only what needs no root,
 * so opening the page never touches sudo.
 */
export async function firewallStatus(withRules: boolean): Promise<FirewallStatus> {
  const installed = TOOLS.filter((entry) => present(entry.bin));
  const tool = installed[0];
  const isRoot = typeof process.getuid === "function" && process.getuid() === 0;
  const sudo = isRoot || getRootCommandConfig().passwordConfigured;
  if (!tool) return { installed: [], read: false, needsSudo: false };
  // "active" for one of the installed tools' units.
  let serviceActive: boolean | undefined;
  for (const entry of installed) {
    const state = await run("systemctl", ["is-active", entry.unit], { timeoutMs: 3_000 });
    if (state.stdout.trim() === "active") { serviceActive = true; break; }
    if (state.stdout.trim() === "inactive" || state.stdout.trim() === "failed") serviceActive ??= false;
  }
  const base: FirewallStatus = { tool: tool.tool, installed: installed.map((entry) => entry.tool), serviceActive, read: false, needsSudo: !sudo };
  if (!withRules || !sudo) return base;
  try {
    if (tool.tool === "ufw") {
      const result = await rootRead("ufw", ["status", "verbose"]);
      if (result.exitCode !== 0) return { ...base, error: (result.stderr || result.stdout).trim().slice(0, 400) || "ufw status gagal" };
      return { ...base, read: true, ...parseUfw(result.stdout) };
    }
    const [command, args] = tool.tool === "firewalld" ? ["firewall-cmd", ["--list-all"]] : tool.tool === "nftables" ? ["nft", ["list", "ruleset"]] : ["iptables", ["-S"]];
    const result = await rootRead(command as string, args as string[]);
    if (result.exitCode !== 0) return { ...base, error: (result.stderr || result.stdout).trim().slice(0, 400) || `${command} gagal` };
    const raw = result.stdout.trim();
    return { ...base, read: true, active: raw.length > 0, raw: raw.length > 60_000 ? raw.slice(0, 60_000) + "\n…" : raw };
  } catch (error) {
    return { ...base, error: error instanceof Error ? error.message : String(error) };
  }
}

/* ------------------------------ certificates ------------------------------- */

export interface CertificateInfo {
  path: string;
  /** Where it was found: an nginx site, or Let's Encrypt. */
  source: "nginx" | "letsencrypt";
  sites: string[];
  subject?: string;
  names: string[];
  issuer?: string;
  validFrom?: string;
  validTo?: string;
  daysLeft?: number;
  error?: string;
}

/** The first certificate of a PEM file (the leaf in a fullchain). */
export function describeCertificate(pem: string, now = Date.now()) {
  const cert = new X509Certificate(pem);
  const names = (cert.subjectAltName ?? "").split(",").map((entry) => entry.trim()).filter((entry) => entry.startsWith("DNS:")).map((entry) => entry.slice(4));
  const validTo = new Date(cert.validTo);
  return {
    subject: /CN=([^\n,]+)/.exec(cert.subject)?.[1],
    names,
    issuer: /O=([^\n,]+)/.exec(cert.issuer)?.[1] ?? /CN=([^\n,]+)/.exec(cert.issuer)?.[1],
    validFrom: new Date(cert.validFrom).toISOString(),
    validTo: validTo.toISOString(),
    daysLeft: Math.floor((validTo.getTime() - now) / 86_400_000),
  };
}

async function readCert(path: string): Promise<Partial<CertificateInfo>> {
  try { return describeCertificate(await readFile(path, "utf8")); }
  catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    return { names: [], error: code === "EACCES" ? "Tidak ada izin baca" : code === "ENOENT" ? "File tidak ada" : "Bukan sertifikat yang bisa dibaca" };
  }
}

export async function listCertificates(): Promise<{ certificates: CertificateInfo[]; letsencryptReadable: boolean }> {
  const byPath = new Map<string, { source: CertificateInfo["source"]; sites: Set<string> }>();
  const nginx = await cached("nginx-state", 10_000, readNginxState).catch(() => null);
  for (const site of nginx?.sites ?? []) {
    if (!site.certificate) continue;
    const entry = byPath.get(site.certificate) ?? { source: "nginx" as const, sites: new Set<string>() };
    entry.sites.add(site.serverNames?.[0] ?? site.key);
    byPath.set(site.certificate, entry);
  }
  let letsencryptReadable = true;
  try {
    for (const name of await readdir("/etc/letsencrypt/live")) {
      if (name === "README") continue;
      const path = join("/etc/letsencrypt/live", name, "fullchain.pem");
      if (!byPath.has(path)) byPath.set(path, { source: "letsencrypt", sites: new Set() });
    }
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") letsencryptReadable = false;
  }
  const certificates = await Promise.all([...byPath].map(async ([path, entry]) => ({ path, source: entry.source, sites: [...entry.sites], names: [], ...(await readCert(path)) } as CertificateInfo)));
  return { certificates: certificates.sort((a, b) => (a.daysLeft ?? 1e9) - (b.daysLeft ?? 1e9)), letsencryptReadable };
}
