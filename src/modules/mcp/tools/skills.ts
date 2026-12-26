import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { z } from "zod";
import { config } from "../../../lib/config";
import { agentName } from "../../projects/agent";
import { ensureProject, recordContextAction } from "../../projects/store";
import { getSkill, readSkillFile, skillsForProject } from "../../skills/store";
import { registerExposedTool } from "./register";
import { errorResult, result } from "./shared";

const readOnce = { readOnlyHint: true, destructiveHint: false, idempotentHint: true, openWorldHint: false } as const;
const pathArg = z.string().optional().describe("Any path inside the project, to use that project's skill settings. Omit to use the workspace folder.");
const errorMessage = (error: unknown) => (error instanceof Error ? error.message : String(error));

/**
 * Skills installed once in Toolsmith, offered to every agent. The list is
 * names and descriptions only; the full instructions load on demand.
 */
export function registerSkillTools(server: McpServer) {
  const projectFor = (path?: string) => ensureProject(path?.trim() ? path : config.defaultCwd, agentName(server));

  registerExposedTool(server, "skill_list", {
    description:
      "List the skills available for this project: reusable instructions (SKILL.md) the user installed in Toolsmith, shared by every agent. " +
      "Returns names and descriptions only. When a task matches a skill's description, call skill_load before doing the task.",
    inputSchema: { path: pathArg },
    annotations: readOnce,
  }, async ({ path }) => {
    try {
      const project = projectFor(path);
      const list = skillsForProject(project.id).filter((s) => s.enabled);
      return result({
        project: project.name,
        skills: list.map((s) => ({ name: s.name, description: s.description, hasScripts: s.hasScripts })),
        ...(list.length ? {} : { hint: "Belum ada skill aktif untuk proyek ini. Skill dikelola di Toolsmith Console." }),
      });
    } catch (error) {
      return errorResult(errorMessage(error));
    }
  });

  registerExposedTool(server, "skill_load", {
    description:
      "Load a skill's full instructions (SKILL.md) and its file list, or one file of the skill (references, templates, scripts) with `file`. " +
      "Follow the instructions for the matching task. Scripts are only listed and readable here: Toolsmith never runs them; if a skill says to " +
      "run one, use `bash` with the skill's `dir`, which keeps its normal permission rules.",
    inputSchema: {
      name: z.string().min(1).max(64).describe("Skill name from skill_list."),
      file: z.string().max(500).optional().describe("A file inside the skill, e.g. reference/forms.md. Omit for SKILL.md."),
      path: pathArg,
    },
    annotations: readOnce,
  }, async ({ name, file, path }, extra) => {
    try {
      const project = projectFor(path);
      const view = skillsForProject(project.id).find((s) => s.name === name);
      if (!view) throw new Error(`Skill "${name}" tidak ada. Pakai skill_list untuk melihat skill yang tersedia.`);
      if (!view.enabled) throw new Error(`Skill "${name}" dinonaktifkan untuk proyek ini.`);
      if (file && file !== "SKILL.md") return result({ skill: name, file: readSkillFile(name, file) });
      const skill = getSkill(name);
      recordContextAction(project.id, agentName(server), "skill_load", name, extra.sessionId);
      return result({
        skill: skill.name,
        description: skill.description,
        dir: skill.path,
        instructions: skill.content,
        files: skill.files.filter((f) => f.path !== "SKILL.md").map((f) => ({ path: f.path, size: f.size, script: f.script })),
      });
    } catch (error) {
      return errorResult(errorMessage(error));
    }
  });
}
