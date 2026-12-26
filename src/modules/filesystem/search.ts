import { open, readdir } from "node:fs/promises";
import { constants } from "node:fs";
import { basename, join, relative, resolve } from "node:path";
import { resolveWorkspacePath } from "../../lib/workspace-path";
import { assertSafePathWithinRoot, isPinnedDescriptorPath, walkPinnedFiles, withPinnedSearchPath } from "../../lib/secure-filesystem";

interface CommandOptions {
  cwd: string;
  signal?: AbortSignal;
  timeoutMs: number;
}

async function runCommand(command: string[], options: CommandOptions): Promise<string> {
  const binary = command[0];
  if (!binary || !Bun.which(binary)) {
    throw new Error(`${binary ?? "search command"} is not installed`);
  }

  const child = Bun.spawn(command, {
    cwd: options.cwd,
    stdout: "pipe",
    stderr: "pipe",
    detached: process.platform !== "win32",
  });

  let aborted = false;
  let timedOut = false;
  let forceKillTimer: ReturnType<typeof setTimeout> | undefined;
  const terminate = (signal: "SIGTERM" | "SIGKILL") => {
    try { if (process.platform !== "win32" && child.pid) process.kill(-child.pid, signal); else child.kill(signal); }
    catch { try { child.kill(signal); } catch {} }
    if (signal === "SIGTERM") forceKillTimer ??= setTimeout(() => terminate("SIGKILL"), 1_000);
  };
  const abort = () => {
    aborted = true;
    terminate("SIGTERM");
  };
  if (options.signal?.aborted) abort();
  else options.signal?.addEventListener("abort", abort, { once: true });

  const timeout = setTimeout(() => {
    timedOut = true;
    terminate("SIGTERM");
  }, options.timeoutMs);
  try {
    const [exitCode, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);

    if (aborted) throw new Error("Search aborted");
    if (timedOut) throw new Error(`${binary} timed out after ${options.timeoutMs}ms`);
    if (exitCode !== 0) {
      const message = stderr.trim();
      throw new Error(message || `${binary} exited with code ${exitCode}`);
    }

    return stdout;
  } finally {
    clearTimeout(timeout);
    if (forceKillTimer) clearTimeout(forceKillTimer);
    options.signal?.removeEventListener("abort", abort);
  }
}

export interface FsFindInput {
  pattern?: string;
  path?: string;
  type?: "file" | "directory" | "both";
  hidden?: boolean;
  max_results?: number;
  max_depth?: number;
}

export interface FsGrepInput {
  pattern: string;
  path?: string;
  glob?: string;
  hidden?: boolean;
  max_results?: number;
  max_depth?: number;
  fixed_strings?: boolean;
}

async function fsFindDescriptorWalk(
  pinnedRoot: string,
  displayRoot: string,
  input: FsFindInput,
  maxResults: number,
  signal?: AbortSignal,
): Promise<string[]> {
  const deadline = Date.now() + 10_000;
  let matcher: RegExp | null = null;
  if (input.pattern) {
    try { matcher = new RegExp(input.pattern, "i"); }
    catch { throw new Error("pattern must be a valid regular expression"); }
  }
  const results: string[] = [];

  async function walk(directory: string, displayDirectory: string, depth: number): Promise<void> {
    if (signal?.aborted) throw new Error("Search aborted");
    if (Date.now() > deadline) throw new Error("Search timed out after 10000ms");
    if (results.length >= maxResults || (input.max_depth !== undefined && depth >= input.max_depth)) return;

    let directoryHandle;
    try {
      directoryHandle = await open(directory, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0) | (isPinnedDescriptorPath(directory) ? 0 : (constants.O_NOFOLLOW ?? 0)));
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code;
      if (code === "ENOENT" || code === "ELOOP" || code === "ENOTDIR") return;
      throw error;
    }
    try {
      const pinnedDirectory = `/proc/${process.pid}/fd/${directoryHandle.fd}`;
      const entries = await readdir(pinnedDirectory, { withFileTypes: true });
      for (const entry of entries) {
        if (signal?.aborted) throw new Error("Search aborted");
        if (Date.now() > deadline) throw new Error("Search timed out after 10000ms");
        if (results.length >= maxResults) break;
        if (!input.hidden && entry.name.startsWith(".")) continue;
        // Dirent metadata is obtained from the pinned directory. Symlink entries
        // are never opened or traversed, even if swapped during the walk.
        if (entry.isSymbolicLink()) continue;
        const fullPath = join(pinnedDirectory, entry.name);
        const displayPath = join(displayDirectory, entry.name);
        const isDirectory = entry.isDirectory();
        if (input.type === "file" && isDirectory) {
          if (input.max_depth === undefined || depth + 1 < input.max_depth) await walk(fullPath, displayPath, depth + 1);
          continue;
        }
        if (input.type === "directory" && !isDirectory) continue;
        const matchPath = relative(displayRoot, displayPath);
        if (!matcher || matcher.test(entry.name) || matcher.test(matchPath)) results.push(displayPath);
        if (isDirectory && (input.max_depth === undefined || depth + 1 < input.max_depth)) await walk(fullPath, displayPath, depth + 1);
      }
    } finally {
      await directoryHandle.close();
    }
  }

  await walk(pinnedRoot, displayRoot, 0);
  return results;
}

export async function fsFind(
  input: FsFindInput,
  cwd: string,
  signal?: AbortSignal,
): Promise<unknown> {
  const searchPath = resolveWorkspacePath(input.path, cwd);
  await assertSafePathWithinRoot(searchPath, "/");

  const maxResults = Math.min(Math.max(Math.floor(input.max_results ?? 100), 1), 1000);
  if (input.max_depth !== undefined && (!Number.isInteger(input.max_depth) || input.max_depth < 0)) {
    throw new Error("max_depth must be a non-negative integer");
  }

  if (signal?.aborted) throw new Error("Search aborted");
  let results: string[];
  try {
    results = await withPinnedSearchPath(searchPath, "/", async (pinned) => {
      if (!pinned.isDirectory) {
        if (input.type === "directory") return [];
        if (!input.pattern) return [searchPath];
        let matcher: RegExp;
        try { matcher = new RegExp(input.pattern, "i"); }
        catch { throw new Error("pattern must be a valid regular expression"); }
        return matcher.test(basename(searchPath)) ? [searchPath] : [];
      }
      // fd's CLI accepts pathnames, not an already-open directory descriptor.
      // Use the descriptor-relative walker instead so every child directory is
      // opened with O_NOFOLLOW and a symlink swap cannot redirect traversal.
      return fsFindDescriptorWalk(pinned.path, searchPath, input, maxResults, signal);
    });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") throw new Error(`Path not found: ${searchPath}`);
    throw error;
  }

  return {
    results,
    count: results.length,
    truncated: results.length >= maxResults,
  };
}

export async function fsGrep(
  input: FsGrepInput,
  cwd: string,
  signal?: AbortSignal,
): Promise<unknown> {
  if (!input.pattern.trim()) throw new Error("pattern must be non-empty");
  if (signal?.aborted) throw new Error("Search aborted");

  const searchPath = resolveWorkspacePath(input.path, cwd);
  await assertSafePathWithinRoot(searchPath, "/");

  const maxResults = Math.min(Math.max(Math.floor(input.max_results ?? 100), 1), 1000);
  if (input.max_depth !== undefined && (!Number.isInteger(input.max_depth) || input.max_depth < 0)) {
    throw new Error("max_depth must be a non-negative integer");
  }

  const args = ["rg", "--color", "never", "--no-follow", "--line-number", "--max-count", String(maxResults)];
  if (input.hidden) args.push("--hidden");
  if (input.fixed_strings) args.push("--fixed-strings");
  args.push(input.pattern);

  const includeGlob = input.glob && !input.glob.startsWith("!") ? new Bun.Glob(input.glob) : null;
  const excludeGlob = input.glob?.startsWith("!") ? new Bun.Glob(input.glob.slice(1)) : null;
  const matches: string[] = [];
  // rg's recursive walker accepts pathnames rather than open directory handles.
  // Walk safely ourselves and give rg only an already-open regular-file handle.
  try {
    await walkPinnedFiles(searchPath, "/", { includeHidden: input.hidden, maxDepth: input.max_depth, signal, concurrency: 4 }, async (file) => {
      const relativeName = file.relativePath;
      const basenameMatch = basename(relativeName);
      if (includeGlob && !includeGlob.match(relativeName) && !includeGlob.match(basenameMatch)) return;
      if (excludeGlob && (excludeGlob.match(relativeName) || excludeGlob.match(basenameMatch))) return;
      const output = await runCommand([...args, file.path], { cwd: "/", signal, timeoutMs: 10_000 }).catch((error) => {
        if (error instanceof Error && error.message.includes("exited with code 1")) return "";
        throw error;
      });
      for (const line of output.split("\n").filter(Boolean)) {
        matches.push(line.startsWith(file.path + ":") ? file.displayPath + line.slice(file.path.length) : line);
      }
    });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") throw new Error(`Path not found: ${searchPath}`);
    throw error;
  }

  return {
    matches,
    count: matches.length,
    truncated: matches.length >= maxResults,
  };
}
