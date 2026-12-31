import { describe, expect, test } from "bun:test";
import { buildYdotoolKeyArgs, parseShortcut, pickBackend, pressShortcut, sessionEnv, typeText, type KeyboardDeps } from "../src/modules/computer/linux/keyboard";

function fakeDeps(installed: string[], env: Record<string, string> = {}): KeyboardDeps & { calls: string[][] } {
  const calls: string[][] = [];
  return {
    calls,
    which: (name) => (installed.includes(name) ? `/usr/bin/${name}` : null),
    run: async (argv) => { calls.push(argv); return "ok"; },
    env,
    socketReady: () => true,
    uid: 1000,
  };
}

describe("desktop keyboard", () => {
  test("parses shortcuts and rejects unknown keys", () => {
    expect(parseShortcut("ctrl+shift+t")).toEqual({ modifiers: ["CTRL", "SHIFT"], key: "t" });
    expect(parseShortcut("super+l")).toEqual({ modifiers: ["SUPER"], key: "l" });
    expect(parseShortcut("enter")).toEqual({ modifiers: [], key: "Return" });
    expect(parseShortcut("ctrl++")).toEqual({ modifiers: ["CTRL", "SHIFT"], key: "equal" });
    expect(() => parseShortcut("hyper+x")).toThrow("Unknown modifier");
    expect(() => parseShortcut("ctrl+banana")).toThrow("Unknown key");
    expect(() => parseShortcut("constructor")).toThrow("Unknown key");
  });

  test("sends compositor-style shortcuts as real ydotool key events without inspecting Hyprland", async () => {
    const deps = fakeDeps(["ydotool", "wtype", "xdotool", "hyprctl"], {
      XDG_CURRENT_DESKTOP: "Hyprland", XDG_SESSION_TYPE: "wayland", WAYLAND_DISPLAY: "wayland-1",
      HYPRLAND_INSTANCE_SIGNATURE: "must-not-be-read-or-used",
    });
    const cases = [
      ["super+enter", ["125:1", "28:1", "28:0", "125:0"]],
      ["super+u", ["125:1", "22:1", "22:0", "125:0"]],
      ["super+b", ["125:1", "48:1", "48:0", "125:0"]],
      ["ctrl+alt+l", ["29:1", "56:1", "38:1", "38:0", "56:0", "29:0"]],
    ] as const;
    for (const [shortcut, events] of cases) {
      const result = await pressShortcut(shortcut, deps);
      expect(result.backend).toBe("ydotool");
      expect(deps.calls.at(-1)).toEqual(["ydotool", "key", ...events]);
    }
    expect(deps.calls.every((argv) => argv[0] === "ydotool")).toBe(true);
  });

  test("selects ydotool before fallbacks and uses wtype only when ydotool is unavailable on Wayland", () => {
    const wayland = { XDG_SESSION_TYPE: "wayland", WAYLAND_DISPLAY: "wayland-1", XDG_CURRENT_DESKTOP: "Hyprland" };
    expect(pickBackend(fakeDeps(["ydotool", "wtype", "xdotool"]), wayland)).toBe("ydotool");
    expect(pickBackend(fakeDeps(["wtype", "xdotool", "hyprctl"]), wayland)).toBe("wtype");
    expect(() => pickBackend(fakeDeps(["xdotool", "hyprctl"]), wayland)).toThrow("No desktop keyboard backend");
  });

  test("uses xdotool only as the X11 fallback", () => {
    const x11 = { XDG_SESSION_TYPE: "x11", DISPLAY: ":0", XDG_CURRENT_DESKTOP: "XFCE" };
    expect(pickBackend(fakeDeps(["ydotool", "xdotool"]), x11)).toBe("ydotool");
    expect(pickBackend(fakeDeps(["xdotool"]), x11)).toBe("xdotool");
  });

  test("finds bundled ydotool outside PATH for typing and shortcuts", async () => {
    const deps = fakeDeps(["hyprctl"], { XDG_SESSION_TYPE: "wayland", WAYLAND_DISPLAY: "wayland-1", PATH: "/usr/bin:/bin" });
    deps.ydotoolPath = "/home/pstar7/.toolsmith/bin/ydotool";
    await typeText("hello", deps);
    const pressed = await pressShortcut("ctrl+l", deps);
    expect(pressed.backend).toBe("ydotool");
    expect(deps.calls).toEqual([
      ["ydotool", "type", "--escape=0", "--key-delay=5", "--key-hold=5", "--", "hello"],
      ["ydotool", "key", "29:1", "38:1", "38:0", "29:0"],
    ]);
    expect(deps.calls.every((argv) => argv[0] !== "hyprctl")).toBe(true);
  });

  test("types and presses through wtype when ydotool is unavailable", async () => {
    const deps = fakeDeps(["wtype"], { WAYLAND_DISPLAY: "wayland-1" });
    await typeText("halo é", deps);
    await pressShortcut("ctrl+shift+t", deps);
    expect(deps.calls).toEqual([
      ["wtype", "--", "halo é"],
      ["wtype", "-M", "ctrl", "-M", "shift", "-k", "t", "-m", "shift", "-m", "ctrl"],
    ]);
  });

  test("types and presses through xdotool only when ydotool is unavailable on X11", async () => {
    const deps = fakeDeps(["xdotool"], { XDG_SESSION_TYPE: "x11", DISPLAY: ":0" });
    await typeText("hello", deps);
    await pressShortcut("ctrl+alt+l", deps);
    expect(deps.calls).toEqual([
      ["xdotool", "type", "--clearmodifiers", "--", "hello"],
      ["xdotool", "key", "--clearmodifiers", "ctrl+alt+l"],
    ]);
  });

  test("does not switch away from active ydotool for Unicode typing", async () => {
    const deps = fakeDeps(["ydotool", "wtype"], { WAYLAND_DISPLAY: "wayland-1" });
    await expect(typeText("halo é", deps)).rejects.toThrow("ydotool can only type ASCII");
    expect(deps.calls).toEqual([]);
  });

  test("clear error when no backend is available", async () => {
    const deps = fakeDeps([]);
    await expect(typeText("halo", deps)).rejects.toThrow("No desktop keyboard backend");
    expect(() => pickBackend(deps, sessionEnv(deps))).toThrow("systemctl --user");
  });

  test("session env fills runtime dir", () => {
    const env = sessionEnv(fakeDeps([], {}));
    expect(env.XDG_RUNTIME_DIR).toBe("/run/user/1000");
  });

  test("discovers a non-default Wayland socket from the runtime directory", () => {
    const deps = fakeDeps([], { XDG_RUNTIME_DIR: "/nonexistent-runtime" });
    expect(sessionEnv(deps).WAYLAND_DISPLAY).toBeUndefined();
  });

  test("builds ydotool key events with modifiers released in reverse order", () => {
    expect(buildYdotoolKeyArgs(["SUPER"], "Return")).toEqual(["ydotool", "key", "125:1", "28:1", "28:0", "125:0"]);
  });
});
