import { existsSync, readFileSync, readdirSync } from "node:fs";

/**
 * Desktop keyboard input for GUI automation (not browser automation).
 *
 * Backend order, lightest first and no new packages:
 *  1. wtype   (Wayland virtual-keyboard; full Unicode typing)
 *  2. ydotool (uinput daemon; Unicode typing and Linux input keycodes)
 *  3. xdotool (X11 sessions only; under Wayland it reaches XWayland windows only)
 *  4. hyprctl Lua dispatch (Hyprland; registered compositor binds are dispatched
 *     through their configured hl.dsp action, app shortcuts use send_shortcut)
 *
 * The running session is detected first; backends that cannot work on it are skipped.
 *
 * Writing /dev/uinput directly needs write permission on the device node
 * (root-only by default, or a udev rule granting the user access), so it is
 * not used unless a helper above is installed.
 *
 * Go portability: every backend is an external CLI invoked with an argv
 * array, and the key/shortcut mapping is plain data, so a Go port only
 * needs os/exec with the same arguments. No Bun/Node-specific library is
 * involved; a future native /dev/uinput backend would likewise port via
 * plain syscalls in both languages.
 */

export type KeyboardBackend = "wtype" | "ydotool" | "xdotool" | "hyprctl";

export interface KeyboardDeps {
  /** Resolve an executable name to a path, or null when not installed. */
  which: (name: string) => string | null;
  /** Run argv (never a shell string); resolves on exit code 0. */
  run: (argv: string[], env: Record<string, string>) => Promise<string | void>;
  env: Record<string, string | undefined>;
  /** Hyprland Lua config directory; defaults to ~/.config/hypr/config. */
  hyprConfigDir?: string;
  /** Directory holding the Hyprland instance socket, for env discovery. */
  hyprDir?: string;
  uid?: number;
}

const MODIFIERS: Record<string, string> = {
  ctrl: "CTRL", control: "CTRL",
  alt: "ALT",
  shift: "SHIFT",
  super: "SUPER", meta: "SUPER", win: "SUPER", cmd: "SUPER",
};

const NAMED_KEYS: Record<string, string> = {
  enter: "Return", return: "Return",
  esc: "Escape", escape: "Escape",
  tab: "Tab", space: "space", backspace: "BackSpace", delete: "Delete", del: "Delete",
  insert: "Insert", home: "Home", end: "End", pageup: "Prior", pagedown: "Next",
  up: "Up", down: "Down", left: "Left", right: "Right",
  minus: "minus", equal: "equal", comma: "comma", period: "period", slash: "slash",
  backslash: "backslash", semicolon: "semicolon", apostrophe: "apostrophe",
  bracketleft: "bracketleft", bracketright: "bracketright", grave: "grave",
};

/** Base keysym + whether Shift is needed, for one printable ASCII character. */
function charKey(char: string): { key: string; shift: boolean } | null {
  if (/^[a-z0-9]$/.test(char)) return { key: char, shift: false };
  if (/^[A-Z]$/.test(char)) return { key: char.toLowerCase(), shift: true };
  const plain: Record<string, string> = {
    " ": "space", "-": "minus", "=": "equal", "[": "bracketleft", "]": "bracketright",
    "\\": "backslash", ";": "semicolon", "'": "apostrophe", ",": "comma", ".": "period",
    "/": "slash", "`": "grave", "\n": "Return", "\t": "Tab",
  };
  if (plain[char]) return { key: plain[char], shift: false };
  const shifted: Record<string, string> = {
    "!": "1", "@": "2", "#": "3", "$": "4", "%": "5", "^": "6", "&": "7", "*": "8",
    "(": "9", ")": "0", "_": "minus", "+": "equal", "{": "bracketleft", "}": "bracketright",
    "|": "backslash", ":": "semicolon", '"': "apostrophe", "<": "comma", ">": "period",
    "?": "slash", "~": "grave",
  };
  if (shifted[char]) return { key: shifted[char], shift: true };
  return null;
}

export function parseShortcut(shortcut: string): { modifiers: string[]; key: string } {
  const raw = shortcut.trim().toLowerCase();
  const parts = (raw.endsWith("++") ? [...raw.slice(0, -2).split("+"), "+"] : raw.split("+"))
    .map((part) => part.trim()).filter(Boolean);
  if (!parts.length) throw new Error("Shortcut must not be empty, e.g. \"ctrl+shift+t\".");
  const keyPart = parts[parts.length - 1]!;
  const modifiers: string[] = [];
  for (const part of parts.slice(0, -1)) {
    const modifier = Object.hasOwn(MODIFIERS, part) ? MODIFIERS[part] : undefined;
    if (!modifier) throw new Error(`Unknown modifier "${part}" in shortcut "${shortcut}". Use ctrl, alt, shift, or super.`);
    if (!modifiers.includes(modifier)) modifiers.push(modifier);
  }
  let key: string;
  if (/^f([1-9]|1[0-2])$/.test(keyPart)) key = keyPart.toUpperCase();
  else if (Object.hasOwn(NAMED_KEYS, keyPart)) key = NAMED_KEYS[keyPart]!;
  else if (keyPart.length === 1 && charKey(keyPart)) {
    const mapped = charKey(keyPart)!;
    key = mapped.key;
    if (mapped.shift && !modifiers.includes("SHIFT")) modifiers.push("SHIFT");
  } else {
    throw new Error(`Unknown key "${keyPart}" in shortcut "${shortcut}".`);
  }
  return { modifiers, key };
}

/** Fill in GUI session env the Toolsmith service may not inherit. */
export function sessionEnv(deps: KeyboardDeps): Record<string, string> {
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
  // Only look for Hyprland when no other desktop is announced (leftover sockets can linger).
  if (!desktops.length || desktops.includes("hyprland")) {
    const dir = deps.hyprDir ?? `${env.XDG_RUNTIME_DIR}/hypr`;
    const current = env.HYPRLAND_INSTANCE_SIGNATURE;
    if (!current || !existsSync(`${dir}/${current}/.socket.sock`)) {
      try {
        // Names are <commit>_<start time>_<random>; prefer the newest live instance.
        const newest = readdirSync(dir)
          .filter((name) => existsSync(`${dir}/${name}/.socket.sock`))
          .sort((a, b) => Number(b.split("_")[1] ?? 0) - Number(a.split("_")[1] ?? 0))[0];
        if (newest) env.HYPRLAND_INSTANCE_SIGNATURE = newest;
      } catch { /* no Hyprland session */ }
    }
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
  const hyprland = type !== "x11" && Boolean(env.HYPRLAND_INSTANCE_SIGNATURE) &&
    (!names.length || names.includes("hyprland"));
  // GNOME and KDE do not offer the Wayland virtual-keyboard protocol wtype needs.
  const virtualKeyboard = !names.includes("gnome") && !names.includes("kde");
  return { type, hyprland, virtualKeyboard, desktop: names.join(":") || (hyprland ? "hyprland" : "unknown") };
}

export function pickBackend(deps: KeyboardDeps, env: Record<string, string>): KeyboardBackend {
  const session = detectSession(env);
  if (session.type !== "x11" && session.virtualKeyboard && env.WAYLAND_DISPLAY && deps.which("wtype")) return "wtype";
  if (deps.which("ydotool")) return "ydotool";
  if (session.type === "x11" && env.DISPLAY && deps.which("xdotool")) return "xdotool";
  if (session.hyprland && deps.which("hyprctl")) return "hyprctl";
  throw new Error(
    `No desktop keyboard backend is available for this session (desktop: ${session.desktop}, type: ${session.type}). ` +
    "Install wtype (Hyprland/wlroots Wayland), ydotool (any session), or xdotool (X11), " +
    "or run Toolsmith inside a Hyprland session so hyprctl can be used.",
  );
}

/** hyprctl argv for Lua-config Hyprland; all values are from fixed key tables. */
function hyprctlSendShortcut(modifiers: string[], key: string): string[] {
  return ["hyprctl", "dispatch",
    `hl.dsp.send_shortcut({ mods = ${JSON.stringify(modifiers.join(" "))}, key = ${JSON.stringify(key)}, window = "activewindow" })`];
}

const HYPR_MODMASK: Record<string, number> = { SHIFT: 1, CTRL: 4, ALT: 8, SUPER: 64 };

function hyprKeyName(key: string): string {
  if (key === "space") return "Space";
  return key;
}

/** Split a Lua call's arguments without splitting nested calls or quoted strings. */
function splitLuaArguments(source: string): string[] {
  const parts: string[] = [];
  let start = 0, depth = 0, quote = "", escaped = false;
  for (let i = 0; i < source.length; i++) {
    const char = source[i]!;
    if (quote) {
      if (escaped) escaped = false;
      else if (char === "\\") escaped = true;
      else if (char === quote) quote = "";
      continue;
    }
    if (char === "\"" || char === "'") quote = char;
    else if (char === "(" || char === "{" || char === "[") depth++;
    else if (char === ")" || char === "}" || char === "]") depth--;
    else if (char === "," && depth === 0) { parts.push(source.slice(start, i).trim()); start = i + 1; }
  }
  parts.push(source.slice(start).trim());
  return parts;
}

function matchingParen(source: string, open: number): number {
  let depth = 0, quote = "", escaped = false;
  for (let i = open; i < source.length; i++) {
    const char = source[i]!;
    if (quote) {
      if (escaped) escaped = false;
      else if (char === "\\") escaped = true;
      else if (char === quote) quote = "";
      continue;
    }
    if (char === "\"" || char === "'") quote = char;
    else if (char === "(") depth++;
    else if (char === ")" && --depth === 0) return i;
  }
  return -1;
}

function luaStringVariables(source: string): Record<string, string> {
  const values: Record<string, string> = {};
  const assignment = /(?:^|\n)\s*(?:local\s+)?([A-Za-z_]\w*)\s*=\s*(["'])(.*?)\2\s*(?:--.*)?$/gm;
  for (const match of source.matchAll(assignment)) values[match[1]!] = match[3]!;
  return values;
}

function resolveLuaString(expression: string, variables: Record<string, string>): string | null {
  const tokens = expression.split(/\s*\.\.\s*/);
  let result = "";
  for (const token of tokens) {
    const value = token.match(/^(?:"((?:\\.|[^"\\])*)"|'((?:\\.|[^'\\])*)')$/);
    if (value) result += (value[1] ?? value[2] ?? "").replace(/\\([\\"'])/g, "$1");
    else if (Object.hasOwn(variables, token)) result += variables[token]!;
    else return null;
  }
  return result;
}

/**
 * Resolve only a literal `hl.dsp.*` expression from the configured bind.
 * Passing that dispatcher to `hyprctl dispatch` invokes the compositor action,
 * unlike send_shortcut which targets the active application window.
 */
export function resolveHyprlandBindDispatcher(
  bindsSource: string,
  variablesSource: string,
  modifiers: string[],
  key: string,
): string | null {
  const variables = { ...luaStringVariables(variablesSource), ...luaStringVariables(bindsSource) };
  const expectedMods = [...new Set(modifiers)].sort().join("+");
  const expectedKey = hyprKeyName(key).toLowerCase();
  let cursor = 0;
  while ((cursor = bindsSource.indexOf("hl.bind(", cursor)) !== -1) {
    const open = cursor + "hl.bind".length;
    const close = matchingParen(bindsSource, open);
    if (close < 0) break;
    const args = splitLuaArguments(bindsSource.slice(open + 1, close));
    cursor = close + 1;
    if (args.length < 2) continue;
    const bind = resolveLuaString(args[0]!, variables);
    if (!bind) continue;
    const pieces = bind.split("+").map((part) => part.trim().toUpperCase()).filter(Boolean);
    const bindKey = pieces.pop()?.toLowerCase();
    const bindMods = pieces.map((part) => part === "CONTROL" ? "CTRL" : part).sort().join("+");
    if (bindKey !== expectedKey || bindMods !== expectedMods) continue;
    const dispatcher = args[1]!.trim();
    const execCommand = dispatcher.match(/^hl\.dsp\.exec_cmd\((.*)\)$/s);
    if (execCommand) {
      const command = resolveLuaString(execCommand[1]!, variables);
      return command === null ? null : `hl.dsp.exec_cmd(${JSON.stringify(command)})`;
    }
    if (!/^hl\.dsp\.[A-Za-z_][\w.]*\s*\(/.test(dispatcher)) return null;
    // Do not forward expressions containing unresolved variable references into
    // hyprctl's separate Lua evaluation scope.
    const withoutStrings = dispatcher
      .replace(/"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'/g, "")
      .replace(/\b[A-Za-z_][A-Za-z0-9_]*\s*(?==)/g, "");
    const identifiers = withoutStrings.match(/[A-Za-z_][A-Za-z0-9_]*/g) ?? [];
    const allowed = new Set(["hl", "dsp", ...dispatcher.match(/hl\.dsp\.([A-Za-z_][\w.]*)/)?.[1]?.split(".") ?? []]);
    if (identifiers.some((name) => !allowed.has(name) && !["true", "false"].includes(name))) return null;
    return dispatcher;
  }
  return null;
}

async function hyprlandShortcutArgs(
  deps: KeyboardDeps,
  env: Record<string, string>,
  modifiers: string[],
  key: string,
): Promise<string[]> {
  const bindsOutput = await deps.run(["hyprctl", "binds", "-j"], env);
  if (typeof bindsOutput === "string") {
    let activeBind = false;
    try {
      const mask = modifiers.reduce((value, modifier) => value | (HYPR_MODMASK[modifier] ?? 0), 0);
      const binds = JSON.parse(bindsOutput) as Array<{ modmask?: number; key?: string }>;
      activeBind = binds.some((bind) => bind.modmask === mask && (bind.key ?? "").toLowerCase() === hyprKeyName(key).toLowerCase());
    } catch { /* malformed binds output: fall back to application-level input */ }
    if (activeBind) {
      const configDir = deps.hyprConfigDir ?? `${env.HOME ?? ""}/.config/hypr/config`;
      try {
        const bindsSource = readFileSync(`${configDir}/binds.lua`, "utf8");
        let variablesSource = "";
        try { variablesSource = readFileSync(`${configDir}/variables.lua`, "utf8"); } catch { /* optional */ }
        const dispatcher = resolveHyprlandBindDispatcher(bindsSource, variablesSource, modifiers, key);
        if (dispatcher) return ["hyprctl", "dispatch", dispatcher];
      } catch { /* config not readable; report below rather than silently swallowing a compositor bind */ }
      throw new Error(`Hyprland has a compositor bind for ${[...modifiers, key].join("+")}, but its Lua dispatcher could not be resolved safely. Install wtype or ydotool for real desktop key input.`);
    }
  }
  return hyprctlSendShortcut(modifiers, key);
}

export async function typeText(text: string, deps: KeyboardDeps = defaultDeps()) {
  if (!text) throw new Error("Text to type must not be empty.");
  if (text.length > 4000) throw new Error("Text to type is too long (max 4000 characters).");
  const env = sessionEnv(deps);
  const backend = pickBackend(deps, env);
  if (backend === "wtype") await deps.run(["wtype", "--", text], env);
  else if (backend === "ydotool") await deps.run(["ydotool", "type", "--", text], env);
  else if (backend === "xdotool") await deps.run(["xdotool", "type", "--clearmodifiers", "--", text], env);
  else {
    // Validate everything first so an unsupported character never leaves partial input.
    const keys = [...text].map((char) => {
      const mapped = charKey(char);
      if (!mapped) {
        throw new Error(
          `Character ${JSON.stringify(char)} cannot be typed through hyprctl send_shortcut (ASCII only). ` +
          "Install wtype for Unicode typing.",
        );
      }
      return mapped;
    });
    for (const { key, shift } of keys) await deps.run(hyprctlSendShortcut(shift ? ["SHIFT"] : [], key), env);
  }
  return { typed: true, backend, characters: text.length };
}

export async function pressShortcut(shortcut: string, deps: KeyboardDeps = defaultDeps()) {
  const { modifiers, key } = parseShortcut(shortcut);
  const env = sessionEnv(deps);
  const backend = pickBackend(deps, env);
  if (backend === "wtype") {
    const argv = ["wtype"];
    const names = modifiers.map((m) => (m === "SUPER" ? "logo" : m.toLowerCase()));
    for (const name of names) argv.push("-M", name);
    argv.push("-k", key);
    for (const name of [...names].reverse()) argv.push("-m", name);
    await deps.run(argv, env);
  } else if (backend === "xdotool") {
    const combo = [...modifiers.map((m) => m.toLowerCase()), key].join("+");
    await deps.run(["xdotool", "key", "--clearmodifiers", combo], env);
  } else if (backend === "ydotool") {
    await deps.run(buildYdotoolKeyArgs(modifiers, key), env);
  } else if (backend === "hyprctl") {
    await deps.run(await hyprlandShortcutArgs(deps, env, modifiers, key), env);
  }
  return { pressed: true, backend, shortcut, modifiers, key };
}

const LINUX_KEYCODES: Record<string, number> = {
  Escape: 1, Return: 28, Tab: 15, space: 57, BackSpace: 14, Delete: 111,
  Insert: 110, Home: 102, End: 107, Prior: 104, Next: 109,
  Up: 103, Down: 108, Left: 105, Right: 106,
  minus: 12, equal: 13, bracketleft: 26, bracketright: 27, backslash: 43,
  semicolon: 39, apostrophe: 40, comma: 51, period: 52, slash: 53, grave: 41,
  a: 30, b: 48, c: 46, d: 32, e: 18, f: 33, g: 34, h: 35, i: 23,
  j: 36, k: 37, l: 38, m: 50, n: 49, o: 24, p: 25, q: 16, r: 19,
  s: 31, t: 20, u: 22, v: 47, w: 17, x: 45, y: 21, z: 44,
  "0": 11, "1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10,
  F1: 59, F2: 60, F3: 61, F4: 62, F5: 63, F6: 64,
  F7: 65, F8: 66, F9: 67, F10: 68, F11: 87, F12: 88,
};
const MODIFIER_KEYCODES: Record<string, number> = { CTRL: 29, ALT: 56, SHIFT: 42, SUPER: 125 };

/** Build ydotool's Linux input-event keycode sequence; each key is pressed then released. */
export function buildYdotoolKeyArgs(modifiers: string[], key: string): string[] {
  const keycode = LINUX_KEYCODES[key];
  if (!keycode) throw new Error(`Key "${key}" is not supported by the ydotool key backend.`);
  const modifierCodes = modifiers.map((modifier) => {
    const code = MODIFIER_KEYCODES[modifier];
    if (!code) throw new Error(`Modifier "${modifier}" is not supported by the ydotool key backend.`);
    return code;
  });
  const events = [
    ...modifierCodes.map((code) => `${code}:1`),
    `${keycode}:1`,
    `${keycode}:0`,
    ...modifierCodes.slice().reverse().map((code) => `${code}:0`),
  ];
  return ["ydotool", "key", ...events];
}

function defaultDeps(): KeyboardDeps {
  return {
    which: (name) => Bun.which(name),
    env: process.env,
    run: async (argv, env) => {
      const proc = Bun.spawn(argv, { stdout: "pipe", stderr: "pipe", env });
      const [stdout, stderr, code] = await Promise.all([
        new Response(proc.stdout).text(), new Response(proc.stderr).text(), proc.exited,
      ]);
      if (code !== 0) throw new Error(stderr.trim() || stdout.trim() || `${argv[0]} failed with exit code ${code}`);
      // hyprctl prints "ok" on success and an error string otherwise, exit 0 either way.
      if (argv[0] === "hyprctl" && argv[1] === "dispatch" && stdout.trim() && stdout.trim() !== "ok") throw new Error(stdout.trim());
      return stdout;
    },
  };
}
