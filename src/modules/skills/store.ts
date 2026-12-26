/**
 * Skill hub: skills in the standard SKILL.md folder format, stored once in
 * Toolsmith and offered to every agent (any MCP client).
 *
 *   <data dir>/skills/<name>/SKILL.md      (+ references, scripts, assets)
 *
 * Toolsmith never runs a skill's scripts. Agents read a skill with
 * skill_load and, if they choose to run a script, do it through `bash`,
 * which keeps its own permission rules.
 */
import { randomUUID } from "node:crypto";
import {
  cpSync, existsSync, lstatSync, mkdirSync, readdirSync, readFileSync, renameSync, rmSync, statSync, writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, isAbsolute, join, normalize, relative, resolve, sep } from "node:path";
import { inflateRawSync } from "node:zlib";
import { and, eq } from "drizzle-orm";
import { dataDirectory, db } from "../../control-plane/db";
import { projects, projectSkills, skills, type SkillRow } from "../../control-plane/db/schema";

export class SkillError extends Error {
  constructor(message: string, readonly status = 400) {
    super(message);
  }
}

const MAX_FILES = 500;
const MAX_TOTAL_BYTES = 20 * 1024 * 1024;
const MAX_TEXT_BYTES = 256 * 1024;
const NAME_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/;
const SCRIPT_EXT = /\.(sh|bash|zsh|py|js|mjs|cjs|ts|rb|pl|ps1|bat|cmd|php|lua)$/i;
const now = () => new Date().toISOString();

export function skillsRoot(): string {
  const root = join(dataDirectory, "skills");
  mkdirSync(root, { recursive: true });
  return root;
}

// ---- SKILL.md frontmatter -----------------------------------------------
export interface SkillMeta { name: string; description: string; body: string }

export function parseSkillMd(text: string): SkillMeta {
  const match = /^---\r?\n([\s\S]*?)\r?\n---\r?\n?([\s\S]*)$/.exec(text);
  if (!match) throw new SkillError("SKILL.md harus diawali frontmatter (--- name/description ---).");
  const lines = match[1]!.split(/\r?\n/);
  const fields: Record<string, string> = {};
  for (let i = 0; i < lines.length; i++) {
    const m = /^([A-Za-z_][\w-]*):\s*(.*)$/.exec(lines[i]!);
    if (!m) continue;
    let value = m[2]!.trim();
    if (value === ">" || value === "|" || value === ">-" || value === "|-") {
      const block: string[] = [];
      while (i + 1 < lines.length && /^\s+\S/.test(lines[i + 1]!)) block.push(lines[++i]!.trim());
      value = block.join(value.startsWith(">") ? " " : "\n");
    }
    fields[m[1]!.toLowerCase()] = value.replace(/^(["'])([\s\S]*)\1$/, "$2");
  }
  const name = slugName(fields.name ?? "");
  if (!name) throw new SkillError("Frontmatter SKILL.md belum punya name.");
  return { name, description: (fields.description ?? "").slice(0, 1024), body: match[2] ?? "" };
}

export function slugName(value: string): string {
  return value.trim().toLowerCase().replace(/[^a-z0-9._-]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 64);
}

function validName(name: string): string {
  if (!NAME_RE.test(name)) throw new SkillError("Nama skill hanya boleh huruf kecil, angka, titik, garis bawah dan strip.");
  return name;
}

export function buildSkillMd(name: string, description: string, body: string): string {
  const desc = description.replace(/\r?\n/g, " ").trim();
  return `---\nname: ${name}\ndescription: ${JSON.stringify(desc)}\n---\n\n${body.trim()}\n`;
}

// ---- folder scanning -----------------------------------------------------
export interface SkillFile { path: string; size: number; script: boolean }

/** Files of a skill folder; symlinks are skipped, limits enforced. */
export function scanFolder(dir: string): { files: SkillFile[]; total: number; hasScripts: boolean } {
  const files: SkillFile[] = [];
  let total = 0;
  const walk = (current: string) => {
    for (const entry of readdirSync(current, { withFileTypes: true })) {
      if (entry.name === ".git" || entry.name === "node_modules" || entry.name === "__pycache__") continue;
      const full = join(current, entry.name);
      const info = lstatSync(full);
      if (info.isSymbolicLink()) continue;
      if (info.isDirectory()) {
        walk(full);
        continue;
      }
      if (!info.isFile()) continue;
      const rel = relative(dir, full).split(sep).join("/");
      total += info.size;
      files.push({ path: rel, size: info.size, script: SCRIPT_EXT.test(rel) || rel.startsWith("scripts/") });
      if (files.length > MAX_FILES) throw new SkillError(`Skill terlalu banyak file (maks ${MAX_FILES}).`);
      if (total > MAX_TOTAL_BYTES) throw new SkillError("Skill terlalu besar (maks 20 MB).");
    }
  };
  walk(dir);
  files.sort((a, b) => (a.path === "SKILL.md" ? -1 : b.path === "SKILL.md" ? 1 : a.path.localeCompare(b.path)));
  return { files, total, hasScripts: files.some((f) => f.script) };
}

function skillDir(name: string): string {
  return join(skillsRoot(), validName(name));
}

function inside(child: string, parent: string): boolean {
  const rel = relative(resolve(parent), resolve(child));
  return rel !== "" && rel !== ".." && !rel.startsWith(".." + sep) && !isAbsolute(rel);
}

// ---- install ---------------------------------------------------------------
function upsert(meta: SkillMeta, source: string, hasScripts: boolean): SkillRow {
  const at = now();
  const existing = db.select().from(skills).where(eq(skills.name, meta.name)).get();
  if (existing) {
    db.update(skills).set({ description: meta.description, source, hasScripts, updatedAt: at }).where(eq(skills.name, meta.name)).run();
  } else {
    db.insert(skills).values({ name: meta.name, description: meta.description, source, hasScripts, enabledByDefault: true, createdAt: at, updatedAt: at }).run();
  }
  return db.select().from(skills).where(eq(skills.name, meta.name)).get()!;
}

/** Copy a skill folder (containing SKILL.md) into the hub. */
export function installFromFolder(folder: string, opts: { source: string; overwrite?: boolean }): SkillRow {
  const dir = resolve(folder);
  const md = join(dir, "SKILL.md");
  if (!existsSync(md) || !statSync(md).isFile()) throw new SkillError("SKILL.md tidak ditemukan di " + folder);
  const meta = parseSkillMd(readFileSync(md, "utf8"));
  const scan = scanFolder(dir);
  const target = skillDir(meta.name);
  if (existsSync(target) && !opts.overwrite) throw new SkillError(`Skill "${meta.name}" sudah ada.`, 409);
  const staging = join(skillsRoot(), `.staging-${randomUUID()}`);
  mkdirSync(staging, { recursive: true });
  try {
    for (const file of scan.files) {
      const to = join(staging, ...file.path.split("/"));
      mkdirSync(dirname(to), { recursive: true });
      cpSync(join(dir, ...file.path.split("/")), to);
    }
    if (existsSync(target)) rmSync(target, { recursive: true, force: true });
    renameSync(staging, target);
  } catch (error) {
    rmSync(staging, { recursive: true, force: true });
    throw error;
  }
  return upsert(meta, opts.source, scan.hasScripts);
}

// ---- zip / .skill ---------------------------------------------------------
interface ZipEntry { name: string; data: Buffer }

/** Minimal ZIP reader (stored + deflate), with size and path checks. */
export function readZip(buffer: Buffer): ZipEntry[] {
  let eocd = -1;
  for (let i = buffer.length - 22; i >= Math.max(0, buffer.length - 65_557); i--) {
    if (buffer.readUInt32LE(i) === 0x06054b50) { eocd = i; break; }
  }
  if (eocd < 0) throw new SkillError("File bukan zip yang valid.");
  const count = buffer.readUInt16LE(eocd + 10);
  let offset = buffer.readUInt32LE(eocd + 16);
  if (count > MAX_FILES + 50) throw new SkillError(`Zip terlalu banyak file (maks ${MAX_FILES}).`);
  const entries: ZipEntry[] = [];
  let total = 0;
  for (let n = 0; n < count; n++) {
    if (buffer.readUInt32LE(offset) !== 0x02014b50) throw new SkillError("Zip rusak (central directory).");
    const method = buffer.readUInt16LE(offset + 10);
    const compressed = buffer.readUInt32LE(offset + 20);
    const size = buffer.readUInt32LE(offset + 24);
    const nameLen = buffer.readUInt16LE(offset + 28);
    const extraLen = buffer.readUInt16LE(offset + 30);
    const commentLen = buffer.readUInt16LE(offset + 32);
    const local = buffer.readUInt32LE(offset + 42);
    const name = buffer.subarray(offset + 46, offset + 46 + nameLen).toString("utf8");
    offset += 46 + nameLen + extraLen + commentLen;
    if (name.endsWith("/")) continue;
    if (name.startsWith("__MACOSX/") || basename(name) === ".DS_Store") continue;
    const clean = normalize(name).replace(/\\/g, "/");
    if (clean.startsWith("/") || clean.startsWith("../") || clean.includes("/../") || /^[A-Za-z]:/.test(clean)) {
      throw new SkillError("Zip berisi path yang tidak aman: " + name);
    }
    total += size;
    if (total > MAX_TOTAL_BYTES) throw new SkillError("Isi zip terlalu besar (maks 20 MB).");
    if (buffer.readUInt32LE(local) !== 0x04034b50) throw new SkillError("Zip rusak (local header).");
    const start = local + 30 + buffer.readUInt16LE(local + 26) + buffer.readUInt16LE(local + 28);
    const raw = buffer.subarray(start, start + compressed);
    let data: Buffer;
    if (method === 0) data = Buffer.from(raw);
    else if (method === 8) data = inflateRawSync(raw, { maxOutputLength: Math.max(1, size) });
    else throw new SkillError("Metode kompresi zip tidak didukung untuk " + name);
    if (data.length !== size) throw new SkillError("Ukuran file di zip tidak cocok: " + name);
    entries.push({ name: clean, data });
  }
  return entries;
}

export function installFromZip(buffer: Buffer, filename: string, overwrite = false): SkillRow {
  const entries = readZip(buffer);
  const mdEntries = entries.filter((e) => e.name === "SKILL.md" || /^[^/]+\/SKILL\.md$/.test(e.name));
  if (mdEntries.length !== 1) throw new SkillError("Zip harus berisi tepat satu SKILL.md, di akar atau di dalam satu folder.");
  const prefix = mdEntries[0]!.name.slice(0, -"SKILL.md".length);
  const staging = join(skillsRoot(), `.upload-${randomUUID()}`);
  try {
    for (const entry of entries) {
      if (!entry.name.startsWith(prefix)) continue;
      const rel = entry.name.slice(prefix.length);
      const to = join(staging, ...rel.split("/"));
      if (!inside(to, staging)) throw new SkillError("Zip berisi path yang tidak aman: " + entry.name);
      mkdirSync(dirname(to), { recursive: true });
      writeFileSync(to, entry.data);
    }
    return installFromFolder(staging, { source: "upload:" + basename(filename).slice(0, 120), overwrite });
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
}

// ---- create / edit / delete -----------------------------------------------
export function createSkill(input: { name: string; description: string; body: string }): SkillRow {
  const name = validName(slugName(input.name));
  if (existsSync(skillDir(name))) throw new SkillError(`Skill "${name}" sudah ada.`, 409);
  if (!input.description.trim()) throw new SkillError("Deskripsi skill wajib diisi: agent memakainya untuk memutuskan kapan skill ini dipakai.");
  const dir = skillDir(name);
  mkdirSync(dir, { recursive: true });
  writeFileSync(join(dir, "SKILL.md"), buildSkillMd(name, input.description, input.body || ""));
  return upsert({ name, description: input.description.trim().slice(0, 1024), body: input.body }, "manual", false);
}

export function updateSkillMd(name: string, content: string): SkillRow {
  const row = getRow(name);
  const meta = parseSkillMd(content);
  if (meta.name !== row.name) throw new SkillError(`name di frontmatter harus tetap "${row.name}".`);
  if (Buffer.byteLength(content) > MAX_TEXT_BYTES) throw new SkillError("SKILL.md terlalu besar.");
  writeFileSync(join(skillDir(name), "SKILL.md"), content);
  const scan = scanFolder(skillDir(name));
  db.update(skills).set({ description: meta.description, hasScripts: scan.hasScripts, updatedAt: now() }).where(eq(skills.name, name)).run();
  return getRow(name);
}

export function setSkillDefault(name: string, enabled: boolean): SkillRow {
  getRow(name);
  db.update(skills).set({ enabledByDefault: enabled, updatedAt: now() }).where(eq(skills.name, name)).run();
  return getRow(name);
}

export function deleteSkill(name: string) {
  getRow(name);
  rmSync(skillDir(name), { recursive: true, force: true });
  db.delete(projectSkills).where(eq(projectSkills.skillName, name)).run();
  db.delete(skills).where(eq(skills.name, name)).run();
}

// ---- read ----------------------------------------------------------------
function getRow(name: string): SkillRow {
  const row = db.select().from(skills).where(eq(skills.name, name)).get();
  if (!row) throw new SkillError(`Skill "${name}" tidak ditemukan.`, 404);
  return row;
}

export function listSkills(): SkillRow[] {
  return db.select().from(skills).all().sort((a, b) => a.name.localeCompare(b.name));
}

export interface SkillDetail extends SkillRow { path: string; content: string; files: SkillFile[] }

export function getSkill(name: string): SkillDetail {
  const row = getRow(name);
  const dir = skillDir(name);
  const content = existsSync(join(dir, "SKILL.md")) ? readFileSync(join(dir, "SKILL.md"), "utf8") : "";
  return { ...row, path: dir, content, files: existsSync(dir) ? scanFolder(dir).files : [] };
}

/** A file inside a skill folder: text (≤ 256 KB) or a note that it is binary. */
export function readSkillFile(name: string, file: string): { path: string; size: number; text?: string; binary?: boolean; truncated?: boolean } {
  const dir = skillDir(getRow(name).name);
  const target = resolve(dir, file);
  if (!inside(target, dir)) throw new SkillError("Path file tidak valid.");
  if (!existsSync(target) || lstatSync(target).isSymbolicLink() || !statSync(target).isFile()) throw new SkillError("File tidak ditemukan di skill.", 404);
  const size = statSync(target).size;
  const data = readFileSync(target);
  if (data.subarray(0, 8000).includes(0)) return { path: file, size, binary: true };
  const text = data.subarray(0, MAX_TEXT_BYTES).toString("utf8");
  return { path: file, size, text, truncated: size > MAX_TEXT_BYTES };
}

// ---- per project -------------------------------------------------------------
export interface ProjectSkillView { name: string; description: string; hasScripts: boolean; enabled: boolean; override: boolean | null; enabledByDefault: boolean }

export function skillsForProject(projectId: string | null): ProjectSkillView[] {
  const overrides = new Map(projectId
    ? db.select().from(projectSkills).where(eq(projectSkills.projectId, projectId)).all().map((r) => [r.skillName, r.enabled] as const)
    : []);
  return listSkills().map((row) => {
    const override = overrides.has(row.name) ? overrides.get(row.name)! : null;
    return {
      name: row.name, description: row.description, hasScripts: row.hasScripts,
      enabled: override ?? row.enabledByDefault, override, enabledByDefault: row.enabledByDefault,
    };
  });
}

export function setProjectSkill(projectId: string, name: string, enabled: boolean | null) {
  if (!db.select({ id: projects.id }).from(projects).where(eq(projects.id, projectId)).get()) throw new SkillError("Proyek tidak ditemukan.", 404);
  getRow(name);
  db.delete(projectSkills).where(and(eq(projectSkills.projectId, projectId), eq(projectSkills.skillName, name))).run();
  if (enabled !== null) db.insert(projectSkills).values({ projectId, skillName: name, enabled, updatedAt: now() }).run();
  return skillsForProject(projectId).find((s) => s.name === name)!;
}

// ---- discovery -----------------------------------------------------------------
export interface DiscoveredSkill { path: string; name: string; description: string; origin: string; imported: boolean; error?: string }

export function discoverSkills(extraRoots: string[] = []): DiscoveredSkill[] {
  const home = homedir();
  const roots: [string, string][] = [
    [join(home, ".claude", "skills"), "Claude"],
    [join(home, ".codex", "skills"), "Codex"],
    [join(home, ".agents", "skills"), "Agents"],
    [join(home, ".config", "opencode", "skills"), "OpenCode"],
    [join(home, ".cursor", "skills"), "Cursor"],
    ...db.select({ root: projects.root, name: projects.name }).from(projects).all().flatMap((p) => [
      [join(p.root, ".claude", "skills"), "Proyek " + p.name] as [string, string],
      [join(p.root, ".agents", "skills"), "Proyek " + p.name] as [string, string],
    ]),
    ...extraRoots.map((root) => [resolve(root), "Folder"] as [string, string]),
  ];
  const installed = new Set(listSkills().map((s) => s.name));
  const found: DiscoveredSkill[] = [];
  const seen = new Set<string>();
  const walk = (dir: string, origin: string, depth: number) => {
    if (depth > 4 || found.length >= 500) return;
    let entries;
    try { entries = readdirSync(dir, { withFileTypes: true }); } catch { return; }
    if (entries.some((e) => e.isFile() && e.name === "SKILL.md")) {
      if (seen.has(dir)) return;
      seen.add(dir);
      try {
        const meta = parseSkillMd(readFileSync(join(dir, "SKILL.md"), "utf8"));
        found.push({ path: dir, name: meta.name, description: meta.description, origin, imported: installed.has(meta.name) });
      } catch (error) {
        found.push({ path: dir, name: basename(dir), description: "", origin, imported: false, error: error instanceof Error ? error.message : String(error) });
      }
      return;
    }
    for (const entry of entries) {
      if (entry.isDirectory() && !entry.name.startsWith(".") && entry.name !== "node_modules") walk(join(dir, entry.name), origin, depth + 1);
    }
  };
  for (const [root, origin] of roots) if (existsSync(root)) walk(root, origin, 0);
  return found;
}
