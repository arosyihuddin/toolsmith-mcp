import type { MouseButton, ScrollDirection } from "./input";
import * as linux from "./linux";
import * as macos from "./macos";
import * as windows from "./windows";

const platform = process.platform;
const computer = platform === "linux" ? linux : platform === "darwin" ? macos : platform === "win32" ? windows : null;
if (!computer) throw new Error("Unsupported OS: " + platform);

export const takeScreenshot = computer.takeScreenshot;
export const listApps = computer.listApps;

export async function listWindows() {
  if (platform !== "linux") throw new Error("Window listing is only supported on Linux");
  return linux.listWindows();
}

export async function activeWindow() {
  if (platform !== "linux") throw new Error("Active window lookup is only supported on Linux");
  return linux.activeWindow();
}
export async function keyboardType(text: string) {
  if (platform !== "linux") throw new Error("Desktop keyboard typing is only supported on Linux");
  return linux.keyboardType(text);
}
export async function keyboardShortcut(shortcut: string) {
  if (platform !== "linux") throw new Error("Desktop keyboard shortcuts are only supported on Linux");
  return linux.keyboardShortcut(shortcut);
}
export async function mouseMove(x: number, y: number, relative?: boolean) {
  if (platform !== "linux") throw new Error("Desktop mouse control is only supported on Linux");
  return linux.mouseMove(x, y, relative);
}
export async function mouseClick(button?: MouseButton, clicks?: number) {
  if (platform !== "linux") throw new Error("Desktop mouse control is only supported on Linux");
  return linux.mouseClick(button, clicks);
}
export async function mouseScroll(direction: ScrollDirection, amount?: number) {
  if (platform !== "linux") throw new Error("Desktop mouse control is only supported on Linux");
  return linux.mouseScroll(direction, amount);
}
