import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bashFolder, leadingCd } from "../src/modules/mcp/tools/session-folder";

const root = mkdtempSync(join(tmpdir(), "folder-"));
const [a, b, spaced] = ["a", "b", "with space"].map((name) => (mkdirSync(join(root, name)), join(root, name)));
const chat = (id: string, sessionId: string = crypto.randomUUID()) => ({ sessionId, _meta: { "openai/session": id } });
const run = (command: string, extra: object, workdir?: string) => bashFolder({ command, workdir }, extra, root);

test("each conversation keeps its own folder across new MCP sessions", () => {
  expect(run("ls", chat("one")).chosen).toBe(false);
  expect(run(`cd ${a} && ls`, chat("one")).effective).toBe(a);
  run(`cd ${b}`, chat("two"));
  expect(run("ls", chat("one")).start).toBe(a);
  expect(run("ls", chat("two")).start).toBe(b);
  expect(run("cd ../b && ls", chat("one")).effective).toBe(b);
  expect(run("ls", chat("one")).start).toBe(b);
});

test("workdir and non-leading cd do not move the conversation", () => {
  run(`cd ${a}`, chat("three"));
  expect(run("ls", chat("three"), b).effective).toBe(b);
  run(`(cd ${b} && ls)`, chat("three"));
  run(`ls && cd ${b}`, chat("three"));
  expect(run("ls", chat("three")).start).toBe(a);
  expect(() => run("ls", chat("three"), join(root, "missing"))).toThrow();
});

test("quoted paths work, dynamic ones are ignored, removed folders are forgotten", () => {
  expect(leadingCd(`cd "${spaced}" && ls`, root)).toBe(spaced);
  expect(leadingCd("cd $HOME && ls", root)).toBeUndefined();
  run(`cd "${spaced}"`, chat("four"));
  rmSync(spaced, { recursive: true });
  expect(run("ls", chat("four")).start).toBe(root);
});
