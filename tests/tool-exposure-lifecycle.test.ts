import { afterEach, describe, expect, it } from "bun:test";
import { getToolExposureSubscriberCount } from "../src/control-plane/tools/exposure.js";
import { createServer } from "../src/modules/mcp/server.js";
import { disposeRegisteredTools } from "../src/modules/mcp/tools/register.js";
import { disposeLiveServer } from "../src/modules/mcp/tools/upstream.js";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";

const createdServers: McpServer[] = [];

afterEach(async () => {
  for (const server of createdServers.splice(0)) {
    await server.close();
    disposeRegisteredTools(server);
    disposeLiveServer(server);
  }
});

describe("MCP tool exposure subscription lifecycle", () => {
  it("unsubscribes a server listener when its registration is disposed", async () => {
    const before = getToolExposureSubscriberCount();
    const server = await createServer();
    createdServers.push(server);

    expect(getToolExposureSubscriberCount()).toBe(before + 1);

    disposeRegisteredTools(server);
    expect(getToolExposureSubscriberCount()).toBe(before);

    // Disposal is idempotent and must not leave a duplicate listener behind.
    disposeRegisteredTools(server);
    expect(getToolExposureSubscriberCount()).toBe(before);
  });
});
