import { expect, test } from "bun:test";
import { homedir } from "node:os";
import { resolve } from "node:path";
import { parseFileLineRange, resolveWorkspacePath } from "../src/lib/workspace-path";

test("resolves relative paths from the configured workspace", () => {
  expect(resolveWorkspacePath("src/file.ts", "/workspace/project")).toBe("/workspace/project/src/file.ts");
});

test("preserves absolute paths rather than nesting them under the workspace", () => {
  expect(resolveWorkspacePath("/home/era/Documents/file.ts", "/workspace/project")).toBe("/home/era/Documents/file.ts");
});

test("expands home shorthand and the home directory itself", () => {
  expect(resolveWorkspacePath("~/Documents/file.ts", "/workspace/project")).toBe(resolve(homedir(), "Documents/file.ts"));
  expect(resolveWorkspacePath("~", "/workspace/project")).toBe(homedir());
});

test("rejects unsupported named-user home shorthand", () => {
  expect(() => resolveWorkspacePath("~someone/file.ts", "/workspace/project")).toThrow("Unsupported home-directory path");
});

test("parses single-line and inclusive line ranges from a read path", () => {
  expect(parseFileLineRange("src/file.ts:217-595")).toEqual({ path: "src/file.ts", range: { startLine: 217, endLine: 595 } });
  expect(parseFileLineRange("src/file.ts:217")).toEqual({ path: "src/file.ts", range: { startLine: 217, endLine: 217 } });
});

test("leaves ordinary paths unchanged and rejects invalid line ranges", () => {
  expect(parseFileLineRange("src/file.ts")).toEqual({ path: "src/file.ts", range: {} });
  expect(() => parseFileLineRange("src/file.ts:0-4")).toThrow("Invalid line range");
  expect(() => parseFileLineRange("src/file.ts:8-4")).toThrow("Invalid line range");
});
