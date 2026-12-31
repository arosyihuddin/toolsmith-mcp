import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { buildYdotoolKeyArgs, parseShortcut, pickBackend, pressShortcut, resolveHyprlandBindDispatcher, sessionEnv, typeText, type KeyboardDeps } from "../src/modules/computer/linux/keyboard";

function fakeDeps(installed: string[], env: Record<string, string> = {}): KeyboardDeps & { calls: string[][] } {
  const calls: string[][] = [];
  return {
    calls,
    which: (name) => (installed.includes(name) ? `/usr/bin/${name}` : null),
    run: async (argv) => { calls.push(argv); return argv[1] === "binds" ? "[]" : "ok"; },
    env,
    hyprDir: "/nonexistent-hypr",
    uid: 1000,
  };
}

const lua = (mods: string, key: string) =>
  ["hyprctl", "dispatch", `hl.dsp.send_shortcut({ mods = "${mods}", key = "${key}", window = "activewindow" })`];

describe("desktop keyboard", () => {
  test("parses shortcuts and rejects unknown keys", () => {
    expect(parseShortcut("ctrl+shift+t")).toEqual({ modifiers: ["CTRL", "SHIFT"], key: "t" });
    expect(parseShortcut("super+l")).toEqual({ modifiers: ["SUPER"], key: "l" });
    expect(parseShortcut("enter")).toEqual({ modifiers: [], key: "Return" });
    expect(parseShortcut("ctrl++")).toEqual({ modifiers: ["CTRL", "SHIFT"], key: "equal" });
    expect(() => parseShortcut("hyper+x")).toThrow("Unknown modifier");
    expect(() => parseShortcut("ctrl+banana")).toThrow("Unknown key");
  });

  test("types through hyprctl Lua dispatch one ASCII key at a time", async () => {
    const deps = fakeDeps(["hyprctl"], { HYPRLAND_INSTANCE_SIGNATURE: "sig" });
    const result = await typeText("Hi!", deps);
    expect(result).toEqual({ typed: true, backend: "hyprctl", characters: 3 });
    expect(deps.calls).toEqual([
      lua("SHIFT", "h"),
      lua("", "i"),
      lua("SHIFT", "1"),
    ]);
  });

  test("rejects non-ASCII on hyprctl backend with a clear message", async () => {
    const deps = fakeDeps(["hyprctl"], { HYPRLAND_INSTANCE_SIGNATURE: "sig" });
    await expect(typeText("halo é", deps)).rejects.toThrow("ASCII only");
  });

  test("uses ydotool for shortcuts with Linux input keycodes", async () => {
    const deps = fakeDeps(["ydotool", "xdotool", "hyprctl"]);
    const result = await pressShortcut("ctrl+shift+t", deps);
    expect(result.backend).toBe("ydotool");
    expect(deps.calls).toEqual([["ydotool", "key", "29:1", "42:1", "20:1", "20:0", "42:0", "29:0"]]);
    expect(buildYdotoolKeyArgs(["SUPER"], "Return")).toEqual(["ydotool", "key", "125:1", "28:1", "28:0", "125:0"]);
  });

  test("selects backends in the agreed order", () => {
    const env = { WAYLAND_DISPLAY: "wayland-1", DISPLAY: ":0", HYPRLAND_INSTANCE_SIGNATURE: "sig" };
    expect(pickBackend(fakeDeps(["wtype", "ydotool", "xdotool", "hyprctl"]), env)).toBe("wtype");
    expect(pickBackend(fakeDeps(["ydotool", "xdotool", "hyprctl"]), env)).toBe("ydotool");
    expect(pickBackend(fakeDeps(["xdotool", "hyprctl"]), env)).toBe("hyprctl");
    expect(pickBackend(fakeDeps(["wtype", "xdotool", "hyprctl"]), { ...env, XDG_SESSION_TYPE: "x11" })).toBe("xdotool");
    expect(pickBackend(fakeDeps(["hyprctl"]), env)).toBe("hyprctl");
  });

  test("skips backends that do not fit the running desktop", () => {
    const gnome = { XDG_CURRENT_DESKTOP: "ubuntu:GNOME", XDG_SESSION_TYPE: "wayland", WAYLAND_DISPLAY: "wayland-0", HYPRLAND_INSTANCE_SIGNATURE: "stale" };
    expect(pickBackend(fakeDeps(["wtype", "ydotool", "hyprctl"]), gnome)).toBe("ydotool");
    expect(() => pickBackend(fakeDeps(["wtype", "xdotool", "hyprctl"]), gnome)).toThrow("ubuntu:gnome");
  });

  test("sends application shortcuts through Hyprland Lua send_shortcut", async () => {
    const deps = fakeDeps(["hyprctl"], { HYPRLAND_INSTANCE_SIGNATURE: "sig" });
    await pressShortcut("ctrl+shift+t", deps);
    expect(deps.calls).toEqual([["hyprctl", "binds", "-j"], lua("CTRL SHIFT", "t")]);
    expect(() => parseShortcut("constructor")).toThrow("Unknown key");
  });

  test("resolves a compositor bind to its Lua dispatcher expression", () => {
    const binds = 'local mainMod = "SUPER"\nlocal launchPrefix = "uwsm app -- "\nhl.bind(mainMod .. " + Return", hl.dsp.exec_cmd(launchPrefix .. TERMINAL))';
    const variables = 'TERMINAL = "kitty"';
    expect(resolveHyprlandBindDispatcher(binds, variables, ["SUPER"], "Return"))
      .toBe('hl.dsp.exec_cmd("uwsm app -- kitty")');
    expect(resolveHyprlandBindDispatcher(binds, variables, ["CTRL"], "Return")).toBeNull();
    const otherBind = 'local mainMod = "SUPER"\nhl.bind(mainMod .. " + ALT + Space", hl.dsp.window.float({ action = "toggle" }))';
    expect(resolveHyprlandBindDispatcher(otherBind, "", ["SUPER", "ALT"], "space"))
      .toBe('hl.dsp.window.float({ action = "toggle" })');
  });

  test("dispatches matching compositor shortcuts instead of sending them to the active window", async () => {
    const configDir = mkdtempSync(join(tmpdir(), "toolsmith-hypr-config-"));
    try {
      writeFileSync(join(configDir, "binds.lua"), 'local mainMod = "SUPER"\nlocal launchPrefix = "uwsm app -- "\nhl.bind(mainMod .. " + Return", hl.dsp.exec_cmd(launchPrefix .. TERMINAL))');
      writeFileSync(join(configDir, "variables.lua"), 'TERMINAL = "kitty"');
      const deps = { ...fakeDeps(["hyprctl"], { HYPRLAND_INSTANCE_SIGNATURE: "sig" }), hyprConfigDir: configDir };
      deps.run = async (argv) => {
        deps.calls.push(argv);
        if (argv[1] === "binds") return JSON.stringify([{ modmask: 64, key: "Return" }]);
        return "ok";
      };
      await pressShortcut("super+enter", deps);
      expect(deps.calls).toEqual([["hyprctl", "binds", "-j"], ["hyprctl", "dispatch", 'hl.dsp.exec_cmd("uwsm app -- kitty")']]);
    } finally {
      rmSync(configDir, { recursive: true, force: true });
    }
  });

  test("keeps ctrl+a as an application shortcut when no compositor bind matches", async () => {
    const deps = fakeDeps(["hyprctl"], { HYPRLAND_INSTANCE_SIGNATURE: "sig" });
    await pressShortcut("ctrl+a", deps);
    expect(deps.calls).toEqual([["hyprctl", "binds", "-j"], lua("CTRL", "a")]);
  });

  test("does not type anything when a later character is unsupported", async () => {
    const deps = fakeDeps(["hyprctl"], { HYPRLAND_INSTANCE_SIGNATURE: "sig" });
    await expect(typeText("ab é", deps)).rejects.toThrow("ASCII only");
    expect(deps.calls).toEqual([]);
  });

  test("uses logo for Super with wtype", async () => {
    const deps = fakeDeps(["wtype"], { WAYLAND_DISPLAY: "wayland-1" });
    await pressShortcut("super+l", deps);
    expect(deps.calls).toEqual([["wtype", "-M", "logo", "-k", "l", "-m", "logo"]]);
  });

  test("prefers wtype for Unicode typing and shortcuts", async () => {
    const deps = fakeDeps(["wtype", "hyprctl"], { WAYLAND_DISPLAY: "wayland-1", HYPRLAND_INSTANCE_SIGNATURE: "sig" });
    await typeText("halo é", deps);
    await pressShortcut("ctrl+shift+t", deps);
    expect(deps.calls).toEqual([
      ["wtype", "--", "halo é"],
      ["wtype", "-M", "ctrl", "-M", "shift", "-k", "t", "-m", "shift", "-m", "ctrl"],
    ]);
  });

  test("clear error when no backend is available", async () => {
    const deps = fakeDeps([]);
    await expect(typeText("halo", deps)).rejects.toThrow("No desktop keyboard backend");
    expect(() => pickBackend(deps, sessionEnv(deps))).toThrow("Install wtype");
  });

  test("session env fills runtime dir", () => {
    const env = sessionEnv(fakeDeps([], {}));
    expect(env.XDG_RUNTIME_DIR).toBe("/run/user/1000");
  });

  test("discovers a non-default Wayland socket from the runtime directory", () => {
    const runtime = mkdtempSync(join(tmpdir(), "toolsmith-wayland-"));
    try {
      writeFileSync(join(runtime, "wayland-0"), "");
      writeFileSync(join(runtime, "wayland-2"), "");
      const deps = { ...fakeDeps([], {}), env: { XDG_RUNTIME_DIR: runtime } };
      expect(sessionEnv(deps).WAYLAND_DISPLAY).toBe("wayland-0");
    } finally {
      rmSync(runtime, { recursive: true, force: true });
    }
  });
});
