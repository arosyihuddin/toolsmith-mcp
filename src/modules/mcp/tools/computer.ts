import { registerExposedTool } from "./register";
import { z } from "zod";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { takeScreenshot, listWindows, activeWindow, listApps, keyboardType, keyboardShortcut } from "../../computer";
import { errorMessage, errorResult, result } from "./shared";
import { createShortcut, deleteShortcut, findShortcut, listShortcuts } from "../../computer/shortcuts";
import { isToolExposed } from "../../../control-plane/tools/exposure";
import { getToolPermission } from "../../../control-plane/tools/permissions";
import { evaluateCustomPermissionRule } from "../../../control-plane/tools/custom-rules";

/** A saved shortcut must not get around a block the user put on keyboard_shortcut. */
function keyboardShortcutBlocked(shortcut: string): boolean {
  if (!isToolExposed("keyboard_shortcut")) return true;
  const { permission, customRule } = getToolPermission("keyboard_shortcut", "medium");
  return permission === "blocked" || (permission === "custom" &&
    evaluateCustomPermissionRule(customRule, { name: "keyboard_shortcut", risk: "medium", args: { shortcut } }) === "block");
}

const keyboardInput = { readOnlyHint: false, destructiveHint: true, idempotentHint: false, openWorldHint: false } as const;
const screenshotOutput = { readOnlyHint: true, destructiveHint: false, idempotentHint: false, openWorldHint: false } as const;

export function registerComputerTools(server: McpServer) {
  registerExposedTool(server, "window_list", {
    description: "List currently open desktop windows and their workspace, monitor, application, and focus state.",
    inputSchema: {}, annotations: screenshotOutput,
  }, async () => {
    try { return result({ windows: await listWindows() }); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "window_active", {
    description: "Get the desktop window that currently has keyboard focus.",
    inputSchema: {}, annotations: screenshotOutput,
  }, async () => {
    try { return result({ window: await activeWindow() }); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "app_list", {
    description: "List desktop applications available on the operating system. Supports optional search and result limit.",
    inputSchema: {
      query: z.string().optional().describe("Search by application name, id, or executable."),
      limit: z.number().int().min(1).max(100).optional().default(20).describe("Maximum number of applications to return."),
    }, annotations: screenshotOutput,
  }, async ({ query, limit }) => {
    try { return result({ apps: await listApps({ query, limit }) }); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "screenshot", {
    description: "Capture the current desktop screen as a PNG. Requires an interactive GUI session.",
    inputSchema: { output_path: z.string().min(1).optional() }, annotations: screenshotOutput,
  }, async ({ output_path }) => {
    try {
      const image = await takeScreenshot(output_path);
      return { content: [
        { type: "text", text: JSON.stringify({ mime_type: image.mime_type, size_bytes: image.size_bytes, path: image.path }) },
        { type: "image", data: image.data_base64, mimeType: image.mime_type },
      ] };
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "keyboard_type", {
    description: "Type text into the focused desktop window (GUI automation, not the browser). Selects Linux backends in order: wtype, ydotool, xdotool, then hyprctl (ASCII only). Check window_active first; text goes to whatever window has focus.",
    inputSchema: { text: z.string().min(1).max(4000).describe("Text to type into the focused desktop window.") },
    annotations: keyboardInput,
  }, async ({ text }) => {
    try { return result(await keyboardType(text)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "keyboard_shortcut", {
    description: "Press a desktop keyboard shortcut (GUI automation, not browser automation), e.g. ctrl+shift+t, alt+tab, super+l, enter, f5. On Hyprland, matching compositor binds run their configured desktop action; other shortcuts are sent to the focused app. Modifiers: ctrl, alt, shift, super.",
    inputSchema: { shortcut: z.string().min(1).max(64).describe("Shortcut like ctrl+shift+t.") },
    annotations: keyboardInput,
  }, async ({ shortcut }) => {
    try { return result(await keyboardShortcut(shortcut)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "shortcut", {
    description: "Manage and run the named keyboard shortcuts saved in Toolsmith. list: show names and keys. add: save a new one (needs name and keys; presses nothing and never overwrites). run: press a saved one in the focused desktop window (needs name; check window_active first). remove: delete one (needs name).",
    inputSchema: {
      action: z.enum(["list", "add", "run", "remove"]),
      name: z.string().min(1).max(64).optional().describe("Shortcut name, not case-sensitive. For add, run and remove."),
      keys: z.string().min(1).max(64).optional().describe("For add: key combination like super+enter. Modifiers: ctrl, alt, shift, super."),
    },
    annotations: keyboardInput,
  }, async ({ action, name, keys }) => {
    try {
      if (action === "list") return result({ shortcuts: listShortcuts().map((item) => ({ name: item.name, keys: item.keys })) });
      if (!name) return errorResult(`name is required for ${action}.`);
      if (action === "add") {
        const saved = createShortcut({ name, keys });
        return result({ saved: true, name: saved.name, keys: saved.keys });
      }
      const saved = findShortcut(name);
      if (!saved) return errorResult(`No saved shortcut named "${name}". Use action list to see the names.`);
      if (action === "remove") {
        deleteShortcut(saved.id);
        return result({ removed: true, name: saved.name });
      }
      if (keyboardShortcutBlocked(saved.keys)) return errorResult("keyboard_shortcut is turned off or blocked, so saved shortcuts cannot be run.");
      return result({ name: saved.name, ...(await keyboardShortcut(saved.keys)) });
    } catch (error) { return errorResult(errorMessage(error)); }
  });
}
