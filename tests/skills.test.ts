import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { deflateRawSync } from "node:zlib";
import { Client } from "@modelcontextprotocol/sdk/client/index";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp";
import { createProject } from "../src/modules/projects/store";
import {
  discoverSkills, getSkill, installFromFolder, installFromZip, parseSkillMd, readSkillFile, setProjectSkill, skillsForProject,
} from "../src/modules/skills/store";

/** Build a zip (deflate) in memory, for tests. */
function zip(files: Record<string, string>): Buffer {
  const locals: Buffer[] = [];
  const centrals: Buffer[] = [];
  let offset = 0;
  for (const [name, text] of Object.entries(files)) {
    const data = Buffer.from(text);
    const packed = deflateRawSync(data);
    const nameBuf = Buffer.from(name);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0); local.writeUInt16LE(20, 4); local.writeUInt16LE(8, 8);
    local.writeUInt32LE(packed.length, 18); local.writeUInt32LE(data.length, 22); local.writeUInt16LE(nameBuf.length, 26);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0); central.writeUInt16LE(20, 4); central.writeUInt16LE(20, 6); central.writeUInt16LE(8, 10);
    central.writeUInt32LE(packed.length, 20); central.writeUInt32LE(data.length, 24); central.writeUInt16LE(nameBuf.length, 28);
    central.writeUInt32LE(offset, 42);
    locals.push(local, nameBuf, packed);
    centrals.push(central, nameBuf);
    offset += 30 + nameBuf.length + packed.length;
  }
  const dir = Buffer.concat(centrals);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0); end.writeUInt16LE(Object.keys(files).length, 8); end.writeUInt16LE(Object.keys(files).length, 10);
  end.writeUInt32LE(dir.length, 12); end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, dir, end]);
}

const md = (name: string, description: string, body = "Langkah-langkah.") => `---\nname: ${name}\ndescription: ${description}\n---\n\n${body}\n`;

describe("skill store", () => {
  test("parses frontmatter, including folded descriptions", () => {
    expect(parseSkillMd(md("Laporan Mingguan", "Buat laporan."))).toMatchObject({ name: "laporan-mingguan", description: "Buat laporan." });
    expect(parseSkillMd("---\nname: x\ndescription: >\n  baris satu\n  baris dua\n---\nisi").description).toBe("baris satu baris dua");
    expect(() => parseSkillMd("tanpa frontmatter")).toThrow(/frontmatter/);
  });

  test("installs a folder copy, flags scripts, skips symlinks", () => {
    const src = mkdtempSync(join(tmpdir(), "ts-skill-src-"));
    writeFileSync(join(src, "SKILL.md"), md("pdf-tools", "Kerja dengan PDF."));
    mkdirSync(join(src, "scripts"));
    writeFileSync(join(src, "scripts", "fill.py"), "print(1)\n");
    writeFileSync(join(src, "reference.md"), "# Ref\n");
    symlinkSync("/etc/passwd", join(src, "passwd-link"));
    const row = installFromFolder(src, { source: "import:" + src });
    expect(row).toMatchObject({ name: "pdf-tools", hasScripts: true, enabledByDefault: true });
    const skill = getSkill("pdf-tools");
    expect(skill.files.map((f) => f.path)).toEqual(["SKILL.md", "reference.md", "scripts/fill.py"]);
    expect(existsSync(join(skill.path, "passwd-link"))).toBe(false);
    expect(readSkillFile("pdf-tools", "reference.md").text).toBe("# Ref\n");
    expect(() => readSkillFile("pdf-tools", "../../control-plane.db")).toThrow(/tidak valid/);
    expect(() => installFromFolder(src, { source: "x" })).toThrow(/sudah ada/);
  });

  test("imports a zip / .skill (one folder inside) and rejects unsafe archives", () => {
    const row = installFromZip(zip({ "notulen/SKILL.md": md("notulen", "Tulis notulen rapat."), "notulen/template.md": "## Agenda\n" }), "notulen.skill");
    expect(row.source).toBe("upload:notulen.skill");
    expect(getSkill("notulen").files.map((f) => f.path)).toEqual(["SKILL.md", "template.md"]);
    expect(() => installFromZip(zip({ "SKILL.md": md("jahat", "x"), "../../evil.sh": "rm -rf /" }), "evil.zip")).toThrow(/tidak aman/);
    expect(() => installFromZip(zip({ "a.md": "x" }), "kosong.zip")).toThrow(/tepat satu SKILL.md/);
    expect(() => installFromZip(Buffer.from("bukan zip"), "x.zip")).toThrow(/zip/);
  });

  test("project overrides and discovery", () => {
    const dir = mkdtempSync(join(tmpdir(), "ts-skill-project-"));
    const project = createProject({ root: dir });
    expect(skillsForProject(project.id).find((s) => s.name === "notulen")!.enabled).toBe(true);
    setProjectSkill(project.id, "notulen", false);
    expect(skillsForProject(project.id).find((s) => s.name === "notulen")).toMatchObject({ enabled: false, override: false });
    setProjectSkill(project.id, "notulen", null);
    expect(skillsForProject(project.id).find((s) => s.name === "notulen")!.override).toBeNull();

    const extra = mkdtempSync(join(tmpdir(), "ts-skill-discover-"));
    mkdirSync(join(extra, "grup", "ringkas"), { recursive: true });
    writeFileSync(join(extra, "grup", "ringkas", "SKILL.md"), md("ringkas", "Ringkas dokumen."));
    const found = discoverSkills([extra]).filter((s) => s.path.startsWith(extra));
    expect(found).toEqual([expect.objectContaining({ name: "ringkas", imported: false, origin: "Folder" })]);
  });
});

// ---- agents use skills through MCP ------------------------------------------
const root = join(import.meta.dir, "..");
const port = 3109;
const base = `http://127.0.0.1:${port}`;
const token = "test-skills-token";
const repo = mkdtempSync(join(tmpdir(), "ts-skill-repo-"));
const dataDir = mkdtempSync(join(tmpdir(), "ts-skill-data-"));
let serverProcess: ReturnType<typeof Bun.spawn>;
mkdirSync(join(repo, ".git"));

const api = (path: string, init: RequestInit = {}) =>
  fetch(base + path, { ...init, headers: { authorization: "Bearer " + token, "content-type": "application/json", ...(init.headers ?? {}) } });

async function agent(name: string) {
  const c = new Client({ name, version: "1.0.0" });
  await c.connect(new StreamableHTTPClientTransport(new URL(base + "/mcp"), { requestInit: { headers: { authorization: "Bearer " + token } } }));
  return {
    close: () => c.close(),
    call: async (tool: string, args: Record<string, unknown>) => {
      const r = await c.callTool({ name: tool, arguments: args });
      const text = (r.content as { text: string }[])[0]!.text;
      return { error: Boolean(r.isError), data: r.isError ? text : JSON.parse(text) };
    },
  };
}

beforeAll(async () => {
  serverProcess = Bun.spawn(["bun", "run", "src/index.ts"], {
    cwd: root,
    env: {
      ...process.env, NODE_ENV: "test", MCP_TRANSPORT: "http", TOOLSMITH_DEFAULT_CWD: repo, TOOLSMITH_DATA_DIR: dataDir,
      MCP_HTTP_HOST: "127.0.0.1", MCP_HTTP_PORT: String(port), MCP_HTTP_PATH: "/mcp", TOOLSMITH_API_TOKEN: token,
    },
    stdout: "ignore", stderr: "ignore",
  });
  for (let i = 0; i < 200; i++) {
    try { await fetch(base + "/api/skills", { headers: { authorization: "Bearer " + token } }); return; } catch { await Bun.sleep(100); }
  }
  throw new Error("server did not start");
}, 30_000);

afterAll(async () => {
  serverProcess.kill("SIGTERM");
  await serverProcess.exited;
});

describe("skills over MCP and the dashboard API", () => {
  test("upload once, every agent lists and loads it; per-project disable is respected", async () => {
    const upload = await api("/api/skills/upload", {
      method: "POST",
      body: JSON.stringify({ filename: "rilis.skill", data: zip({ "rilis/SKILL.md": md("rilis", "Langkah rilis versi baru.", "1. Naikkan versi.\n2. Tag."), "rilis/scripts/tag.sh": "git tag\n" }).toString("base64") }),
    });
    expect(upload.status).toBe(201);
    const created = await api("/api/skills", { method: "POST", body: JSON.stringify({ name: "Gaya Commit", description: "Format pesan commit tim.", body: "Pakai feat:/fix:." }) });
    expect(created.status).toBe(201);

    const claude = await agent("claude-code");
    const list = await claude.call("skill_list", {});
    expect(list.data.skills.map((s: { name: string }) => s.name).sort()).toEqual(["gaya-commit", "rilis"]);
    const ctx = await claude.call("project_context", {});
    expect(ctx.data.skills.map((s: { name: string }) => s.name).sort()).toEqual(["gaya-commit", "rilis"]);
    const loaded = await claude.call("skill_load", { name: "rilis" });
    expect(loaded.data.instructions).toContain("Naikkan versi");
    expect(loaded.data.files).toEqual([{ path: "scripts/tag.sh", size: 8, script: true }]);
    const file = await claude.call("skill_load", { name: "rilis", file: "scripts/tag.sh" });
    expect(file.data.file.text).toBe("git tag\n");
    await claude.close();

    // Disable "rilis" for this project from the console; another agent no longer gets it.
    const project = (await (await api("/api/projects")).json() as { projects: { id: string; root: string }[] }).projects.find((p) => p.root === repo)!;
    expect((await api(`/api/projects/${project.id}/skills/rilis`, { method: "PUT", body: JSON.stringify({ enabled: false }) })).status).toBe(200);
    const codex = await agent("codex-mcp-client");
    expect((await codex.call("skill_list", {})).data.skills.map((s: { name: string }) => s.name)).toEqual(["gaya-commit"]);
    const blocked = await codex.call("skill_load", { name: "rilis" });
    expect(blocked.error).toBe(true);
    expect(blocked.data).toContain("dinonaktifkan");
    await codex.close();
  }, 30_000);

  test("edit SKILL.md, default toggle, delete; tools allowed by default", async () => {
    const detail = await (await api("/api/skills/gaya-commit")).json() as { skill: { content: string } };
    const next = detail.skill.content.replace("Format pesan commit tim.", "Format commit: feat/fix/chore.");
    const patched = await (await api("/api/skills/gaya-commit", { method: "PATCH", body: JSON.stringify({ content: next, enabledByDefault: false }) })).json() as { skill: { description: string; enabledByDefault: boolean } };
    expect(patched.skill).toMatchObject({ description: "Format commit: feat/fix/chore.", enabledByDefault: false });
    const renamed = await api("/api/skills/gaya-commit", { method: "PATCH", body: JSON.stringify({ content: next.replace("name: gaya-commit", "name: lain") }) });
    expect(renamed.status).toBe(400);
    expect((await api("/api/skills/gaya-commit", { method: "DELETE" })).status).toBe(204);
    expect((await api("/api/skills/gaya-commit")).status).toBe(404);
    expect((await fetch(base + "/api/skills")).status).toBe(401);

    const tools = await (await api("/api/tools")).json() as { tools: { name: string; permission: string }[] };
    for (const name of ["skill_list", "skill_load"]) expect(tools.tools.find((t) => t.name === name)?.permission).toBe("always_allow");
  });
});
