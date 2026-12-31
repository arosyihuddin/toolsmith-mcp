import { describe, expect, test } from "bun:test";
import { mouseClick, mouseMove, mouseScroll } from "../src/modules/computer/linux/mouse";
import type { InputDeps } from "../src/modules/computer/linux/input";

function fakeDeps(installed: string[], env: Record<string, string> = {}, socket = true) {
  const calls: string[][] = [];
  const envs: Record<string, string>[] = [];
  const deps: InputDeps = {
    which: (name) => (installed.includes(name) ? `/usr/bin/${name}` : null),
    run: async (argv, runEnv) => { calls.push(argv); envs.push(runEnv); return "ok"; },
    env: { XDG_RUNTIME_DIR: "/run/user/1000", ...env },
    socketReady: () => socket,
  };
  return { deps, calls, envs };
}

describe("desktop mouse", () => {
  test("builds ydotool commands for move, click and scroll", async () => {
    const { deps, calls, envs } = fakeDeps(["ydotool", "xdotool", "hyprctl"], {
      XDG_SESSION_TYPE: "wayland", XDG_CURRENT_DESKTOP: "Hyprland", HYPRLAND_INSTANCE_SIGNATURE: "unused",
    });
    await mouseMove(10, 20, false, deps);
    await mouseMove(-5, 6, true, deps);
    await mouseClick("right", 2, deps);
    await mouseScroll("down", 4, deps);
    expect(calls).toEqual([
      ["ydotool", "mousemove", "--absolute", "-x", "10", "-y", "20"],
      ["ydotool", "mousemove", "-x", "-5", "-y", "6"],
      ["ydotool", "click", "--repeat=2", "0xC1"],
      ["ydotool", "mousemove", "--wheel", "-x", "0", "-y", "-4"],
    ]);
    expect(envs[0]!.YDOTOOL_SOCKET).toBe("/run/user/1000/.ydotool_socket");
    expect(calls.every((argv) => argv[0] !== "hyprctl")).toBe(true);
  });

  test("finds bundled ydotool outside the dev server PATH", async () => {
    const { deps, calls, envs } = fakeDeps(["hyprctl"], { XDG_SESSION_TYPE: "wayland" });
    deps.ydotoolPath = "/home/pstar7/.toolsmith/bin/ydotool";
    deps.env.PATH = "/usr/bin:/bin";
    expect((await mouseMove(12, 34, false, deps)).backend).toBe("ydotool");
    expect((await mouseClick("left", 1, deps)).backend).toBe("ydotool");
    expect((await mouseScroll("down", 2, deps)).backend).toBe("ydotool");
    expect(calls).toEqual([
      ["ydotool", "mousemove", "--absolute", "-x", "12", "-y", "34"],
      ["ydotool", "click", "--repeat=1", "0xC0"],
      ["ydotool", "mousemove", "--wheel", "-x", "0", "-y", "-2"],
    ]);
    expect(envs[0]!.PATH).toBe("/home/pstar7/.toolsmith/bin:/usr/bin:/bin");
  });

  test("uses xdotool only when ydotool is unavailable on X11", async () => {
    const { deps, calls } = fakeDeps(["xdotool", "hyprctl"], { XDG_SESSION_TYPE: "x11", DISPLAY: ":0" }, false);
    expect((await mouseMove(5, 10, true, deps)).backend).toBe("xdotool");
    await mouseClick("right", 2, deps);
    expect(calls).toEqual([
      ["xdotool", "mousemove_relative", "--", "5", "10"],
      ["xdotool", "click", "--repeat", "2", "3"],
    ]);
  });

  test("does not use hyprctl as an input fallback", async () => {
    const { deps, calls } = fakeDeps(["hyprctl", "xdotool"], { XDG_SESSION_TYPE: "wayland", WAYLAND_DISPLAY: "wayland-1" }, false);
    await expect(mouseMove(5, 10, true, deps)).rejects.toThrow("No desktop mouse backend");
    expect(calls).toEqual([]);
  });

  test("rejects invalid values before running anything", async () => {
    const { deps, calls } = fakeDeps(["ydotool"]);
    await expect(mouseMove(1.5, 0, false, deps)).rejects.toThrow("whole number");
    await expect(mouseMove(-1, 0, false, deps)).rejects.toThrow("negative");
    await expect(mouseClick("left", 9, deps)).rejects.toThrow("from 1 to 3");
    expect(calls).toEqual([]);
  });
});
