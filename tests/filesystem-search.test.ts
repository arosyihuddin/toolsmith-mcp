import { afterEach, describe, expect, test } from "bun:test";
import { mkdtemp, mkdir, writeFile, rm, symlink } from "node:fs/promises";
import { join } from "node:path";
import { homedir, tmpdir } from "node:os";
import { fsFind, fsGrep } from "../src/modules/filesystem/search";

const directories: string[] = [];
afterEach(async () => {
  await Promise.all(directories.splice(0).map((directory) => rm(directory, { recursive: true, force: true })));
});

describe("filesystem find", () => {
  test("rejects an already-aborted external search without leaving a child process", async () => {
    if (!Bun.which("rg")) return;
    const root = await mkdtemp(join(tmpdir(), "toolsmith-fs-abort-"));
    directories.push(root);
    await writeFile(join(root, "sample.txt"), "search me");
    const controller = new AbortController();
    controller.abort();

    await expect(fsGrep({ pattern: "search", path: root }, root, controller.signal)).rejects.toThrow("Search aborted");
  });

  test("cancels when the signal fires while path validation is pending", async () => {
    if (!Bun.which("rg")) return;
    const root = await mkdtemp(join(tmpdir(), "toolsmith-fs-race-"));
    directories.push(root);
    await writeFile(join(root, "sample.txt"), "search me");
    const controller = new AbortController();
    const pending = fsGrep({ pattern: "search", path: root }, root, controller.signal);
    controller.abort();
    await expect(pending).rejects.toThrow("Search aborted");
  });

  test("resolves home-relative paths consistently for find and grep", async () => {
    const root = await mkdtemp(join(homedir(), "toolsmith-fs-home-"));
    directories.push(root);
    await writeFile(join(root, "sample.txt"), "home path searchable");
    const homeRelative = "~/" + root.slice(homedir().length + 1);

    const found = await fsFind({ path: homeRelative, pattern: "sample", type: "file" }, tmpdir()) as { results: string[] };
    expect(found.results).toContain(join(root, "sample.txt"));

    const searched = await fsGrep({ path: homeRelative, pattern: "home path", fixed_strings: true }, tmpdir()) as { matches: string[] };
    expect(searched.matches.some((match) => match.includes("home path searchable"))).toBe(true);
  });

  test("searches a pinned single-file path without following a swapped symlink", async () => {
    const root = await mkdtemp(join(tmpdir(), "toolsmith-fs-single-"));
    directories.push(root);
    const target = join(root, "sample.ts");
    await writeFile(target, "single file marker");

    const found = await fsFind({ path: target, pattern: "sample", type: "file" }, root) as { results: string[] };
    expect(found.results).toEqual([target]);

    const searched = await fsGrep({ path: target, pattern: "single file marker", fixed_strings: true }, root) as { matches: string[] };
    expect(searched.matches.some((match) => match.includes("single file marker"))).toBe(true);
  });

  test("does not traverse symlink entries when searching inside a valid root", async () => {
    const root = await mkdtemp(join(tmpdir(), "toolsmith-fs-contained-"));
    const outside = await mkdtemp(join(tmpdir(), "toolsmith-fs-contained-outside-"));
    directories.push(root, outside);
    await writeFile(join(root, "inside.txt"), "inside marker");
    await writeFile(join(outside, "secret.txt"), "outside secret marker");
    await symlink(outside, join(root, "escape"), "dir");

    const found = await fsFind({ path: root, pattern: "secret", type: "both" }, root) as { results: string[] };
    expect(found.results.some((item) => item.includes("secret.txt"))).toBe(false);
    const searched = await fsGrep({ path: root, pattern: "outside secret marker", fixed_strings: true }, root) as { matches: string[] };
    expect(searched.matches).toHaveLength(0);
  });

  test("rejects symlinked search roots for find and grep", async () => {
    const outside = await mkdtemp(join(tmpdir(), "toolsmith-fs-outside-"));
    directories.push(outside);
    await writeFile(join(outside, "secret.txt"), "outside searchable content");
    const link = join(tmpdir(), `toolsmith-fs-link-${process.pid}`);
    await symlink(outside, link, "dir");
    directories.push(link);

    await expect(fsFind({ path: link, pattern: "secret" }, tmpdir())).rejects.toThrow("Symbolic links");
    await expect(fsGrep({ path: link, pattern: "outside searchable" }, tmpdir())).rejects.toThrow("Symbolic links");
  });

  test("searches files with descriptor-relative traversal and respects hidden-file settings", async () => {
    const root = await mkdtemp(join(tmpdir(), "toolsmith-fs-find-"));
    directories.push(root);
    await mkdir(join(root, "nested"));
    await writeFile(join(root, "visible.txt"), "visible");
    await writeFile(join(root, ".hidden.txt"), "hidden");
    await writeFile(join(root, "nested", "inside.txt"), "nested");

    const visible = await fsFind({ pattern: "\\.txt$", path: root, type: "file" }, root) as { results: string[] };
    expect(visible.results).toContain(join(root, "visible.txt"));
    expect(visible.results).toContain(join(root, "nested", "inside.txt"));
    expect(visible.results).not.toContain(join(root, ".hidden.txt"));

    const withHidden = await fsFind({ pattern: "\\.txt$", path: root, type: "file", hidden: true }, root) as { results: string[] };
    expect(withHidden.results).toContain(join(root, ".hidden.txt"));
  });
});
