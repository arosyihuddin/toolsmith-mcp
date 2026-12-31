import { uniqueIndex, index, integer, primaryKey, sqliteTable, text } from "drizzle-orm/sqlite-core";

export const toolConfigs = sqliteTable(
  "tool_configs",
  {
    toolName: text("tool_name").primaryKey(),
    exposed: integer("exposed", { mode: "boolean" }).notNull().default(true),
    permissionOverride: text("permission_override"),
    customRule: text("custom_rule"),
    createdAt: text("created_at").notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [index("idx_tool_configs_updated_at").on(table.updatedAt)],
);

export const toolCallLogs = sqliteTable(
  "tool_call_logs",
  {
    id: text("id").primaryKey(),
    timestamp: text("timestamp").notNull(),
    requestId: text("request_id"),
    sessionId: text("session_id"),
    toolName: text("tool_name").notNull(),
    status: text("status").notNull(),
    approval: text("approval"),
    durationMs: integer("duration_ms"),
    arguments: text("arguments"),
    error: text("error"),
    result: text("result"),
  },
  (table) => [
    index("idx_tool_call_logs_timestamp").on(table.timestamp),
    index("idx_tool_call_logs_tool_name").on(table.toolName),
    index("idx_tool_call_logs_session_id").on(table.sessionId),
  ],
);

export const profile = sqliteTable("profile", {
  id: text("id").primaryKey(),
  displayName: text("display_name").notNull().default("User"),
  avatarColor: text("avatar_color"),
  updatedAt: text("updated_at").notNull(),
});

export const workspacePins = sqliteTable("workspace_pins", {
  path: text("path").primaryKey(),
  name: text("name").notNull(),
  sortOrder: integer("sort_order").notNull().default(0),
  createdAt: text("created_at").notNull(),
});

export const workspaceFavorites = sqliteTable("workspace_favorites", {
  path: text("path").primaryKey(),
  name: text("name").notNull(),
  type: text("type").notNull(),
  createdAt: text("created_at").notNull(),
});

export const workspaceRecents = sqliteTable(
  "workspace_recents",
  {
    path: text("path").primaryKey(),
    name: text("name").notNull(),
    openedAt: text("opened_at").notNull(),
  },
  (table) => [index("idx_workspace_recents_opened_at").on(table.openedAt)],
);

export const workspacePrefs = sqliteTable("workspace_prefs", {
  key: text("key").primaryKey(),
  value: text("value").notNull(),
  updatedAt: text("updated_at").notNull(),
});

export const editorSessions = sqliteTable("editor_sessions", {
  root: text("root").primaryKey(),
  tabs: text("tabs").notNull(),
  activePath: text("active_path"),
  updatedAt: text("updated_at").notNull(),
});

export type ToolConfig = typeof toolConfigs.$inferSelect;
export type NewToolConfig = typeof toolConfigs.$inferInsert;
export type ToolCallLog = typeof toolCallLogs.$inferSelect;
export type NewToolCallLog = typeof toolCallLogs.$inferInsert;
export const toolPermissionGroups = sqliteTable("tool_permission_groups", {
  section: text("section").primaryKey(),
  permission: text("permission").notNull(),
  customRule: text("custom_rule").notNull().default("approval"),
  updatedAt: text("updated_at").notNull(),
});
export const oauthClients = sqliteTable("oauth_clients", {
  clientId: text("client_id").primaryKey(),
  clientName: text("client_name").notNull(),
  redirectUris: text("redirect_uris").notNull(),
  grantTypes: text("grant_types").notNull(),
  responseTypes: text("response_types").notNull(),
  tokenEndpointAuthMethod: text("token_endpoint_auth_method").notNull(),
  createdAt: integer("created_at").notNull(),
});

export const oauthCodes = sqliteTable("oauth_codes", {
  codeHash: text("code_hash").primaryKey(),
  clientId: text("client_id").notNull(),
  redirectUri: text("redirect_uri").notNull(),
  codeChallenge: text("code_challenge").notNull(),
  state: text("state"),
  scopes: text("scopes").notNull(),
  resource: text("resource").notNull(),
  expiresAt: integer("expires_at").notNull(),
});

export const oauthTokens = sqliteTable("oauth_tokens", {
  tokenHash: text("token_hash").primaryKey(),
  clientId: text("client_id").notNull(),
  tokenType: text("token_type").notNull(),
  scopes: text("scopes").notNull(),
  resource: text("resource").notNull(),
  expiresAt: integer("expires_at").notNull(),
  createdAt: integer("created_at").notNull(),
});

export const upstreamServers = sqliteTable(
  "upstream_servers",
  {
    id: text("id").primaryKey(),
    name: text("name").notNull(),
    transport: text("transport").notNull(),
    command: text("command"),
    args: text("args"),
    env: text("env"),
    cwd: text("cwd"),
    url: text("url"),
    authType: text("auth_type"),
    authSecret: text("auth_secret"),
    headers: text("headers"),
    readRoots: text("read_roots"),
    writeRoots: text("write_roots"),
    timeoutMs: integer("timeout_ms").notNull().default(30000),
    enabled: integer("enabled", { mode: "boolean" }).notNull().default(true),
    status: text("status").notNull().default("down"),
    lastError: text("last_error"),
    createdAt: text("created_at").notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [index("idx_upstream_servers_updated_at").on(table.updatedAt)],
);

export const upstreamTools = sqliteTable(
  "upstream_tools",
  {
    serverId: text("server_id").notNull(),
    name: text("name").notNull(),
    exposedName: text("exposed_name").notNull(),
    description: text("description"),
    inputSchema: text("input_schema"),
    annotations: text("annotations"),
    exposed: integer("exposed", { mode: "boolean" }).notNull().default(true),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.serverId, table.name] }),
    index("idx_upstream_tools_server_id").on(table.serverId),
    index("idx_upstream_tools_exposed_name").on(table.exposedName),
  ],
);

export type UpstreamServer = typeof upstreamServers.$inferSelect;
export type NewUpstreamServer = typeof upstreamServers.$inferInsert;
export type UpstreamTool = typeof upstreamTools.$inferSelect;
export type NewUpstreamTool = typeof upstreamTools.$inferInsert;

/**
 * Website accounts the browser extension can fill without the model ever
 * seeing the secret. Username and password are AES-256-GCM encrypted
 * (see modules/credentials). `domains` is a JSON array of hostnames the
 * account may be used on; the extension re-checks the tab before typing.
 */
export const browserCredentials = sqliteTable(
  "browser_credentials",
  {
    id: text("id").primaryKey(),
    name: text("name").notNull(),
    label: text("label"),
    usernameSecret: text("username_secret"),
    passwordSecret: text("password_secret").notNull(),
    domains: text("domains").notNull(),
    hideUsername: integer("hide_username", { mode: "boolean" }).notNull().default(false),
    lastUsedAt: text("last_used_at"),
    createdAt: text("created_at").notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [index("idx_browser_credentials_name").on(table.name)],
);

export type BrowserCredentialRow = typeof browserCredentials.$inferSelect;

// ---- Shared project context (survives switching agents) ----------------
export const projects = sqliteTable(
  "projects",
  {
    id: text("id").primaryKey(),
    name: text("name").notNull(),
    root: text("root").notNull(),
    summary: text("summary").notNull().default(""),
    summaryUpdatedBy: text("summary_updated_by"),
    summaryUpdatedAt: text("summary_updated_at"),
    lastAgent: text("last_agent"),
    lastActiveAt: text("last_active_at"),
    createdAt: text("created_at").notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [index("idx_projects_root").on(table.root)],
);

export const projectNotes = sqliteTable(
  "project_notes",
  {
    id: text("id").primaryKey(),
    projectId: text("project_id").notNull(),
    kind: text("kind").notNull(), // handoff | auto
    agent: text("agent").notNull(),
    sessionId: text("session_id"),
    summary: text("summary").notNull(),
    done: text("done").notNull().default("[]"),
    next: text("next").notNull().default("[]"),
    files: text("files").notNull().default("[]"),
    pinned: integer("pinned", { mode: "boolean" }).notNull().default(false),
    createdAt: text("created_at").notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [index("idx_project_notes_project").on(table.projectId, table.createdAt)],
);

export const projectTodos = sqliteTable(
  "project_todos",
  {
    id: text("id").primaryKey(),
    projectId: text("project_id").notNull(),
    title: text("title").notNull(),
    status: text("status").notNull().default("pending"), // pending | in_progress | completed
    position: integer("position").notNull().default(0),
    updatedBy: text("updated_by"),
    createdAt: text("created_at").notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [index("idx_project_todos_project").on(table.projectId, table.position)],
);

export const projectActivity = sqliteTable(
  "project_activity",
  {
    id: text("id").primaryKey(),
    projectId: text("project_id").notNull(),
    sessionId: text("session_id"),
    agent: text("agent").notNull(),
    action: text("action").notNull(), // tool name or context action
    detail: text("detail").notNull().default(""),
    path: text("path"),
    createdAt: text("created_at").notNull(),
  },
  (table) => [
    index("idx_project_activity_project").on(table.projectId, table.createdAt),
    index("idx_project_activity_session").on(table.sessionId),
  ],
);

export type ProjectRow = typeof projects.$inferSelect;
export type ProjectNoteRow = typeof projectNotes.$inferSelect;
export type ProjectTodoRow = typeof projectTodos.$inferSelect;
export type ProjectActivityRow = typeof projectActivity.$inferSelect;

// ---- Skill hub (SKILL.md folders shared by every agent) -----------------
export const skills = sqliteTable("skills", {
  name: text("name").primaryKey(),
  description: text("description").notNull().default(""),
  source: text("source").notNull().default("manual"),
  hasScripts: integer("has_scripts", { mode: "boolean" }).notNull().default(false),
  enabledByDefault: integer("enabled_by_default", { mode: "boolean" }).notNull().default(true),
  createdAt: text("created_at").notNull(),
  updatedAt: text("updated_at").notNull(),
});

export const projectSkills = sqliteTable(
  "project_skills",
  {
    projectId: text("project_id").notNull(),
    skillName: text("skill_name").notNull(),
    enabled: integer("enabled", { mode: "boolean" }).notNull(),
    updatedAt: text("updated_at").notNull(),
  },
  (table) => [primaryKey({ columns: [table.projectId, table.skillName] })],
);

export type SkillRow = typeof skills.$inferSelect;

// One local replica per project. A detached replica keeps its local materialized data.
export const brainLinks = sqliteTable("brain_links", {
  project: text("project").primaryKey().references(() => projects.id, { onDelete: "cascade" }),
  brain: text("brain").notNull(),
  replica: text("replica").notNull(),
  mode: text("mode").notNull(),
  categories: text("categories").notNull(),
  endpoint: text("endpoint"),
  credential: text("credential"),
  cursor: integer("cursor").notNull().default(0),
  checkpoint: text("checkpoint"),
  state: text("state").notNull(),
  synced: text("synced"),
});

export const brainPeers = sqliteTable("brain_peers", {
  digest: text("digest").primaryKey(),
  project: text("project").notNull().references(() => brainLinks.project, { onDelete: "cascade" }),
  replica: text("replica"),
  expires: integer("expires"),
  revoked: integer("revoked").notNull().default(0),
});

export const brainEvents = sqliteTable("brain_events", {
  seq: integer("seq").primaryKey({ autoIncrement: true }),
  project: text("project").notNull().references(() => projects.id, { onDelete: "cascade" }),
  brain: text("brain").notNull(),
  item: text("item").notNull(),
  revision: text("revision").notNull(),
  payload: text("payload").notNull(),
  pending: integer("pending").notNull(),
}, t => [
  uniqueIndex("brain_revision").on(t.project, t.brain, t.revision),
  index("brain_history").on(t.project, t.brain, t.item, t.seq),
  index("brain_stream").on(t.project, t.brain, t.pending, t.seq),
]);

export const brainMemory = sqliteTable("brain_memory", {
  project: text("project").notNull().references(() => projects.id, { onDelete: "cascade" }),
  id: text("id").notNull(),
  kind: text("kind").notNull(),
  content: text("content").notNull(),
  revision: text("revision").notNull(),
  author: text("author").notNull(),
  updated: text("updated").notNull(),
  /** Parsed from the header in content (brain/memory-format.ts). */
  title: text("title").notNull().default(""),
  status: text("status").notNull().default("active"),
}, t => [primaryKey({ columns: [t.project, t.id] })]);

/** History of MCP client connections (one row per session). */
export const mcpConnections = sqliteTable(
  "mcp_connections",
  {
    id: text("id").primaryKey(),
    transport: text("transport").notNull(),
    clientName: text("client_name"),
    clientVersion: text("client_version"),
    protocolVersion: text("protocol_version"),
    userAgent: text("user_agent"),
    origin: text("origin"),
    remoteAddress: text("remote_address"),
    auth: text("auth").notNull(),
    oauthClientId: text("oauth_client_id"),
    connectedAt: text("connected_at").notNull(),
    lastActivityAt: text("last_activity_at").notNull(),
    disconnectedAt: text("disconnected_at"),
    closeReason: text("close_reason"),
  },
  (table) => [index("idx_mcp_connections_connected").on(table.connectedAt)],
);

/** Named keyboard shortcuts; the unique index on lower(name) is in migration 0008. */
export const keyboardShortcuts = sqliteTable("keyboard_shortcuts", {
  id: text("id").primaryKey(),
  name: text("name").notNull(),
  keys: text("keys").notNull(),
  createdAt: text("created_at").notNull(),
  updatedAt: text("updated_at").notNull(),
});
