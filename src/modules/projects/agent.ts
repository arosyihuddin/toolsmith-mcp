import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { browserCallerFromClientInfo } from "../browser/caller";

/** Display name of the MCP client behind a server (from clientInfo). */
export function agentName(server: McpServer): string {
  try {
    const caller = browserCallerFromClientInfo(server.server.getClientVersion());
    return caller?.name || "Agent";
  } catch {
    return "Agent";
  }
}
