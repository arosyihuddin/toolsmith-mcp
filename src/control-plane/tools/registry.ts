import { asc } from "drizzle-orm";
import { db } from "../db";
import { toolConfigs, upstreamServers, upstreamTools } from "../db/schema";
import {
  getToolPermission,
  type CustomPermissionRule,
  type PermissionMode,
  type PermissionSection,
} from "./permissions";
import { getToolInputFields, type InputField } from "./input-schema";

export type ToolRisk = "low" | "medium" | "high" | "isolated";
export type ToolCategory =
  | "system_diagnostics"
  | "desktop_automation"
  | "browser_automation"
  | "files_search"
  | "code_development"
  | "terminal_execution"
  | "network_tunnels"
  | "agent_workflow"
  | "upstream";

export type ToolCatalogEntry = {
  name: string;
  group: string;
  category: ToolCategory;
  risk: ToolRisk;
  description: string;
  exposed: boolean;
  section: PermissionSection;
  permission: PermissionMode;
  permissionOverride: PermissionMode | null;
  /** Built-in per-tool default used when there is no override (see permissions.ts). */
  defaultPermission: PermissionMode | null;
  /** Always asks for approval; only "blocked" overrides it (see ALWAYS_ASK_TOOLS). */
  alwaysAsk: boolean;
  sectionPermission: PermissionMode;
  customRule: CustomPermissionRule;
  inputFields: InputField[];
  sectionCustomRule: CustomPermissionRule;
};

const staticTools: Omit<
  ToolCatalogEntry,
  | "category"
  | "exposed"
  | "section"
  | "permission"
  | "permissionOverride"
  | "defaultPermission"
  | "alwaysAsk"
  | "sectionPermission"
  | "customRule"
  | "sectionCustomRule"
  | "inputFields"
>[] = [
  [
    "read",
    "Toolsmith",
    "low",
    "Read UTF-8 text files within the configured workspace.",
  ],
  [
    "write",
    "Toolsmith",
    "high",
    "Write UTF-8 text files within the configured workspace.",
  ],
  [
    "edit",
    "Toolsmith",
    "high",
    "Replace a unique text match in a workspace file.",
  ],
  [
    "bash",
    "Toolsmith",
    "high",
    "Run a shell command in the configured workspace, subject to permissions and approval.",
  ],
  [
    "find",
    "Toolsmith",
    "low",
    "Find files and directories within the configured workspace.",
  ],
  [
    "grep",
    "Toolsmith",
    "low",
    "Search file contents within the configured workspace.",
  ],
  [
    "system_info",
    "System",
    "low",
    "Get a structured snapshot of the host OS, CPU, memory, GPU, disk, desktop session, display, runtimes, and network interfaces. Read-only.",
  ],
  [
    "hardware_info",
    "System",
    "low",
    "Get CPU, memory, GPU, and root filesystem information. Read-only.",
  ],
  [
    "capabilities",
    "System",
    "low",
    "Detect host capabilities relevant to computer automation, including GUI session, display server, accessibility bus, NVIDIA GPU, and installed runtimes. Read-only.",
  ],
  [
    "fs_find",
    "Filesystem",
    "low",
    "Search files and directories by pattern. Uses fd when available and a built-in fallback otherwise; read-only.",
  ],
  [
    "fs_grep",
    "Filesystem",
    "low",
    "Fast recursive content search using ripgrep. Suitable for large directory trees; read-only.",
  ],
  [
    "window_list",
    "Computer",
    "low",
    "List currently open desktop windows and their workspace, monitor, application, and focus state.",
  ],
  [
    "window_active",
    "Computer",
    "low",
    "Get the desktop window that currently has keyboard focus.",
  ],
  [
    "app_list",
    "Computer",
    "low",
    "List desktop applications available on the operating system. Supports optional search and result limit.",
  ],
  [
    "screenshot",
    "Computer",
    "low",
    "Capture the current desktop screen as a PNG. Requires an interactive GUI session.",
  ],
  ["keyboard_type", "Computer", "medium", "Type text into the focused desktop window (GUI automation, not the browser)."],
  ["keyboard_shortcut", "Computer", "medium", "Press a keyboard shortcut like ctrl+shift+t in the focused desktop window (GUI automation, not the browser)."],
  ["mouse_move", "Computer", "medium", "Move the desktop mouse pointer (GUI automation, not the browser)."],
  ["mouse_click", "Computer", "medium", "Click a mouse button in the desktop session (GUI automation, not the browser)."],
  ["mouse_scroll", "Computer", "medium", "Scroll the mouse wheel in the desktop session (GUI automation, not the browser)."],
  ["shortcut", "Computer", "medium", "List, add, run, or remove saved keyboard shortcuts."],
  ["brave_container_list", "Brave", "low", "List Brave containers from user profile Preferences files (names and IDs only)."],
  ["brave_container_new_tab", "Brave", "medium", "Open a URL in a new tab inside a validated Brave container."],
  [
    "tunnel_list",
    "Cloudflare Tunnel",
    "low",
    "List Cloudflare Quick Tunnels managed by Toolsmith, including state, target URL, public URL, and recent logs.",
  ],
  [
    "tunnel_status",
    "Cloudflare Tunnel",
    "low",
    "Get the current state and recent logs for a managed Cloudflare Quick Tunnel.",
  ],
  [
    "tunnel_start",
    "Cloudflare Tunnel",
    "high",
    "Start a Cloudflare Quick Tunnel to a local HTTP(S) service. Target must use localhost, 127.0.0.1, or ::1. Requires cloudflared installed on the Toolsmith host.",
  ],
  [
    "tunnel_stop",
    "Cloudflare Tunnel",
    "high",
    "Stop a managed Cloudflare Quick Tunnel by its ID.",
  ],
  [
    "sudo_exec",
    "Root Command",
    "high",
    "Execute a root command directly. Exact matches to enabled root-command rules bypass approval; other commands follow the Toolsmith permission policy and required approval, without shell parsing.",
  ],
  ["glob", "Files", "low", "Find workspace files matching a glob pattern."],
  [
    "eval",
    "Execution",
    "high",
    "Execute JavaScript or Python code in a child process.",
  ],
  [
    "context_notes",
    "Agent Workflow",
    "medium",
    "Read and update context notes scoped to the current session.",
  ],
  ["wait", "Agent Workflow", "low", "Wait for a bounded duration."],
  ["todo", "Agent Workflow", "medium", "Manage a session-scoped task list."],
  ["project_list", "Agent Workflow", "low", "List registered projects and their absolute filesystem paths."],
  ["project_context", "Agent Workflow", "low", "Read the shared project context left by previous agents: summary, AGENTS.md/CLAUDE.md, handoffs, todos."],
  ["project_memory", "Agent Workflow", "medium", "Search or save project decisions and knowledge."],
  ["project_search", "Agent Workflow", "low", "Full-text search over project decisions, knowledge, handoffs, todos and summary."],
  ["project_summary", "Agent Workflow", "medium", "Replace or append to the shared project summary."],
  ["project_handoff", "Agent Workflow", "medium", "Leave a handoff note for the next agent on a project."],
  ["project_todo", "Agent Workflow", "medium", "Manage the project's todo list shared by every agent."],
  ["skill_list", "Agent Workflow", "low", "List the skills installed in Toolsmith for this project (names and descriptions)."],
  ["skill_load", "Agent Workflow", "low", "Load a skill's SKILL.md instructions or one of its files."],
  [
    "ast_grep",
    "Code Development",
    "low",
    "Search code using structural AST patterns.",
  ],
  ["ast_edit", "Code Development", "high", "Apply AST-based code rewrites."],
  [
    "github",
    "GitHub",
    "low",
    "Use GitHub CLI for repository, issue, pull request, and workflow queries.",
  ],
  ["browser_tab_list", "Browser", "low", "List open tabs in the browser connected through the Toolsmith extension."],
  ["browser_tab_new", "Browser", "high", "Open a new tab in the connected browser, optionally at a URL."],
  ["browser_tab_close", "Browser", "medium", "Close a tab in the connected browser by id."],
  ["browser_tab_select", "Browser", "medium", "Make a tab in the connected browser the active tab."],
  ["browser_navigate", "Browser", "high", "Navigate a tab in the connected browser to a URL."],
  ["browser_snapshot", "Browser", "low", "Capture an accessibility-style snapshot of the page."],
  ["browser_inspect_dom", "Browser", "low", "Read-only inspection of DOM elements and bounded ancestor markup."],
  ["browser_click", "Browser", "high", "Click a page element by its snapshot ref (left, right or middle button, single or double)."],
  ["browser_hover", "Browser", "medium", "Move the mouse over a page element by its snapshot ref."],
  ["browser_drag", "Browser", "high", "Drag a page element onto another by their snapshot refs."],
  ["browser_handle_dialog", "Browser", "high", "Choose how the next alert, confirm, or prompt on the page is answered."],
  ["browser_upload_file", "Browser", "high", "Put workspace files into a file input or drop zone on a website. Always asks first."],
  ["browser_downloads", "Browser", "low", "List or wait for downloads started from Toolsmith tabs (names and status only)."],
  ["browser_type", "Browser", "high", "Type text into a page element by its snapshot ref."],
  ["browser_press_key", "Browser", "high", "Press a keyboard key in the connected browser page."],
  ["browser_screenshot", "Browser", "low", "Capture a PNG screenshot of the visible tab."],
  ["browser_wait", "Browser", "low", "Wait in the connected browser for a bounded duration."],
  ["browser_back", "Browser", "medium", "Go back one page in the tab history of the connected browser."],
  ["browser_forward", "Browser", "medium", "Go forward one page in the tab history of the connected browser."],
  ["browser_reload", "Browser", "medium", "Reload the page in the connected browser."],
  ["browser_scroll", "Browser", "low", "Scroll the page or a scrollable element, or bring an element into view."],
  ["browser_select_option", "Browser", "high", "Choose option(s) in a dropdown by its snapshot ref."],
  ["browser_wait_for", "Browser", "low", "Wait until text appears or disappears, or a CSS selector matches."],
  ["browser_get_text", "Browser", "low", "Read the page or an element as compact Markdown."],
  ["browser_list_credentials", "Browser", "low", "List saved website accounts (names, domains, usernames; never passwords)."],
  ["browser_fill_credential", "Browser", "high", "Fill a saved account into a login form without exposing its secrets."],
  ["browser_done", "Browser", "medium", "Finish one Toolsmith tab group by groupId; optionally close only tabs Toolsmith opened in that group."],
].map(([name, group, risk, description]) => ({
  name,
  group,
  risk: risk as ToolRisk,
  description,
}));

function categoryForTool(name: string): ToolCategory {
  if (["system_info", "hardware_info", "capabilities"].includes(name))
    return "system_diagnostics";
  if (/^(window_|app_list|mouse_|keyboard_|shortcut$|screenshot$)/.test(name))
    return "desktop_automation";
  if (name.startsWith("browser_") || name.startsWith("brave_container_")) return "browser_automation";
  if (["fs_find", "fs_grep", "read", "glob", "grep", "find"].includes(name))
    return "files_search";
  if (["edit", "write", "ast_grep", "ast_edit", "lsp", "debug"].includes(name))
    return "code_development";
  if (["bash", "eval"].includes(name)) return "terminal_execution";
  if (name.startsWith("tunnel_")) return "network_tunnels";
  if (name === "sudo_exec") return "terminal_execution";
  return "agent_workflow";
}

function now() {
  return new Date().toISOString();
}

function ensureToolConfig(name: string) {
  const timestamp = now();
  db.insert(toolConfigs)
    .values({
      toolName: name,
      exposed: true,
      createdAt: timestamp,
      updatedAt: timestamp,
    })
    .onConflictDoNothing({ target: toolConfigs.toolName })
    .run();
}

export async function getToolCatalog(): Promise<ToolCatalogEntry[]> {
  const catalog = new Map<
    string,
    Omit<
      ToolCatalogEntry,
      | "exposed"
      | "section"
      | "permission"
      | "permissionOverride"
      | "defaultPermission"
      | "alwaysAsk"
      | "sectionPermission"
      | "customRule"
      | "sectionCustomRule"
      | "inputFields"
    >
  >();
  for (const tool of staticTools)
    catalog.set(tool.name, { ...tool, category: categoryForTool(tool.name) });
  // Upstream tools cached in the database (see modules/mcp/upstream).
  // They appear in the dashboard catalog even when the upstream
  // server is currently down; liveness is reported separately.
  const upstreamRows = db.select().from(upstreamTools).all();
  if (upstreamRows.length > 0) {
    const serverRows = db.select().from(upstreamServers).all();
    const serverNames = new Map(serverRows.map((row) => [row.id, row.name]));
    for (const row of upstreamRows) {
      let readOnly = false;
      try {
        const annotations = row.annotations ? (JSON.parse(row.annotations) as { readOnlyHint?: boolean }) : null;
        readOnly = annotations?.readOnlyHint === true;
      } catch {
        readOnly = false;
      }
      catalog.set(row.exposedName, {
        name: row.exposedName,
        group: serverNames.get(row.serverId) ?? row.serverId,
        category: "upstream",
        risk: readOnly ? "low" : "medium",
        description: row.description ?? row.name,
      });
    }
  }
  const tools = [...catalog.values()];

  for (const tool of tools) ensureToolConfig(tool.name);

  const rows = db.select().from(toolConfigs).all();
  const exposure = new Map(rows.map((row) => [row.toolName, row.exposed]));

  return tools.map((tool) => ({
    ...tool,
    inputFields: getToolInputFields(tool.name),
    exposed: exposure.get(tool.name) ?? true,
    ...getToolPermission(tool.name, tool.risk),
  }));
}

export function listToolConfigs() {
  return db
    .select()
    .from(toolConfigs)
    .orderBy(asc(toolConfigs.toolName))
    .all()
    .map((row) => ({
      toolName: row.toolName,
      exposed: row.exposed,
      createdAt: row.createdAt,
      updatedAt: row.updatedAt,
    }));
}

export { ensureToolConfig, isToolExposed, setToolExposed } from "./exposure";
export {
  getSectionPermissions,
  getSectionCustomRules,
  permissionModes,
  customRules,
  setSectionPermission,
  setToolPermission,
  type CustomPermissionRule,
  type PermissionMode,
  type PermissionSection,
} from "./permissions";
