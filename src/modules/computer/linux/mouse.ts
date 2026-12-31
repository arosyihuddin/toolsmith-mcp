import type { MouseButton, ScrollDirection } from "../input";
import { defaultDeps, detectSession, sessionEnv, ydotoolReady, YDOTOOL_SETUP, type InputDeps } from "./input";

/** Desktop mouse input. ydotool is the primary Linux backend for every action. */
type MouseBackend = "ydotool" | "xdotool";

function pickMouseBackend(deps: InputDeps, env: Record<string, string>): MouseBackend {
  const session = detectSession(env);
  if (ydotoolReady(deps, env)) return "ydotool";
  if (session.type === "x11" && env.DISPLAY && deps.which("xdotool")) return "xdotool";
  throw new Error(
    `No desktop mouse backend is available for this session (desktop: ${session.desktop}, type: ${session.type}). ${YDOTOOL_SETUP}`,
  );
}

function assertInteger(name: string, value: number, min: number, max: number) {
  if (!Number.isInteger(value) || value < min || value > max) {
    throw new Error(`${name} must be a whole number from ${min} to ${max}.`);
  }
}

export async function mouseMove(x: number, y: number, relative = false, deps: InputDeps = defaultDeps()) {
  assertInteger("x", x, -32768, 32767);
  assertInteger("y", y, -32768, 32767);
  const env = sessionEnv(deps);
  const backend = pickMouseBackend(deps, env);
  if (backend === "ydotool") {
    // ydotool jumps to the top-left corner first, so it cannot reach negative positions.
    if (!relative && (x < 0 || y < 0)) throw new Error("Absolute x and y must not be negative with ydotool.");
    await deps.run(["ydotool", "mousemove", ...(relative ? [] : ["--absolute"]), "-x", String(x), "-y", String(y)], env);
  } else if (backend === "xdotool") {
    await deps.run(["xdotool", relative ? "mousemove_relative" : "mousemove", "--", String(x), String(y)], env);
  }
  return { moved: true, backend, x, y, relative };
}

const YDOTOOL_BUTTONS: Record<MouseButton, string> = { left: "0xC0", right: "0xC1", middle: "0xC2" };
const XDOTOOL_BUTTONS: Record<MouseButton, string> = { left: "1", middle: "2", right: "3" };

export async function mouseClick(button: MouseButton = "left", clicks = 1, deps: InputDeps = defaultDeps()) {
  assertInteger("clicks", clicks, 1, 3);
  const env = sessionEnv(deps);
  const backend = pickMouseBackend(deps, env);
  if (backend === "ydotool") {
    await deps.run(["ydotool", "click", `--repeat=${clicks}`, YDOTOOL_BUTTONS[button]], env);
  } else {
    await deps.run(["xdotool", "click", "--repeat", String(clicks), XDOTOOL_BUTTONS[button]], env);
  }
  return { clicked: true, backend, button, clicks };
}

/** REL_WHEEL is positive upward, REL_HWHEEL positive to the right. */
const WHEEL: Record<ScrollDirection, { x: number; y: number; xdotool: string }> = {
  up: { x: 0, y: 1, xdotool: "4" },
  down: { x: 0, y: -1, xdotool: "5" },
  left: { x: -1, y: 0, xdotool: "6" },
  right: { x: 1, y: 0, xdotool: "7" },
};

export async function mouseScroll(direction: ScrollDirection, amount = 3, deps: InputDeps = defaultDeps()) {
  assertInteger("amount", amount, 1, 50);
  const env = sessionEnv(deps);
  const backend = pickMouseBackend(deps, env);
  const wheel = WHEEL[direction];
  if (backend === "ydotool") {
    await deps.run(["ydotool", "mousemove", "--wheel", "-x", String(wheel.x * amount), "-y", String(wheel.y * amount)], env);
  } else {
    await deps.run(["xdotool", "click", "--repeat", String(amount), wheel.xdotool], env);
  }
  return { scrolled: true, backend, direction, amount };
}
