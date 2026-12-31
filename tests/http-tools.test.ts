import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { mkdtempSync, rmSync, symlinkSync, writeFileSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";

const root = new URL("../", import.meta.url).pathname;
const port = 3102;
const endpoint = `http://127.0.0.1:${port}/mcp`;

let serverProcess: ReturnType<typeof Bun.spawn>;

const filesystemTools = ["fs_find", "fs_grep"] as const;

const computerTools = [
  "window_list",
  "window_active",
  "app_list",
  "screenshot",
  "keyboard_type",
  "keyboard_shortcut",
  "shortcut",
  "mouse_move",
  "mouse_click",
  "mouse_scroll",
] as const;

const systemTools = ["system_info", "hardware_info", "capabilities"] as const;
const controlTools = ["sudo_exec"] as const;

const tunnelTools = ["tunnel_list", "tunnel_status", "tunnel_start", "tunnel_stop"] as const;

const nativeTools = ["read", "write", "edit", "bash", "find", "grep"] as const;
const compatTools = ["glob", "eval", "context_notes", "wait", "todo", "ast_grep", "ast_edit", "github"] as const;

const braveTools = ["brave_container_list", "brave_container_new_tab"] as const;

const browserTools = [
  "browser_tab_list", "browser_tab_new", "browser_tab_close", "browser_tab_select",
  "browser_navigate", "browser_snapshot", "browser_inspect_dom", "browser_click", "browser_hover", "browser_drag", "browser_handle_dialog", "browser_upload_file", "browser_downloads", "browser_type",
  "browser_press_key", "browser_screenshot", "browser_wait",
  "browser_back", "browser_forward", "browser_reload", "browser_scroll",
  "browser_select_option", "browser_wait_for", "browser_get_text",
  "browser_list_credentials", "browser_fill_credential", "browser_done",
] as const;

const projectTools = ["project_list", "project_context", "project_memory", "project_search", "project_summary", "project_handoff", "project_todo", "skill_list", "skill_load"] as const;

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
  const client = new Client({
    name: "toolsmith-http-tools-test",
    version: "0.1.0",
  });

  const transport = new StreamableHTTPClientTransport(new URL(endpoint), {
    requestInit: { headers: { authorization: "Bearer test-toolsmith-token" } },
  });
  await client.connect(transport);

  return { client, transport };
}

async function callTool(
  client: Client,
  name: string,
  args: Record<string, unknown>,
) {
  return client.callTool({ name, arguments: args });
}

async function callToolWithApproval(client: Client, name: string, args: Record<string, unknown>, decision: "approve" | "deny" = "approve") {
  const pendingCall = callTool(client, name, args);
  for (let attempt = 0; attempt < 120; attempt++) {
    const response = await fetch("http://127.0.0.1:" + port + "/api/approvals", {
      headers: { authorization: "Bearer test-toolsmith-token" },
    });
    if (response.ok) {
      const body = await response.json() as { approvals?: Array<{ id: string; tool: string; status: string }> };
      const approval = body.approvals?.find((item) => item.tool === name && item.status === "pending");
      if (approval) {
        await fetch("http://127.0.0.1:" + port + "/api/approvals/" + approval.id + "/" + decision, {
          method: "POST",
          headers: { authorization: "Bearer test-toolsmith-token" },
        });
        break;
      }
    }
    await Bun.sleep(25);
  }
  return pendingCall;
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
      TOOLSMITH_API_TOKEN: "test-toolsmith-token",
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

describe("MCP Streamable HTTP tool coverage", () => {
  test("exposes every expected MCP and core tool", async () => {
    const { client, transport } = await createClient();

    try {
      const result = await client.listTools();
      const names = new Set(result.tools.map((tool) => tool.name));
      const expected = [...filesystemTools, ...computerTools, ...systemTools, ...tunnelTools, ...nativeTools, ...controlTools, ...compatTools, ...browserTools, ...braveTools, ...projectTools];

      expect(result.tools).toHaveLength(expected.length);

      for (const name of expected) {
        expect(names.has(name)).toBe(true);
      }

      expect(names.size).toBe(expected.length);

    } finally {
      await transport.close();
    }
  }, 30_000);

  test("lists Brave containers and rejects an unknown container without launching Brave", async () => {
    const { client, transport } = await createClient();
    try {
      const listed = await callTool(client, "brave_container_list", {});
      expect(listed.isError).not.toBe(true);
      const body = JSON.parse((listed.content as Array<{ text: string }>)[0]!.text) as { containers: Array<{ name: string; id: string }> };
      expect(Array.isArray(body.containers)).toBe(true);
      for (const container of body.containers) {
        expect(typeof container.name).toBe("string");
        expect(typeof container.id).toBe("string");
        expect(Object.keys(container).sort()).toEqual(["id", "name"]);
      }

      const rejected = await callToolWithApproval(client, "brave_container_new_tab", {
        container: "__toolsmith_container_that_does_not_exist__",
        url: "https://example.com",
      });
      expect(rejected.isError).toBe(true);
      expect((rejected.content as Array<{ text: string }>)[0]!.text).toContain("was not found");
    } finally {
      await transport.close();
    }
  }, 30_000);

  test("executes representative Toolsmith tools over HTTP with isolated approvals", async () => {
    const { client, transport } = await createClient();

    try {
      const read = await callTool(client, "read", { path: "package.json" });
      expect(read.isError).not.toBe(true);

      const readContent = read.content as Array<{ type: string; text?: string }> | undefined;
      expect(readContent?.some((item) => item.text?.includes("package.json"))).toBe(true);

      const rangedRead = await callTool(client, "read", { path: join(root, "package.json:1-2") });
      expect(rangedRead.isError).not.toBe(true);
      const rangedContent = rangedRead.content as Array<{ type: string; text?: string }> | undefined;
      expect(rangedContent?.some((item) => item.text?.includes("1:{" ) && item.text?.includes("2:  "))).toBe(true);

      const fsFind = await callTool(client, "fs_find", { pattern: "package.json", path: root });
      expect(fsFind.isError).not.toBe(true);

      const fsGrep = await callTool(client, "fs_grep", { pattern: "toolsmith", path: root, glob: "package.json" });
      expect(fsGrep.isError).not.toBe(true);

      const liteFind = await callTool(client, "find", { pattern: "package.json", path: ".", type: "file", max_results: 10 });
      expect(liteFind.isError).not.toBe(true);

      const liteGrep = await callTool(client, "grep", { pattern: "\"name\"", path: "package.json", max_results: 10 });
      expect(liteGrep.isError).not.toBe(true);

      const testFile = ".test-data/toolsmith-write-edit-test.txt";
      const write = await callToolWithApproval(client, "write", { path: testFile, content: "toolsmith-before" });
      expect(write.isError).not.toBe(true);
      const edit = await callToolWithApproval(client, "edit", { path: testFile, old_text: "toolsmith-before", new_text: "toolsmith-after" });
      expect(edit.isError).not.toBe(true);
      const edited = await callTool(client, "read", { path: testFile });
      const editedContent = edited.content as Array<{ type: string; text?: string }> | undefined;
      expect(edited.isError).not.toBe(true);
      expect(editedContent?.some((item) => item.text?.includes("toolsmith-after"))).toBe(true);

      const outsideDir = mkdtempSync(join(tmpdir(), "toolsmith-mcp-symlink-"));
      const outsideFile = join(outsideDir, "protected.txt");
      const linkPath = join(root, ".test-data", `symlink-${process.pid}.txt`);
      writeFileSync(outsideFile, "protected contents");
      symlinkSync(outsideFile, linkPath);
      try {
        const blockedWrite = await callToolWithApproval(client, "write", { path: linkPath, content: "overwrite" });
        expect(blockedWrite.isError).toBe(true);
        const blockedEdit = await callToolWithApproval(client, "edit", { path: linkPath, old_text: "protected", new_text: "changed" });
        expect(blockedEdit.isError).toBe(true);
        expect(readFileSync(outsideFile, "utf8")).toBe("protected contents");
      } finally {
        rmSync(linkPath, { force: true });
        rmSync(outsideDir, { recursive: true, force: true });
      }

      const bash = await callToolWithApproval(client, "bash", {
        command: "printf MCP_HTTP_BASH_OK",
      });
      expect(bash.isError).not.toBe(true);

      const bashContent = bash.content as Array<{ type: string; text?: string }> | undefined;
      expect(bashContent?.some((item) => item.text?.includes("MCP_HTTP_BASH_OK"))).toBe(true);

      const timedCommand = await callToolWithApproval(client, "bash", { command: "sleep 10", timeout_ms: 100 });
      const timedContent = timedCommand.content as Array<{ type: string; text?: string }> | undefined;
      expect(timedCommand.isError).not.toBe(true);
      expect(timedContent?.some((item) => /"timed_out"\s*:\s*true/.test(item.text ?? ""))).toBe(true);

      const denied = await callToolWithApproval(client, "bash", { command: "printf SHOULD_NOT_RUN" }, "deny");
      expect(denied.isError).toBe(true);
      expect((denied.content as Array<{ text?: string }>).some((item) => item.text?.includes("SHOULD_NOT_RUN"))).toBe(false);
    } finally {
      await transport.close();
    }
  }, 30_000);



  test("executes compatibility tools with bounded state and subprocesses", async () => {
    const { client, transport } = await createClient();
    try {
      const glob = await callTool(client, "glob", { pattern: "package.json", max_results: 5 });
      expect(glob.isError).not.toBe(true);
      expect((glob.content as Array<{ text?: string }>).some((item) => item.text?.includes("package.json"))).toBe(true);

      const evaluated = await callToolWithApproval(client, "eval", { code: "console.log('EVAL_OK')", language: "javascript", timeout_ms: 3000 });
      expect(evaluated.isError).not.toBe(true);
      expect((evaluated.content as Array<{ text?: string }>).some((item) => item.text?.includes("EVAL_OK"))).toBe(true);

      // context_notes and todo are allowed by default: no approval round-trip.
      const notes = await callTool(client, "context_notes", { action: "replace", text: "compat-test-note" });
      expect(notes.isError).not.toBe(true);
      const readNotes = await callTool(client, "context_notes", { action: "read" });
      expect((readNotes.content as Array<{ text?: string }>).some((item) => item.text?.includes("compat-test-note"))).toBe(true);

      const todo = await callTool(client, "todo", { action: "add", title: "compat-test-task" });
      expect(todo.isError).not.toBe(true);
      const listed = await callTool(client, "todo", { action: "list" });
      expect((listed.content as Array<{ text?: string }>).some((item) => item.text?.includes("compat-test-task"))).toBe(true);

      const waited = await callTool(client, "wait", { duration_ms: 20 });
      expect(waited.isError).not.toBe(true);
      const github = await callTool(client, "github", { operation: "auth_status" });
      expect(github.isError).not.toBe(true);
      const astMatches = await callTool(client, "ast_grep", { pattern: "registerExposedTool($A, $B, $$$REST)", path: "src/modules/mcp/tools", language: "ts", max_results: 3 });
      expect(astMatches.isError).not.toBe(true);
      expect((astMatches.content as Array<{ text?: string }>).some((item) => item.text?.includes("registerExposedTool"))).toBe(true);
      const inferredAstMatches = await callTool(client, "ast_grep", { pattern: "registerExposedTool($A, $B, $$$REST)", path: "src/modules/mcp/tools", max_results: 3 });
      expect(inferredAstMatches.isError).not.toBe(true);
      expect((inferredAstMatches.content as Array<{ text?: string }>).some((item) => item.text?.includes("registerExposedTool"))).toBe(true);

      const astEditFile = `.test-data/ast-edit-${process.pid}.ts`;
      writeFileSync(join(root, astEditFile), "const ast_edit_value = 1;\n");
      try {
        const appliedAstEdit = await callToolWithApproval(client, "ast_edit", { pattern: "const $A = $B", rewrite: "let $A = $B", path: astEditFile, dry_run: false });
        expect(appliedAstEdit.isError).not.toBe(true);
        expect(readFileSync(join(root, astEditFile), "utf8")).toContain("let ast_edit_value = 1");
      } finally {
        rmSync(join(root, astEditFile), { force: true });
      }

      const astPreview = await callToolWithApproval(client, "ast_edit", { pattern: "registerExposedTool($A, $B, $$$REST)", rewrite: "PREVIEW_ONLY", path: "src/modules/mcp/tools", language: "ts", dry_run: true });
      expect(astPreview.isError).not.toBe(true);
      expect((astPreview.content as Array<{ text?: string }>).some((item) => item.text?.includes("Preview only"))).toBe(true);

    } finally {
      await transport.close();
    }
  }, 30_000);


  test("all native tools expose an MCP input schema", async () => {
    const { client, transport } = await createClient();

    try {
      const result = await client.listTools();
      const toolsByName = new Map(result.tools.map((tool) => [tool.name, tool]));

      for (const name of nativeTools) {
        const tool = toolsByName.get(name);
        expect(tool).toBeDefined();
        expect(tool?.inputSchema).toBeDefined();
        expect(tool?.inputSchema.type).toBe("object");
      }
    } finally {
      await transport.close();
    }
  }, 30_000);
});


describe("default tool permissions", () => {
  const api = (path: string, init: RequestInit = {}) => fetch(`http://127.0.0.1:${port}${path}`, {
    ...init,
    headers: { authorization: "Bearer test-toolsmith-token", "content-type": "application/json", ...(init.headers ?? {}) },
  });
  type Tool = { name: string; permission: string; permissionOverride: string | null; defaultPermission: string | null; sectionPermission: string; exposed: boolean };
  const catalog = async () => ((await (await api("/api/tools")).json()) as { tools: Tool[] }).tools;

  test("desktop input and Brave tools default to always_allow; shortcut database keeps section policy", async () => {
    const tools = await catalog();
    for (const name of ["keyboard_type", "keyboard_shortcut", "mouse_move", "mouse_click", "mouse_scroll", "brave_container_list", "brave_container_new_tab"]) {
      const tool = tools.find((item) => item.name === name)!;
      expect(tool.defaultPermission).toBe("always_allow");
      expect(tool.permission).toBe("always_allow");
      expect(tool.permissionOverride).toBeNull();
    }
    const shortcut = tools.find((item) => item.name === "shortcut")!;
    expect(shortcut.defaultPermission).toBeNull();
    expect(shortcut.permission).toBe(shortcut.sectionPermission);
  });

  test("todo, wait and context_notes default to always_allow; others keep the section policy", async () => {
    const tools = await catalog();
    for (const name of ["todo", "wait", "context_notes"]) {
      const tool = tools.find((item) => item.name === name)!;
      expect(tool.defaultPermission).toBe("always_allow");
      expect(tool.permission).toBe("always_allow");
      expect(tool.permissionOverride).toBeNull();
    }
    const braveList = tools.find((item) => item.name === "brave_container_list")!;
    expect(braveList.permission).toBe("always_allow");
    const braveNewTab = tools.find((item) => item.name === "brave_container_new_tab")!;
    expect(braveNewTab.defaultPermission).toBe("always_allow");
    expect(braveNewTab.permission).toBe("always_allow");
    const bash = tools.find((item) => item.name === "bash")!;
    expect(bash.defaultPermission).toBeNull();
    expect(bash.permission).toBe(bash.sectionPermission);
  });

  test("an explicit override beats the default, and clearing it restores the default", async () => {
    try {
      expect((await api("/api/tools/todo", { method: "PATCH", body: JSON.stringify({ permission: "require_approval" }) })).ok).toBe(true);
      expect((await catalog()).find((item) => item.name === "todo")!.permission).toBe("require_approval");
    } finally {
      await api("/api/tools/todo", { method: "PATCH", body: JSON.stringify({ permission: null }) });
    }
    const todo = (await catalog()).find((item) => item.name === "todo")!;
    expect(todo.permission).toBe("always_allow");
    expect(todo.permissionOverride).toBeNull();
  });

  test("explicit desktop-input permission overrides still take precedence", async () => {
    try {
      expect((await api("/api/tools/mouse_click", { method: "PATCH", body: JSON.stringify({ permission: "require_approval" }) })).ok).toBe(true);
      const tool = (await catalog()).find((item) => item.name === "mouse_click")!;
      expect(tool.defaultPermission).toBe("always_allow");
      expect(tool.permission).toBe("require_approval");
      expect(tool.permissionOverride).toBe("require_approval");
    } finally {
      await api("/api/tools/mouse_click", { method: "PATCH", body: JSON.stringify({ permission: null }) });
    }
    const restored = (await catalog()).find((item) => item.name === "mouse_click")!;
    expect(restored.permission).toBe("always_allow");
    expect(restored.permissionOverride).toBeNull();
  });

  test("bulk PATCH changes a whole category and null restores defaults", async () => {
    const names = ["system_info", "hardware_info", "capabilities"];
    try {
      const response = await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names, permission: "blocked" }) });
      expect(response.ok).toBe(true);
      const tools = ((await response.json()) as { tools: Tool[] }).tools;
      for (const name of names) expect(tools.find((tool) => tool.name === name)!.permission).toBe("blocked");
      expect((await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names: ["nope"], permission: "blocked" }) })).status).toBe(404);
      expect((await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names, permission: "custom" }) })).status).toBe(400);
    } finally {
      await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names, permission: null }) });
    }
    for (const name of names) expect((await catalog()).find((tool) => tool.name === name)!.permissionOverride).toBeNull();
  });

  test("bulk PATCH turns a whole category off and on for MCP clients", async () => {
    const names = ["system_info", "hardware_info"];
    const { client, transport } = await createClient();
    try {
      const off = await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names, exposed: false }) });
      expect(off.ok).toBe(true);
      const updated = ((await off.json()) as { tools: Tool[] }).tools;
      for (const name of names) expect(updated.find((tool) => tool.name === name)!.exposed).toBe(false);
      const listed = new Set((await client.listTools()).tools.map((tool) => tool.name));
      for (const name of names) expect(listed.has(name)).toBe(false);
      expect((await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names, exposed: "no" }) })).status).toBe(400);
      expect((await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names }) })).status).toBe(400);
    } finally {
      await api("/api/tools/bulk", { method: "PATCH", body: JSON.stringify({ names, exposed: true }) });
      await transport.close();
    }
    for (const name of names) expect((await catalog()).find((tool) => tool.name === name)!.exposed).toBe(true);
  }, 30_000);
});
