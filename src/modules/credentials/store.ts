/**
 * Website accounts for browser automation. Secrets are encrypted at rest
 * (same AES-256-GCM key as upstream secrets) and never leave this module
 * except through `resolveCredentialForFill`, whose result goes straight to
 * the browser extension, never to the model or the dashboard.
 */
import { randomUUID } from "node:crypto";
import { encryptionKeyMissingMessage } from "../../lib/encryption-key.js";
import { eq } from "drizzle-orm";
import { db } from "../../control-plane/db";
import { browserCredentials, type BrowserCredentialRow } from "../../control-plane/db/schema";
import { decryptSecret, encryptSecret, isSecretEncryptionConfigured } from "../mcp/upstream/crypto";

export const CREDENTIAL_NAME_PATTERN = /^[a-z0-9][a-z0-9._-]{0,63}$/;
const MAX_SECRET = 4_096;
const MAX_DOMAINS = 20;

/** What the dashboard sees: everything except the password. */
export interface CredentialView {
  id: string;
  name: string;
  label: string;
  username: string;
  hasPassword: true;
  domains: string[];
  hideUsername: boolean;
  lastUsedAt: string | null;
  createdAt: string;
  updatedAt: string;
}

/** What the model sees: no password, username masked when hidden. */
export interface CredentialForModel {
  name: string;
  label: string;
  domains: string[];
  username: string | null;
  usernameHidden: boolean;
}

export interface CredentialInput {
  name?: unknown;
  label?: unknown;
  username?: unknown;
  password?: unknown;
  domains?: unknown;
  hideUsername?: unknown;
}

export class CredentialError extends Error {
  constructor(message: string, readonly status = 400) {
    super(message);
  }
}

function now() {
  return new Date().toISOString();
}

function requireEncryption() {
  if (!isSecretEncryptionConfigured()) {
    throw new CredentialError(
      encryptionKeyMissingMessage("menyimpan akun browser"),
      503,
    );
  }
}

/**
 * "tokopedia.com", "https://www.tokopedia.com/login" → "tokopedia.com" /
 * "www.tokopedia.com". Rejects bare TLDs and wildcards so an account can
 * never match "every .com site".
 */
export function normalizeDomain(raw: string): string {
  let value = raw.trim().toLowerCase();
  if (!value) throw new CredentialError("Domain tidak boleh kosong.");
  if (value.includes("*")) throw new CredentialError(`Wildcard tidak didukung: ${raw}. Tulis domainnya saja, subdomain ikut cocok.`);
  try {
    value = new URL(value.includes("://") ? value : `https://${value}`).hostname;
  } catch {
    throw new CredentialError(`Domain tidak valid: ${raw}`);
  }
  value = value.replace(/^www\./, "").replace(/\.$/, "");
  const isLocal = value === "localhost" || /^\d{1,3}(\.\d{1,3}){3}$/.test(value);
  if (!isLocal && (!value.includes(".") || !/^[a-z0-9.-]+$/.test(value))) {
    throw new CredentialError(`Domain tidak valid: ${raw}`);
  }
  return value;
}

/** Host matches a domain itself or any of its subdomains. */
export function hostMatchesDomains(host: string, domains: string[]): boolean {
  const clean = host.toLowerCase().replace(/^www\./, "").replace(/\.$/, "");
  return domains.some((domain) => clean === domain || clean.endsWith("." + domain));
}

function parseDomains(value: string): string[] {
  try {
    const parsed = JSON.parse(value);
    return Array.isArray(parsed) ? parsed.filter((item) => typeof item === "string") : [];
  } catch {
    return [];
  }
}

export function maskUsername(username: string): string {
  if (!username) return "";
  const at = username.indexOf("@");
  if (at > 0) return username[0] + "***" + username.slice(at);
  return username.length <= 2 ? "***" : username[0] + "***" + username[username.length - 1];
}

function safeDecrypt(value: string | null): string {
  if (!value) return "";
  try {
    return decryptSecret(value);
  } catch {
    return "";
  }
}

function toView(row: BrowserCredentialRow): CredentialView {
  return {
    id: row.id,
    name: row.name,
    label: row.label ?? "",
    username: safeDecrypt(row.usernameSecret),
    hasPassword: true,
    domains: parseDomains(row.domains),
    hideUsername: row.hideUsername,
    lastUsedAt: row.lastUsedAt,
    createdAt: row.createdAt,
    updatedAt: row.updatedAt,
  };
}

function textField(value: unknown, field: string, max: number): string {
  if (value === undefined || value === null) return "";
  if (typeof value !== "string") throw new CredentialError(`${field} harus berupa teks.`);
  if (value.length > max) throw new CredentialError(`${field} terlalu panjang (maks ${max} karakter).`);
  return value;
}

function validateDomains(value: unknown): string[] {
  if (!Array.isArray(value) || !value.length) throw new CredentialError("Isi minimal satu domain tempat akun ini boleh dipakai.");
  if (value.length > MAX_DOMAINS) throw new CredentialError(`Maksimal ${MAX_DOMAINS} domain per akun.`);
  const domains = value.map((item) => normalizeDomain(String(item)));
  return [...new Set(domains)];
}

function validateName(value: unknown, exceptId?: string): string {
  const name = textField(value, "Nama", 64).trim().toLowerCase();
  if (!CREDENTIAL_NAME_PATTERN.test(name)) {
    throw new CredentialError("Nama hanya boleh huruf kecil, angka, titik, minus, dan garis bawah (mis. tokopedia-toko).");
  }
  const clash = db.select({ id: browserCredentials.id }).from(browserCredentials)
    .where(eq(browserCredentials.name, name)).all().find((row) => row.id !== exceptId);
  if (clash) throw new CredentialError(`Nama "${name}" sudah dipakai akun lain.`, 409);
  return name;
}

export function listCredentials(): CredentialView[] {
  return db.select().from(browserCredentials).all()
    .map(toView)
    .sort((a, b) => a.name.localeCompare(b.name));
}

export function listCredentialsForModel(): CredentialForModel[] {
  return listCredentials().map((item) => ({
    name: item.name,
    label: item.label,
    domains: item.domains,
    username: item.username ? (item.hideUsername ? maskUsername(item.username) : item.username) : null,
    usernameHidden: item.hideUsername,
  }));
}

export function createCredential(input: CredentialInput): CredentialView {
  requireEncryption();
  const name = validateName(input.name);
  const password = textField(input.password, "Password", MAX_SECRET);
  if (!password) throw new CredentialError("Password wajib diisi.");
  const username = textField(input.username, "Username", 320).trim();
  const domains = validateDomains(input.domains);
  const timestamp = now();
  const row = {
    id: randomUUID(),
    name,
    label: textField(input.label, "Label", 120).trim() || null,
    usernameSecret: username ? encryptSecret(username) : null,
    passwordSecret: encryptSecret(password),
    domains: JSON.stringify(domains),
    hideUsername: input.hideUsername === true,
    lastUsedAt: null,
    createdAt: timestamp,
    updatedAt: timestamp,
  };
  db.insert(browserCredentials).values(row).run();
  return toView(row);
}

/** Password is only replaced when a non-empty one is supplied. */
export function updateCredential(id: string, input: CredentialInput): CredentialView {
  requireEncryption();
  const existing = db.select().from(browserCredentials).where(eq(browserCredentials.id, id)).get();
  if (!existing) throw new CredentialError("Akun tidak ditemukan.", 404);
  const patch: Partial<BrowserCredentialRow> = { updatedAt: now() };
  if (input.name !== undefined) patch.name = validateName(input.name, id);
  if (input.label !== undefined) patch.label = textField(input.label, "Label", 120).trim() || null;
  if (input.username !== undefined) {
    const username = textField(input.username, "Username", 320).trim();
    patch.usernameSecret = username ? encryptSecret(username) : null;
  }
  if (input.password !== undefined && input.password !== "") {
    patch.passwordSecret = encryptSecret(textField(input.password, "Password", MAX_SECRET));
  }
  if (input.domains !== undefined) patch.domains = JSON.stringify(validateDomains(input.domains));
  if (input.hideUsername !== undefined) patch.hideUsername = input.hideUsername === true;
  db.update(browserCredentials).set(patch).where(eq(browserCredentials.id, id)).run();
  return toView({ ...existing, ...patch } as BrowserCredentialRow);
}

export function deleteCredential(id: string): boolean {
  const existing = db.select({ id: browserCredentials.id }).from(browserCredentials).where(eq(browserCredentials.id, id)).get();
  if (!existing) return false;
  db.delete(browserCredentials).where(eq(browserCredentials.id, id)).run();
  return true;
}

/** Internal: plaintext for the extension only. Never return this to a model or the dashboard. */
export function resolveCredentialForFill(name: string) {
  requireEncryption();
  const row = db.select().from(browserCredentials)
    .where(eq(browserCredentials.name, String(name).trim().toLowerCase())).get();
  if (!row) {
    const available = listCredentials().map((item) => item.name);
    throw new CredentialError(
      `Akun "${name}" tidak ada.` + (available.length ? ` Akun tersedia: ${available.join(", ")}.` : " Belum ada akun tersimpan; tambahkan di Toolsmith Console → Akun browser."),
      404,
    );
  }
  db.update(browserCredentials).set({ lastUsedAt: now() }).where(eq(browserCredentials.id, row.id)).run();
  return {
    name: row.name,
    username: safeDecrypt(row.usernameSecret),
    password: decryptSecret(row.passwordSecret),
    domains: parseDomains(row.domains),
    hideUsername: row.hideUsername,
  };
}
