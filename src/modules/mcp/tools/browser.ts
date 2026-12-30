import { registerExposedTool } from "./register";
import { z } from "zod";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { browserCallerFromClientInfo, browserClientManager } from "../../browser";
import type { BrowserMethod } from "../../browser";
import { errorMessage, errorResult, result } from "./shared";
import { listCredentialsForModel, resolveCredentialForFill } from "../../credentials/store";
import { loadUploadFiles, UPLOAD_MAX_FILES } from "./browser-upload";

const readOnly = { readOnlyHint: true, destructiveHint: false, idempotentHint: true, openWorldHint: false } as const;
const readOnlyOnce = { readOnlyHint: true, destructiveHint: false, idempotentHint: false, openWorldHint: false } as const;
const webAction = { readOnlyHint: false, destructiveHint: false, idempotentHint: false, openWorldHint: true } as const;
const browserState = { readOnlyHint: false, destructiveHint: false, idempotentHint: true, openWorldHint: false } as const;
const destructive = { readOnlyHint: false, destructiveHint: true, idempotentHint: false, openWorldHint: false } as const;

const clientArg = z.string().min(1).optional()
  .describe("Browser extension clientId or label to use when several extensions are connected. Defaults to the most recently connected extension.");
const tabIdArg = z.number().int().positive().optional()
  .describe("Tab id from browser_tab_list. Defaults to the active tab.");
const refArg = z.string().min(1)
  .describe("Element ref from the latest browser_snapshot, for example e12 or [ref=e12]; elements inside an iframe have refs like f7:e12.");

const EXTENSION_HINT = "Requires the Toolsmith browser extension connected with browser control enabled.";

function normalizeRef(ref: string): string {
  const match = ref.trim().match(/^(?:\[ref=)?((?:f\d+:)?e\d+)\]?$/);
  return match ? match[1] : ref.trim();
}

// An extension older than the tool answers "Metode tidak dikenal" for
// methods it does not have; say what to do about it.
function newerExtensionHint(message: string): string {
  return /Metode tidak dikenal/i.test(message)
    ? `${message}. This needs Toolsmith Extension 0.6.0 or newer: update the extension and reload it in chrome://extensions.`
    : message;
}

function assertWebUrl(url: string): string {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    throw new Error(`Invalid URL: ${url}`);
  }
  if (!["http:", "https:", "about:"].includes(parsed.protocol)) {
    throw new Error(`Refusing to open non-web URL scheme '${parsed.protocol}'. Only http, https, and about URLs are allowed.`);
  }
  return parsed.href;
}


function screenshotContent(data: unknown) {
  const record = data && typeof data === "object" && !Array.isArray(data)
    ? data as Record<string, unknown>
    : {};
  const base64 = [record.data, record.base64, record.png, record.image]
    .find((value): value is string => typeof value === "string" && value.length > 0);
  if (!base64) return result(data);
  const mimeType = typeof record.mimeType === "string" ? record.mimeType
    : typeof record.mime_type === "string" ? record.mime_type
    : "image/png";
  const { data: _data, base64: _base64, png: _png, image: _image, ...meta } = record;
  return {
    content: [
      { type: "text" as const, text: JSON.stringify({ mime_type: mimeType, ...meta }, null, 2) },
      { type: "image" as const, data: base64, mimeType },
    ],
  };
}

export function registerBrowserTools(server: McpServer) {
  // Commands carry the calling MCP client's identity so the extension can
  // show who is driving the tab (name + icon from clientInfo).
  const dispatch = (method: BrowserMethod, params: Record<string, unknown>, client?: string, timeoutMs?: number) =>
    browserClientManager.dispatch(method, params, {
      client,
      timeoutMs,
      caller: browserCallerFromClientInfo(server.server.getClientVersion()),
    });

  registerExposedTool(server, "browser_tab_list", {
    description: `List open tabs in the connected browser, including Toolsmith groupId for tabs managed by a Toolsmith tab group. Use that groupId with browser_done to finish only that group. ${EXTENSION_HINT}`,
    inputSchema: { client: clientArg }, annotations: readOnly,
  }, async ({ client }) => {
    try {
      const tabs = await dispatch("tabs.list", {}, client);
      return result({ clients: browserClientManager.listClients(), tabs });
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_tab_new", {
    description: `Open a new browser tab, optionally at a URL. The tab opens in the background so the user's current tab stays in front; use the returned tabId with other browser tools (they work on background tabs), and browser_tab_select only when the user should see it. ${EXTENSION_HINT}`,
    inputSchema: {
      url: z.string().min(1).optional().describe("URL to open in the new tab. Only http, https, and about URLs are allowed."),
      client: clientArg,
    }, annotations: webAction,
  }, async ({ url, client }) => {
    try { return result(await dispatch("tabs.new", url ? { url: assertWebUrl(url) } : {}, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_tab_close", {
    description: `Close a browser tab by id. Unsaved page state in that tab is lost. ${EXTENSION_HINT}`,
    inputSchema: {
      tabId: z.number().int().positive().describe("Tab id from browser_tab_list."),
      client: clientArg,
    }, annotations: destructive,
  }, async ({ tabId, client }) => {
    try { return result(await dispatch("tabs.close", { tabId }, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_done", {
    description: `Finish one Toolsmith tab group only. Get groupId from browser_tab_list; other groups and existing user tabs are unaffected. Set closeTabs to true to close only tabs opened by Toolsmith in that group; user-owned or user-taken-over tabs stay open. Without this call the group status turns done after a minute without browser commands. ${EXTENSION_HINT}`,
    inputSchema: {
      groupId: z.number().int().positive().describe("Toolsmith groupId from browser_tab_list. Required when more than one group exists; always specify the target group."),
      closeTabs: z.boolean().optional().describe("Close only tabs opened by Toolsmith in this group. Default false: keep them open."),
      client: clientArg,
    }, annotations: browserState,
  }, async ({ groupId, closeTabs, client }) => {
    try { return result(await dispatch("done", { groupId, closeTabs: closeTabs === true }, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_tab_select", {
    description: `Make a browser tab the active tab. ${EXTENSION_HINT}`,
    inputSchema: {
      tabId: z.number().int().positive().describe("Tab id from browser_tab_list."),
      client: clientArg,
    }, annotations: browserState,
  }, async ({ tabId, client }) => {
    try { return result(await dispatch("tabs.select", { tabId }, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_navigate", {
    description: `Navigate a browser tab to a URL and return the resulting page snapshot when available. ${EXTENSION_HINT}`,
    inputSchema: {
      url: z.string().min(1).describe("URL to open. Only http, https, and about URLs are allowed."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ url, tabId, client }) => {
    try { return result(await dispatch("navigate", { url: assertWebUrl(url), ...(tabId ? { tabId } : {}) }, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_snapshot", {
    description: `Capture a compact accessibility-style snapshot of the page. Interactive elements carry [ref=eN] markers; pass a ref to browser_click or browser_type. Take a fresh snapshot after navigation or page changes. ${EXTENSION_HINT}`,
    inputSchema: { tabId: tabIdArg, client: clientArg }, annotations: readOnly,
  }, async ({ tabId, client }) => {
    try { return result(await dispatch("snapshot", tabId ? { tabId } : {}, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_inspect_dom", {
    description: `Read-only inspection of matching DOM elements and their ancestor chain, including tag names, attributes, href, role, tabindex, inline onclick, shadow-root summary and bounded outerHTML. This is a diagnostic tool; it does not click or modify the page. Registered addEventListener callbacks cannot be enumerated. `,
    inputSchema: {
      selector: z.string().min(1).max(500).describe("CSS selector for the element to inspect, for example ytd-thumbnail or #thumbnail."),
      index: z.number().int().min(0).max(10000).optional().describe("Zero-based index of the first matching element. Defaults to 0."),
      maxResults: z.number().int().min(1).max(5).optional().describe("Maximum matching elements to return. Defaults to 3."),
      ancestorDepth: z.number().int().min(0).max(10).optional().describe("Maximum number of ancestors to include. Defaults to 6."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: readOnly,
  }, async ({ selector, index, maxResults, ancestorDepth, tabId, client }) => {
    try {
      return result(await dispatch("inspect", {
        selector,
        ...(index !== undefined ? { index } : {}),
        ...(maxResults !== undefined ? { maxResults } : {}),
        ...(ancestorDepth !== undefined ? { ancestorDepth } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_click", {
    description: `Click an element by its snapshot ref and return a fresh snapshot when available. Use button "right" to open a page's own context menu (the browser's built-in menu does not appear), clickCount 2 for a double click, and modifiers for Shift/Control/Alt/Meta clicks. Native dropdowns (combobox/listbox from a <select>) cannot be opened by clicking; use browser_select_option for those. ${EXTENSION_HINT}`,
    inputSchema: {
      ref: refArg,
      button: z.enum(["left", "right", "middle"]).optional().describe("Mouse button. Defaults to left."),
      clickCount: z.union([z.literal(1), z.literal(2)]).optional().describe("2 for a double click. Defaults to 1."),
      modifiers: z.array(z.enum(["Alt", "Control", "Meta", "Shift"])).max(4).optional()
        .describe("Keys held during the click, for example [\"Shift\"] to extend a selection."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ ref, button, clickCount, modifiers, tabId, client }) => {
    try {
      return result(await dispatch("click", {
        ref: normalizeRef(ref),
        ...(button && button !== "left" ? { button } : {}),
        ...(clickCount === 2 ? { clickCount } : {}),
        ...(modifiers && modifiers.length ? { modifiers } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_handle_dialog", {
    description: `Choose the answer to the next alert, confirm, or prompt the page shows in a Toolsmith tab, then trigger it (for example with browser_click). Without this, alerts are closed, confirms are dismissed (false) and prompts are cancelled (null), and each answered dialog is listed under "dialogs" in the result of the action that raised it. Applies to the top frame, once. ${EXTENSION_HINT}`,
    inputSchema: {
      action: z.enum(["accept", "dismiss"]).describe("accept: confirm returns true, prompt returns promptText. dismiss: confirm returns false, prompt returns null."),
      promptText: z.string().max(2000).optional().describe("Text a prompt returns when accepted. Defaults to the prompt's own default value."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ action, promptText, tabId, client }) => {
    try {
      if (promptText !== undefined && action !== "accept") return errorResult("promptText only applies with action accept.");
      return result(await dispatch("dialog", {
        action,
        ...(promptText !== undefined ? { promptText } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_upload_file", {
    description: `Put files from the workspace into a file input (input type=file) or a drop zone on the page, by snapshot ref. Never opens the system file picker. Only regular files inside the workspace are sent; secrets such as .env files, SSH keys, .git and Toolsmith data are refused, at most ${UPLOAD_MAX_FILES} files, 10 MB each and 25 MB in all. Always asks the user first. expectedHost must be the site the files go to (for example drive.google.com); the upload stops if the page is anywhere else. ${EXTENSION_HINT}`,
    inputSchema: {
      ref: refArg.describe("Snapshot ref of the file input or the drop zone."),
      paths: z.array(z.string().min(1).max(1000)).min(1).max(UPLOAD_MAX_FILES).describe("Workspace paths of the files, relative to the workspace or absolute inside it."),
      expectedHost: z.string().min(1).max(253).regex(/^[a-z0-9.-]+$/i, "a host name such as example.com")
        .describe("Host the files go to, shown to the user in the approval. The page's own host must be this host or a subdomain of it."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ ref, paths, expectedHost, tabId, client }) => {
    try {
      const files = await loadUploadFiles(paths);
      const sent = await dispatch("upload", {
        ref: normalizeRef(ref),
        expectedHost: expectedHost.toLowerCase().replace(/^www\./, ""),
        files: files.map(({ name, mimeType, data }) => ({ name, mimeType, data })),
        ...(tabId ? { tabId } : {}),
      }, client, 60_000);
      return result(sent);
    } catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_downloads", {
    description: `List downloads that Toolsmith tabs started (action list), or wait for the next one to finish (action wait). Returns file names, source host, state, size and type; file contents are not read. Needs the downloads permission, granted when browser control is turned on. ${EXTENSION_HINT}`,
    inputSchema: {
      action: z.enum(["list", "wait"]).optional().describe("list (default) or wait for a download started in the last 10 seconds or later to complete."),
      timeoutMs: z.number().int().min(100).max(30_000).optional().describe("For wait: maximum wait in milliseconds, default 15000."),
      client: clientArg,
    }, annotations: readOnlyOnce,
  }, async ({ action, timeoutMs, client }) => {
    try {
      const timeout = timeoutMs ?? 15_000;
      return result(await dispatch("downloads", { action: action ?? "list", timeoutMs: timeout }, client, timeout + 10_000));
    } catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_hover", {
    description: `Move the mouse over an element by its snapshot ref (pointer and mouse over/enter/move events) and return a fresh snapshot, for menus and tooltips that open on hover. Menus opened only by CSS :hover do not react to these events. ${EXTENSION_HINT}`,
    inputSchema: { ref: refArg, tabId: tabIdArg, client: clientArg }, annotations: webAction,
  }, async ({ ref, tabId, client }) => {
    try { return result(await dispatch("hover", { ref: normalizeRef(ref), ...(tabId ? { tabId } : {}) }, client)); }
    catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_drag", {
    description: `Drag one element onto another, both by snapshot ref, and return a fresh snapshot. Draggable elements get HTML5 drag events; others get a pointer press, a short straight move and a release, which drag libraries such as SortableJS and dnd-kit understand. offsetX/offsetY drop at a point measured from the target's top-left corner. ${EXTENSION_HINT}`,
    inputSchema: {
      from: refArg.describe("Snapshot ref of the element to drag."),
      to: refArg.describe("Snapshot ref of the element to drop onto."),
      offsetX: z.number().min(0).max(10000).optional().describe("Drop point from the target's left edge, in CSS pixels. Use together with offsetY."),
      offsetY: z.number().min(0).max(10000).optional().describe("Drop point from the target's top edge, in CSS pixels. Use together with offsetX."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ from, to, offsetX, offsetY, tabId, client }) => {
    try {
      if ((offsetX === undefined) !== (offsetY === undefined)) {
        return errorResult("Give offsetX and offsetY together, or neither.");
      }
      return result(await dispatch("drag", {
        from: normalizeRef(from),
        to: normalizeRef(to),
        ...(offsetX !== undefined ? { offsetX, offsetY } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(newerExtensionHint(errorMessage(error))); }
  });

  registerExposedTool(server, "browser_type", {
    description: `Type text into an element by its snapshot ref, character by character, optionally submitting afterwards, and return a fresh snapshot when available. With submit the result says whether and how it was submitted (submitted, submitVia, submitButton); when submitted is false, click the page's submit button yourself. ${EXTENSION_HINT}`,
    inputSchema: {
      ref: refArg,
      text: z.string().describe("Text to type into the element."),
      submit: z.boolean().optional().describe("Submit after typing: clicks the form's submit button, or a nearby Submit/Login button when the page has no form."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ ref, text, submit, tabId, client }) => {
    try {
      return result(await dispatch("type", {
        ref: normalizeRef(ref),
        text,
        ...(submit !== undefined ? { submit } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_press_key", {
    description: `Press a keyboard key in the page, for example Enter, Escape, Tab, ArrowDown, or a single character. ${EXTENSION_HINT}`,
    inputSchema: {
      key: z.string().min(1).describe("Key name, for example Enter, Escape, Tab, ArrowDown, PageDown, or a single character."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ key, tabId, client }) => {
    try { return result(await dispatch("press_key", { key, ...(tabId ? { tabId } : {}) }, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_screenshot", {
    description: `Capture a PNG screenshot of the visible browser tab. ${EXTENSION_HINT}`,
    inputSchema: { tabId: tabIdArg, client: clientArg }, annotations: readOnlyOnce,
  }, async ({ tabId, client }) => {
    try { return screenshotContent(await dispatch("screenshot", tabId ? { tabId } : {}, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  for (const [name, method, verb] of [
    ["browser_back", "back", "Go back one page in the tab history"],
    ["browser_forward", "forward", "Go forward one page in the tab history"],
    ["browser_reload", "reload", "Reload the page"],
  ] as const) {
    registerExposedTool(server, name, {
      description: `${verb} and return the resulting URL and title once it has loaded. ${EXTENSION_HINT}`,
      inputSchema: { tabId: tabIdArg, client: clientArg }, annotations: webAction,
    }, async ({ tabId, client }) => {
      try { return result(await dispatch(method, tabId ? { tabId } : {}, client)); }
      catch (error) { return errorResult(errorMessage(error)); }
    });
  }

  registerExposedTool(server, "browser_scroll", {
    description: "Scroll the page or a scrollable element. Pass only ref to bring that element into view; pass direction (with optional amount in pixels) or to=top/bottom to scroll the page, or the element given by ref when it scrolls on its own (a chat panel, a table). Returns the scroll position, whether the end was reached, and a fresh snapshot. " + EXTENSION_HINT,
    inputSchema: {
      ref: refArg.optional(),
      direction: z.enum(["up", "down", "left", "right"]).optional().describe("Direction to scroll."),
      amount: z.number().int().min(1).max(20_000).optional().describe("Pixels to scroll; defaults to about one screen."),
      to: z.enum(["top", "bottom", "left", "right"]).optional().describe("Jump to an edge instead of scrolling by an amount."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: readOnlyOnce, // moves the view only; same "low" risk as the catalog
  }, async ({ ref, direction, amount, to, tabId, client }) => {
    try {
      if (!ref && !direction && !to) throw new Error("Provide ref, direction, or to.");
      if (direction && to) throw new Error("Use either direction or to, not both.");
      return result(await dispatch("scroll", {
        ...(ref ? { ref: normalizeRef(ref) } : {}),
        ...(direction ? { direction } : {}),
        ...(amount ? { amount } : {}),
        ...(to ? { to } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_select_option", {
    description: `Choose option(s) in a native dropdown (<select>, shown as combobox, or listbox when it allows several) by its snapshot ref, without opening it. Match by option value or visible label; pass several values for a listbox. Returns a fresh snapshot. For custom JavaScript dropdowns, click the control and then the option instead. ${EXTENSION_HINT}`,
    inputSchema: {
      ref: refArg,
      values: z.array(z.string().min(1)).min(1).max(50).describe("Option values or labels to select."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ ref, values, tabId, client }) => {
    try { return result(await dispatch("select_option", { ref: normalizeRef(ref), values, ...(tabId ? { tabId } : {}) }, client)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_wait_for", {
    description: "Wait until text appears on the page (text), disappears (textGone), an element matching a CSS selector exists (selector), or the tab opens a new tab or popup window (newTab), up to timeoutMs. Prefer this over a fixed browser_wait. Returns met=false with timedOut=true when the condition did not happen in time; with newTab, met=true carries the new tab in newTab. " + EXTENSION_HINT,
    inputSchema: {
      text: z.string().min(1).optional().describe("Text that must appear (case-insensitive)."),
      textGone: z.string().min(1).optional().describe("Text that must disappear (case-insensitive)."),
      selector: z.string().min(1).max(500).optional().describe("CSS selector that must match a visible element."),
      newTab: z.boolean().optional().describe("Wait for this tab to open a new tab or popup window (window.open, target=_blank)."),
      timeoutMs: z.number().int().min(100).max(30_000).optional().describe("Maximum wait in milliseconds, default 10000, at most 30000."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: readOnlyOnce,
  }, async ({ text, textGone, selector, newTab, timeoutMs, tabId, client }) => {
    try {
      if (!text && !textGone && !selector && !newTab) throw new Error("Provide text, textGone, selector, or newTab.");
      const timeout = timeoutMs ?? 10_000;
      return result(await dispatch("wait_for", {
        ...(text ? { text } : {}),
        ...(textGone ? { textGone } : {}),
        ...(selector ? { selector } : {}),
        ...(newTab ? { newTab: true } : {}),
        timeoutMs: timeout,
        ...(tabId ? { tabId } : {}),
      }, client, timeout + 10_000));
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_get_text", {
    description: "Read the readable content of the page (or of one element by ref) as compact Markdown: headings, paragraphs, lists, links, and tables. Much smaller than a snapshot when you only need to read; use browser_snapshot when you need refs to act on. " + EXTENSION_HINT,
    inputSchema: {
      ref: refArg.optional(),
      maxChars: z.number().int().min(500).max(100_000).optional().describe("Maximum characters to return, default 20000."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: readOnly,
  }, async ({ ref, maxChars, tabId, client }) => {
    try {
      return result(await dispatch("get_text", {
        ...(ref ? { ref: normalizeRef(ref) } : {}),
        ...(maxChars ? { maxChars } : {}),
        ...(tabId ? { tabId } : {}),
      }, client));
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_list_credentials", {
    description: "List website accounts saved by the user for browser automation: name, label, allowed domains, and username (masked when the user hid it). Passwords are never shown. Use the name with browser_fill_credential. " + EXTENSION_HINT,
    inputSchema: {}, annotations: readOnly,
  }, async () => {
    try { return result({ credentials: listCredentialsForModel() }); }
    catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_fill_credential", {
    description: "Fill a saved account into a login form without seeing its secrets: the browser extension types the password into the password field (ref) and, when usernameRef is given, the username into that field. It only works on the account's allowed domains and only into a real password field. You get back which fields were filled, never the values. Optionally submits afterwards; the result then says submitted, submitVia (button, form or none) and submitButton. When submitted is false, click the login button yourself. " + EXTENSION_HINT,
    inputSchema: {
      credential: z.string().min(1).max(64).describe("Account name from browser_list_credentials."),
      ref: refArg.describe("Snapshot ref of the password field."),
      usernameRef: refArg.optional().describe("Snapshot ref of the username/email field, when the form has one."),
      submit: z.boolean().optional().describe("Submit after filling: clicks the form's submit button, or a nearby Submit/Login button when the page has no form."),
      tabId: tabIdArg,
      client: clientArg,
    }, annotations: webAction,
  }, async ({ credential, ref, usernameRef, submit, tabId, client }) => {
    try {
      const account = resolveCredentialForFill(credential);
      if (usernameRef && !account.username) throw new Error(`Akun "${account.name}" tidak punya username tersimpan.`);
      // The secret goes to the extension only; the reply carries no values.
      return result(await dispatch("fill_credential", {
        credential: account.name,
        ref: normalizeRef(ref),
        ...(usernameRef ? { usernameRef: normalizeRef(usernameRef) } : {}),
        ...(submit ? { submit: true } : {}),
        ...(tabId ? { tabId } : {}),
        domains: account.domains,
        maskUsername: account.hideUsername,
        secret: { password: account.password, ...(usernameRef ? { username: account.username } : {}) },
      }, client));
    } catch (error) { return errorResult(errorMessage(error)); }
  });

  registerExposedTool(server, "browser_wait", {
    description: `Wait in the browser for a bounded duration, for example while a page loads or an animation finishes. ${EXTENSION_HINT}`,
    inputSchema: {
      ms: z.number().int().min(0).max(60_000).describe("Milliseconds to wait, at most 60000."),
      client: clientArg,
    }, annotations: readOnlyOnce,
  }, async ({ ms, client }) => {
    try { return result(await dispatch("wait", { ms }, client, ms + 10_000)); }
    catch (error) { return errorResult(errorMessage(error)); }
  });
}
