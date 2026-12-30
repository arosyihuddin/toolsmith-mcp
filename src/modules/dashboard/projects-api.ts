import { existsSync, mkdirSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { join, resolve } from "node:path";
import { brainApi } from "../brain/api";
import {
  addNote, addTodo, createProject, deleteNote, deleteProject, deleteTodo, getProject, listActivity,
  listNotes, listProjects, listTodos, ProjectError, readRepoDocs, saveSummaryToAgentsMd, updateNote,
  updateProject, updateTodo, type TodoStatus,
} from "../projects/store";

const noStore = { "cache-control": "no-store" };
const ID = "[0-9a-f-]{36}";

/** Who made a change from a UI: "Console" by default, "Toolsmith UI" from the admin UI. */
function actor(request: Request) {
  return request.headers.get("x-toolsmith-actor") === "Toolsmith UI" ? "Toolsmith UI" : "Console";
}

async function body(request: Request): Promise<Record<string, unknown>> {
  try {
    const value = await request.json();
    return value && typeof value === "object" ? value as Record<string, unknown> : {};
  } catch {
    throw new ProjectError("Body JSON tidak valid.");
  }
}

function detail(id: string) {
  const project = getProject(id);
  return {
    project,
    repoDocs: readRepoDocs(project.root),
    notes: listNotes(id, 100),
    todos: listTodos(id),
    activity: listActivity(id, 100),
  };
}

/**
 * GET/POST          /api/projects
 * GET/PATCH/DELETE  /api/projects/:id
 * POST              /api/projects/:id/agents-md     (explicit: write summary into AGENTS.md)
 * POST              /api/projects/:id/notes
 * PATCH/DELETE      /api/projects/:id/notes/:noteId
 * POST              /api/projects/:id/todos
 * PATCH/DELETE      /api/projects/:id/todos/:todoId
 * GET               /api/projects/:id/activity
 */
/** Absolute project folder. "~" and relative paths start at home; `newName` creates that folder inside. */
function projectFolder(input: string, newName?: string): string {
  if (!input.trim()) return "";
  const base = resolve(homedir(), input.trim().replace(/^~(?=$|\/)/, homedir()));
  if (newName === undefined) return base;
  if (!newName || newName === "." || newName === ".." || /[\\/\0]/.test(newName)) throw new ProjectError("Nama folder tidak valid");
  if (!existsSync(base) || !statSync(base).isDirectory()) throw new ProjectError("Folder lokasi tidak ditemukan: " + input);
  const target = join(base, newName);
  if (existsSync(target)) throw new ProjectError("Folder sudah ada: " + target, 409);
  mkdirSync(target);
  return target;
}

export async function handleProjectsApi(request: Request, url: URL): Promise<Response | null> {
  if (!url.pathname.startsWith("/api/projects")) return null;
  const method = request.method;
  const path = url.pathname;
  const json = (data: unknown, status = 200) => Response.json(data, { status, headers: noStore });
  try {
    const brain = new RegExp(`^/api/projects/(${ID})/brain/([a-z-]+)$`).exec(path);
    if (brain) return brainApi(request, url, brain[1], brain[2]);
    if (path === "/api/projects") {
      if (method === "GET") return json({ projects: listProjects() });
      if (method === "POST") {
        const input = await body(request);
        const name = input.name ? String(input.name).trim() : undefined;
        const root = projectFolder(String(input.root ?? ""), input.create ? name ?? "" : undefined);
        return json({ project: createProject({ root, name }, actor(request)) }, 201);
      }
      return json({ error: "Method not allowed" }, 405);
    }
    let m = new RegExp(`^/api/projects/(${ID})$`).exec(path);
    if (m) {
      const id = m[1]!;
      if (method === "GET") return json(detail(id));
      if (method === "PATCH") {
        const input = await body(request);
        const patch: { name?: string; summary?: string } = {};
        if (input.name !== undefined) patch.name = String(input.name);
        if (input.summary !== undefined) patch.summary = String(input.summary);
        return json({ project: updateProject(id, patch, actor(request)) });
      }
      if (method === "DELETE") {
        deleteProject(id);
        return new Response(null, { status: 204 });
      }
      return json({ error: "Method not allowed" }, 405);
    }
    m = new RegExp(`^/api/projects/(${ID})/agents-md$`).exec(path);
    if (m) {
      if (method !== "POST") return json({ error: "Method not allowed" }, 405);
      return json(saveSummaryToAgentsMd(m[1]!));
    }
    m = new RegExp(`^/api/projects/(${ID})/activity$`).exec(path);
    if (m) {
      if (method !== "GET") return json({ error: "Method not allowed" }, 405);
      const limit = Math.min(500, Math.max(1, Number(url.searchParams.get("limit") || 100)));
      getProject(m[1]!);
      return json({ activity: listActivity(m[1]!, limit) });
    }
    m = new RegExp(`^/api/projects/(${ID})/notes$`).exec(path);
    if (m) {
      if (method !== "POST") return json({ error: "Method not allowed" }, 405);
      const input = await body(request);
      return json({ note: addNote(m[1]!, { summary: String(input.summary ?? ""), done: input.done, next: input.next, files: input.files }, actor(request)) }, 201);
    }
    m = new RegExp(`^/api/projects/(${ID})/notes/(${ID})$`).exec(path);
    if (m) {
      if (method === "PATCH") {
        const input = await body(request);
        return json({ note: updateNote(m[1]!, m[2]!, {
          ...(input.summary !== undefined ? { summary: String(input.summary) } : {}),
          ...(input.pinned !== undefined ? { pinned: Boolean(input.pinned) } : {}),
          ...(input.next !== undefined ? { next: input.next } : {}),
          ...(input.done !== undefined ? { done: input.done } : {}),
        }, actor(request)) });
      }
      if (method === "DELETE") {
        deleteNote(m[1]!, m[2]!, actor(request));
        return new Response(null, { status: 204 });
      }
      return json({ error: "Method not allowed" }, 405);
    }
    m = new RegExp(`^/api/projects/(${ID})/todos$`).exec(path);
    if (m) {
      if (method !== "POST") return json({ error: "Method not allowed" }, 405);
      const input = await body(request);
      return json({ todo: addTodo(m[1]!, String(input.title ?? ""), actor(request), (input.status as TodoStatus) ?? "pending") }, 201);
    }
    m = new RegExp(`^/api/projects/(${ID})/todos/(${ID})$`).exec(path);
    if (m) {
      if (method === "PATCH") {
        const input = await body(request);
        return json({ todo: updateTodo(m[1]!, m[2]!, {
          ...(input.title !== undefined ? { title: String(input.title) } : {}),
          ...(input.status !== undefined ? { status: input.status as TodoStatus } : {}),
          ...(input.position !== undefined ? { position: Number(input.position) } : {}),
        }, actor(request)) });
      }
      if (method === "DELETE") {
        deleteTodo(m[1]!, m[2]!, actor(request));
        return new Response(null, { status: 204 });
      }
      return json({ error: "Method not allowed" }, 405);
    }
    return json({ error: "Not found" }, 404);
  } catch (error) {
    if (error instanceof ProjectError) return json({ error: error.message }, error.status);
    throw error;
  }
}
