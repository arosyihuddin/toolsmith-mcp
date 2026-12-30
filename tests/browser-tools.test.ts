import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";
import { BrowserClientManager } from "../src/modules/browser/manager";
import type { BrowserSocket } from "../src/modules/browser/types";

/* ------------------------------------------------------------------ */
/* Unit tests: manager driven by fake sockets                          */
/* ------------------------------------------------------------------ */

class FakeSocket implements BrowserSocket {
  sent: Array<Record<string, any>> = [];
  closed: { code?: number; reason?: string } | null = null;

  send(data: string) {
    this.sent.push(JSON.parse(data));
  }

  close(code?: number, reason?: string) {
    this.closed = { code, reason };
  }

  lastCommand() {
    return [...this.sent].reverse().find((message) => message.type === "command");
  }
}

function makeManager(options: { commandTimeoutMs?: number; authTimeoutMs?: number } = {}) {
  return new BrowserClientManager({
    verifyToken: async (token) => token === "good-token",
    commandTimeoutMs: options.commandTimeoutMs ?? 1_000,
    authTimeoutMs: options.authTimeoutMs ?? 1_000,
  });
}

const upgradeRequest = () => new Request("http://127.0.0.1/browser/ws");

async function connectClient(
  manager: BrowserClientManager,
  identity: { clientId: string; label?: string; token?: string },
) {
  const socket = new FakeSocket();
  manager.attach(socket, upgradeRequest());
  await manager.handleMessage(socket, JSON.stringify({
    type: "auth",
    token: identity.token ?? "good-token",
    clientId: identity.clientId,
    label: identity.label ?? identity.clientId,
    version: "0.4.0",
  }));
  return socket;
}

async function replyToCommand(
  manager: BrowserClientManager,
  socket: FakeSocket,
  reply: { ok: boolean; result?: unknown; error?: string },
) {
  const command = socket.lastCommand();
  if (!command) throw new Error("Expected a command to have been sent");
  await manager.handleMessage(socket, JSON.stringify({ type: "result", id: command.id, ...reply }));
  return command;
}

describe("BrowserClientManager", () => {
  test("fails closed with a clear error when no extension is connected", async () => {
    const manager = makeManager();
    await expect(manager.dispatch("snapshot", {})).rejects.toThrow(/No browser extension is connected/);
    await expect(manager.dispatch("snapshot", {}, { client: "PC Rumah" }))
      .rejects.toThrow(/Browser client 'PC Rumah' is not connected/);
    manager.disposeAll();
  });

  test("rejects a bad token and does not register the client", async () => {
    const manager = makeManager();
    const socket = await connectClient(manager, { clientId: "ext-1", token: "wrong-token" });
    expect(socket.sent).toContainEqual({ type: "auth_error", error: "Invalid or expired token." });
    expect(socket.closed?.code).toBe(1008);
    expect(manager.listClients()).toHaveLength(0);
    manager.disposeAll();
  });

  test("rejects a non-auth first message", async () => {
    const manager = makeManager();
    const socket = new FakeSocket();
    manager.attach(socket, upgradeRequest());
    await manager.handleMessage(socket, JSON.stringify({ type: "result", id: "x", ok: true }));
    expect(socket.sent[0]?.type).toBe("auth_error");
    expect(socket.closed?.code).toBe(1008);
    expect(manager.listClients()).toHaveLength(0);
    manager.disposeAll();
  });

  test("closes sockets that never authenticate", async () => {
    const manager = makeManager({ authTimeoutMs: 30 });
    const socket = new FakeSocket();
    manager.attach(socket, upgradeRequest());
    await Bun.sleep(80);
    expect(socket.sent).toContainEqual({ type: "auth_error", error: "Authentication timed out." });
    expect(socket.closed?.code).toBe(1008);
    manager.disposeAll();
  });

  test("authenticates, answers ping, and round-trips a command", async () => {
    const manager = makeManager();
    const socket = await connectClient(manager, { clientId: "ext-1", label: "PC Rumah" });
    expect(socket.sent).toContainEqual({ type: "auth_ok" });
    expect(manager.listClients()).toEqual([
      expect.objectContaining({ clientId: "ext-1", label: "PC Rumah", version: "0.4.0" }),
    ]);

    await manager.handleMessage(socket, JSON.stringify({ type: "ping" }));
    expect(socket.sent).toContainEqual({ type: "pong" });

    const pending = manager.dispatch("snapshot", { tabId: 7 });
    const command = await replyToCommand(manager, socket, {
      ok: true,
      result: { url: "https://example.com/", title: "Example", snapshot: "- button \"Go\" [ref=e1]" },
    });
    expect(command.method).toBe("snapshot");
    expect(command.params).toEqual({ tabId: 7 });
    await expect(pending).resolves.toEqual({
      url: "https://example.com/",
      title: "Example",
      snapshot: "- button \"Go\" [ref=e1]",
    });
    manager.disposeAll();
  });

  test("propagates extension errors", async () => {
    const manager = makeManager();
    const socket = await connectClient(manager, { clientId: "ext-1" });
    const pending = manager.dispatch("click", { ref: "e9" });
    await replyToCommand(manager, socket, { ok: false, error: "Element e9 not found. Take a new snapshot." });
    await expect(pending).rejects.toThrow("Element e9 not found. Take a new snapshot.");
    manager.disposeAll();
  });

  test("times out when the extension does not answer", async () => {
    const manager = makeManager({ commandTimeoutMs: 40 });
    const socket = await connectClient(manager, { clientId: "ext-1", label: "PC Rumah" });
    await expect(manager.dispatch("navigate", { url: "https://example.com/" }))
      .rejects.toThrow(/Browser command 'navigate' timed out after 40ms/);
    // A late result after the timeout is ignored, not an error.
    await replyToCommand(manager, socket, { ok: true, result: { late: true } });
    manager.disposeAll();
  });

  test("disconnect rejects in-flight commands and unregisters the client", async () => {
    const manager = makeManager();
    const socket = await connectClient(manager, { clientId: "ext-1", label: "PC Rumah" });
    const pending = manager.dispatch("snapshot", {});
    const outcome = pending.then(() => "resolved", (error: Error) => error.message);
    manager.handleClose(socket);
    expect(await outcome).toMatch(/disconnected/);
    expect(manager.listClients()).toHaveLength(0);
    await expect(manager.dispatch("snapshot", {})).rejects.toThrow(/No browser extension is connected/);
    manager.disposeAll();
  });

  test("selects clients by id and label, defaults to most recent", async () => {
    const manager = makeManager();
    const first = await connectClient(manager, { clientId: "ext-1", label: "PC Rumah" });
    const second = await connectClient(manager, { clientId: "ext-2", label: "Laptop" });

    const byDefault = manager.dispatch("tabs.list", {});
    expect(second.lastCommand()?.method).toBe("tabs.list");
    expect(first.lastCommand()).toBeUndefined();
    await replyToCommand(manager, second, { ok: true, result: [] });
    await byDefault;

    const byLabel = manager.dispatch("tabs.list", {}, { client: "PC Rumah" });
    expect(first.lastCommand()?.method).toBe("tabs.list");
    await replyToCommand(manager, first, { ok: true, result: [] });
    await byLabel;

    const byId = manager.dispatch("tabs.list", {}, { client: "ext-2" });
    await replyToCommand(manager, second, { ok: true, result: [] });
    await byId;

    await expect(manager.dispatch("tabs.list", {}, { client: "Kantor" }))
      .rejects.toThrow(/Browser client 'Kantor' is not connected\. Connected browser clients: PC Rumah \(ext-1\), Laptop \(ext-2\)\./);
    manager.disposeAll();
  });

  test("ambiguous labels fail closed and name the clientIds", async () => {
    const manager = makeManager();
    await connectClient(manager, { clientId: "ext-1", label: "Chrome" });
    await connectClient(manager, { clientId: "ext-2", label: "Chrome" });
    await expect(manager.dispatch("tabs.list", {}, { client: "Chrome" }))
      .rejects.toThrow(/matches multiple connected extensions \(ext-1, ext-2\)/);
    manager.disposeAll();
  });

  test("reconnect with the same clientId replaces the old socket", async () => {
    const manager = makeManager();
    const first = await connectClient(manager, { clientId: "ext-1", label: "PC Rumah" });
    const pending = manager.dispatch("snapshot", {});
    const outcome = pending.then(() => "resolved", (error: Error) => error.message);
    const second = await connectClient(manager, { clientId: "ext-1", label: "PC Rumah" });
    expect(await outcome).toMatch(/reconnected/);
    expect(first.closed?.code).toBe(1000);
    // The old socket closing late must not unregister the new connection.
    manager.handleClose(first);
    expect(manager.listClients()).toHaveLength(1);
    const after = manager.dispatch("tabs.list", {});
    expect(second.lastCommand()?.method).toBe("tabs.list");
    await replyToCommand(manager, second, { ok: true, result: [] });
    await after;
    manager.disposeAll();
  });

  test("disposeAll rejects pending commands and closes sockets", async () => {
    const manager = makeManager();
    const socket = await connectClient(manager, { clientId: "ext-1" });
    const pending = manager.dispatch("snapshot", {});
    const outcome = pending.then(() => "resolved", (error: Error) => error.message);
    manager.disposeAll();
    expect(await outcome).toMatch(/shutting down/);
    expect(socket.closed?.code).toBe(1001);
    expect(manager.listClients()).toHaveLength(0);
    manager.disposeAll();
  });
});

/* ------------------------------------------------------------------ */
/* Integration: real server process + fake extension over WebSocket    */
/* ------------------------------------------------------------------ */

const root = new URL("../", import.meta.url).pathname;
const port = 3110;
const endpoint = `http://127.0.0.1:${port}/mcp`;
const apiToken = "test-browser-token";

let serverProcess: ReturnType<typeof Bun.spawn>;

async function waitForServer() {
  for (let i = 0; i < 100; i++) {
    try {
      const response = await fetch(endpoint, { method: "GET" });
      if (response.status === 401) return;
    } catch {
      // Server is still starting.
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  throw new Error(`MCP HTTP server did not start at ${endpoint}`);
}

async function createClient() {
  const client = new Client({ name: "toolsmith-browser-tools-test", version: "0.1.0" });
  const transport = new StreamableHTTPClientTransport(new URL(endpoint), {
    requestInit: { headers: { authorization: `Bearer ${apiToken}` } },
  });
  await client.connect(transport);
  return { client, transport };
}

async function callToolWithApproval(client: Client, name: string, args: Record<string, unknown>) {
  const pendingCall = client.callTool({ name, arguments: args });
  for (let attempt = 0; attempt < 120; attempt++) {
    const response = await fetch(`http://127.0.0.1:${port}/api/approvals`, {
      headers: { authorization: `Bearer ${apiToken}` },
    });
    if (response.ok) {
      const body = await response.json() as { approvals?: Array<{ id: string; tool: string; status: string }> };
      const approval = body.approvals?.find((item) => item.tool === name && item.status === "pending");
      if (approval) {
        await fetch(`http://127.0.0.1:${port}/api/approvals/${approval.id}/approve`, {
          method: "POST",
          headers: { authorization: `Bearer ${apiToken}` },
        });
        break;
      }
    }
    await Bun.sleep(25);
  }
  return pendingCall;
}

type FakeExtension = {
  ws: WebSocket;
  commands: Array<Record<string, any>>;
  ignoreMethods: Set<string>;
  waitForMessage: (type: string) => Promise<Record<string, any>>;
  closed: Promise<{ code: number }>;
};

function connectFakeExtension(token: string): Promise<FakeExtension> {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(`ws://127.0.0.1:${port}/browser/ws`);
    const commands: Array<Record<string, any>> = [];
    const ignoreMethods = new Set<string>();
    const waiters = new Map<string, Array<(message: Record<string, any>) => void>>();
    const received: Array<Record<string, any>> = [];
    let resolveClosed: (value: { code: number }) => void = () => {};
    const closed = new Promise<{ code: number }>((res) => { resolveClosed = res; });

    const waitForMessage = (type: string) => {
      const existing = received.find((message) => message.type === type);
      if (existing) return Promise.resolve(existing);
      return new Promise<Record<string, any>>((res, rej) => {
        const timer = setTimeout(() => rej(new Error(`Timed out waiting for ${type}`)), 5_000);
        const list = waiters.get(type) ?? [];
        list.push((message) => { clearTimeout(timer); res(message); });
        waiters.set(type, list);
      });
    };

    ws.addEventListener("open", () => {
      ws.send(JSON.stringify({
        type: "auth",
        token,
        clientId: "fake-extension-1",
        label: "Fake Browser",
        version: "0.4.0",
      }));
      resolve({ ws, commands, ignoreMethods, waitForMessage, closed });
    });
    ws.addEventListener("error", () => reject(new Error("Fake extension WebSocket error")));
    ws.addEventListener("close", (event) => resolveClosed({ code: event.code }));
    ws.addEventListener("message", (event) => {
      const message = JSON.parse(String(event.data)) as Record<string, any>;
      received.push(message);
      for (const waiter of waiters.get(message.type) ?? []) waiter(message);
      waiters.delete(message.type);
      if (message.type !== "command") return;
      commands.push(message);
      if (ignoreMethods.has(message.method)) return;
      const reply = (result: unknown) =>
        ws.send(JSON.stringify({ type: "result", id: message.id, ok: true, result }));
      switch (message.method) {
        case "tabs.list":
          reply([{ tabId: 1, title: "Example", url: "https://example.com/", active: true, groupId: 42, controlledBy: "toolsmith" }]);
          break;
        case "snapshot":
          reply({ url: "https://example.com/", title: "Example", snapshot: "- button \"Go\" [ref=e1]" });
          break;
        case "inspect":
          reply({ url: "https://example.com/", title: "Example", selector: message.params.selector, matchCount: 1, returned: 1, items: [] });
          break;
        case "click":
          reply({ url: "https://example.com/done", title: "Done", snapshot: "- heading \"Done\"" });
          break;
        case "hover":
          reply({ url: "https://example.com/", title: "Example", snapshot: "- menu \"Open\"" });
          break;
        case "dialog":
          reply({ tabId: 1, nextDialog: message.params.action });
          break;
        case "drag":
          reply({ url: "https://example.com/", title: "Example", snapshot: "- list", dragMode: "pointer" });
          break;
        case "screenshot":
          reply({ data: "aGVsbG8=", mimeType: "image/png", url: "https://example.com/" });
          break;
        case "wait":
          reply({ waited: true });
          break;
        case "get_text":
          reply({ tabId: 1, url: "https://example.com/", title: "Example", text: "# Example\nHello", truncated: false });
          break;
        case "scroll":
        case "select_option":
        case "wait_for":
        case "back":
          reply({ tabId: 1, echo: message.params });
          break;
        case "done":
          reply({ done: true, closed: message.params.closeTabs ? [7, 8] : [] });
          break;
        default:
          ws.send(JSON.stringify({ type: "result", id: message.id, ok: false, error: `Unknown method ${message.method}` }));
      }
    });
  });
}

function textContent(call: unknown): string {
  const content = (call as { content?: unknown }).content as Array<{ type: string; text?: string }> | undefined;
  return (content ?? []).filter((item) => item.type === "text").map((item) => item.text ?? "").join("\n");
}

beforeAll(async () => {
  serverProcess = Bun.spawn(["bun", "run", "src/index.ts"], {
    cwd: root,
    env: {
      ...process.env,
      NODE_ENV: "test",
      MCP_TRANSPORT: "http",
      TOOLSMITH_DEFAULT_CWD: root,
      MCP_HTTP_HOST: "127.0.0.1",
      MCP_HTTP_PORT: String(port),
      MCP_HTTP_PATH: "/mcp",
      TOOLSMITH_API_TOKEN: apiToken,
      TOOLSMITH_BROWSER_COMMAND_TIMEOUT_MS: "600",
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  await waitForServer();
});

afterAll(async () => {
  serverProcess.kill("SIGTERM");
  const exited = await Promise.race([serverProcess.exited.then(() => true), Bun.sleep(2_000).then(() => false)]);
  if (!exited && serverProcess.exitCode === null) serverProcess.kill("SIGKILL");
  await serverProcess.exited;
});

describe("browser tools over HTTP with a fake extension", () => {
  test("browser tools fail clearly before any extension connects", async () => {
    const { client, transport } = await createClient();
    try {
      const listed = await client.listTools();
      const names = listed.tools.map((tool) => tool.name);
      for (const name of ["browser_tab_list", "browser_snapshot", "browser_click", "browser_screenshot"]) {
        expect(names).toContain(name);
      }
      const snapshot = await client.callTool({ name: "browser_snapshot", arguments: {} });
      expect(snapshot.isError).toBe(true);
      expect(textContent(snapshot)).toContain("No browser extension is connected");
    } finally {
      await transport.close();
    }
  }, 30_000);

  test("rejects an extension with a bad token", async () => {
    const extension = await connectFakeExtension("wrong-token");
    const message = await extension.waitForMessage("auth_error");
    expect(message.error).toContain("Invalid or expired token");
    const close = await extension.closed;
    expect(close.code).toBe(1008);
  }, 30_000);

  test("round-trips tab list, snapshot, click, and screenshot", async () => {
    const extension = await connectFakeExtension(apiToken);
    await extension.waitForMessage("auth_ok");
    extension.ws.send(JSON.stringify({ type: "ping" }));
    await extension.waitForMessage("pong");

    const { client, transport } = await createClient();
    try {
      const tabs = await client.callTool({ name: "browser_tab_list", arguments: {} });
      expect(tabs.isError).not.toBe(true);
      expect(textContent(tabs)).toContain("Fake Browser");
      expect(textContent(tabs)).toContain("https://example.com/");
      expect(JSON.parse(textContent(tabs)).tabs[0].groupId).toBe(42);

      const snapshot = await client.callTool({ name: "browser_snapshot", arguments: {} });
      expect(snapshot.isError).not.toBe(true);
      expect(textContent(snapshot)).toContain("[ref=e1]");

      const click = await callToolWithApproval(client, "browser_click", { ref: "[ref=e1]" });
      expect(click.isError).not.toBe(true);
      expect(textContent(click)).toContain("Done");
      const clickCommand = extension.commands.find((command) => command.method === "click");
      expect(clickCommand?.params).toEqual({ ref: "e1" });
      // The command names the MCP client that asked for it (for the overlay).
      expect(clickCommand?.caller).toEqual({ name: "toolsmith-browser-tools-test", version: "0.1.0" });

      const inspected = await client.callTool({
        name: "browser_inspect_dom",
        arguments: { selector: "ytd-thumbnail", index: 1, maxResults: 2, ancestorDepth: 4, tabId: 7 },
      });
      expect(inspected.isError).not.toBe(true);
      const inspectCommand = extension.commands.find((command) => command.method === "inspect");
      expect(inspectCommand?.params).toEqual({ selector: "ytd-thumbnail", index: 1, maxResults: 2, ancestorDepth: 4, tabId: 7 });

      const shot = await client.callTool({ name: "browser_screenshot", arguments: {} });
      expect(shot.isError).not.toBe(true);
      const content = shot.content as Array<{ type: string; data?: string; mimeType?: string }>;
      expect(content.some((item) => item.type === "image" && item.data === "aGVsbG8=" && item.mimeType === "image/png")).toBe(true);

      const catalog = await fetch(`http://127.0.0.1:${port}/api/tools`, {
        headers: { authorization: `Bearer ${apiToken}` },
      });
      expect(catalog.ok).toBe(true);
      const body = await catalog.json() as { tools: Array<{ name: string; category: string; risk: string }> };
      const byName = new Map(body.tools.map((tool) => [tool.name, tool]));
      expect(byName.get("browser_snapshot")).toMatchObject({ category: "browser_automation", risk: "low" });
      expect(byName.get("browser_click")).toMatchObject({ category: "browser_automation", risk: "high" });
      expect(byName.get("browser_tab_close")).toMatchObject({ category: "browser_automation", risk: "medium" });
    } finally {
      await transport.close();
      extension.ws.close();
      await extension.closed;
    }
  }, 30_000);

  test("click options, hover and drag forward params and refuse bad input", async () => {
    const extension = await connectFakeExtension(apiToken);
    await extension.waitForMessage("auth_ok");
    const { client, transport } = await createClient();
    try {
      const right = await callToolWithApproval(client, "browser_click", {
        ref: "e3", button: "right", clickCount: 2, modifiers: ["Shift"],
      });
      expect(right.isError).not.toBe(true);
      expect(extension.commands.filter((c) => c.method === "click").at(-1)?.params)
        .toEqual({ ref: "e3", button: "right", clickCount: 2, modifiers: ["Shift"] });

      // Defaults stay out of the command, so older extensions see the same call.
      await callToolWithApproval(client, "browser_click", { ref: "e4", button: "left", clickCount: 1 });
      expect(extension.commands.filter((c) => c.method === "click").at(-1)?.params).toEqual({ ref: "e4" });

      const hover = await callToolWithApproval(client, "browser_hover", { ref: "[ref=e5]" });
      expect(hover.isError).not.toBe(true);
      expect(extension.commands.find((c) => c.method === "hover")?.params).toEqual({ ref: "e5" });

      const drag = await callToolWithApproval(client, "browser_drag", { from: "e6", to: "[ref=e7]", offsetX: 10, offsetY: 20 });
      expect(drag.isError).not.toBe(true);
      expect(extension.commands.find((c) => c.method === "drag")?.params)
        .toEqual({ from: "e6", to: "e7", offsetX: 10, offsetY: 20 });

      const half = await callToolWithApproval(client, "browser_drag", { from: "e6", to: "e7", offsetX: 10 });
      expect(half.isError).toBe(true);
      expect(textContent(half)).toContain("offsetX and offsetY together");

      const badButton = await client.callTool({ name: "browser_click", arguments: { ref: "e1", button: "back" } });
      expect(badButton.isError).toBe(true);

      // Refs inside iframes keep their frame prefix.
      await callToolWithApproval(client, "browser_click", { ref: "[ref=f7:e12]" });
      expect(extension.commands.filter((c) => c.method === "click").at(-1)?.params).toEqual({ ref: "f7:e12" });

      const dialog = await callToolWithApproval(client, "browser_handle_dialog", { action: "accept", promptText: "Era" });
      expect(dialog.isError).not.toBe(true);
      expect(extension.commands.find((c) => c.method === "dialog")?.params).toEqual({ action: "accept", promptText: "Era" });
      const badDialog = await callToolWithApproval(client, "browser_handle_dialog", { action: "dismiss", promptText: "x" });
      expect(badDialog.isError).toBe(true);
    } finally {
      await transport.close();
      extension.ws.close();
      await extension.closed;
    }
  }, 30_000);

  test("new browser tools validate input and forward params", async () => {
    const extension = await connectFakeExtension(apiToken);
    await extension.waitForMessage("auth_ok");
    const { client, transport } = await createClient();
    try {
      const text = await client.callTool({ name: "browser_get_text", arguments: { maxChars: 5000 } });
      expect(text.isError).not.toBe(true);
      expect(textContent(text)).toContain("# Example");
      expect(extension.commands.find((c) => c.method === "get_text")?.params).toEqual({ maxChars: 5000 });

      const noArgs = await client.callTool({ name: "browser_scroll", arguments: {} });
      expect(noArgs.isError).toBe(true);
      expect(textContent(noArgs)).toContain("Provide ref, direction, or to");
      const both = await client.callTool({ name: "browser_scroll", arguments: { direction: "down", to: "top" } });
      expect(both.isError).toBe(true);
      const scroll = await client.callTool({ name: "browser_scroll", arguments: { ref: "[ref=e4]", direction: "down", amount: 300 } });
      expect(scroll.isError).not.toBe(true);
      expect(extension.commands.find((c) => c.method === "scroll")?.params).toEqual({ ref: "e4", direction: "down", amount: 300 });

      const doneMissingGroup = await client.callTool({ name: "browser_done", arguments: { closeTabs: true } });
      expect(doneMissingGroup.isError).toBe(true);
      const done = await callToolWithApproval(client, "browser_done", { groupId: 42, closeTabs: true });
      expect(done.isError).not.toBe(true);
      expect(textContent(done)).toContain("\"closed\"");
      expect(extension.commands.filter((c) => c.method === "done").at(-1)?.params).toEqual({ groupId: 42, closeTabs: true });
      const doneKeep = await callToolWithApproval(client, "browser_done", { groupId: 42 });
      expect(doneKeep.isError).not.toBe(true);
      expect(extension.commands.filter((c) => c.method === "done").at(-1)?.params).toEqual({ groupId: 42, closeTabs: false });

      const waitNone = await client.callTool({ name: "browser_wait_for", arguments: {} });
      expect(waitNone.isError).toBe(true);
      const waitFor = await client.callTool({ name: "browser_wait_for", arguments: { text: "Selesai", timeoutMs: 2000 } });
      expect(waitFor.isError).not.toBe(true);
      expect(extension.commands.find((c) => c.method === "wait_for")?.params).toEqual({ text: "Selesai", timeoutMs: 2000 });

      const catalog = await (await fetch(`http://127.0.0.1:${port}/api/tools`, { headers: { authorization: `Bearer ${apiToken}` } })).json() as { tools: Array<{ name: string; permission: string }> };
      const permission = (name: string) => catalog.tools.find((tool) => tool.name === name)?.permission;
      // Every browser tool is allowed by default (the user sees and can take over each tab).
      const browserTools = catalog.tools.filter((tool) => tool.name.startsWith("browser_"));
      expect(browserTools.length).toBeGreaterThanOrEqual(18);
      // Every browser tool is allowed by default except upload, which
      // sends local files to a website and always asks.
      for (const tool of browserTools) {
        expect(permission(tool.name)).toBe(tool.name === "browser_upload_file" ? "require_approval" : "always_allow");
      }
      // Calling one that changes the page needs no approval round-trip.
      const back = await client.callTool({ name: "browser_back", arguments: {} });
      expect(back.isError).not.toBe(true);
    } finally {
      await transport.close();
      extension.ws.close();
    }
  }, 30_000);

  test("times out when the extension ignores a command", async () => {
    const extension = await connectFakeExtension(apiToken);
    await extension.waitForMessage("auth_ok");
    extension.ignoreMethods.add("snapshot");
    const { client, transport } = await createClient();
    try {
      const snapshot = await client.callTool({ name: "browser_snapshot", arguments: {} });
      expect(snapshot.isError).toBe(true);
      expect(textContent(snapshot)).toContain("timed out after 600ms");
    } finally {
      await transport.close();
      extension.ws.close();
      await extension.closed;
    }
  }, 30_000);

  test("disconnect during a command fails the tool call", async () => {
    const extension = await connectFakeExtension(apiToken);
    await extension.waitForMessage("auth_ok");
    extension.ignoreMethods.add("wait");
    const { client, transport } = await createClient();
    try {
      const pending = client.callTool({ name: "browser_wait", arguments: { ms: 5_000 } });
      await Bun.sleep(150);
      extension.ws.close();
      const waited = await pending;
      expect(waited.isError).toBe(true);
      expect(textContent(waited)).toContain("disconnected");
    } finally {
      await transport.close();
    }
  }, 30_000);
});
