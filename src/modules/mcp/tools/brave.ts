import { z } from "zod";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { findBraveBinary, listBraveContainers, openBraveContainerTab } from "../../brave/containers";
import { registerExposedTool } from "./register";
import { errorMessage, errorResult, result } from "./shared";

const readOnly = { readOnlyHint: true, destructiveHint: false, idempotentHint: true, openWorldHint: false } as const;
const webAction = { readOnlyHint: false, destructiveHint: false, idempotentHint: false, openWorldHint: true } as const;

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
    description: "Open a URL in a new Brave tab inside an existing named Brave container. The container name is validated against brave_container_list first. Uses the Brave executable directly with argv (no shell).",
    inputSchema: {
      container: z.string().trim().min(1).describe("Exact existing Brave container name from brave_container_list."),
      url: z.string().trim().min(1).describe("HTTP, HTTPS, or about: URL to open."),
    },
    annotations: webAction,
  }, async ({ container, url }) => {
    try {
      const launched = await openBraveContainerTab(container, url);
      return result({ opened: true, container, url: launched.args[1], pid: launched.pid, executable: launched.binary });
    } catch (error) {
      return errorResult(errorMessage(error));
    }
  });
}
