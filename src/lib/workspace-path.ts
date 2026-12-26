import { homedir } from "node:os";
import { isAbsolute, resolve } from "node:path";

export interface FileLineRange {
  startLine?: number;
  endLine?: number;
}

/** Resolve a user-supplied path consistently against the configured workspace. */
export function resolveWorkspacePath(input: string | undefined, cwd: string): string {
  const base = resolve(cwd);
  const value = input === undefined || input === "" ? "." : input;

  let expanded = value;
  if (value === "~") expanded = homedir();
  else if (value.startsWith("~/")) expanded = resolve(homedir(), value.slice(2));
  else if (value.startsWith("~")) {
    throw new Error("Unsupported home-directory path. Use '~' or '~/…'.");
  }

  return isAbsolute(expanded) ? resolve(expanded) : resolve(base, expanded);
}

/** Accept the conventional file.ts:START-END suffix on read paths. */
export function parseFileLineRange(path: string): { path: string; range: FileLineRange } {
  const match = /^(.*):(\d+)(?:-(\d+))?$/.exec(path);
  if (!match || !match[1]) return { path, range: {} };

  const startLine = Number(match[2]);
  const endLine = match[3] === undefined ? startLine : Number(match[3]);
  if (!Number.isSafeInteger(startLine) || startLine < 1 || !Number.isSafeInteger(endLine) || endLine < startLine) {
    throw new Error("Invalid line range. Expected path:START-END with positive line numbers and END >= START.");
  }
  return { path: match[1], range: { startLine, endLine } };
}
