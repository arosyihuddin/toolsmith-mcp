import { accessSync, constants, existsSync, readdirSync, statSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";

/** Shared plumbing for Linux keyboard and mouse input. See docs/desktop-input.md. */

export interface InputDeps {
  /** Resolve an executable name to a path, or null when not installed. */
  which: (name: string) => string | null;
  /** Run argv (never a shell string); resolves on exit code 0. */
  run: (argv: string[], env: Record<string, string>) => Promise<string | void>;
  env: Record<string, string | undefined>;
  uid?: number;
  /** True when a ydotoold socket at this path can be written to. */
  socketReady?: (path: string) => boolean;
  /** Absolute path to the bundled ydotool executable, when it is outside PATH. */
  ydotoolPath?: string;
}

/** Fill in GUI session env the Toolsmith service may not inherit. */
export function sessionEnv(deps: InputDeps): Record<string, string> {
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(deps.env)) if (value) env[name] = value;
  const uid = deps.uid ?? (typeof process.getuid === "function" ? process.getuid() : 1000);
  if (!env.XDG_RUNTIME_DIR) env.XDG_RUNTIME_DIR = `/run/user/${uid}`;
  const desktops = desktopNames(env);
  if (!env.WAYLAND_DISPLAY && env.XDG_SESSION_TYPE !== "x11") {
    try {
      const sockets = readdirSync(env.XDG_RUNTIME_DIR)
        .filter((name) => /^wayland-\d+$/.test(name))
        .sort((a, b) => Number(a.slice(8)) - Number(b.slice(8)));
      const socket = sockets.find((name) => existsSync(`${env.XDG_RUNTIME_DIR}/${name}`));
      if (socket) env.WAYLAND_DISPLAY = socket;
    } catch { /* no accessible Wayland runtime directory */ }
  }
  return env;
}

function desktopNames(env: Record<string, string>): string[] {
  return (env.XDG_CURRENT_DESKTOP ?? "").toLowerCase().split(":").filter(Boolean);
}

export function detectSession(env: Record<string, string>) {
  const names = desktopNames(env);
  const type = env.XDG_SESSION_TYPE === "wayland" || env.XDG_SESSION_TYPE === "x11"
    ? env.XDG_SESSION_TYPE
    : env.WAYLAND_DISPLAY ? "wayland" : env.DISPLAY ? "x11" : "unknown";
  // GNOME and KDE do not offer the Wayland virtual-keyboard protocol wtype needs.
  const virtualKeyboard = !names.includes("gnome") && !names.includes("kde");
  return { type, virtualKeyboard, desktop: names.join(":") || "unknown" };
}

export const YDOTOOL_SETUP =
  "Run `toolsmith setup-input` to set up the bundled ydotool. Without the bundle, install ydotool 1.0 or newer, " +
  "give your user access to /dev/uinput and run `systemctl --user enable --now ydotool.service`. See docs/desktop-input.md.";

function socketWritable(path: string): boolean {
  try {
    if (!statSync(path).isSocket()) return false;
    accessSync(path, constants.W_OK);
    return true;
  } catch {
    return false;
  }
}

/**
 * ydotool only works with a reachable ydotoold daemon. When one is found, its
 * socket is put in env.YDOTOOL_SOCKET so the client talks to that daemon.
 */
export function ydotoolReady(deps: InputDeps, env: Record<string, string>): boolean {
  const binary = deps.which("ydotool") ?? deps.ydotoolPath;
  if (!binary) return false;
  // Dev servers and systemd services often have a deliberately minimal PATH.
  // The installer keeps the bundled client in ~/.toolsmith/bin, so make it
  // available both to this process and to the child command spawned below.
  const binaryDir = dirname(binary);
  const pathEntries = (env.PATH ?? "").split(":").filter(Boolean);
  if (!pathEntries.includes(binaryDir)) env.PATH = [binaryDir, ...pathEntries].join(":");
  const candidates = env.YDOTOOL_SOCKET
    ? [env.YDOTOOL_SOCKET]
    : [`${env.XDG_RUNTIME_DIR}/.ydotool_socket`, "/tmp/.ydotool_socket"];
  const socket = candidates.find(deps.socketReady ?? socketWritable);
  if (!socket) return false;
  env.YDOTOOL_SOCKET = socket;
  return true;
}

export function defaultDeps(): InputDeps {
  const bundledYdotool = join(homedir(), ".toolsmith", "bin", "ydotool");
  let executableBundledYdotool: string | undefined;
  try { accessSync(bundledYdotool, constants.X_OK); executableBundledYdotool = bundledYdotool; } catch { /* bundle not installed */ }
  return {
    which: (name) => Bun.which(name),
    ydotoolPath: executableBundledYdotool,
    env: process.env,
    run: async (argv, env) => {
      const proc = Bun.spawn(argv, { stdout: "pipe", stderr: "pipe", env });
      const [stdout, stderr, code] = await Promise.all([
        new Response(proc.stdout).text(), new Response(proc.stderr).text(), proc.exited,
      ]);
      if (code !== 0) throw new Error(stderr.trim() || stdout.trim() || `${argv[0]} failed with exit code ${code}`);
      return stdout;
    },
  };
}
