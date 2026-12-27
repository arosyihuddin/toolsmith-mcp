import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";

const root = join(import.meta.dir, "..");
const port = 3131;
const base = `http://127.0.0.1:${port}`;
const token = "test-connections-token";
const dataDir = mkdtempSync(join(tmpdir(), "ts-connections-data-"));
let serverProcess: ReturnType<typeof Bun.spawn>;

const api = async (path: string) => (await fetch(base + path, { headers: { authorization: "Bearer " + token } })).json() as Promise<any>;

beforeAll(async () => {
  serverProcess = Bun.spawn(["bun", "run", "src/index.ts"], {
    cwd: root,
    env: {
      ...process.env, NODE_ENV: "test", MCP_TRANSPORT: "http", TOOLSMITH_DEFAULT_CWD: dataDir, TOOLSMITH_DATA_DIR: dataDir,
      MCP_HTTP_HOST: "127.0.0.1", MCP_HTTP_PORT: String(port), MCP_HTTP_PATH: "/mcp", TOOLSMITH_API_TOKEN: token,
    },
    stdout: Bun.file(join(dataDir, "server.log")), stderr: Bun.file(join(dataDir, "server.err")),
  });
  for (let i = 0; i < 200; i++) {
    try { await fetch(base + "/api/mcp/connections", { headers: { authorization: "Bearer " + token } }); return; } catch { await Bun.sleep(100); }
  }
  throw new Error("server did not start: " + readFileSync(join(dataDir, "server.err"), "utf8").slice(-2000));
}, 30_000);

afterAll(async () => {
  serverProcess.kill("SIGTERM");
  await serverProcess.exited;
});

test("MCP client connections are recorded from connect to disconnect", async () => {
  const client = new Client({ name: "connection-test-client", version: "2.3.4" });
  const transport = new StreamableHTTPClientTransport(new URL(base + "/mcp"), {
    requestInit: { headers: { authorization: "Bearer " + token, "user-agent": "conn-test/1" } },
  });
  await client.connect(transport);
  await client.listTools();

  const open = await api("/api/mcp/connections?active=1");
  expect(open.active).toBe(1);
  const row = open.connections[0];
  expect(row).toMatchObject({ transport: "http", clientName: "connection-test-client", clientVersion: "2.3.4", auth: "token", active: true, disconnectedAt: null });
  expect(row.id).toBe(transport.sessionId);

  await transport.terminateSession();
  await client.close();
  for (let i = 0; i < 50; i++) {
    const after = await api("/api/mcp/connections");
    if (after.connections[0]?.disconnectedAt) {
      expect(after.connections[0]).toMatchObject({ id: row.id, active: false });
      expect(after.connections[0].closeReason).toBeTruthy();
      expect((await api("/api/mcp/connections?active=1")).total).toBe(0);
      expect((await api("/api/mcp/connections?query=connection-test")).total).toBe(1);
      return;
    }
    await Bun.sleep(100);
  }
  throw new Error("disconnect was not recorded");
}, 30_000);
