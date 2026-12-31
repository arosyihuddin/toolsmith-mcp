import { eq } from "drizzle-orm";
import { db } from "../db";
import { toolConfigs, toolPermissionGroups } from "../db/schema";
import {
  legacyCustomRules, normalizeCustomPermissionRule, serializeCustomPermissionRule,
  type CustomPermissionRule,
} from "./custom-rules";

export const permissionModes = ["always_allow", "require_approval", "blocked", "custom"] as const;
export type PermissionMode = typeof permissionModes[number];
export type PermissionSection = "read_only" | "edit_delete" | "other";
export { legacyCustomRules as customRules };
export type { CustomPermissionRule } from "./custom-rules";

/**
 * Per-tool defaults that win over the section policy while the tool has no
 * explicit override. These are harmless agent-bookkeeping tools that would
 * otherwise ask for approval on every call. An explicit override (including
 * "require_approval") still takes precedence; clearing it returns here.
 */
export const defaultToolPermissions: Readonly<Record<string, PermissionMode>> = Object.freeze({
  todo: "always_allow",
  wait: "always_allow",
  context_notes: "always_allow",
  project_list: "always_allow",
  project_context: "always_allow",
  project_memory: "always_allow",
  project_search: "always_allow",
  project_summary: "always_allow",
  project_handoff: "always_allow",
  project_todo: "always_allow",
  skill_list: "always_allow",
  skill_load: "always_allow",
  brave_container_list: "always_allow",
  brave_container_new_tab: "always_allow",
  keyboard_type: "always_allow",
  keyboard_shortcut: "always_allow",
  mouse_move: "always_allow",
  mouse_click: "always_allow",
  mouse_scroll: "always_allow",
});

/**
 * Browser automation runs in the user's own browser, which shows every
 * action (frame, cursor, activity log) and lets the user take over a tab
 * with one click, so it is allowed by default. Credentials stay
 * domain-locked and are never shown to the model.
 */
const BROWSER_TOOL_PREFIX = "browser_";

/**
 * Tools that always ask, whatever the defaults, section policy or
 * per-tool override say (only "blocked" goes further). Sending a file
 * from this machine to a website is never automatic.
 */
export const ALWAYS_ASK_TOOLS: ReadonlySet<string> = new Set(["browser_upload_file"]);

export function defaultPermissionForTool(name: string): PermissionMode | null {
  if (ALWAYS_ASK_TOOLS.has(name)) return "require_approval";
  if (Object.hasOwn(defaultToolPermissions, name)) return defaultToolPermissions[name];
  if (name.startsWith(BROWSER_TOOL_PREFIX)) return "always_allow";
  return null;
}

export function permissionSectionForRisk(risk: string): PermissionSection {
  if (risk === "low") return "read_only";
  if (risk === "isolated") return "other";
  return "edit_delete";
}
function now() { return new Date().toISOString(); }

export function getSectionPermissions(): Record<PermissionSection, PermissionMode> {
  const rows = db.select().from(toolPermissionGroups).all();
  const values = new Map(rows.map((row) => [row.section, row.permission]));
  return { read_only: validMode(values.get("read_only"), "always_allow"), edit_delete: validMode(values.get("edit_delete"), "require_approval"), other: validMode(values.get("other"), "require_approval") };
}
export function getSectionCustomRules(): Record<PermissionSection, CustomPermissionRule> {
  const rows = db.select().from(toolPermissionGroups).all();
  const values = new Map(rows.map((row) => [row.section, row.customRule]));
  return {
    read_only: normalizeCustomPermissionRule(values.get("read_only")),
    edit_delete: normalizeCustomPermissionRule(values.get("edit_delete")),
    other: normalizeCustomPermissionRule(values.get("other")),
  };
}
function validMode(value: string | undefined | null, fallback: PermissionMode): PermissionMode {
  return ["always_allow", "require_approval", "blocked", "custom"].includes(value ?? "") ? value as PermissionMode : fallback;
}
export function getToolPermission(name: string, risk: string) {
  const section = permissionSectionForRisk(risk);
  const row = db.select({ permissionOverride: toolConfigs.permissionOverride, customRule: toolConfigs.customRule })
    .from(toolConfigs).where(eq(toolConfigs.toolName, name)).get();
  const override = validMode(row?.permissionOverride, "custom");
  const hasOverride = !!row?.permissionOverride && ["always_allow", "require_approval", "blocked", "custom"].includes(row.permissionOverride);
  const sectionPermission = getSectionPermissions()[section];
  const sectionCustomRule = getSectionCustomRules()[section];
  const defaultPermission = defaultPermissionForTool(name);
  const chosen = hasOverride ? override : defaultPermission ?? sectionPermission;
  const permission: PermissionMode = ALWAYS_ASK_TOOLS.has(name) && chosen !== "blocked" ? "require_approval" : chosen;
  const customRule = hasOverride && override === "custom" ? normalizeCustomPermissionRule(row?.customRule) : sectionCustomRule;
  return { section, permission, permissionOverride: hasOverride ? override : null, defaultPermission, sectionPermission, customRule, sectionCustomRule, alwaysAsk: ALWAYS_ASK_TOOLS.has(name) };
}
export function setToolPermission(name: string, permission: PermissionMode | null, customRule?: CustomPermissionRule) {
  const timestamp = now();
  db.insert(toolConfigs).values({
    toolName: name, exposed: true, permissionOverride: permission,
    customRule: customRule ? serializeCustomPermissionRule(customRule) : serializeCustomPermissionRule(normalizeCustomPermissionRule("approval")),
    createdAt: timestamp, updatedAt: timestamp,
  }).onConflictDoUpdate({
    target: toolConfigs.toolName,
    set: { permissionOverride: permission, ...(customRule ? { customRule: serializeCustomPermissionRule(customRule) } : {}), updatedAt: timestamp },
  }).run();
}
export function setSectionPermission(section: PermissionSection, permission: PermissionMode, customRule?: CustomPermissionRule) {
  const timestamp = now();
  const rule = customRule ? serializeCustomPermissionRule(customRule) : serializeCustomPermissionRule(normalizeCustomPermissionRule("approval"));
  db.insert(toolPermissionGroups).values({ section, permission, customRule: rule, updatedAt: timestamp })
    .onConflictDoUpdate({ target: toolPermissionGroups.section, set: { permission, ...(customRule ? { customRule: rule } : {}), updatedAt: timestamp } }).run();
}
export function resetSectionToolOverrides(section: PermissionSection, tools: Array<{ name: string; risk: string }>) {
  const timestamp = now();
  for (const tool of tools) {
    if (permissionSectionForRisk(tool.risk) !== section) continue;
    db.update(toolConfigs).set({ permissionOverride: null, updatedAt: timestamp }).where(eq(toolConfigs.toolName, tool.name)).run();
  }
}
