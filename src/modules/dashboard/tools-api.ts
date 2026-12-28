import { getDashboardTools } from "./tools";
import { setToolExposed } from "../../control-plane/tools/exposure";
import { permissionModes, customRules, setSectionPermission, setToolPermission, resetSectionToolOverrides, getSectionPermissions, getSectionCustomRules, type PermissionMode, type PermissionSection } from "../../control-plane/tools/permissions";
import { isCustomPermissionRule, normalizeCustomPermissionRule } from "../../control-plane/tools/custom-rules";
import { validateCustomRuleFields } from "../../control-plane/tools/input-schema";

export async function handleToolsApi(request: Request, url: URL): Promise<Response | null> {
  const sectionPermissionMatch = url.pathname.match(
    /^\/api\/tools\/sections\/(read_only|edit_delete|other)\/permission$/,
  );
  if (sectionPermissionMatch && request.method === "PATCH") {
    try {
      const section = sectionPermissionMatch[1] as PermissionSection;
      const body = (await request.json()) as {
        permission?: unknown;
        customRule?: unknown;
      };
      if (!permissionModes.includes(body.permission as PermissionMode))
        throw new Error("Invalid permission mode");
      if (
        body.customRule !== undefined &&
        !(
          isCustomPermissionRule(body.customRule) ||
          (typeof body.customRule === "string" &&
            customRules.includes(body.customRule))
        )
      )
        throw new Error("Invalid custom permission rule");
      const tools = await getDashboardTools();
      if (body.customRule !== undefined) {
        const fieldError = validateCustomRuleFields(
          normalizeCustomPermissionRule(body.customRule),
          tools
            .filter((tool) => tool.section === section)
            .map((tool) => tool.name),
        );
        if (fieldError) throw new Error(fieldError);
      }
      setSectionPermission(
        section,
        body.permission as PermissionMode,
        body.customRule === undefined
          ? undefined
          : normalizeCustomPermissionRule(body.customRule),
      );
      resetSectionToolOverrides(section, tools);
      return Response.json(
        {
          tools: await getDashboardTools(),
          sectionPermissions: getSectionPermissions(),
          sectionCustomRules: getSectionCustomRules(),
        },
        { headers: { "cache-control": "no-store" } },
      );
    } catch (error) {
      return Response.json(
        {
          error:
            error instanceof Error
              ? error.message
              : "Unable to update section permission",
        },
        { status: 400 },
      );
    }
  }

  // Bulk change, e.g. every tool in one category: { names, permission }
  // where permission null clears the overrides (back to default/section).
  if (url.pathname === "/api/tools/bulk" && request.method === "PATCH") {
    try {
      // Many tools at once, e.g. a whole category: their permission, whether they are exposed, or both.
      const body = (await request.json()) as { names?: unknown; permission?: unknown; exposed?: unknown };
      if (!Array.isArray(body.names) || !body.names.length || body.names.length > 500 || !body.names.every((name) => typeof name === "string"))
        throw new Error("names must be a non-empty array of tool names");
      if (body.permission === undefined && body.exposed === undefined) throw new Error("No tool setting provided");
      if (body.permission !== undefined && body.permission !== null && (body.permission === "custom" || !permissionModes.includes(body.permission as PermissionMode)))
        throw new Error("permission must be always_allow, require_approval, blocked, or null");
      if (body.exposed !== undefined && typeof body.exposed !== "boolean") throw new Error("exposed must be a boolean");
      const known = new Set((await getDashboardTools()).map((tool) => tool.name));
      const unknown = (body.names as string[]).filter((name) => !known.has(name));
      if (unknown.length) return Response.json({ error: `Unknown tool: ${unknown.join(", ")}` }, { status: 404 });
      for (const name of new Set(body.names as string[])) {
        if (body.exposed !== undefined) setToolExposed(name, body.exposed as boolean);
        if (body.permission !== undefined) setToolPermission(name, body.permission as PermissionMode | null);
      }
      return Response.json({ tools: await getDashboardTools() }, { headers: { "cache-control": "no-store" } });
    } catch (error) {
      return Response.json({ error: error instanceof Error ? error.message : "Unable to update tools" }, { status: 400 });
    }
  }

  const toolMatch = url.pathname.match(/^\/api\/tools\/(.+)$/);
  if (toolMatch && request.method === "PATCH") {
    try {
      const name = decodeURIComponent(toolMatch[1]);
      const currentTools = await getDashboardTools();
      if (!currentTools.some((item) => item.name === name))
        return Response.json({ error: "Unknown tool" }, { status: 404 });
      const body = (await request.json()) as {
        exposed?: unknown;
        permission?: unknown;
        customRule?: unknown;
      };
      if (body.exposed !== undefined) {
        if (typeof body.exposed !== "boolean")
          throw new Error("exposed must be a boolean");
        setToolExposed(name, body.exposed);
      }
      if (body.permission !== undefined || body.customRule !== undefined) {
        if (
          body.permission !== undefined &&
          body.permission !== null &&
          !permissionModes.includes(body.permission as PermissionMode)
        )
          throw new Error("Invalid permission mode");
        if (
          body.customRule !== undefined &&
          !(
            isCustomPermissionRule(body.customRule) ||
            (typeof body.customRule === "string" &&
              customRules.includes(body.customRule))
          )
        )
          throw new Error("Invalid custom permission rule");
        if (body.customRule !== undefined) {
          const fieldError = validateCustomRuleFields(
            normalizeCustomPermissionRule(body.customRule),
            [name],
          );
          if (fieldError) throw new Error(fieldError);
        }
        setToolPermission(
          name,
          body.permission as PermissionMode | null,
          body.customRule === undefined
            ? undefined
            : normalizeCustomPermissionRule(body.customRule),
        );
      }
      if (
        body.exposed === undefined &&
        body.permission === undefined &&
        body.customRule === undefined
      )
        throw new Error("No tool setting provided");
      const tool = (await getDashboardTools()).find(
        (item) => item.name === name,
      );
      return Response.json(
        { tool },
        { headers: { "cache-control": "no-store" } },
      );
    } catch (error) {
      return Response.json(
        {
          error:
            error instanceof Error
              ? error.message
              : "Unable to update tool settings",
        },
        { status: 400 },
      );
    }
  }
  if (url.pathname === "/api/tools" && request.method === "GET") {
    return Response.json(
      { tools: await getDashboardTools() },
      { headers: { "cache-control": "no-store" } },
    );
  }

  return null;
}
