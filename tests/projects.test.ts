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
    await call(claude, "project_handoff", {
      summary: "Login setengah jadi. token=abcdef1234567890",
      done: ["Buat src/login.ts"], next: ["Validasi password"], files: ["src/login.ts"],
    });
    await claude.close();

    const codex = await client("codex-mcp-client");
    const ctx = await call(codex, "project_context", {});
    expect(ctx.project.root).toBe(repo);
    expect(ctx.summary.text).toBe("Proyek demo. Stack: Bun.");
    expect(ctx.summary.updatedBy).toBe("claude-code");
    expect(ctx.handoffs[0].agent).toBe("claude-code");
    expect(ctx.handoffs[0].next).toEqual(["Validasi password"]);
    expect(ctx.handoffs[0].summary).toContain("token=••••");
    expect(ctx.handoffs[0].summary).not.toContain("abcdef1234567890");
    expect(ctx.openTodos.map((t: { title: string }) => t.title)).toEqual(["Tambah test login"]);
    expect(ctx.recentActivity.some((a: { agent: string; action: string; detail: string }) =>
      a.agent === "claude-code" && a.action === "write" && a.detail === "src/login.ts")).toBe(true);

    const done = await call(codex, "project_todo", { action: "update", id: ctx.openTodos[0].id, status: "completed" });
    expect(done.items[0].updatedBy).toBe("codex-mcp-client");
    await codex.close();
  }, 30_000);

  test("project tools are allowed by default", async () => {
    const tools = await (await api("/api/tools")).json() as { tools: { name: string; permission: string }[] };
    for (const name of ["project_context", "project_summary", "project_handoff", "project_todo", "project_memory"]) {
      expect(tools.tools.find((t) => t.name === name)?.permission).toBe("always_allow");
    }
  });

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
