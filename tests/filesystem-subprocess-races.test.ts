import { afterEach, expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rename, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { atomicWriteFile, walkPinnedFiles, withPinnedSearchPath } from "../src/lib/secure-filesystem";

const roots: string[] = [];
afterEach(async () => {
  await Promise.all(roots.splice(0).map((path) => rm(path, { recursive: true, force: true })));
});

async function fixture() {
  const root = await mkdtemp(join(tmpdir(), "toolsmith-scan-race-root-"));
  const outside = await mkdtemp(join(tmpdir(), "toolsmith-scan-race-outside-"));
  roots.push(root, outside);
  await writeFile(join(root, "inside.ts"), "// 🔒\nconst inside_marker = 1;\nconst second_marker = 2;\n");
  await writeFile(join(outside, "secret.ts"), "const outside_secret_marker = 2;\n");
  await symlink(outside, join(root, "escape"), "dir");
  return { root, outside, moved: `${root}-pinned` };
}

async function replaceRootWithOutsideSymlink(root: string, moved: string, outside: string) {
  await rename(root, moved);
  await symlink(outside, root, "dir");
}

async function runDuringPathSwap(command: string, args: string[], cwd: string, root: string, moved: string, outside: string, input?: string) {
  const control = await mkdtemp(join(tmpdir(), "toolsmith-scan-race-control-"));
  roots.push(control);
  const started = join(control, "started");
  const release = join(control, "release");
  const child = Bun.spawn([
    "sh", "-c",
    'touch "$1"; while [ ! -e "$2" ]; do sleep 0.005; done; shift 2; exec "$@"',
    "sh", started, release, command, ...args,
  ], { cwd, stdin: "pipe", stdout: "pipe", stderr: "pipe" });
  for (let attempt = 0; attempt < 200; attempt++) {
    try { await readFile(started); break; }
    catch { await Bun.sleep(5); }
  }
  await replaceRootWithOutsideSymlink(root, moved, outside);
  await writeFile(release, "go");
  if (input !== undefined) child.stdin.write(input);
  child.stdin.end();
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code !== 0) throw new Error(stderr || `${command} exited with ${code}`);
  return stdout;
}

test("descriptor-relative file walk ignores symlink entries and remains on the pinned root after a swap", async () => {
  const { root, outside, moved } = await fixture();
  const files: string[] = [];
  await walkPinnedFiles(root, "/", {}, async (file) => {
    files.push(file.relativePath);
    await replaceRootWithOutsideSymlink(root, moved, outside);
  });
  expect(files).toContain("inside.ts");
  expect(files).not.toContain("escape/secret.ts");
});

test("a child directory swapped to an outside symlink during traversal is not opened", async () => {
  const { root, outside } = await fixture();
  const nested = join(root, "nested");
  await mkdir(nested);
  await writeFile(join(nested, "inside-nested.ts"), "const nested_marker = 3;\n");
  const found: string[] = [];
  await walkPinnedFiles(root, "/", {}, async (file) => {
    found.push(file.relativePath);
    if (file.relativePath === "nested/inside-nested.ts") {
      await rename(nested, join(root, "nested-original"));
      await symlink(outside, nested, "dir");
    }
  });
  expect(found).toContain("inside.ts");
  expect(found).toContain("nested/inside-nested.ts");
  expect(found).not.toContain("nested/secret.ts");
});

test("rg reads only the pinned file descriptor when the root pathname is swapped during subprocess startup", async () => {
  const rg = Bun.which("rg");
  if (!rg) return;
  const { root, outside, moved } = await fixture();
  const outputs: string[] = [];
  await walkPinnedFiles(root, "/", {}, async (file) => {
    const output = await runDuringPathSwap(rg, ["--color", "never", "--no-follow", "--line-number", "--fixed-strings", "inside_marker", file.path], "/", root, moved, outside);
    outputs.push(output.replace(file.path + ":", file.displayPath + ":"));
  });
  expect(outputs.join("\n")).toContain("inside_marker");
  expect(outputs.join("\n")).not.toContain("outside_secret_marker");
});

test("ast-grep stdin search does not traverse symlinks or reopen a swapped pathname", async () => {
  const astGrep = Bun.which("ast-grep") ?? Bun.which("sg");
  if (!astGrep) return;
  const { root, outside, moved } = await fixture();
  const matches: Array<{ file: string }> = [];
  await walkPinnedFiles(root, "/", {}, async (file) => {
    const source = (await file.handle.readFile()).toString("utf8");
    const output = await runDuringPathSwap(astGrep, ["run", "--pattern", "const $A = $B", "--lang", "ts", "--stdin", "--json=compact", "--color", "never"], "/", root, moved, outside, source);
    const parsed = JSON.parse(output) as Array<{ file: string }>;
    matches.push(...parsed.map((match) => ({ ...match, file: file.displayPath })));
  });
  expect(matches.some((match) => match.file.endsWith("inside.ts"))).toBe(true);
  expect(matches.some((match) => match.file.endsWith("secret.ts"))).toBe(false);
});

test("ast-grep rewrite applies atomically to the pinned file and never modifies the symlink target", async () => {
  const astGrep = Bun.which("ast-grep") ?? Bun.which("sg");
  if (!astGrep) return;
  const { root, outside, moved } = await fixture();
  await walkPinnedFiles(root, "/", {}, async (file) => {
    const original = await file.handle.readFile();
    const output = await runDuringPathSwap(astGrep, ["run", "--pattern", "const $A = $B", "--rewrite", "let $A = $B", "--lang", "ts", "--stdin", "--json=compact"], "/", root, moved, outside, original.toString("utf8"));
    const parsed = JSON.parse(output) as Array<{ replacement: string; replacementOffsets: { start: number; end: number } }>;
    let updated = original;
    for (const replacement of parsed.map((item) => ({ ...item, bytes: Buffer.from(item.replacement) })).sort((a, b) => b.replacementOffsets.start - a.replacementOffsets.start)) {
      updated = Buffer.concat([updated.subarray(0, replacement.replacementOffsets.start), replacement.bytes, updated.subarray(replacement.replacementOffsets.end)]);
    }
    if (!updated.equals(original)) await atomicWriteFile(file.writePath, updated, file.info);
  });
  const rewritten = await readFile(join(moved, "inside.ts"), "utf8");
  expect(rewritten).toContain("let inside_marker = 1");
  expect(rewritten).toContain("let second_marker = 2");
  expect(await readFile(join(outside, "secret.ts"), "utf8")).toContain("const outside_secret_marker = 2;");
});

test("Bun glob matching uses descriptor-relative enumeration and excludes symlink targets", async () => {
  const { root, outside, moved } = await fixture();
  const glob = new Bun.Glob("**/*.ts");
  const matches: string[] = [];
  await walkPinnedFiles(root, "/", {}, async (file) => {
    if (glob.match(file.relativePath) || glob.match(file.relativePath.split("/").at(-1)!)) matches.push(file.relativePath);
    await replaceRootWithOutsideSymlink(root, moved, outside);
  });
  expect(matches).toContain("inside.ts");
  expect(matches.some((item) => item.includes("secret.ts"))).toBe(false);
  expect(matches.some((item) => item.startsWith("escape/"))).toBe(false);
});

test("rg cannot be redirected when a single-file path is replaced by a symlink", async () => {
  const rg = Bun.which("rg");
  if (!rg) return;
  const { root, outside } = await fixture();
  const target = join(root, "inside.ts");
  const moved = join(root, "inside-pinned.ts");
  const output = await withPinnedSearchPath(target, "/", async (pinned) => {
    const control = await mkdtemp(join(tmpdir(), "toolsmith-file-race-control-"));
    roots.push(control);
    const started = join(control, "started");
    const release = join(control, "release");
    const child = Bun.spawn(["sh", "-c", 'touch "$1"; while [ ! -e "$2" ]; do sleep 0.005; done; shift 2; exec "$@"', "sh", started, release, rg, "--color", "never", "--no-follow", "--line-number", "--fixed-strings", "inside_marker", pinned.path], { cwd: "/", stdout: "pipe", stderr: "pipe" });
    for (let attempt = 0; attempt < 200; attempt++) { try { await readFile(started); break; } catch { await Bun.sleep(5); } }
    await rename(target, moved);
    await symlink(join(outside, "secret.ts"), target);
    await writeFile(release, "go");
    const [code, stdout, stderr] = await Promise.all([child.exited, new Response(child.stdout).text(), new Response(child.stderr).text()]);
    if (code !== 0) throw new Error(stderr || `rg exited with ${code}`);
    return stdout;
  });
  expect(output).toContain("inside_marker");
  expect(output).not.toContain("outside_secret_marker");
});
