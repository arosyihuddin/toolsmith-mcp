import { constants, type Stats } from "node:fs";
import { lstat, open, realpath, readdir, rename, stat, unlink, type FileHandle } from "node:fs/promises";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { randomUUID } from "node:crypto";
import { Readable } from "node:stream";


export function isPinnedDescriptorPath(path: string): boolean {
  const prefix = `/proc/${process.pid}/fd/`;
  return path.startsWith(prefix) && /^\d+$/.test(path.slice(prefix.length));
}

function isWithin(target: string, root: string): boolean {
  const rel = relative(root, target);
  return rel === "" || (rel !== ".." && !rel.startsWith(`..${sep}`) && !isAbsolute(rel));
}

/** Open an absolute directory one component at a time without following symlinks. */
async function openDirectoryPathNoFollow(path: string): Promise<FileHandle> {
  const absolute = resolve(path);
  if (isPinnedDescriptorPath(absolute)) {
    return open(absolute, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0));
  }
  if (process.platform !== "linux") {
    return open(absolute, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0) | (constants.O_NOFOLLOW ?? 0));
  }

  let current = await open("/", constants.O_RDONLY | (constants.O_DIRECTORY ?? 0));
  try {
    for (const component of absolute.split(sep).filter(Boolean)) {
      const nextPath = join(`/proc/${process.pid}/fd/${current.fd}`, component);
      const next = await open(nextPath, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0) | (constants.O_NOFOLLOW ?? 0));
      await current.close();
      current = next;
    }
    return current;
  } catch (error) {
    await current.close().catch(() => undefined);
    throw error;
  }
}

/** Reject symlink components and verify the canonical path remains under root. */
export async function assertSafePathWithinRoot(target: string, root: string): Promise<void> {
  const absoluteRoot = resolve(root);
  const absoluteTarget = resolve(target);
  if (!isWithin(absoluteTarget, absoluteRoot)) {
    throw new Error("Workspace path is outside the allowed directory");
  }

  const rootReal = await realpath(absoluteRoot);
  const rel = relative(absoluteRoot, absoluteTarget);
  let current = absoluteRoot;
  for (const part of rel.split(sep).filter(Boolean)) {
    current = resolve(current, part);
    try {
      const info = await lstat(current);
      if (info.isSymbolicLink()) {
        throw new Error("Symbolic links are not allowed in workspace paths");
      }
    } catch (error) {
      if (error instanceof Error && error.message.includes("Symbolic links")) throw error;
      if ((error as NodeJS.ErrnoException).code === "ENOENT") break;
      throw error;
    }
  }

  let existing = absoluteTarget;
  while (true) {
    try {
      const canonical = await realpath(existing);
      if (!isWithin(canonical, rootReal)) {
        throw new Error("Workspace path resolves outside the allowed directory");
      }
      return;
    } catch (error) {
      if (error instanceof Error && error.message.includes("outside the allowed")) throw error;
      const code = (error as NodeJS.ErrnoException).code;
      if (code !== "ENOENT" && code !== "ENOTDIR") throw error;
      const parent = dirname(existing);
      if (parent === existing) throw error;
      existing = parent;
    }
  }
}

/** Execute an operation through a pinned parent-directory descriptor on Linux. */
export async function withSafePath<T>(
  path: string,
  root: string,
  operation: (safePath: string) => Promise<T>,
): Promise<T> {
  await assertSafePathWithinRoot(path, root);
  // The root itself is pinned directly. Its parent lies outside the root, so
  // going through the parent (as for any other path) would always be rejected.
  if (resolve(path) === resolve(root)) {
    const directory = await openDirectoryPathNoFollow(root);
    try {
      const pinnedRoot = process.platform === "linux" ? `/proc/${process.pid}/fd/${directory.fd}` : root;
      if ((await realpath(pinnedRoot)) !== (await realpath(root))) throw new Error("Workspace path resolves outside the allowed directory");
      return await operation(pinnedRoot);
    } finally {
      await directory.close();
    }
  }
  const parent = dirname(path);
  const directory = await openDirectoryPathNoFollow(parent);
  try {
    const pinnedParent = process.platform === "linux" ? `/proc/${process.pid}/fd/${directory.fd}` : parent;
    const rootReal = await realpath(root);
    const parentReal = await realpath(pinnedParent);
    if (!isWithin(parentReal, rootReal)) throw new Error("Workspace path resolves outside the allowed directory");
    const safePath = join(pinnedParent, basename(path));
    const leaf = await lstat(safePath).catch((error) => {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return null;
      throw error;
    });
    if (leaf?.isSymbolicLink()) throw new Error("Symbolic links are not allowed in workspace paths");
    return await operation(safePath);
  } finally {
    await directory.close();
  }
}

/** Read a regular file without following a final-component symlink. */
export async function readRegularFile(path: string): Promise<Buffer> {
  const handle = await open(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0));
  try {
    const info = await handle.stat();
    if (!info.isFile()) throw new Error("Path is not a regular file");
    return await handle.readFile();
  } finally {
    await handle.close();
  }
}

export async function openRegularFileWithinRoot(path: string, root: string) {
  return withSafePath(path, root, async (safePath) => {
    const handle = await open(safePath, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0));
    const info = await handle.stat();
    if (!info.isFile()) {
      await handle.close();
      throw new Error("Path is not a regular file");
    }
    return { handle, info };
  });
}

export async function readRegularFileWithinRoot(path: string, root: string): Promise<Buffer> {
  const { handle } = await openRegularFileWithinRoot(path, root);
  try { return await handle.readFile(); }
  finally { await handle.close(); }
}

export async function streamRegularFileWithinRoot(path: string, root: string): Promise<ReadableStream<Uint8Array>> {
  const { handle } = await openRegularFileWithinRoot(path, root);
  const stream = handle.createReadStream({ autoClose: true });
  return Readable.toWeb(stream) as unknown as ReadableStream<Uint8Array>;
}

/** Replace a regular file atomically; never follows a final-component symlink. */
export async function atomicWriteFile(
  path: string,
  content: string | Uint8Array,
  expectedIdentity?: Pick<Stats, "dev" | "ino" | "size" | "mtimeMs" | "ctimeMs">,
): Promise<void> {
  const parent = dirname(path);
  const directory = await openDirectoryPathNoFollow(parent);
  const pinnedParent = process.platform === "linux" ? `/proc/${process.pid}/fd/${directory.fd}` : parent;
  const target = join(pinnedParent, basename(path));
  const temporary = join(pinnedParent, `.toolsmith-${randomUUID()}.tmp`);
  let handle: Awaited<ReturnType<typeof open>> | undefined;
  try {
    let mode = 0o666;
    try {
      const existing = await lstat(target);
      if (existing.isSymbolicLink()) throw new Error("Refusing to replace a symbolic link");
      if (!existing.isFile()) throw new Error("Target is not a regular file");
      if (expectedIdentity && (existing.dev !== expectedIdentity.dev || existing.ino !== expectedIdentity.ino ||
        existing.size !== expectedIdentity.size || existing.mtimeMs !== expectedIdentity.mtimeMs || existing.ctimeMs !== expectedIdentity.ctimeMs)) {
        throw new Error("Target changed while the filesystem operation was running");
      }
      mode = existing.mode & 0o777;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }

    handle = await open(temporary, "wx", mode);
    await handle.writeFile(content);
    await handle.sync();
    await handle.close();
    handle = undefined;

    const current = await lstat(target).catch((error) => {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return null;
      throw error;
    });
    if (current?.isSymbolicLink()) throw new Error("Refusing to replace a symbolic link");
    if (current && !current.isFile()) throw new Error("Target is not a regular file");
    if (expectedIdentity && (!current || current.dev !== expectedIdentity.dev || current.ino !== expectedIdentity.ino ||
      current.size !== expectedIdentity.size || current.mtimeMs !== expectedIdentity.mtimeMs || current.ctimeMs !== expectedIdentity.ctimeMs)) {
      throw new Error("Target changed while the filesystem operation was running");
    }

    await rename(temporary, target);
    await directory.sync();
  } catch (error) {
    await handle?.close().catch(() => undefined);
    await unlink(temporary).catch(() => undefined);
    throw error;
  } finally {
    await directory.close();
  }
}

export async function atomicWriteFileWithinRoot(path: string, root: string, content: string | Uint8Array): Promise<void> {
  await withSafePath(path, root, async (safePath) => atomicWriteFile(safePath, content));
}

export async function readDirectoryWithinRoot(path: string, root: string) {
  return withSafePath(path, root, async (safePath) => {
    if (resolve(path) === resolve(root)) return await readdir(safePath, { withFileTypes: true });
    const handle = await open(safePath, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0) | (constants.O_NOFOLLOW ?? 0));
    try {
      const directoryPath = process.platform === "linux" ? `/proc/${process.pid}/fd/${handle.fd}` : safePath;
      return await readdir(directoryPath, { withFileTypes: true });
    } finally {
      await handle.close();
    }
  });
}


export interface PinnedSearchPath {
  /** Path resolved through a live descriptor owned by this process. */
  path: string;
  isDirectory: boolean;
  writePath?: string;
  info?: Stats;
}

/**
 * Keep the selected search root pinned for the complete scanner lifetime.
 * Linux /proc/<pid>/fd paths refer to descriptors held by this process, so a
 * rename or replacement of the original pathname cannot redirect the child.
 */
export async function withPinnedSearchPath<T>(
  path: string,
  root: string,
  operation: (pinned: PinnedSearchPath) => Promise<T>,
): Promise<T> {
  if (process.platform !== "linux") {
    throw new Error("Race-resistant filesystem scanning requires Linux procfs file descriptors");
  }
  return withSafePath(path, root, async (safePath) => {
    const isRootPath = resolve(path) === resolve(root);
    const info = isRootPath ? await stat(safePath) : await lstat(safePath);
    if (info.isDirectory()) {
      const isDescriptorPath = isPinnedDescriptorPath(safePath);
      const directory = await open(safePath, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0) | (isDescriptorPath ? 0 : (constants.O_NOFOLLOW ?? 0)));
      try {
        if (!(await directory.stat()).isDirectory()) throw new Error("Search path is not a directory");
        const pinned = `/proc/${process.pid}/fd/${directory.fd}`;
        return await operation({ path: pinned, isDirectory: true });
      } finally {
        await directory.close();
      }
    }
    if (!info.isFile()) throw new Error("Search path is not a regular file or directory");

    const file = await open(safePath, constants.O_RDONLY | (isRootPath ? 0 : (constants.O_NOFOLLOW ?? 0)));
    try {
      if (!(await file.stat()).isFile()) throw new Error("Search path is not a regular file");
      const pinned = `/proc/${process.pid}/fd/${file.fd}`;
      const parent = dirname(safePath);
      return await operation({ path: pinned, isDirectory: false, writePath: safePath, info: await file.stat() });
    } finally {
      await file.close();
    }
  });
}

export interface PinnedRegularFile {
  path: string;
  writePath: string;
  displayPath: string;
  relativePath: string;
  info: Stats;
  handle: FileHandle;
}

export interface PinnedWalkOptions {
  includeHidden?: boolean;
  maxDepth?: number;
  signal?: AbortSignal;
  concurrency?: number;
}

export async function walkPinnedFiles(
  rootPath: string,
  allowedRoot: string,
  options: PinnedWalkOptions,
  visit: (file: PinnedRegularFile) => Promise<void | boolean>,
): Promise<void> {
  if (options.signal?.aborted) throw new Error("Search aborted");
  await withPinnedSearchPath(rootPath, allowedRoot, async (pinnedRoot) => {
    const displayRoot = resolve(rootPath);
    if (!pinnedRoot.isDirectory) {
      if (!options.includeHidden && basename(displayRoot).startsWith(".")) return;
      const handle = await open(pinnedRoot.path, constants.O_RDONLY | (isPinnedDescriptorPath(pinnedRoot.path) ? 0 : (constants.O_NOFOLLOW ?? 0)));
      try {
        const info = await handle.stat();
        if (!info.isFile()) return;
        await visit({ path: pinnedRoot.path, writePath: pinnedRoot.writePath!, displayPath: displayRoot, relativePath: basename(displayRoot), info, handle });
      } finally { await handle.close(); }
      return;
    }

    const maxDepth = options.maxDepth;
    if (maxDepth === 0) return;
    let stopped = false;
    const pending = new Set<Promise<void>>();
    const concurrency = Math.max(1, Math.min(16, Math.floor(options.concurrency ?? 1)));

    async function visitFile(file: PinnedRegularFile): Promise<void> {
      const task = (async () => {
        try { if (await visit(file) === false) stopped = true; }
        finally { await file.handle.close(); }
      })();
      pending.add(task);
      void task.then(() => pending.delete(task), () => pending.delete(task));
      if (pending.size >= concurrency) await Promise.race(pending);
    }

    async function walk(directoryPath: string, displayDirectory: string, depth: number): Promise<void> {
      if (stopped) return;
      let directory: FileHandle;
      try {
        directory = await open(directoryPath, constants.O_RDONLY | (constants.O_DIRECTORY ?? 0) | (isPinnedDescriptorPath(directoryPath) ? 0 : (constants.O_NOFOLLOW ?? 0)));
      } catch (error) {
        const code = (error as NodeJS.ErrnoException).code;
        if (code === "ENOENT" || code === "ELOOP" || code === "ENOTDIR") return;
        throw error;
      }
      try {
        if (!(await directory.stat()).isDirectory()) return;
        const pinnedDirectory = `/proc/${process.pid}/fd/${directory.fd}`;
        const entries = await readdir(pinnedDirectory, { withFileTypes: true });
        for (const entry of entries) {
          if (options.signal?.aborted) throw new Error("Search aborted");
          if (stopped) break;
          if (!options.includeHidden && entry.name.startsWith(".")) continue;
          if (entry.isSymbolicLink()) continue;
          const childPath = join(pinnedDirectory, entry.name);
          const displayPath = join(displayDirectory, entry.name);
          if (entry.isDirectory()) {
            if (maxDepth === undefined || depth + 1 < maxDepth) await walk(childPath, displayPath, depth + 1);
            continue;
          }
          if (!entry.isFile()) continue;
          let file: FileHandle;
          try { file = await open(childPath, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0)); }
          catch (error) {
            const code = (error as NodeJS.ErrnoException).code;
            if (code === "ENOENT" || code === "ELOOP" || code === "ENOTDIR") continue;
            throw error;
          }
          const info = await file.stat();
          if (!info.isFile()) { await file.close(); continue; }
          const filePath = `/proc/${process.pid}/fd/${file.fd}`;
          await visitFile({
            path: filePath,
            writePath: childPath,
            displayPath,
            relativePath: relative(displayRoot, displayPath),
            info,
            handle: file,
          });
        }
        await Promise.all(pending);
      } finally {
        await Promise.allSettled(pending);
        await directory.close();
      }
    }

    await walk(pinnedRoot.path, displayRoot, 0);
  });
}
