import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";
import {
  addNote, createProject, detectRoot, listNotes, materializeAutoNotes, recordToolActivity, redactSecrets,
} from "../src/modules/projects/store";

const root = join(import.meta.dir, "..");
const port = 3107;
const base = `http://127.0.0.1:${port}`;
const token = "test-projects-token";
const repo = mkdtempSync(join(tmpdir(), "ts-project-repo-"));
const dataDir = mkdtempSync(join(tmpdir(), "ts-project-data-"));
let serverProcess: ReturnType<typeof Bun.spawn>;

mkdirSync(join(repo, ".git"));
mkdirSync(join(repo, "src"));
writeFileSync(join(repo, "AGENTS.md"), "# Demo\n\nPakai bun test.\n");

async function client(name: string) {
  const c = new Client({ name, version: "1.0.0" });
  const transport = new StreamableHTTPClientTransport(new URL(base + "/mcp"), { requestInit: { headers: { authorization: "Bearer " + token } } });
  await c.connect(transport);
  return c;
}

async function call(c: Client, name: string, args: Record<string, unknown>) {
  const response = await c.callTool({ name, arguments: args });
  const text = (response.content as { type: string; text: string }[])[0]!.text;
  if (response.isError) throw new Error(text);
  return JSON.parse(text);
}

const api = (path: string, init: RequestInit = {}) =>
  fetch(base + path, { ...init, headers: { authorization: "Bearer " + token, "content-type": "application/json", ...(init.headers ?? {}) } });

beforeAll(async () => {
  serverProcess = Bun.spawn(["bun", "run", "src/index.ts"], {
    cwd: root,
    env: {
      ...process.env, NODE_ENV: "test", MCP_TRANSPORT: "http", TOOLSMITH_DEFAULT_CWD: repo, TOOLSMITH_DATA_DIR: dataDir,
      MCP_HTTP_HOST: "127.0.0.1", MCP_HTTP_PORT: String(port), MCP_HTTP_PATH: "/mcp", TOOLSMITH_API_TOKEN: token,
    },
    stdout: Bun.file(join(dataDir, "server.log")), stderr: Bun.file(join(dataDir, "server.err")),
  });
  for (let i = 0; i < 200; i++) {
    try { await fetch(base + "/api/projects", { headers: { authorization: "Bearer " + token } }); return; } catch { await Bun.sleep(100); }
  }
  throw new Error("server did not start: " + readFileSync(join(dataDir, "server.err"), "utf8").slice(-2000));
}, 30_000);

// The test agent writes a file; let `write` run without an approval prompt.
async function allowWrite() {
  const res = await api("/api/tools/write", { method: "PATCH", body: JSON.stringify({ permission: "always_allow" }) });
  if (!res.ok) throw new Error("allow write: " + res.status + " " + (await res.text()));
}

afterAll(async () => {
  serverProcess.kill("SIGTERM");
  await serverProcess.exited;
});

describe("shared project context across agents", () => {
  test("one agent leaves context, a different MCP client picks it up", async () => {
    await allowWrite();
    const claude = await client("claude-code");
    const first = await call(claude, "project_context", { path: join(repo, "src") });
    expect(first.project.root).toBe(repo);
    expect(first.summary.text).toBe("");
    expect(first.repoDocs[0].file).toBe("AGENTS.md");
    expect(first.repoDocs[0].content).toContain("Pakai bun test.");

    await call(claude, "project_summary", { action: "replace", text: "Proyek demo. Stack: Bun." });
    const todo = await call(claude, "project_todo", { action: "add", title: "Tambah test login" });
    expect(todo.items).toHaveLength(1);
    await call(claude, "write", { path: join(repo, "src", "login.ts"), content: "export {};\n" });
    const handoff = await call(claude, "project_handoff", {
      summary: "Login setengah jadi. token=abcdef1234567890",
      done: ["Buat src/login.ts"], next: ["Validasi password", "tambah  TEST login"], files: ["src/login.ts"],
    });
    // Next steps become todos, except one that matches an open todo.
    expect(handoff.todosAdded.map((t: { title: string }) => t.title)).toEqual(["Validasi password"]);
    await claude.close();

    const codex = await client("codex-mcp-client");
    const ctx = await call(codex, "project_context", {});
    expect(ctx.project.root).toBe(repo);
    expect(ctx.summary.text).toBe("Proyek demo. Stack: Bun.");
    expect(ctx.summary.updatedBy).toBe("claude-code");
    expect(ctx.handoffs[0].agent).toBe("claude-code");
    expect(ctx.handoffs[0].next).toEqual(["Validasi password", "tambah  TEST login"]);
    expect(ctx.earlierHandoffs).toEqual([]);
    expect(ctx.handoffs[0].summary).toContain("token=••••");
    expect(ctx.handoffs[0].summary).not.toContain("abcdef1234567890");
    expect(ctx.openTodos.map((t: { title: string }) => t.title)).toEqual(["Tambah test login", "Validasi password"]);
    expect(ctx.recentActivity.some((a: { agent: string; action: string; detail: string }) =>
      a.agent === "claude-code" && a.action === "write" && a.detail === "src/login.ts")).toBe(true);

    const done = await call(codex, "project_todo", { action: "update", id: ctx.openTodos[0].id, status: "completed" });
    expect(done.items[0].updatedBy).toBe("codex-mcp-client");
    await codex.close();
  }, 30_000);

  test("full-text search: memory, handoffs, todos and summary, ranked with snippets", async () => {
    const agent = await client("claude-code");
    await call(agent, "project_memory", { kind: "decision", text: "Sinkronisasi Brain event-driven\n\nPolling dihapus karena boros baterai di mobile." });
    await call(agent, "project_memory", { kind: "knowledge", text: "Port runtime 48765, dijalankan systemd user service." });
    const note = await call(agent, "project_todo", { action: "add", title: "Ganti polling halaman Ports dengan SSE" });
    expect(note.items.length).toBeGreaterThan(0);

    // Prefix match, every word required, punctuation in the query is harmless.
    const hits = (await call(agent, "project_search", { query: "poll: \"brain" })).items as { kind: string; title: string; snippet: string }[];
    expect(hits.map((hit) => hit.kind)).toEqual(["decision"]);
    expect(hits[0]!.title).toBe("Sinkronisasi Brain event-driven");
    expect(hits[0]!.snippet).toContain("«Polling»");

    const kinds = (await call(agent, "project_search", { query: "polling" })).items.map((hit: { kind: string }) => hit.kind).sort();
    expect(kinds).toEqual(["decision", "todo"]);
    expect((await call(agent, "project_search", { query: "login", kinds: ["handoff"] })).items).toHaveLength(1);
    expect((await call(agent, "project_search", { query: "stack bun", kinds: ["summary"] })).items).toHaveLength(1);

    // project_memory search is ranked too and keeps the revision for edits.
    const memory = (await call(agent, "project_memory", { query: "systemd port" })).items;
    expect(memory).toHaveLength(1);
    expect(memory[0].revision).toBeTruthy();
    const edited = await call(agent, "project_memory", { kind: "knowledge", id: memory[0].id, revision: memory[0].revision, title: "Port runtime", text: "Port runtime 48765 via launchd." });
    expect(edited.id).toBe(memory[0].id);
    expect((await call(agent, "project_search", { query: "systemd" })).items).toHaveLength(0);
    expect((await call(agent, "project_search", { query: "launchd" })).items).toHaveLength(1);
    await agent.close();
  }, 30_000);

  test("memory entries: title, status, similar-entry warning and the index in project_context", async () => {
    const agent = await client("claude-code");
    const first = await call(agent, "project_memory", { kind: "decision", title: "Database pakai SQLite", text: "Satu file SQLite di data dir, tanpa server terpisah." });
    expect(first.title).toBe("Database pakai SQLite");
    expect(first.status).toBe("active");
    expect(first.similar).toBeUndefined();

    // A near-duplicate is saved, but points at the existing entry.
    const second = await call(agent, "project_memory", { kind: "decision", text: "SQLite dipakai sebagai database utama runtime." });
    expect(second.title).toBe("SQLite dipakai sebagai database utama runtime.");
    expect(second.similar.map((hit: { id: string }) => hit.id)).toContain(first.id);

    // Mark the first one superseded by the second; text and title stay.
    const [entry] = (await call(agent, "project_memory", { query: "file sqlite data dir" })).items;
    expect(entry.id).toBe(first.id);
    const superseded = await call(agent, "project_memory", { kind: "decision", id: first.id, revision: entry.revision, supersededBy: second.id });
    expect(superseded.status).toBe("superseded");
    expect(superseded.title).toBe("Database pakai SQLite");

    const after = (await call(agent, "project_memory", { query: "sqlite" })).items as { id: string; status: string; content: string }[];
    expect(after.map((item) => item.status)).toEqual(["active", "superseded"]);
    // The header travels in the text, so Brain peers on older versions accept the event.
    expect(after[1]!.content).toBe(`# Database pakai SQLite\nStatus: superseded by ${second.id}\n\nSatu file SQLite di data dir, tanpa server terpisah.`);

    // Text written with its own header is not doubled.
    const own = await call(agent, "project_memory", { kind: "knowledge", text: "# Cara build\nStatus: stale\n\nbun run build" });
    expect(own.title).toBe("Cara build");
    expect(own.status).toBe("stale");

    const ctx = await call(agent, "project_context", {});
    const titles = ctx.brain.memoryIndex.entries.map((e: { title: string }) => e.title);
    expect(titles).toContain("SQLite dipakai sebagai database utama runtime.");
    expect(titles).not.toContain("Database pakai SQLite");
    expect(titles).not.toContain("Cara build");
    expect(ctx.brain.memoryIndex.inactive).toBe(2);
    expect(ctx.brain.decisions[0].title).toBe("SQLite dipakai sebagai database utama runtime.");
    await expect(call(agent, "project_memory", { kind: "decision", id: second.id, revision: second.revision, supersededBy: second.id })).rejects.toThrow("dirinya sendiri");
    await agent.close();
  }, 30_000);

  test("project_context: latest handoff in full, earlier ones as one line", async () => {
    const agent = await client("claude-code");
    await call(agent, "project_handoff", { summary: "Pekerjaan lama selesai.\nDetail panjang yang tidak perlu dibaca ulang.", done: ["a"], addTodos: false });
    await call(agent, "project_handoff", { summary: "Pekerjaan terbaru.", next: ["Langkah lanjutan"], addTodos: false });
    const ctx = await call(agent, "project_context", {});
    expect(ctx.handoffs.map((n: { summary: string }) => n.summary)).toEqual(["Pekerjaan terbaru."]);
    expect(ctx.handoffs[0].next).toEqual(["Langkah lanjutan"]);
    expect(ctx.earlierHandoffs[0].summary).toBe("Pekerjaan lama selesai.");
    expect(ctx.earlierHandoffs[0].done).toBeUndefined();
    expect(ctx.openTodos.some((t: { title: string }) => t.title === "Langkah lanjutan")).toBe(false);
    await agent.close();
  }, 30_000);

  test("project_list returns registered projects and absolute paths without registering the default workspace", async () => {
    const agent = await client("project-list-test");
    const listed = await call(agent, "project_list", {});
    expect(listed.projects).toEqual([
      expect.objectContaining({ name: repo.split("/").pop(), path: repo }),
    ]);
    expect(listed.projects[0].id).toBeTruthy();
    await agent.close();
  });

  test("project tools are allowed by default", async () => {
    const tools = await (await api("/api/tools")).json() as { tools: { name: string; permission: string }[] };
    for (const name of ["project_list", "project_context", "project_summary", "project_handoff", "project_todo", "project_memory", "project_search"]) {
      expect(tools.tools.find((t) => t.name === name)?.permission).toBe("always_allow");
    }
  });

  test("reading a project announces no change (the console refreshes on project.updated)", async () => {
    const list = await (await api("/api/projects")).json() as { projects: { id: string; root: string }[] };
    const project = list.projects.find((p) => p.root === repo)!;
    // The runtime runs in its own process: listen on its event stream.
    const events = await fetch(base + "/api/events", { headers: { authorization: "Bearer " + token } });
    const reader = events.body!.getReader();
    let text = "";
    const collect = (async () => { for (;;) { const { value, done } = await reader.read(); if (done) return; text += new TextDecoder().decode(value); } })();
    // Changes from earlier tests are announced up to 500 ms late: let them pass first.
    await new Promise((resolve) => setTimeout(resolve, 800));
    const start = text.length;
    for (let i = 0; i < 3; i++) {
      expect((await api(`/api/projects/${project.id}`)).status).toBe(200);
      expect((await api("/api/projects")).status).toBe(200);
    }
    await new Promise((resolve) => setTimeout(resolve, 900));
    await reader.cancel();
    await collect.catch(() => {});
    expect(text).toContain("stream.ready");
    expect(text.slice(start)).not.toContain("project.updated");
  }, 30_000);

  test("dashboard API: list, edit, notes, todos and the explicit AGENTS.md save", async () => {
    const list = await (await api("/api/projects")).json() as { projects: { id: string; root: string; openTodos: number }[] };
    const project = list.projects.find((p) => p.root === repo)!;
    expect(project).toBeTruthy();
    expect((await fetch(base + "/api/projects")).status).toBe(401);

    const patched = await (await api(`/api/projects/${project.id}`, { method: "PATCH", body: JSON.stringify({ summary: "Ringkasan dari Console." }) })).json() as { project: { summaryUpdatedBy: string } };
    expect(patched.project.summaryUpdatedBy).toBe("Console");
    const fromUi = await (await api(`/api/projects/${project.id}/notes`, { method: "POST", headers: { "x-toolsmith-actor": "Toolsmith UI" }, body: JSON.stringify({ summary: "Catatan manual" }) })).json() as { note: { id: string; agent: string } };
    expect(fromUi.note.agent).toBe("Toolsmith UI");
    const pinned = await (await api(`/api/projects/${project.id}/notes/${fromUi.note.id}`, { method: "PATCH", body: JSON.stringify({ pinned: true }) })).json() as { note: { pinned: boolean } };
    expect(pinned.note.pinned).toBe(true);

    // AGENTS.md is only written on request, inside markers, keeping the rest.
    expect(readFileSync(join(repo, "AGENTS.md"), "utf8")).not.toContain("toolsmith:summary");
    expect((await api(`/api/projects/${project.id}/agents-md`, { method: "POST" })).status).toBe(200);
    await api(`/api/projects/${project.id}`, { method: "PATCH", body: JSON.stringify({ summary: "Versi kedua." }) });
    await api(`/api/projects/${project.id}/agents-md`, { method: "POST" });
    const md = readFileSync(join(repo, "AGENTS.md"), "utf8");
    expect(md).toContain("Pakai bun test.");
    expect(md).toContain("Versi kedua.");
    expect(md).not.toContain("Ringkasan dari Console.");
    expect(md.match(/toolsmith:summary:start/g)).toHaveLength(1);

    const detail = await (await api(`/api/projects/${project.id}`)).json() as { notes: { pinned: boolean }[]; activity: unknown[] };
    expect(detail.notes[0]!.pinned).toBe(true);
    expect(detail.activity.length).toBeGreaterThan(0);
    expect((await api(`/api/projects/00000000-0000-0000-0000-000000000000`)).status).toBe(404);
  });
});

describe("project store", () => {
  test("detects the repo root from a nested path", () => {
    expect(detectRoot(join(repo, "src", "login.ts"))).toBe(repo);
  });

  test("redacts secrets", () => {
    expect(redactSecrets("Authorization: Bearer abc.def.ghi123")).toBe("Authorization: Bearer ••••");
    expect(redactSecrets("export API_KEY=sk-1234567890abcdef")).not.toContain("1234567890abcdef");
    expect(redactSecrets("password: hunter22")).toBe("password: ••••");
    expect(redactSecrets("ghp_ABCDEFGHIJKLMNOP")).toBe("ghp_••••");
  });

  test("a quiet session without a handoff gets one automatic note", () => {
    const dir = mkdtempSync(join(tmpdir(), "ts-project-auto-"));
    mkdirSync(join(dir, ".git"));
    const project = createProject({ root: dir });
    const record = (sessionId: string, tool: string, args: Record<string, unknown>) =>
      recordToolActivity({ tool, args, agent: "cursor-vscode", sessionId, readOnly: false, defaultCwd: dir });
    record("s1", "write", { path: join(dir, "a.ts") });
    record("s1", "bash", { command: "bun test", cwd: dir });
    record("s1", "read", { path: join(dir, "a.ts") }); // not a change: ignored
    record("s2", "edit", { path: join(dir, "b.ts") });
    addNote(project.id, { summary: "Selesai b.ts" }, "cursor-vscode", "s2");

    materializeAutoNotes(project.id, 0);
    materializeAutoNotes(project.id, 0);
    const notes = listNotes(project.id);
    const auto = notes.filter((n) => n.kind === "auto");
    expect(auto).toHaveLength(1);
    expect(auto[0]!.agent).toBe("cursor-vscode");
    expect(auto[0]!.files).toEqual(["a.ts"]);
    expect(auto[0]!.done).toEqual(["$ bun test"]);
    expect(notes.filter((n) => n.kind === "handoff")).toHaveLength(1);
  });
});
