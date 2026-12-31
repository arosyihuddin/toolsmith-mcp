export { takeLinuxScreenshot as takeScreenshot } from "./screenshot";
export { listLinuxWindows as listWindows, getLinuxActiveWindow as activeWindow } from "./windows";
export { listLinuxApps as listApps } from "./apps";
export type { InputDeps } from "./input";
export type { DesktopWindow, ActiveWindow } from "./windows";
export type { DesktopApp } from "./apps";
export { typeText as keyboardType, pressShortcut as keyboardShortcut } from "./keyboard";
export { mouseMove, mouseClick, mouseScroll } from "./mouse";
