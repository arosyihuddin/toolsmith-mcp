/**
 * Desktop keyboard input for GUI automation (not browser automation).
 *
 * ydotool is the primary backend on every Linux desktop (see ./input.ts).
 * Fallbacks are used only when ydotool or its daemon is unavailable:
 *  - wtype   (Wayland virtual-keyboard; full Unicode typing)
 *  - xdotool (X11 sessions only)
 *
 * ydotool sends real kernel input events, so compositor binds fire on their own.
 * It sends keycodes (US layout assumed) and can only type ASCII.
 */
import { defaultDeps, detectSession, sessionEnv, ydotoolReady, YDOTOOL_SETUP, type InputDeps } from "./input";

export { sessionEnv, detectSession };
export type KeyboardDeps = InputDeps;

export type KeyboardBackend = "wtype" | "ydotool" | "xdotool";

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

export function pickBackend(deps: KeyboardDeps, env: Record<string, string>): KeyboardBackend {
  const session = detectSession(env);
  if (ydotoolReady(deps, env)) return "ydotool";
  if (session.type !== "x11" && session.virtualKeyboard && env.WAYLAND_DISPLAY && deps.which("wtype")) return "wtype";
  if (session.type === "x11" && env.DISPLAY && deps.which("xdotool")) return "xdotool";
  throw new Error(
    `No desktop keyboard backend is available for this session (desktop: ${session.desktop}, type: ${session.type}). ${YDOTOOL_SETUP}`,
  );
}

export async function typeText(text: string, deps: KeyboardDeps = defaultDeps()) {
  if (!text) throw new Error("Text to type must not be empty.");
  if (text.length > 4000) throw new Error("Text to type is too long (max 4000 characters).");
  const env = sessionEnv(deps);
  const backend = pickBackend(deps, env);
  // ydotool silently mangles non-ASCII. Do not silently switch to a second
  // backend while the configured primary backend is available.
  if (backend === "ydotool" && /[^\t\n\x20-\x7e]/.test(text)) {
    throw new Error("ydotool can only type ASCII text. Unicode typing requires ydotool to be unavailable and a compatible fallback installed.");
  }
  if (backend === "wtype") await deps.run(["wtype", "--", text], env);
  else if (backend === "ydotool") {
    // --escape=0: keep backslashes literal. Short delays so long text does not time out.
    await deps.run(["ydotool", "type", "--escape=0", "--key-delay=5", "--key-hold=5", "--", text], env);
  }
  else if (backend === "xdotool") await deps.run(["xdotool", "type", "--clearmodifiers", "--", text], env);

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
