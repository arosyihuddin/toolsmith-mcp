import { describe, expect, test } from "bun:test";
import { connectUpstream } from "../src/modules/mcp/upstream/client.js";
import { resolveCommand, validateUpstreamServerInput } from "../src/modules/mcp/upstream/types.js";

describe("Sequential Thinking stdio integration", () => {
  test("discovers the upstream tool through stable Node/npm PATH", async () => {
    const { config } = validateUpstreamServerInput({
      name: "Sequential Thinking",
      transport: "stdio",
      command: resolveCommand("npx"),
      args: ["-y", "@modelcontextprotocol/server-sequential-thinking"],
      timeoutMs: 120000,
      enabled: true,
    });
    const connection = await connectUpstream(config);
    try {
      expect(connection.serverName).toBe("sequential-thinking-server");
      expect(connection.tools.map((tool) => tool.name)).toContain("sequentialthinking");
    } finally {
      await connection.close();
    }
  }, 150000);
});
