import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { applyDesktopInput, chooseDesktopInput, readDesktopInputChoice, removeDesktopInput, setupDesktopInput, YDOTOOL_UNIT } from "../src/lib/desktop-input-setup";

async function setup(options: { bundled?: boolean; writable?: boolean; allowSudo?: boolean; sudoFails?: boolean }) {
  const root = mkdtempSync(join(tmpdir(), "toolsmith-input-"));
  const calls: string[][] = [];
  const dirs = { appDir: join(root, "app"), binDir: join(root, "bin"), unitDir: join(root, "units") };
  if (options.bundled ?? true) {
    const vendor = join(dirs.appDir, "vendor/ydotool/x86_64");
    mkdirSync(vendor, { recursive: true });
    for (const name of ["ydotool", "ydotoold"]) writeFileSync(join(vendor, name), name);
  }
  const run = (argv: string[]) => { calls.push(argv); return !argv.includes("is-active") && !(options.sudoFails && argv[0] === "sudo"); };
  const state = await setupDesktopInput({
    ...dirs, arch: "x86_64", log: () => {}, allowSudo: options.allowSudo ?? true,
    run, uinputWritable: () => options.writable ?? false, udevRuleExists: () => false,
  });
  return { root, dirs, calls, state, run };
}

describe("desktop input setup", () => {
  test("does nothing without bundled binaries", async () => {
    const { root, calls, state } = await setup({ bundled: false });
    expect(state).toBe("not-bundled");
    expect(calls).toEqual([]);
    rmSync(root, { recursive: true, force: true });
  });

  test("installs and starts the daemon without sudo when uinput is writable", async () => {
    const { root, dirs, calls, state, run } = await setup({ writable: true });
    expect(state).toBe("ready");
    expect(existsSync(join(dirs.binDir, "ydotoold"))).toBe(true);
    expect(calls.some((argv) => argv[0] === "sudo")).toBe(false);
    expect(calls.at(-1)).toEqual(["systemctl", "--user", "restart", YDOTOOL_UNIT]);
    await removeDesktopInput({ ...dirs, log: () => {}, run });
    expect(existsSync(join(dirs.unitDir, YDOTOOL_UNIT))).toBe(false);
    expect(existsSync(join(dirs.binDir, "ydotool"))).toBe(false);
    rmSync(root, { recursive: true, force: true });
  });

  test("does not enable the daemon when the udev rule could not be installed", async () => {
    const { root, calls, state } = await setup({ sudoFails: true });
    expect(state).toBe("needs-permission");
    expect(calls.some((argv) => argv.includes("enable"))).toBe(false);
    rmSync(root, { recursive: true, force: true });
  });

  test("asks sudo only when allowed and does not start a daemon without access", async () => {
    const asked = await setup({});
    expect(asked.calls[0]!.slice(0, 2)).toEqual(["sudo", "install"]);
    expect(asked.calls.some((argv) => argv.at(-1) === "/etc/modules-load.d/toolsmith-uinput.conf")).toBe(true);
    expect(asked.state).toBe("needs-permission");
    const quiet = await setup({ allowSudo: false });
    expect(quiet.calls.some((argv) => argv[0] === "sudo" || argv.includes("restart"))).toBe(false);
    for (const { root } of [asked, quiet]) rmSync(root, { recursive: true, force: true });
  });
});

describe("desktop input choice", () => {
  test("defaults to no on desktop and only defaults to yes after a saved opt-in", () => {
    const questions: string[] = [];
    const ask = (question: string) => { questions.push(question); return ""; };

    expect(chooseDesktopInput({ previous: undefined, ask })).toBe(false);
    expect(questions.at(-1)).toContain("[y/N]");
    expect(chooseDesktopInput({ previous: true, ask })).toBe(true);
    expect(questions.at(-1)).toContain("[Y/n]");
    expect(chooseDesktopInput({ previous: false, ask })).toBe(false);
    expect(questions.at(-1)).toContain("[y/N]");
  });

  test("explicit yes is accepted and missing terminal never enables a new setup", () => {
    expect(chooseDesktopInput({ previous: undefined, ask: () => "y" })).toBe(true);
    expect(chooseDesktopInput({ previous: undefined, ask: () => null })).toBe(false);
    expect(chooseDesktopInput({ previous: undefined, ask: () => undefined })).toBeUndefined();
    expect(chooseDesktopInput({ previous: true, ask: () => undefined })).toBe(true);
  });

  test("declining or skipping runs nothing, and update respects it", async () => {
    const root = mkdtempSync(join(tmpdir(), "toolsmith-choice-"));
    const vendor = join(root, "app/vendor/ydotool/x86_64");
    mkdirSync(vendor, { recursive: true });
    for (const name of ["ydotool", "ydotoold"]) writeFileSync(join(vendor, name), name);
    const calls: string[][] = [];
    const options = {
      appDir: join(root, "app"), binDir: join(root, "bin"), unitDir: join(root, "units"),
      choiceFile: join(root, "choice.json"), arch: "x86_64", env: {}, log: () => {},
      run: (argv: string[]) => { calls.push(argv); return true; }, uinputWritable: () => false,
    };
    await applyDesktopInput("install", { ...options, env: { TOOLSMITH_SKIP_DESKTOP_INPUT: "1" }, ask: () => "y" });
    expect(await readDesktopInputChoice(options.choiceFile)).toBeUndefined();
    await applyDesktopInput("update", options);
    await applyDesktopInput("install", { ...options, ask: () => "n" });
    await applyDesktopInput("update", options);
    expect(await readDesktopInputChoice(options.choiceFile)).toBe(false);
    expect(calls).toEqual([]);
    expect(existsSync(options.binDir)).toBe(false);
    expect(existsSync(options.unitDir)).toBe(false);

    // A previously saved opt-in is preserved: Enter keeps it enabled on reinstall.
    await applyDesktopInput("install", { ...options, ask: () => "y" });
    expect(await readDesktopInputChoice(options.choiceFile)).toBe(true);
    expect(calls.some((argv) => argv[0] === "sudo")).toBe(true);
    rmSync(root, { recursive: true, force: true });
  });
});
