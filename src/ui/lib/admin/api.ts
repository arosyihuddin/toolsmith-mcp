/**
 * Client for the dashboard /api used by the built-in admin pages.
 *
 * The /api endpoints accept the server's Bearer API token, the same one
 * Toolsmith Console uses. A signed-in administrator can read it from
 * /admin/token (session cookie), so the admin pages reuse that instead of a
 * second authentication path. The token only lives in memory.
 */
export type PermissionMode = "always_allow" | "require_approval" | "blocked" | "custom";
export type PermissionSection = "read_only" | "edit_delete" | "other";
export type ToolRisk = "low" | "medium" | "high" | "isolated";

export interface AdminTool {
  name: string;
  group: string;
  category: string;
  risk: ToolRisk;
  description: string;
  exposed: boolean;
  section: PermissionSection;
  permission: PermissionMode;
  permissionOverride: PermissionMode | null;
  defaultPermission?: PermissionMode | null;
  /** Always asks for approval; only Block goes further. */
  alwaysAsk?: boolean;
  sectionPermission: PermissionMode;
}

export type ApprovalStatus = "pending" | "approved" | "denied" | "expired" | "cancelled";
export interface AdminApproval {
  id: string;
  tool: string;
  args: Record<string, unknown>;
  risk: "medium" | "high";
  status: ApprovalStatus;
  createdAt: string;
  updatedAt: string;
  sessionId?: string;
  reason?: string;
}

export interface AdminCredential {
  id: string;
  name: string;
  label: string;
  username: string;
  domains: string[];
  hideUsername: boolean;
  lastUsedAt: string | null;
}
export interface AdminCredentialInput {
  name?: string;
  label?: string;
  username?: string;
  password?: string;
  domains?: string[];
  hideUsername?: boolean;
}

export class AdminApi {
  private token = "";

  setToken(token: string) {
    this.token = token;
  }

  private async loadToken() {
    const response = await fetch("/admin/token", {
      credentials: "same-origin",
      cache: "no-store",
      headers: { accept: "application/json" },
    });
    const body = await response.json().catch(() => ({}));
    if (!response.ok || typeof body.token !== "string") {
      throw new Error(body.error ?? "Sesi administrator berakhir. Muat ulang halaman lalu masuk lagi.");
    }
    this.token = body.token;
  }

  async request<T>(path: string, init: { method?: string; body?: unknown } = {}, retry = true): Promise<T> {
    if (!this.token) await this.loadToken();
    const response = await fetch(path, {
      method: init.method ?? "GET",
      cache: "no-store",
      headers: {
        authorization: `Bearer ${this.token}`,
        accept: "application/json",
        // Changes made here are attributed to "Toolsmith UI" in shared project notes.
        "x-toolsmith-actor": "Toolsmith UI",
        ...(init.body === undefined ? {} : { "content-type": "application/json" }),
      },
      body: init.body === undefined ? undefined : JSON.stringify(init.body),
    });
    if (response.status === 401 && retry) {
      // Token was rotated elsewhere (e.g. in Console): fetch it again once.
      this.token = "";
      return this.request<T>(path, init, false);
    }
    const body = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(body.error ?? `Permintaan gagal (HTTP ${response.status}).`);
    return body as T;
  }

  tools() {
    return this.request<{ tools: AdminTool[] }>("/api/tools").then((body) => body.tools);
  }
  setToolPermission(name: string, permission: PermissionMode | null) {
    return this.request<{ tool: AdminTool }>(`/api/tools/${encodeURIComponent(name)}`, { method: "PATCH", body: { permission } });
  }
  setToolExposed(name: string, exposed: boolean) {
    return this.request<{ tool: AdminTool }>(`/api/tools/${encodeURIComponent(name)}`, { method: "PATCH", body: { exposed } });
  }
  setSectionPermission(section: PermissionSection, permission: PermissionMode) {
    return this.request<{ tools: AdminTool[] }>(`/api/tools/sections/${section}/permission`, { method: "PATCH", body: { permission } });
  }
  setBulkPermission(names: string[], permission: Exclude<PermissionMode, "custom"> | null) {
    return this.request<{ tools: AdminTool[] }>("/api/tools/bulk", { method: "PATCH", body: { names, permission } }).then((body) => body.tools);
  }
  projects() {
    return this.request<{ projects: AdminProject[] }>("/api/projects");
  }

  project(id: string) {
    return this.request<AdminProjectDetail>("/api/projects/" + encodeURIComponent(id));
  }

  projectSkills(id: string) {
    return this.request<{ skills: AdminProjectSkill[] }>("/api/projects/" + encodeURIComponent(id) + "/skills");
  }

  // Skill library (shared by every agent through skill_list / skill_load).
  skills() { return this.request<{ skills: AdminSkill[]; root: string }>("/api/skills"); }
  skill(name: string) { return this.request<{ skill: AdminSkillDetail }>("/api/skills/" + encodeURIComponent(name)); }
  createSkill(input: { name: string; description: string; body: string }) { return this.request<{ skill: AdminSkill }>("/api/skills", { method: "POST", body: input }); }
  updateSkill(name: string, patch: { content?: string; enabledByDefault?: boolean }) { return this.request<{ skill: AdminSkillDetail }>("/api/skills/" + encodeURIComponent(name), { method: "PATCH", body: patch }); }
  deleteSkill(name: string) { return this.request<unknown>("/api/skills/" + encodeURIComponent(name), { method: "DELETE" }); }
  skillFile(name: string, path: string) { return this.request<{ file: AdminSkillFileContent }>("/api/skills/" + encodeURIComponent(name) + "/file?path=" + encodeURIComponent(path)); }
  discoverSkills(roots: string[] = []) { return this.request<{ skills: AdminDiscoveredSkill[] }>("/api/skills/discover" + (roots.length ? "?" + roots.map((r) => "root=" + encodeURIComponent(r)).join("&") : "")); }
  importSkills(paths: string[], overwrite = false) { return this.request<{ results: { path: string; ok: boolean; skill?: string; error?: string }[] }>("/api/skills/import", { method: "POST", body: { paths, overwrite } }); }
  uploadSkill(filename: string, data: string, overwrite = false) { return this.request<{ skill: AdminSkill }>("/api/skills/upload", { method: "POST", body: { filename, data, overwrite } }); }
  setProjectSkill(id: string, name: string, enabled: boolean | null) {
    return this.request<{ skill: AdminProjectSkill }>("/api/projects/" + encodeURIComponent(id) + "/skills/" + encodeURIComponent(name), { method: "PUT", body: { enabled } });
  }

  // Project Brain: decisions/knowledge and sync state (full sync setup lives in the Console).
  projectMemory(id: string, query = "") {
    return this.request<{ items: AdminBrainMemory[] }>(brainPath(id, "memory") + (query ? "?q=" + encodeURIComponent(query) : ""));
  }
  saveProjectMemory(id: string, input: { kind: AdminMemoryKind; id?: string; revision?: string; text: string | null }) {
    return this.request<{ id: string; revision: string }>(brainPath(id, "memory"), { method: "POST", body: input });
  }
  projectSync(id: string) {
    return this.request<AdminBrainStatus>(brainPath(id, "status"));
  }

  updateProjectSummary(id: string, summary: string) {
    return this.request<{ project: AdminProject }>("/api/projects/" + encodeURIComponent(id), { method: "PATCH", body: { summary } });
  }

  credentials() {
    return this.request<{ credentials: AdminCredential[]; encryptionConfigured: boolean }>("/api/credentials");
  }
  createCredential(input: AdminCredentialInput) {
    return this.request<{ credential: AdminCredential }>("/api/credentials", { method: "POST", body: input }).then((body) => body.credential);
  }
  updateCredential(id: string, input: AdminCredentialInput) {
    return this.request<{ credential: AdminCredential }>(`/api/credentials/${encodeURIComponent(id)}`, { method: "PATCH", body: input }).then((body) => body.credential);
  }
  deleteCredential(id: string) {
    return this.request(`/api/credentials/${encodeURIComponent(id)}`, { method: "DELETE" });
  }
  approvals() {
    return this.request<{ approvals: AdminApproval[] }>("/api/approvals").then((body) => body.approvals);
  }
  decide(id: string, decision: "approve" | "deny") {
    return this.request(`/api/approvals/${encodeURIComponent(id)}/${decision}`, { method: "POST" });
  }
  clearApprovals() {
    return this.request<{ approvals: AdminApproval[] }>("/api/approvals/clear", { method: "POST" }).then((body) => body.approvals);
  }
}

export const permissionLabels: Record<PermissionMode, string> = {
  always_allow: "Selalu izinkan",
  require_approval: "Perlu persetujuan",
  blocked: "Blokir",
  custom: "Kustom",
};

export const sectionLabels: Record<PermissionSection, { label: string; description: string }> = {
  read_only: { label: "Read-only", description: "Tool berisiko rendah yang hanya membaca." },
  edit_delete: { label: "Edit/Delete", description: "Tool yang dapat mengubah state, file, atau sistem." },
  other: { label: "Lainnya", description: "Tool terisolasi atau kategori risiko lain." },
};

export const categoryLabels: Record<string, string> = {
  system_diagnostics: "System & Diagnostics",
  desktop_automation: "Desktop & GUI Automation",
  browser_automation: "Browser Automation",
  files_search: "Files & Search",
  code_development: "Code Development & Debugging",
  terminal_execution: "Terminal & Execution",
  network_tunnels: "Network & Tunnels",
  agent_workflow: "Agent Workflow & Context",
  upstream: "Upstream MCP",
};

export const categoryDescriptions: Record<string, string> = {
  system_diagnostics: "Informasi host, hardware, dan kapabilitas sistem.",
  desktop_automation: "Kontrol aplikasi, jendela, mouse, keyboard, dan screenshot.",
  browser_automation: "Mengendalikan browser lewat Toolsmith Extension: tab, halaman, klik, ketik, dan screenshot.",
  files_search: "Membaca file serta mencari file dan konten.",
  code_development: "Mengedit kode, analisis sintaks, LSP, dan debugging.",
  terminal_execution: "Menjalankan perintah dan evaluasi kode.",
  network_tunnels: "Status dan pengelolaan Cloudflare Tunnel.",
  agent_workflow: "Task, todo, konteks, dan pengelolaan kemampuan agent.",
  upstream: "Tool dari server MCP upstream yang terhubung.",
  other: "Tool yang belum dikenali kategorinya.",
};

export function timeAgo(iso: string, now = Date.now()) {
  const seconds = Math.max(0, Math.round((now - Date.parse(iso)) / 1000));
  if (seconds < 45) return "baru saja";
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `${minutes} mnt lalu`;
  const hours = Math.round(minutes / 60);
  if (hours < 24) return `${hours} jam lalu`;
  return new Date(iso).toLocaleString("id-ID", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}

const brainPath = (id: string, action: string) => "/api/projects/" + encodeURIComponent(id) + "/brain/" + action;

export type AdminMemoryKind = "decision" | "knowledge";
export interface AdminBrainMemory { id: string; kind: AdminMemoryKind; content: string; revision: string; author: string; updated: string }
export type AdminBrainStatus =
  | { protocol: 1; mode: "local"; pending: number; conflicts: number }
  | {
      protocol: 1; mode: "hub" | "replica"; project: string; brain: string; replica: string;
      categories: string[]; endpoint: string | null; cursor: number; state: string; synced: string | null;
      pending: number; conflicts: number;
    };

export interface AdminProject {
  id: string;
  name: string;
  root: string;
  summary: string;
  summaryUpdatedBy: string | null;
  summaryUpdatedAt: string | null;
  lastAgent: string | null;
  lastActiveAt: string | null;
  openTodos: number;
  notes: number;
}

export interface AdminProjectNote {
  id: string;
  kind: "handoff" | "auto";
  agent: string;
  summary: string;
  done: string[];
  next: string[];
  files: string[];
  pinned: boolean;
  createdAt: string;
}

export interface AdminProjectDetail {
  project: AdminProject;
  notes: AdminProjectNote[];
  todos: { id: string; title: string; status: "pending" | "in_progress" | "completed"; updatedBy: string | null }[];
}

export interface AdminSkill { name: string; description: string; source: string; hasScripts: boolean; enabledByDefault: boolean; createdAt: string; updatedAt: string }
export interface AdminSkillDetail extends AdminSkill { path: string; content: string; files: { path: string; size: number; script: boolean }[] }
export interface AdminDiscoveredSkill { path: string; name: string; description: string; origin: string; imported: boolean; error?: string }
export interface AdminSkillFileContent { path: string; size: number; text?: string; binary?: boolean; truncated?: boolean }
export interface AdminProjectSkill { name: string; description: string; hasScripts: boolean; enabled: boolean; override: boolean | null; enabledByDefault: boolean }
