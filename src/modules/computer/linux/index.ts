export { takeLinuxScreenshot as takeScreenshot } from "./screenshot";
export { listLinuxWindows as listWindows, getLinuxActiveWindow as activeWindow } from "./windows";
export { listLinuxApps as listApps } from "./apps";
export type { DesktopWindow, ActiveWindow } from "./windows";
export type { DesktopApp } from "./apps";
export { typeText as keyboardType, pressShortcut as keyboardShortcut } from "./keyboard";
