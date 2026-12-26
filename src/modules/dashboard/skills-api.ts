import {
  createSkill, deleteSkill, discoverSkills, getSkill, installFromFolder, installFromZip, listSkills, readSkillFile,
  setProjectSkill, setSkillDefault, SkillError, skillsForProject, skillsRoot, updateSkillMd,
} from "../skills/store";

const noStore = { "cache-control": "no-store" };
const NAME = "[a-z0-9][a-z0-9._-]{0,63}";
const ID = "[0-9a-f-]{36}";
const MAX_UPLOAD_BASE64 = 28 * 1024 * 1024;

async function body(request: Request): Promise<Record<string, unknown>> {
  try {
    const value = await request.json();
    return value && typeof value === "object" ? value as Record<string, unknown> : {};
  } catch {
    throw new SkillError("Body JSON tidak valid.");
  }
}

/**
 * GET/POST          /api/skills                     list / create
 * GET               /api/skills/discover            skills found in common agent folders
 * POST              /api/skills/import              { paths[], overwrite? } copy folders in
 * POST              /api/skills/upload              { filename, data (base64 zip/.skill), overwrite? }
 * GET/PATCH/DELETE  /api/skills/:name               detail / { content?, enabledByDefault? } / delete
 * GET               /api/skills/:name/file?path=    one file of the skill
 * GET               /api/projects/:id/skills        effective skills for a project
 * PUT               /api/projects/:id/skills/:name  { enabled: true | false | null (follow default) }
 */
export async function handleSkillsApi(request: Request, url: URL): Promise<Response | null> {
  const path = url.pathname;
  const projectSkillsMatch = new RegExp(`^/api/projects/(${ID})/skills(?:/(${NAME}))?$`).exec(path);
  if (!path.startsWith("/api/skills") && !projectSkillsMatch) return null;
  const method = request.method;
  const json = (data: unknown, status = 200) => Response.json(data, { status, headers: noStore });
  try {
    if (projectSkillsMatch) {
      const [, projectId, name] = projectSkillsMatch;
      if (!name) {
        if (method !== "GET") return json({ error: "Method not allowed" }, 405);
        return json({ skills: skillsForProject(projectId!) });
      }
      if (method !== "PUT") return json({ error: "Method not allowed" }, 405);
      const input = await body(request);
      const enabled = input.enabled === null || input.enabled === undefined ? null : Boolean(input.enabled);
      return json({ skill: setProjectSkill(projectId!, name, enabled) });
    }
    if (path === "/api/skills") {
      if (method === "GET") return json({ skills: listSkills(), root: skillsRoot() });
      if (method === "POST") {
        const input = await body(request);
        return json({ skill: createSkill({ name: String(input.name ?? ""), description: String(input.description ?? ""), body: String(input.body ?? "") }) }, 201);
      }
      return json({ error: "Method not allowed" }, 405);
    }
    if (path === "/api/skills/discover") {
      if (method !== "GET") return json({ error: "Method not allowed" }, 405);
      const extra = url.searchParams.getAll("root").filter(Boolean).slice(0, 5);
      return json({ skills: discoverSkills(extra) });
    }
    if (path === "/api/skills/import") {
      if (method !== "POST") return json({ error: "Method not allowed" }, 405);
      const input = await body(request);
      const paths = Array.isArray(input.paths) ? input.paths.map(String).slice(0, 100) : [];
      if (!paths.length) throw new SkillError("Pilih minimal satu folder skill.");
      const results = paths.map((folder) => {
        try {
          const skill = installFromFolder(folder, { source: "import:" + folder, overwrite: Boolean(input.overwrite) });
          return { path: folder, ok: true, skill: skill.name };
        } catch (error) {
          return { path: folder, ok: false, error: error instanceof Error ? error.message : String(error) };
        }
      });
      return json({ results });
    }
    if (path === "/api/skills/upload") {
      if (method !== "POST") return json({ error: "Method not allowed" }, 405);
      const input = await body(request);
      const data = String(input.data ?? "");
      if (!data) throw new SkillError("File kosong.");
      if (data.length > MAX_UPLOAD_BASE64) throw new SkillError("File terlalu besar (maks 20 MB).");
      const skill = installFromZip(Buffer.from(data, "base64"), String(input.filename ?? "skill.zip"), Boolean(input.overwrite));
      return json({ skill }, 201);
    }
    let m = new RegExp(`^/api/skills/(${NAME})$`).exec(path);
    if (m) {
      const name = m[1]!;
      if (method === "GET") return json({ skill: getSkill(name) });
      if (method === "PATCH") {
        const input = await body(request);
        if (typeof input.content === "string") updateSkillMd(name, input.content);
        if (input.enabledByDefault !== undefined) setSkillDefault(name, Boolean(input.enabledByDefault));
        return json({ skill: getSkill(name) });
      }
      if (method === "DELETE") {
        deleteSkill(name);
        return new Response(null, { status: 204 });
      }
      return json({ error: "Method not allowed" }, 405);
    }
    m = new RegExp(`^/api/skills/(${NAME})/file$`).exec(path);
    if (m) {
      if (method !== "GET") return json({ error: "Method not allowed" }, 405);
      const file = url.searchParams.get("path") ?? "";
      if (!file) throw new SkillError("Parameter path wajib diisi.");
      return json({ file: readSkillFile(m[1]!, file) });
    }
    return json({ error: "Not found" }, 404);
  } catch (error) {
    if (error instanceof SkillError) return json({ error: error.message }, error.status);
    throw error;
  }
}
