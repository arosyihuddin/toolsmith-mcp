import { expect, test } from "bun:test";
import { mkdtempSync, mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";

const token = crypto.randomUUID();
const headers = { authorization: "Bearer " + token, "content-type": "application/json" };
function runtime() {
  const dir = mkdtempSync(join(tmpdir(), "brain-runtime-"));
  const root = join(dir, "repo");
  mkdirSync(join(root, ".git"), { recursive: true });
  const socket = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response() });
  const base = socket.url.origin;
  socket.stop(true);
  let proc: ReturnType<typeof Bun.spawn> | undefined;
  let project = "";
  async function api(path: string, body?: unknown, expected = 200) {
    const result = await fetch(base + path, {
      headers,
      method: body === undefined ? "GET" : "POST",
      body: JSON.stringify(body),
    });
    const data = (await result.json()) as any;
    expect(result.status, path + " " + JSON.stringify(data).slice(0, 200)).toBe(expected);
    return data;
  }
  const brain = (path: string, body?: unknown, expected = 200) =>
    api("/api/projects/" + project + "/brain/" + path, body, expected);
  const detail = () => api("/api/projects/" + project);
  return {
    root,
    base,
    dir,
    api,
    brain,
    detail,
    async client(name: string) {
      const client = new Client({ name, version: "1" });
      await client.connect(new StreamableHTTPClientTransport(new URL(base + "/mcp"), { requestInit: { headers } }));
      return client;
    },
    async start() {
      proc = Bun.spawn(["bun", "src/index.ts"], {
        env: {
          ...process.env,
          NODE_ENV: "test",
          MCP_TRANSPORT: "http",
          MCP_HTTP_PORT: new URL(base).port,
          MCP_HTTP_HOST: "127.0.0.1",
          TOOLSMITH_API_TOKEN: token,
          TOOLSMITH_DEFAULT_CWD: root,
          TOOLSMITH_DATA_DIR: dir,
        },
        stdout: "ignore",
        stderr: Bun.file(join(dir, "errors")),
      });
      for (let i = 0; i < 100; i++) {
        try {
          await fetch(base + "/api/projects", { headers });
          break;
        } catch {
          await Bun.sleep(50);
        }
        if (proc.exitCode !== null) throw Error(readFileSync(join(dir, "errors"), "utf8"));
      }
      if (!project) project = (await api("/api/projects", { root }, 201)).project.id;
    },
    async stop() {
      proc?.kill();
      await proc?.exited;
    },
  };
}

async function tool(client: Client, name: string, args: Record<string, unknown> = {}) {
  const response = await client.callTool({ name, arguments: args });
  const text = (response.content as { text: string }[])[0].text;
  if (response.isError) throw Error(text);
  return JSON.parse(text);
}

test("two independent runtimes: selective pairing, offline edits, lost ACK, conflicts, revocation", async () => {
  const hub = runtime(),
    laptop = runtime();
  let offline = false,
    loseAck = false;
  let replicaToken = "";
  const proxy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(req) {
      if (offline) return new Response(null, { status: 503 });
      const path = new URL(req.url).pathname;
      if (path.endsWith("/exchange")) replicaToken = req.headers.get("authorization")!;
      const upstream = await fetch(hub.base + path, { method: "POST", headers: req.headers, body: await req.text() });
      if (loseAck && path.endsWith("/exchange")) {
        loseAck = false;
        return new Response(null, { status: 503 });
      }
      return upstream;
    },
  });
  try {
    await hub.start();
    await laptop.start();
    const a = await hub.client("Agent-A");
    let b = await laptop.client("Agent-B");
    await tool(a, "project_summary", { text: "Base" });
    await tool(a, "project_memory", { kind: "decision", text: "Use Bun" });
    await tool(a, "project_memory", { kind: "knowledge", text: "Local only" });
    await tool(b, "project_handoff", { summary: "before pairing", files: ["src/main.ts"] });
    const categories = ["todo", "handoff", "decision", "summary"];
    await hub.brain("hub", { categories, confirm: true });
    const invite = await hub.brain("invite", {});
    const params = { ...invite, categories, endpoint: proxy.url.origin, confirm: true };
    expect((await laptop.brain("preview", params)).hub.summary).toBe("Base");
    expect((await hub.detail()).notes).toHaveLength(0);
    const joined = await laptop.brain("join", params);
    expect(joined.state).toBe("ready");
    expect((await hub.detail()).notes).toHaveLength(1);
    expect((await tool(b, "project_context")).brain.decisions[0].content).toBe("Use Bun");
    expect((await tool(b, "project_memory", { query: "Local only" })).items).toHaveLength(0);
    await laptop.brain("preview", params, 403);
    expect((await fetch(hub.base + "/api/projects", { headers: { authorization: replicaToken } })).status).toBe(401);
    const wrong = await fetch(hub.base + "/brain/v1/exchange", {
      method: "POST",
      headers: { ...headers, authorization: replicaToken },
      body: JSON.stringify({ protocol: 1, brain: crypto.randomUUID(), replica: joined.replica }),
    });
    expect(wrong.status).toBe(403);
    offline = true;
    await tool(a, "project_summary", { text: "hub edit" });
    await tool(b, "project_summary", { text: "offline edit" });
    await tool(b, "project_handoff", { summary: "offline work" });
    for (let i = 0; i < 10; i++) await tool(b, "project_todo", { action: "add", title: "todo " + i });
    expect((await laptop.brain("retry", {})).state).toBe("offline");
    await b.close();
    await laptop.stop();
    await laptop.start();
    b = await laptop.client("Agent-B");
    expect((await laptop.brain("status")).pending).toBe(12);
    loseAck = true;
    offline = false;
    await laptop.brain("retry", {});
    for (let i = 0; i < 5; i++) await laptop.brain("retry", {});
    expect((await hub.detail()).notes).toHaveLength(2);
    expect((await hub.detail()).todos).toHaveLength(10);
    expect((await laptop.brain("pending")).items).toHaveLength(0);
    expect((await hub.detail()).project.summary).toBe("Base");
    const conflict = (await laptop.brain("conflicts")).items[0];
    expect(conflict.tips).toHaveLength(2);
    const resolution = {
      kind: "summary",
      id: "summary",
      parents: conflict.tips.map((e: any) => e.revision),
      value: { kind: "summary", text: "merged" },
    };
    await laptop.brain("resolve", resolution);
    await laptop.brain("resolve", resolution, 409);
    await laptop.brain("retry", {});
    expect((await hub.detail()).project.summary).toBe("merged");
    expect((await hub.brain("status")).conflicts).toBe(0);
    const task = (await hub.detail()).todos[0];
    offline = true;
    await tool(a, "project_todo", { action: "remove", id: task.id });
    await tool(b, "project_todo", { action: "update", id: task.id, title: "late" });
    offline = false;
    await laptop.brain("retry", {});
    const deletion = (await hub.brain("conflicts")).items[0];
    expect(deletion.tips.some((v: any) => v.value === null)).toBe(true);
    await hub.brain("resolve", {
      kind: "todo",
      id: task.id,
      parents: deletion.tips.map((v: any) => v.revision),
      value: null,
    });
    await laptop.brain("retry", {});
    expect((await laptop.detail()).todos).toHaveLength(9);
    await hub.brain("revoke", { replica: joined.replica });
    await tool(b, "project_handoff", { summary: "private" });
    expect((await laptop.brain("retry", {})).state).toBe("revoked");
    expect((await hub.detail()).notes).toHaveLength(2);
    await laptop.brain("disconnect", {}, 409);
    expect((await laptop.brain("disconnect", { keepPending: true })).mode).toBe("local");
    expect((await laptop.detail()).notes).toHaveLength(3);
    await a.close();
    await b.close();
  } finally {
    proxy.stop(true);
    await laptop.stop();
    await hub.stop();
  }
}, 30000);

test("automatic sync, restricted categories, sensitive input, checkpoint recovery and offline detach", async () => {
  const a = runtime(),
    b = runtime();
  try {
    await a.start();
    await b.start();
    const hubClient = await a.client("Hub");
    const laptopClient = await b.client("Laptop");
    const categories = ["todo"];
    await tool(hubClient, "project_handoff", { summary: "local note" });
    await tool(laptopClient, "project_summary", { text: "unshared" });
    await tool(hubClient, "project_todo", { action: "add", title: "secret=synthetic_example" });
    const review = await a.brain("preview", { categories });
    expect(review.local.blocked.length).toBe(1);
    await a.brain("hub", { categories, confirm: true }, 422);
    const blocked = (await a.detail()).todos[0];
    await tool(hubClient, "project_todo", { action: "remove", id: blocked.id });
    await a.brain("hub", { categories, confirm: true });
    const config = { ...(await a.brain("invite", {})), categories, endpoint: a.base, confirm: true };
    await b.brain("join", config);
    const project = (await a.detail()).project;
    await a.api("/api/projects/" + project.id + "/todos", { title: "/home/example/private" }, 422);
    expect((await a.detail()).todos).toHaveLength(0);
    await a.api("/api/projects/" + project.id + "/todos", { title: "from dashboard" }, 201);
    for (let i = 0; i < 80 && !(await b.detail()).todos.length; i++) await Bun.sleep(100);
    expect((await b.detail()).todos[0].title).toBe("from dashboard");
    expect((await b.detail()).notes).toHaveLength(0);
    expect((await a.detail()).project.summary).toBe("");
    await laptopClient.close();
    await b.stop();
    const { Database } = await import("bun:sqlite");
    const local = new Database(join(b.dir, "control-plane.db"));
    local.run("UPDATE brain_links SET checkpoint=?", [crypto.randomUUID()]);
    local.close();
    await b.start();
    expect((await b.brain("retry", {})).state).toBe("restore_required");
    await b.brain("recover", { confirm: true });
    expect((await b.brain("archives")).items.length).toBeGreaterThan(0);
    expect((await b.detail()).todos).toHaveLength(1);
    expect((await a.brain("status")).conflicts).toBe(0);
    await hubClient.close();
    await a.stop();
    expect((await b.brain("disconnect", {})).state).toBe("disconnecting");
    await a.start();
    expect((await b.brain("retry", {})).mode).toBe("local");
    expect((await a.brain("peers")).items[0].revoked).toBe(1);
  } finally {
    await a.stop();
    await b.stop();
  }
}, 30000);

test("restoring an older hub preserves queued deletions, revisions and acknowledged work", async () => {
  const hub = runtime(),
    replica = runtime();
  try {
    await hub.start();
    await replica.start();
    const a = await hub.client("Hub");
    const b = await replica.client("Laptop");
    const categories = ["todo", "handoff", "summary"];
    await tool(a, "project_todo", { action: "add", title: "remove offline" });
    await tool(a, "project_summary", { text: "original" });
    await hub.brain("hub", { categories, confirm: true });
    await replica.brain("join", {
      ...(await hub.brain("invite", {})),
      categories,
      endpoint: hub.base,
      confirm: true,
    });
    const { Database } = await import("bun:sqlite");
    const path = join(hub.dir, "control-plane.db");
    const db = new Database(path, { readonly: true });
    const backup = db.serialize();
    db.close();
    await tool(a, "project_handoff", { summary: "after backup" });
    await replica.brain("retry", {});
    expect((await replica.detail()).notes).toHaveLength(1);
    await a.close();
    await hub.stop();
    const task = (await replica.detail()).todos[0];
    await tool(b, "project_todo", { action: "remove", id: task.id });
    await tool(b, "project_summary", { text: "first offline edit" });
    await tool(b, "project_summary", { text: "second offline edit" });
    const pending = (await replica.brain("pending")).items;
    expect(pending).toHaveLength(3);
    await Bun.write(path, backup);
    await hub.start();
    expect((await replica.brain("retry", {})).state).toBe("restore_required");
    await replica.brain("recover", { confirm: true });
    await replica.brain("retry", {});
    for (const server of [hub, replica]) {
      const detail = await server.detail();
      expect(detail.todos).toHaveLength(0);
      expect(detail.notes.map((note: { summary: string }) => note.summary)).toEqual(["after backup"]);
      expect(detail.project.summary).toBe("second offline edit");
      expect((await server.brain("status")).conflicts).toBe(0);
      const events = (await server.brain("history?kind=summary&id=summary")).events;
      expect(events.map((e: { revision: string }) => e.revision)).toEqual(
        expect.arrayContaining(pending.slice(1).map((e: { revision: string }) => e.revision)),
      );
      expect(events).toHaveLength(3);
    }
    await b.close();
  } finally {
    await hub.stop();
    await replica.stop();
  }
}, 30000);

test("replicas sync on change, not on a timer", async () => {
  const hub = runtime(),
    laptop = runtime();
  let exchanges = 0,
    watches = 0;
  // Counts what the replica asks the hub; watch streams are passed through as they are.
  const proxy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(req) {
      const path = new URL(req.url).pathname;
      if (path.endsWith("/exchange")) exchanges++;
      if (path.endsWith("/watch")) watches++;
      return fetch(hub.base + path, { method: "POST", headers: req.headers, body: await req.text() });
    },
  });
  try {
    await hub.start();
    await laptop.start();
    const categories = ["todo"];
    await hub.brain("hub", { categories, confirm: true });
    await laptop.brain("join", { ...(await hub.brain("invite", {})), categories, endpoint: proxy.url.origin, confirm: true });
    for (let i = 0; i < 40 && !watches; i++) await Bun.sleep(50);
    expect(watches).toBe(1);

    // Idle: nothing changed, so nothing is asked.
    await Bun.sleep(500);
    const idle = exchanges;
    await Bun.sleep(2500);
    expect(exchanges).toBe(idle);

    // A change on the hub reaches the replica through the watch stream.
    const hubProject = (await hub.detail()).project.id;
    const started = Date.now();
    await hub.api("/api/projects/" + hubProject + "/todos", { title: "pushed from hub" }, 201);
    for (let i = 0; i < 60 && !(await laptop.detail()).todos.length; i++) await Bun.sleep(25);
    expect((await laptop.detail()).todos[0]?.title).toBe("pushed from hub");
    expect(Date.now() - started).toBeLessThan(1500);

    // A change on the replica is sent right away.
    const laptopProject = (await laptop.detail()).project.id;
    await laptop.api("/api/projects/" + laptopProject + "/todos", { title: "sent from laptop" }, 201);
    for (let i = 0; i < 60 && (await hub.detail()).todos.length < 2; i++) await Bun.sleep(25);
    expect((await hub.detail()).todos.map((todo: { title: string }) => todo.title).sort()).toEqual(["pushed from hub", "sent from laptop"]);

    // And then quiet again.
    await Bun.sleep(500);
    const after = exchanges;
    await Bun.sleep(2000);
    expect(exchanges).toBe(after);
  } finally {
    proxy.stop(true);
    await hub.stop();
    await laptop.stop();
  }
}, 30000);

test("hub endpoints: https anywhere, plain http only on private networks", async () => {
  const { privateHost } = await import("../src/modules/brain/replica");
  for (const host of ["127.0.0.1", "localhost", "[::1]", "100.100.199.119", "10.0.0.5", "172.20.1.1", "192.168.1.12", "[fd7a:115c:a1e0::a830:c778]"]) expect(privateHost(host)).toBe(true);
  for (const host of ["8.8.8.8", "100.128.0.1", "172.32.0.1", "example.com", "203.0.113.7", "[2001:db8::1]"]) expect(privateHost(host)).toBe(false);
});
