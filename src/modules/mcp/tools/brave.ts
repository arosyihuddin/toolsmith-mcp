import { z } from "zod";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { findBraveBinary, listBraveContainers, openBraveContainerTab } from "../../brave/containers";
import { browserCallerFromClientInfo, browserClientManager } from "../../browser";
import type { BrowserMethod } from "../../browser";
import { registerExposedTool } from "./register";
import { errorMessage, errorResult, result } from "./shared";

const readOnly = { readOnlyHint: true, destructiveHint: false, idempotentHint: true, openWorldHint: false } as const;
const webAction = { readOnlyHint: false, destructiveHint: false, idempotentHint: false, openWorldHint: true } as const;

type Dispatch = (method: BrowserMethod, params: Record<string, unknown>) => Promise<unknown>;
type Launch = (container: string, url: string) => Promise<{ binary: string; args: string[]; pid?: number }>;

export interface BraveTabGrouping {
  grouped: boolean;
  tabId?: number;
  groupId?: number;
  groupReason?: string;
}

function tabList(value: unknown): Array<{ tabId: number; url: string }> {
  if (!Array.isArray(value)) return [];
  const tabs: Array<{ tabId: number; url: string }> = [];
  for (const item of value) {
    if (!item || typeof item !== "object") continue;
    const record = item as Record<string, unknown>;
    if (typeof record.tabId !== "number") continue;
    tabs.push({ tabId: record.tabId, url: typeof record.url === "string" ? record.url : "" });
  }
  return tabs;
}

function sameUrl(a: string, b: string): boolean {
  try {
    return new URL(a).href === new URL(b).href;
  } catch {
    return a === b;
  }
}

/**
 * Open a Brave container tab and adopt it into the Toolsmith tab group.
 *
 * The tab is launched by the Brave CLI, outside the extension, so the
 * extension cannot tell it apart from a user tab by itself. We snapshot the
 * tab ids before launching, then look for the one new tab whose URL matches
 * exactly; pre-existing user tabs with the same URL are excluded by the
 * snapshot, and several matching new tabs are ambiguous, so none is grouped.
 * Grouping is best-effort: when the extension is not connected (or is too
 * old, or groupTabs is off) the tab still opens and grouped:false says why.
 */
export async function openBraveContainerTabGrouped(
  container: string,
  url: string,
  deps: {
    launch?: Launch;
    dispatch?: Dispatch;
    sleep?: (ms: number) => Promise<void>;
    pollMs?: number;
    timeoutMs?: number;
  } = {},
): Promise<{ binary: string; args: string[]; pid?: number } & BraveTabGrouping> {
  const launch = deps.launch ?? openBraveContainerTab;
  const dispatch = deps.dispatch;
  const sleep = deps.sleep ?? ((ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)));
  const pollMs = deps.pollMs ?? 250;
  const timeoutMs = deps.timeoutMs ?? 6_000;

  if (!dispatch) {
    const launched = await launch(container, url);
    return { ...launched, grouped: false, groupReason: "Browser extension is not connected." };
  }

  let before: Set<number>;
  try {
    before = new Set(tabList(await dispatch("tabs.list", {})).map((tab) => tab.tabId));
  } catch (error) {
    const launched = await launch(container, url);
    return { ...launched, grouped: false, groupReason: `Browser extension is not connected: ${errorMessage(error)}` };
  }

  const launched = await launch(container, url);
  const targetUrl = launched.args[1] ?? url;
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    let tabs: Array<{ tabId: number; url: string }>;
    try {
      tabs = tabList(await dispatch("tabs.list", {}));
    } catch (error) {
      return { ...launched, grouped: false, groupReason: `Browser extension disconnected while grouping: ${errorMessage(error)}` };
    }
    const fresh = tabs.filter((tab) => !before.has(tab.tabId) && sameUrl(tab.url, targetUrl));
    if (fresh.length === 1) {
      try {
        const grouped = await dispatch("tabs.group", { tabId: fresh[0]!.tabId }) as Record<string, unknown>;
        return {
          ...launched,
          grouped: grouped.grouped === true,
          tabId: fresh[0]!.tabId,
          ...(typeof grouped.groupId === "number" ? { groupId: grouped.groupId } : {}),
          ...(grouped.grouped === true ? {} : { groupReason: typeof grouped.reason === "string" ? grouped.reason : "Extension did not group the tab." }),
        };
      } catch (error) {
        return {
          ...launched,
          grouped: false,
          tabId: fresh[0]!.tabId,
          groupReason: `Extension could not group the tab (it may need an update): ${errorMessage(error)}`,
        };
      }
    }
    if (fresh.length > 1) {
      return { ...launched, grouped: false, groupReason: "Several new tabs match the URL; none was grouped to avoid adopting a user tab." };
    }
    if (Date.now() >= deadline) {
      return { ...launched, grouped: false, groupReason: "The new tab was not seen by the extension in time; it may be in another browser or profile." };
    }
    await sleep(pollMs);
  }
}

export function registerBraveTools(server: McpServer) {
  registerExposedTool(server, "brave_container_list", {
    description: "List Brave browser containers from the account_values.brave.containers.list entries in discovered user-profile Preferences files. Returns container names and IDs only. Read-only.",
    inputSchema: {},
    annotations: readOnly,
  }, async () => {
    try {
      await findBraveBinary();
      return result({ containers: await listBraveContainers() });
    } catch (error) {
      return errorResult(errorMessage(error));
    }
  });

  registerExposedTool(server, "brave_container_new_tab", {
    description: "Open a URL in a new Brave tab inside an existing named Brave container. The container name is validated against brave_container_list first. Uses the Brave executable directly with argv (no shell). When the Toolsmith extension is connected, the new tab is adopted into the Toolsmith tab group like browser_tab_new tabs; the result reports grouped, tabId and groupId, or grouped:false with groupReason when grouping was not possible.",
    inputSchema: {
      container: z.string().trim().min(1).describe("Exact existing Brave container name from brave_container_list."),
      url: z.string().trim().min(1).describe("HTTP, HTTPS, or about: URL to open."),
    },
    annotations: webAction,
  }, async ({ container, url }) => {
    try {
      const dispatch: Dispatch = (method, params) => browserClientManager.dispatch(method, params, {
        timeoutMs: 10_000,
        caller: browserCallerFromClientInfo(server.server.getClientVersion()),
      });
      const launched = await openBraveContainerTabGrouped(container, url, { dispatch });
      return result({
        opened: true,
        container,
        url: launched.args[1],
        pid: launched.pid,
        executable: launched.binary,
        grouped: launched.grouped,
        ...(launched.tabId !== undefined ? { tabId: launched.tabId } : {}),
        ...(launched.groupId !== undefined ? { groupId: launched.groupId } : {}),
        ...(launched.groupReason ? { groupReason: launched.groupReason } : {}),
      });
    } catch (error) {
      return errorResult(errorMessage(error));
    }
  });
}
