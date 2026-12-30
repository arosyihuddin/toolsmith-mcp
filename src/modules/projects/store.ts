/**
 * Shared project context: what any agent needs to pick up a project where
 * the previous one left it, whichever MCP client it is.
 *
 * - projects: a folder (repo root) with a summary kept in Toolsmith
 * - notes: handoff notes written by agents, plus automatic notes built
 *   from a session's activity when the agent left without writing one
 * - todos: one task list per project, shared by every agent
 * - activity: which agent changed what (from tool calls), for the console
 *
 * Repo files such as AGENTS.md / CLAUDE.md are read, never written, except
 * when the user explicitly asks to save the summary into AGENTS.md.
 */
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { canonical, within, detectRoot, findProjectForPath, REPO_DOCS } from "./paths";
export { detectRoot, findProjectForPath } from "./paths";
import { basename, join, resolve } from "node:path";
import { and, asc, desc, eq, inArray, isNotNull } from "drizzle-orm";
import { capture } from "../brain/local";
import { emitDashboardEvent } from "../dashboard/events";
import { linkFor, check } from "../brain/journal";
import { sqlite, db } from "../../control-plane/db";
import {
  projectActivity, projectNotes, projects, projectTodos,
  type ProjectActivityRow, type ProjectNoteRow, type ProjectRow, type ProjectTodoRow,
} from "../../control-plane/db/schema";

import { ProjectError, redactSecrets } from "../brain/shared";
export { ProjectError, redactSecrets } from "../brain/shared";

const now = () => new Date().toISOString();
const DOC_LIMIT = 12_000;
const SUMMARY_LIMIT = 40_000;
const AUTO_NOTE_IDLE_MS = 15 * 60_000;

export interface ProjectView {
  id: string;
  name: string;
  root: string;
  summary: string;
  summaryUpdatedBy: string | null;
  summaryUpdatedAt: string | null;
  lastAgent: string | null;
  lastActiveAt: string | null;
  createdAt: string;
  updatedAt: string;
  openTodos: number;
  notes: number;
}

function view(row: ProjectRow): ProjectView {
  const todos = db.select({ status: projectTodos.status }).from(projectTodos).where(eq(projectTodos.projectId, row.id)).all();
  const notes = db.select({ id: projectNotes.id }).from(projectNotes).where(eq(projectNotes.projectId, row.id)).all();
  return { ...row, openTodos: todos.filter((t) => t.status !== "completed").length, notes: notes.length };
}

export function listProjects(): ProjectView[] {
  return db.select().from(projects).all()
    .sort((a, b) => (b.lastActiveAt ?? b.updatedAt).localeCompare(a.lastActiveAt ?? a.updatedAt))
    .map(view);
}

export function getProject(id: string): ProjectView {
  const row = db.select().from(projects).where(eq(projects.id, id)).get();
  if (!row) throw new ProjectError("Proyek tidak ditemukan.", 404);
  return view(row);
}

export function createProject(input: { root: string; name?: string }, agent = "Console"): ProjectView {
  changed(null);
  const root = canonical(String(input.root || "").trim());
  if (!input.root || !existsSync(root) || !statSync(root).isDirectory()) throw new ProjectError("Folder proyek tidak ditemukan: " + input.root);
  const clash = db.select().from(projects).where(eq(projects.root, root)).get();
  if (clash) throw new ProjectError("Folder ini sudah terdaftar sebagai proyek " + clash.name + ".", 409);
  const at = now();
  const row: ProjectRow = {
    id: randomUUID(), name: String(input.name || "").trim().slice(0, 120) || basename(root) || root, root,
    summary: "", summaryUpdatedBy: null, summaryUpdatedAt: null, lastAgent: agent, lastActiveAt: at, createdAt: at, updatedAt: at,
  };
  db.insert(projects).values(row).run();
  return view(row);
}

/** Project for a path, registering the repo root on first use. */
export function ensureProject(path: string, agent: string): ProjectRow {
  const existing = findProjectForPath(path);
  if (existing) return existing;
  const root = detectRoot(path);
  // A nested checkout must be registered explicitly before writes can reach a linked parent.
  const parent = db.select().from(projects).all().find(row => root !== row.root && within(root, row.root));
  if (parent && linkFor(parent.id)) throw new ProjectError("Daftarkan repo anak sebagai proyek terpisah terlebih dahulu", 409);
  const clash = db.select().from(projects).where(eq(projects.root, root)).get();
  if (clash) return clash;
  createProject({ root }, agent);
  changed(null);
  return db.select().from(projects).where(eq(projects.root, root)).get()!;
}

export function updateProject(id: string, patch: { name?: string; summary?: string }, agent: string): ProjectView {
  changed(id);
  return sqlite.transaction(() => {
    const row = db.select().from(projects).where(eq(projects.id, id)).get();
    if (!row) throw new ProjectError("Proyek tidak ditemukan.", 404);
    const at = now();
    const next: Partial<ProjectRow> = { updatedAt: at };
    if (patch.name !== undefined) {
      const name = String(patch.name).trim().slice(0, 120);
      if (!name) throw new ProjectError("Nama proyek tidak boleh kosong.");
      next.name = name;
    }
    if (patch.summary !== undefined) {
      const summary = redactSecrets(String(patch.summary));
      if (summary.length > SUMMARY_LIMIT) throw new ProjectError(`Ringkasan terlalu panjang (maks ${SUMMARY_LIMIT} karakter).`);
      Object.assign(next, { summary, summaryUpdatedBy: agent, summaryUpdatedAt: at });
    }
    db.update(projects).set(next).where(eq(projects.id, id)).run();
    if (patch.summary !== undefined) capture(id, "summary", "summary", agent);
    return getProject(id);
  })();
}

export function deleteProject(id: string) {
  changed(null);
  return sqlite.transaction(() => {
    check(!linkFor(id), "Putuskan tautan Brain sebelum menghapus proyek");
    getProject(id);
    db.delete(projectNotes).where(eq(projectNotes.projectId, id)).run();
    db.delete(projectTodos).where(eq(projectTodos.projectId, id)).run();
    db.delete(projectActivity).where(eq(projectActivity.projectId, id)).run();
    db.delete(projects).where(eq(projects.id, id)).run();
  })();
}

function touch(projectId: string, agent: string) {
  db.update(projects).set({ lastAgent: agent, lastActiveAt: now() }).where(eq(projects.id, projectId)).run();
  changed(projectId);
}

/*
 * Console and app pages showing projects refresh on this event instead of a
 * timer. Agents can write many times a second (every edit is activity), so
 * one event per project is sent at most every half second, after the burst.
 */
const pendingChanges = new Map<string, ReturnType<typeof setTimeout>>();
function changed(projectId: string | null) {
  const key = projectId ?? "*";
  if (pendingChanges.has(key)) return;
  const timer = setTimeout(() => {
    pendingChanges.delete(key);
    emitDashboardEvent({ type: "project.updated", data: projectId ? { project: projectId } : {} });
  }, 500);
  timer.unref?.();
  pendingChanges.set(key, timer);
}

// ---- repo docs ---------------------------------------------------------------
export function readRepoDocs(root: string): { file: string; content: string; truncated: boolean }[] {
  const docs: { file: string; content: string; truncated: boolean }[] = [];
  for (const file of REPO_DOCS) {
    const path = join(root, file);
    try {
      if (!existsSync(path) || !statSync(path).isFile()) continue;
      const text = readFileSync(path, "utf8");
      docs.push({ file, content: text.slice(0, DOC_LIMIT), truncated: text.length > DOC_LIMIT });
    } catch { /* unreadable: skip */ }
  }
  return docs;
}

const MARK_START = "<!-- toolsmith:summary:start -->";
const MARK_END = "<!-- toolsmith:summary:end -->";

/** Write the summary into AGENTS.md between Toolsmith markers (explicit user action). */
export function saveSummaryToAgentsMd(id: string): { file: string; created: boolean } {
  const project = getProject(id);
  if (!project.summary.trim()) throw new ProjectError("Ringkasan masih kosong.");
  const file = join(project.root, "AGENTS.md");
  const block = `${MARK_START}\n<!-- Ditulis dari Toolsmith; bagian di luar penanda ini tidak diubah. -->\n${project.summary.trim()}\n${MARK_END}`;
  const created = !existsSync(file);
  const current = created ? "" : readFileSync(file, "utf8");
  const start = current.indexOf(MARK_START);
  const end = current.indexOf(MARK_END);
  const next = start >= 0 && end > start
    ? current.slice(0, start) + block + current.slice(end + MARK_END.length)
    : (current.trimEnd() ? current.trimEnd() + "\n\n" : "") + block + "\n";
  writeFileSync(file, next);
  return { file, created };
}

// ---- notes -----------------------------------------------------------------
export interface NoteView {
  id: string;
  kind: "handoff" | "auto";
  agent: string;
  summary: string;
  done: string[];
  next: string[];
  files: string[];
  pinned: boolean;
  createdAt: string;
  updatedAt: string;
}

const parseList = (value: string): string[] => {
  try {
    const parsed = JSON.parse(value);
    return Array.isArray(parsed) ? parsed.map(String) : [];
  } catch {
    return [];
  }
};

function noteView(row: ProjectNoteRow): NoteView {
  return {
    id: row.id, kind: row.kind === "auto" ? "auto" : "handoff", agent: row.agent, summary: row.summary,
    done: parseList(row.done), next: parseList(row.next), files: parseList(row.files),
    pinned: row.pinned, createdAt: row.createdAt, updatedAt: row.updatedAt,
  };
}

const cleanList = (items: unknown, max = 50) =>
  (Array.isArray(items) ? items : []).map((item) => redactSecrets(String(item)).trim().slice(0, 500)).filter(Boolean).slice(0, max);

export function addNote(projectId: string, input: { summary: string; done?: unknown; next?: unknown; files?: unknown }, agent: string, sessionId?: string, kind: "handoff" | "auto" = "handoff"): NoteView {
  return sqlite.transaction(() => {
    getProject(projectId);
    const summary = redactSecrets(String(input.summary || "")).trim();
    if (!summary) throw new ProjectError("Ringkasan catatan tidak boleh kosong.");
    const at = now();
    const row: ProjectNoteRow = {
      id: randomUUID(), projectId, kind, agent, sessionId: sessionId ?? null, summary: summary.slice(0, 8000),
      done: JSON.stringify(cleanList(input.done)), next: JSON.stringify(cleanList(input.next)), files: JSON.stringify(cleanList(input.files, 200)),
      pinned: false, createdAt: at, updatedAt: at,
    };
    db.insert(projectNotes).values(row).run();
    touch(projectId, agent);
    if (kind === "handoff") capture(projectId, "handoff", row.id, agent);
    return noteView(row);
  })();
}

export function listNotes(projectId: string, limit = 50): NoteView[] {
  materializeAutoNotes(projectId);
  const rows = db.select().from(projectNotes).where(eq(projectNotes.projectId, projectId)).orderBy(desc(projectNotes.createdAt)).all();
  const pinned = rows.filter((r) => r.pinned);
  const rest = rows.filter((r) => !r.pinned);
  return [...pinned, ...rest].slice(0, limit).map(noteView);
}

export function updateNote(projectId: string, noteId: string, patch: { summary?: string; pinned?: boolean; next?: unknown; done?: unknown }, actor = "Console"): NoteView {
  changed(projectId);
  return sqlite.transaction(() => {
    const row = db.select().from(projectNotes).where(and(eq(projectNotes.id, noteId), eq(projectNotes.projectId, projectId))).get();
    if (!row) throw new ProjectError("Catatan tidak ditemukan.", 404);
    const next: Partial<ProjectNoteRow> = { updatedAt: now() };
    if (patch.summary !== undefined) {
      const summary = redactSecrets(String(patch.summary)).trim();
      if (!summary) throw new ProjectError("Ringkasan catatan tidak boleh kosong.");
      next.summary = summary.slice(0, 8000);
    }
    if (patch.pinned !== undefined) next.pinned = Boolean(patch.pinned);
    if (patch.next !== undefined) next.next = JSON.stringify(cleanList(patch.next));
    if (patch.done !== undefined) next.done = JSON.stringify(cleanList(patch.done));
    db.update(projectNotes).set(next).where(eq(projectNotes.id, noteId)).run();
    if (row.kind === "handoff") capture(projectId, "handoff", noteId, actor);
    return noteView(db.select().from(projectNotes).where(eq(projectNotes.id, noteId)).get()!);
  })();
}

export function deleteNote(projectId: string, noteId: string, actor = "Console") {
  changed(projectId);
  return sqlite.transaction(() => {
    const row = db.select().from(projectNotes).where(and(eq(projectNotes.id, noteId), eq(projectNotes.projectId, projectId))).get();
    if (!row) throw new ProjectError("Catatan tidak ditemukan.", 404);
    db.delete(projectNotes).where(eq(projectNotes.id, noteId)).run();
    if (row.kind === "handoff") capture(projectId, "handoff", noteId, actor);
  })();
}

// ---- todos -----------------------------------------------------------------
export type TodoStatus = "pending" | "in_progress" | "completed";
const STATUSES: TodoStatus[] = ["pending", "in_progress", "completed"];

export function listTodos(projectId: string): ProjectTodoRow[] {
  return db.select().from(projectTodos).where(eq(projectTodos.projectId, projectId)).orderBy(asc(projectTodos.position), asc(projectTodos.createdAt)).all();
}

export function addTodo(projectId: string, title: string, agent: string, status: TodoStatus = "pending"): ProjectTodoRow {
  return sqlite.transaction(() => {
    getProject(projectId);
    const clean = redactSecrets(String(title || "")).trim().slice(0, 500);
    if (!clean) throw new ProjectError("Judul todo tidak boleh kosong.");
    if (!STATUSES.includes(status)) throw new ProjectError("Status todo tidak valid.");
    const at = now();
    const position = listTodos(projectId).reduce((max, t) => Math.max(max, t.position), 0) + 1;
    const row: ProjectTodoRow = { id: randomUUID(), projectId, title: clean, status, position, updatedBy: agent, createdAt: at, updatedAt: at };
    db.insert(projectTodos).values(row).run();
    touch(projectId, agent);
    capture(projectId, "todo", row.id, agent);
    return row;
  })();
}

export function updateTodo(projectId: string, todoId: string, patch: { title?: string; status?: TodoStatus; position?: number }, agent: string): ProjectTodoRow {
  return sqlite.transaction(() => {
    const row = db.select().from(projectTodos).where(and(eq(projectTodos.id, todoId), eq(projectTodos.projectId, projectId))).get();
    if (!row) throw new ProjectError("Todo tidak ditemukan.", 404);
    const next: Partial<ProjectTodoRow> = { updatedAt: now(), updatedBy: agent };
    if (patch.title !== undefined) {
      const title = redactSecrets(String(patch.title)).trim().slice(0, 500);
      if (!title) throw new ProjectError("Judul todo tidak boleh kosong.");
      next.title = title;
    }
    if (patch.status !== undefined) {
      if (!STATUSES.includes(patch.status)) throw new ProjectError("Status todo tidak valid.");
      next.status = patch.status;
    }
    if (patch.position !== undefined && Number.isFinite(patch.position)) next.position = Math.trunc(patch.position);
    db.update(projectTodos).set(next).where(eq(projectTodos.id, todoId)).run();
    touch(projectId, agent);
    capture(projectId, "todo", todoId, agent);
    return db.select().from(projectTodos).where(eq(projectTodos.id, todoId)).get()!;
  })();
}

export function deleteTodo(projectId: string, todoId: string, actor = "Console") {
  changed(projectId);
  return sqlite.transaction(() => {
    const row = db.select().from(projectTodos).where(and(eq(projectTodos.id, todoId), eq(projectTodos.projectId, projectId))).get();
    if (!row) throw new ProjectError("Todo tidak ditemukan.", 404);
    db.delete(projectTodos).where(eq(projectTodos.id, todoId)).run();
    capture(projectId, "todo", todoId, actor);
  })();
}

// ---- activity ----------------------------------------------------------------
const PATH_KEYS = ["path", "file", "file_path", "filePath", "cwd", "directory", "dir", "root", "target", "destination", "source"];
const CHANGE_TOOLS = new Set(["write", "edit", "ast_edit", "multi_edit", "apply_patch", "move", "copy", "delete", "mkdir", "rename"]);
const COMMAND_TOOLS = new Set(["bash", "sudo_exec", "eval", "process_start"]);

function pathsIn(args: unknown): string[] {
  if (!args || typeof args !== "object") return [];
  const found: string[] = [];
  for (const key of PATH_KEYS) {
    const value = (args as Record<string, unknown>)[key];
    if (typeof value === "string" && value.trim()) found.push(value);
  }
  const many = (args as Record<string, unknown>).paths;
  if (Array.isArray(many)) for (const value of many) if (typeof value === "string") found.push(value);
  return found;
}

function commandOf(args: unknown): string {
  if (!args || typeof args !== "object") return "";
  const a = args as Record<string, unknown>;
  const cmd = typeof a.command === "string" ? a.command : "";
  const list = Array.isArray(a.args) ? a.args.map(String).join(" ") : "";
  return redactSecrets([cmd, list].filter(Boolean).join(" ")).replace(/\s+/g, " ").slice(0, 160);
}

/**
 * Called after a successful tool call. Records changes and commands inside
 * a registered project; reads are not recorded (too noisy).
 */
export function recordToolActivity(input: { tool: string; args: unknown; agent: string; sessionId?: string; readOnly: boolean; defaultCwd: string }) {
  if (input.readOnly || input.tool.startsWith("project_")) return;
  const isChange = CHANGE_TOOLS.has(input.tool);
  const isCommand = COMMAND_TOOLS.has(input.tool);
  if (!isChange && !isCommand) return;
  const cwd = (input.args && typeof input.args === "object" && typeof (input.args as Record<string, unknown>).cwd === "string")
    ? String((input.args as Record<string, unknown>).cwd) : input.defaultCwd;
  if (input.tool === "bash" && !(input.args as { cwd?: string } | undefined)?.cwd) return;
  const candidates = pathsIn(input.args).map((p) => resolve(cwd, p));
  if (!candidates.length) candidates.push(resolve(cwd));
  for (const candidate of candidates) {
    const path = canonical(candidate);
    const project = findProjectForPath(path);
    if (!project) continue;
    const at = now();
    const relative = path === project.root ? "." : path.slice(project.root.length + 1);
    const row: ProjectActivityRow = {
      id: randomUUID(), projectId: project.id, sessionId: input.sessionId ?? null, agent: input.agent,
      action: input.tool, detail: isCommand ? commandOf(input.args) : relative, path: isChange ? relative : null, createdAt: at,
    };
    db.insert(projectActivity).values(row).run();
    touch(project.id, input.agent);
    return;
  }
}

export function recordContextAction(projectId: string, agent: string, action: string, detail = "", sessionId?: string) {
  db.insert(projectActivity).values({
    id: randomUUID(), projectId, sessionId: sessionId ?? null, agent, action, detail: redactSecrets(detail).slice(0, 300), path: null, createdAt: now(),
  }).run();
  touch(projectId, agent);
}

export function listActivity(projectId: string, limit = 100): ProjectActivityRow[] {
  return db.select().from(projectActivity).where(eq(projectActivity.projectId, projectId)).orderBy(desc(projectActivity.createdAt)).limit(limit).all();
}

/**
 * Sessions that changed something and went quiet without a handoff get an
 * automatic note, so the next agent still sees what happened.
 */
export function materializeAutoNotes(projectId: string, idleMs = AUTO_NOTE_IDLE_MS) {
  // Runs on every read of a project: announce a change only when a note was
  // actually added, or readers that refresh on project.updated loop forever.
  const rows = db.select().from(projectActivity)
    .where(and(eq(projectActivity.projectId, projectId), isNotNull(projectActivity.sessionId))).all()
    .filter((r) => CHANGE_TOOLS.has(r.action) || COMMAND_TOOLS.has(r.action));
  const bySession = new Map<string, ProjectActivityRow[]>();
  for (const row of rows) {
    const list = bySession.get(row.sessionId!) ?? [];
    list.push(row);
    bySession.set(row.sessionId!, list);
  }
  if (!bySession.size) return;
  const noted = new Set(db.select({ sessionId: projectNotes.sessionId }).from(projectNotes)
    .where(and(eq(projectNotes.projectId, projectId), inArray(projectNotes.sessionId, [...bySession.keys()]))).all()
    .map((r) => r.sessionId));
  const cutoff = Date.now() - idleMs;
  let added = false;
  for (const [sessionId, list] of bySession) {
    if (noted.has(sessionId)) continue;
    const last = list.reduce((max, r) => (r.createdAt > max ? r.createdAt : max), "");
    if (Date.parse(last) > cutoff) continue;
    const files = [...new Set(list.filter((r) => r.path).map((r) => r.path!))];
    const commands = [...new Set(list.filter((r) => COMMAND_TOOLS.has(r.action)).map((r) => r.detail).filter(Boolean))].slice(0, 20);
    const agent = list[list.length - 1]!.agent;
    const parts = [files.length ? `${files.length} file diubah` : "", commands.length ? `${commands.length} perintah dijalankan` : ""].filter(Boolean);
    const at = new Date(Date.parse(last)).toISOString();
    db.insert(projectNotes).values({
      id: randomUUID(), projectId, kind: "auto", agent, sessionId,
      summary: `Catatan otomatis: ${agent} tidak menulis catatan serah terima. Sesi ini: ${parts.join(", ") || "ada aktivitas"}.`,
      done: JSON.stringify(commands.map((c) => "$ " + c)), next: "[]", files: JSON.stringify(files.slice(0, 200)),
      pinned: false, createdAt: at, updatedAt: at,
    }).run();
    added = true;
  }
  if (added) changed(projectId);
}
