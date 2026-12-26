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
