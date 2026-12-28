import { serverInstructions } from "./instructions";
import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { AjvJsonSchemaValidator } from "@modelcontextprotocol/sdk/validation/ajv";
import type { jsonSchemaValidator } from "@modelcontextprotocol/sdk/validation";
import { TOOLSMITH_VERSION } from "../../lib/version";
import "../../control-plane/db";
import { registerTools } from "./tools";
import { disposeLiveServer, registerUpstreamTools } from "./tools/upstream.js";
import { disposeRegisteredTools } from "./tools/register.js";

/**
 * The SDK builds a new Ajv instance (with ajv-formats) for every Server unless
 * one is passed in, and every MCP HTTP session has its own Server. Toolsmith
 * only needs JSON Schema validation for elicitation, so one shared validator is
 * enough, and its Ajv instance is created on first use rather than at startup.
 */
let ajvValidator: AjvJsonSchemaValidator | undefined;
const sharedJsonSchemaValidator: jsonSchemaValidator = {
  getValidator(schema) {
    ajvValidator ??= new AjvJsonSchemaValidator();
    return ajvValidator.getValidator(schema);
  },
};

export async function createServer() {
  const instructions = serverInstructions();
  const server = new McpServer(
    { name: "toolsmith-mcp-server", version: TOOLSMITH_VERSION },
    { jsonSchemaValidator: sharedJsonSchemaValidator, ...(instructions ? { instructions } : {}) },
  );
  try {
    await registerTools(server);
    // Upstream servers that fail to connect are logged and skipped;
    // they never fail server creation.
    await registerUpstreamTools(server);
    return server;
  } catch (error) {
    try {
      await server.close();
    } finally {
      disposeRegisteredTools(server);
      disposeLiveServer(server);
    }
    throw error;
  }
}
