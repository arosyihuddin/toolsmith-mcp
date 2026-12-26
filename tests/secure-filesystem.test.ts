import { afterEach, expect, test } from "bun:test";
import { mkdtemp, mkdir, readFile, rm, symlink, writeFile, lstat, rename } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { assertSafePathWithinRoot, atomicWriteFile, readDirectoryWithinRoot, readRegularFile, withSafePath } from "../src/lib/secure-filesystem";

const roots: string[] = [];

afterEach(async () => {
  await Promise.all(roots.splice(0).map((root) => rm(root, { recursive: true, force: true })));
});

async function fixture() {
  const root = await mkdtemp(join(tmpdir(), "toolsmith-safe-fs-"));
  const outside = await mkdtemp(join(tmpdir(), "toolsmith-safe-fs-outside-"));
  roots.push(root, outside);
  return { root, outside };
}

test("rejects symlinked parent directories that resolve outside the workspace", async () => {
  const { root, outside } = await fixture();
  await writeFile(join(outside, "secret.txt"), "secret");
  await symlink(outside, join(root, "linked"), "dir");
  await expect(assertSafePathWithinRoot(join(root, "linked", "secret.txt"), root)).rejects.toThrow("Symbolic links");
});

test("rejects symlink leaves, including links whose target is inside the workspace", async () => {
  const { root } = await fixture();
  await writeFile(join(root, "real.txt"), "content");
  await symlink(join(root, "real.txt"), join(root, "alias.txt"));
  await expect(assertSafePathWithinRoot(join(root, "alias.txt"), root)).rejects.toThrow("Symbolic links");
  await expect(readRegularFile(join(root, "alias.txt"))).rejects.toThrow();
});

test("rejects dangling symlink components", async () => {
  const { root } = await fixture();
  await symlink(join(root, "missing-target"), join(root, "dangling"));
  await expect(assertSafePathWithinRoot(join(root, "dangling", "file.txt"), root)).rejects.toThrow();
});

test("pinned parent descriptors prevent a parent-path swap from redirecting operations", async () => {
  const { root, outside } = await fixture();
  const original = join(root, "file.txt");
  const moved = `${root}-moved`;
  const outsideFile = join(outside, "file.txt");
  await writeFile(original, "inside original");
  await writeFile(outsideFile, "outside protected");

  const observed = await withSafePath(original, root, async (safePath) => {
    await rename(root, moved);
    await symlink(outside, root, "dir");
    return await readRegularFile(safePath);
  });

  expect(observed.toString("utf8")).toBe("inside original");
  expect(await readFile(outsideFile, "utf8")).toBe("outside protected");
  await rm(root, { force: true });
  await rm(moved, { recursive: true, force: true });
});

test("a pinned nested parent cannot be redirected by a symlink swap", async () => {
  const { root, outside } = await fixture();
  const nested = join(root, "nested");
  const moved = join(root, "nested-original");
  await mkdir(nested);
  await writeFile(join(nested, "file.txt"), "inside original");
  await writeFile(join(outside, "file.txt"), "outside protected");

  const result = await withSafePath(join(nested, "file.txt"), root, async (safePath) => {
    await rename(nested, moved);
    await symlink(outside, nested, "dir");
    return await readRegularFile(safePath);
  });

  expect(result.toString("utf8")).toBe("inside original");
  expect(await readFile(join(outside, "file.txt"), "utf8")).toBe("outside protected");
});

test("atomic writes replace regular files completely and preserve their mode", async () => {
  const { root } = await fixture();
  const target = join(root, "file.txt");
  await writeFile(target, "old", { mode: 0o640 });
  await atomicWriteFile(target, "new complete contents");
  expect(await readFile(target, "utf8")).toBe("new complete contents");
  expect((await lstat(target)).mode & 0o777).toBe(0o640);
  expect((await (await import("node:fs/promises")).readdir(root)).filter((name) => name.endsWith(".tmp"))).toEqual([]);
});

test("atomic writes reject a target whose inode changed during a staged operation", async () => {
  const { root } = await fixture();
  const target = join(root, "target.txt");
  const moved = join(root, "original.txt");
  await writeFile(target, "original");
  const handle = await (await import("node:fs/promises")).open(target, "r");
  const identity = await handle.stat();
  await handle.close();
  await rename(target, moved);
  await writeFile(target, "replacement inode");

  await expect(atomicWriteFile(target, "stale write", identity)).rejects.toThrow("Target changed");
  expect(await readFile(target, "utf8")).toBe("replacement inode");
  expect(await readFile(moved, "utf8")).toBe("original");
});

test("atomic writes reject in-place content changes made after the source snapshot", async () => {
  const { root } = await fixture();
  const target = join(root, "concurrent.txt");
  await writeFile(target, "initial content");
  const handle = await (await import("node:fs/promises")).open(target, "r");
  const snapshot = await handle.stat();
  await handle.close();
  await writeFile(target, "concurrent edit!");

  await expect(atomicWriteFile(target, "stale ast edit", snapshot)).rejects.toThrow("Target changed");
  expect(await readFile(target, "utf8")).toBe("concurrent edit!");
});

test("atomic writes refuse symlink targets without modifying their referents", async () => {
  const { root, outside } = await fixture();
  const secret = join(outside, "secret.txt");
  await writeFile(secret, "unchanged");
  const link = join(root, "link.txt");
  await symlink(secret, link);
  await expect(atomicWriteFile(link, "attack")).rejects.toThrow("symbolic link");
  expect(await readFile(secret, "utf8")).toBe("unchanged");
});

test("concurrent atomic writes never expose partial content", async () => {
  const { root } = await fixture();
  const target = join(root, "contended.txt");
  const candidates = Array.from({ length: 12 }, (_, index) => `${index}:` + "x".repeat(16_384));
  await Promise.all(candidates.map((content) => atomicWriteFile(target, content)));
  expect(candidates).toContain(await readFile(target, "utf8"));
});

test("atomic writes refuse non-file targets", async () => {
  const { root } = await fixture();
  const directory = join(root, "directory");
  await mkdir(directory);
  await expect(atomicWriteFile(directory, "nope")).rejects.toThrow("regular file");
});

// Regression: the workspace root itself must open as the root, not through its
// parent (which lies outside the root and was rejected, or listed instead).
test("lists the workspace root itself", async () => {
  const { root } = await fixture();
  await writeFile(join(root, "a.txt"), "a");
  await mkdir(join(root, "sub"));
  const entries = await readDirectoryWithinRoot(root, root);
  expect(entries.map((entry) => entry.name).sort()).toEqual(["a.txt", "sub"]);
});

test("operations on the root receive a path to the root, not its parent", async () => {
  const { root } = await fixture();
  await writeFile(join(root, "marker.txt"), "here");
  const seen = await withSafePath(root, root, async (safePath) => readFile(join(safePath, "marker.txt"), "utf8"));
  expect(seen).toBe("here");
});

test("rejects a root that is itself reached through a symlink component", async () => {
  const { root, outside } = await fixture();
  const alias = join(outside, "alias-root");
  await symlink(root, alias, "dir");
  await expect(readDirectoryWithinRoot(alias, alias)).rejects.toThrow();
});
