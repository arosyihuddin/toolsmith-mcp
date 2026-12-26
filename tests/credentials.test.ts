import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";
import { hostMatchesDomains, maskUsername, normalizeDomain } from "../src/modules/credentials/store";

const root = new URL("../", import.meta.url).pathname;
const port = 3105;
const base = `http://127.0.0.1:${port}`;
const token = "test-credentials-token";
const PASSWORD = "S3cret-Passw0rd!xyz";
const USERNAME = "toko.budi@example.com";
let dataDir = "";
let serverProcess: ReturnType<typeof Bun.spawn>;
let serverLog = "";

const api = (path: string, init: RequestInit = {}) => fetch(base + path, {
  ...init,
  headers: { authorization: `Bearer ${token}`, "content-type": "application/json", ...(init.headers ?? {}) },
});

describe("credential helpers", () => {
  test("normalizeDomain accepts hosts and URLs, rejects wildcards and bare TLDs", () => {
    expect(normalizeDomain("https://www.Tokopedia.com/login")).toBe("tokopedia.com");
    expect(normalizeDomain("seller.tokopedia.com")).toBe("seller.tokopedia.com");
    expect(normalizeDomain("localhost:3000")).toBe("localhost");
    expect(() => normalizeDomain("*.tokopedia.com")).toThrow();
    expect(() => normalizeDomain("com")).toThrow();
    expect(() => normalizeDomain("")).toThrow();
  });

  test("hostMatchesDomains matches the domain and its subdomains only", () => {
    expect(hostMatchesDomains("www.tokopedia.com", ["tokopedia.com"])).toBe(true);
    expect(hostMatchesDomains("seller.tokopedia.com", ["tokopedia.com"])).toBe(true);
    expect(hostMatchesDomains("tokopedia.com.evil.example", ["tokopedia.com"])).toBe(false);
    expect(hostMatchesDomains("faketokopedia.com", ["tokopedia.com"])).toBe(false);
  });

  test("maskUsername keeps only a hint", () => {
    expect(maskUsername("budi@example.com")).toBe("b***@example.com");
    expect(maskUsername("budisantoso")).toBe("b***o");
  });
});

describe("credential vault over HTTP", () => {
  beforeAll(async () => {
    dataDir = mkdtempSync(join(tmpdir(), "toolsmith-credentials-"));
    serverProcess = Bun.spawn(["bun", "run", "src/index.ts"], {
      cwd: root,
      env: {
        ...process.env,
        NODE_ENV: "test",
        MCP_TRANSPORT: "http",
        MCP_HTTP_HOST: "127.0.0.1",
        MCP_HTTP_PORT: String(port),
        MCP_HTTP_PATH: "/mcp",
        TOOLSMITH_API_TOKEN: token,
        TOOLSMITH_SUDO_ENCRYPTION_KEY: "k".repeat(40),
        TOOLSMITH_DATA_DIR: dataDir,
        TOOLSMITH_DEFAULT_CWD: dataDir,
        LOG_LEVEL: "debug",
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    for (const stream of [serverProcess.stdout, serverProcess.stderr] as ReadableStream<Uint8Array>[]) {
      (async () => { for await (const chunk of stream) serverLog += new TextDecoder().decode(chunk); })();
    }
    for (let i = 0; i < 100; i++) {
      try { if ((await fetch(base + "/mcp")).status === 401) break; } catch { /* starting */ }
      await Bun.sleep(100);
    }
  });

  afterAll(async () => {
    serverProcess.kill("SIGTERM");
    await serverProcess.exited;
    rmSync(dataDir, { recursive: true, force: true });
  });

  let id = "";

  test("create, list, update, and delete never return the password", async () => {
    const bad = await api("/api/credentials", { method: "POST", body: JSON.stringify({ name: "x", password: "p", domains: ["*.com"] }) });
    expect(bad.status).toBe(400);

    const created = await api("/api/credentials", {
      method: "POST",
      body: JSON.stringify({ name: "tokopedia-toko", label: "Toko Budi", username: USERNAME, password: PASSWORD, domains: ["https://www.tokopedia.com/login"], hideUsername: true }),
    });
    expect(created.status).toBe(201);
    const createdText = await created.text();
    expect(createdText).not.toContain(PASSWORD);
    id = JSON.parse(createdText).credential.id;

    const dup = await api("/api/credentials", { method: "POST", body: JSON.stringify({ name: "tokopedia-toko", password: "a", domains: ["a.com"] }) });
    expect(dup.status).toBe(409);

    const listText = await (await api("/api/credentials")).text();
    expect(listText).not.toContain(PASSWORD);
    const listed = JSON.parse(listText).credentials;
    expect(listed).toHaveLength(1);
    expect(listed[0]).toMatchObject({ name: "tokopedia-toko", username: USERNAME, domains: ["tokopedia.com"], hideUsername: true, hasPassword: true });

    // Updating without a password keeps the stored one.
    const updated = await api(`/api/credentials/${id}`, { method: "PATCH", body: JSON.stringify({ label: "Toko Budi (utama)", password: "" }) });
    expect(updated.ok).toBe(true);
    expect(await updated.text()).not.toContain(PASSWORD);

    // Encrypted at rest: the plaintext is not in the database file.
    const files = readdirSync(dataDir).filter((file) => file.startsWith("control-plane.db"));
    for (const file of files) {
      const bytes = readFileSync(join(dataDir, file));
      expect(bytes.includes(Buffer.from(PASSWORD))).toBe(false);
      expect(bytes.includes(Buffer.from(USERNAME))).toBe(false);
    }
  });

  test("the model sees names and masked usernames; the extension alone gets the secret", async () => {
    const commands: Array<Record<string, any>> = [];
    const ws = new WebSocket(`ws://127.0.0.1:${port}/browser/ws`);
    await new Promise((resolve) => ws.addEventListener("open", resolve));
    ws.send(JSON.stringify({ type: "auth", token, clientId: "ext", label: "Ext", version: "1" }));
    ws.addEventListener("message", (event) => {
      const message = JSON.parse(String(event.data));
      if (message.type !== "command") return;
      commands.push(message);
      ws.send(JSON.stringify({ type: "result", id: message.id, ok: true, result: { tabId: 1, filled: ["username", "password"] } }));
    });
    await Bun.sleep(200);

    const client = new Client({ name: "vault-test", version: "1.0.0" });
    const transport = new StreamableHTTPClientTransport(new URL(base + "/mcp"), { requestInit: { headers: { authorization: `Bearer ${token}` } } });
    await client.connect(transport);
    try {
      const list = await client.callTool({ name: "browser_list_credentials", arguments: {} });
      const listText = JSON.stringify(list.content);
      expect(listText).toContain("tokopedia-toko");
      expect(listText).toContain("t***@example.com");
      expect(listText).not.toContain(USERNAME);
      expect(listText).not.toContain(PASSWORD);

      const missing = await client.callTool({ name: "browser_fill_credential", arguments: { credential: "nope", ref: "e2" } });
      expect(missing.isError).toBe(true);
      expect(JSON.stringify(missing.content)).toContain("tokopedia-toko");

      const fill = await client.callTool({ name: "browser_fill_credential", arguments: { credential: "tokopedia-toko", ref: "[ref=e2]", usernameRef: "e1", submit: true } });
      expect(fill.isError).not.toBe(true);
      const fillText = JSON.stringify(fill.content);
      expect(fillText).not.toContain(PASSWORD);
      expect(fillText).not.toContain(USERNAME);

      const command = commands.find((item) => item.method === "fill_credential")!;
      expect(command.params).toMatchObject({
        credential: "tokopedia-toko", ref: "e2", usernameRef: "e1", submit: true,
        domains: ["tokopedia.com"], maskUsername: true,
        secret: { password: PASSWORD, username: USERNAME },
      });

      // Tool-call logs and server output never contain the secret.
      const logs = await (await api("/api/logs")).text();
      expect(logs).toContain("browser_fill_credential");
      expect(logs).not.toContain(PASSWORD);
      expect(logs).not.toContain(USERNAME);
      await Bun.sleep(100);
      expect(serverLog).not.toContain(PASSWORD);

      const listedAfter = JSON.parse(await (await api("/api/credentials")).text()).credentials;
      expect(listedAfter[0].lastUsedAt).not.toBeNull();
    } finally {
      await transport.close();
      ws.close();
    }
  }, 30_000);

  test("delete removes the account", async () => {
    expect((await api(`/api/credentials/${id}`, { method: "DELETE" })).ok).toBe(true);
    expect(JSON.parse(await (await api("/api/credentials")).text()).credentials).toHaveLength(0);
    expect((await api(`/api/credentials/${id}`, { method: "DELETE" })).status).toBe(404);
  });
});
