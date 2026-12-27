import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
import {
  createProject,
  ensureProject,
  findProjectForPath,
  listActivity,
  recordToolActivity,
} from "../src/modules/projects/store";

test("a parent registration cannot absorb a nested checkout through a symlink", () => {
  const root = mkdtempSync(join(tmpdir(), "brain-root-"));
  const child = join(root, "nested");
  const alias = join(root, "link");
  mkdirSync(join(child, ".git"), { recursive: true });
  symlinkSync(child, alias);
  const parent = createProject({ root });
  expect(findProjectForPath(alias)).toBeNull();
  const project = ensureProject(child, "A");
  expect(project.id).not.toBe(parent.id);
  expect(ensureProject(join(alias, "new.ts"), "B").id).toBe(project.id);
  recordToolActivity({
    tool: "write",
    readOnly: false,
    args: { path: join(alias, "new.ts") },
    defaultCwd: root,
    agent: "B",
  });
  expect(listActivity(parent.id)).toHaveLength(0);
  expect(listActivity(project.id)[0]?.path).toBe("new.ts");
});

test("old handoffs that name files in a nested checkout are held for manual review", async () => {
  const { addNote } = await import("../src/modules/projects/store");
  const { inventory, writeMemory, search } = await import("../src/modules/brain/local");
  const root = mkdtempSync(join(tmpdir(), "brain-legacy-"));
  const parent = createProject({ root });
  const note = addNote(parent.id, { summary: "ambiguous", files: ["nested/app.ts"] }, "A");
  const child = join(root, "nested");
  mkdirSync(join(child, ".git"), { recursive: true });
  const nested = ensureProject(child, "A");
  expect(inventory(parent.id, ["handoff"]).blocked).toEqual(["handoff:" + note.id]);
  const data = { kind: "decision" as const, text: "old" };
  const saved = writeMemory(parent.id, data, "A");
  writeMemory(parent.id, { ...data, ...saved, text: "new" }, "B");
  expect(() => writeMemory(parent.id, { ...data, ...saved, text: "stale" }, "A")).toThrow("Versi");
  expect(search(parent.id, "new")).toHaveLength(1);
  expect(search(nested.id, "new")).toHaveLength(0);
});
