import type { McpServer, RegisteredTool } from "@modelcontextprotocol/sdk/server/mcp.js";
import { z } from "zod";
import { recordToolActivity } from "../../projects/store";
import { agentName } from "../../projects/agent";
import { config } from "../../../lib/config";
import type { AnySchema, ZodRawShapeCompat } from "@modelcontextprotocol/sdk/server/zod-compat.js";
import type { ToolAnnotations } from "@modelcontextprotocol/sdk/types.js";
import type { ToolCallback } from "@modelcontextprotocol/sdk/server/mcp.js";
import { ensureToolConfig, isToolExposed, subscribeToolExposure } from "../../../control-plane/tools/exposure";
import { recordToolCallLog, updateToolCallLog } from "../../../control-plane/logs";
import { getToolPermission } from "../../../control-plane/tools/permissions";
import { evaluateCustomPermissionRule } from "../../../control-plane/tools/custom-rules";
import { getApprovalDecisionMessage, requestApproval } from "../../approval";
import { isRootCommandWhitelisted } from "../../../control-plane/root-commands";
import { errorResult } from "./shared";
import { registerToolInputSchema } from "../../../control-plane/tools/input-schema";
interface ServerRegistrationState {
  handles: Map<string, RegisteredTool>;
  unsubscribe: () => void;
  activeToolCalls: number;
}

const serverStates = new WeakMap<McpServer, ServerRegistrationState>();

/**
 * Every MCP HTTP session builds its own McpServer, and the tool modules declare
 * their zod schemas inline, so without sharing each session kept its own copy of
 * every schema (about 1-2 MB per session). Tool schemas are fixed per name, so
 * the first copy is kept as a ready z.object and reused by every later session.
 * Upstream tools pass a fingerprint so a changed upstream schema replaces the copy.
 */
interface SharedToolSchemas {
  fingerprint: string | undefined;
  inputSchema: unknown;
  outputSchema: unknown;
}

const sharedSchemas = new Map<string, SharedToolSchemas>();

function toObjectSchema(schema: unknown): unknown {
  if (schema === undefined || schema === null || typeof schema !== "object") return schema;
  // Already a schema (zod v3 `_def` or v4 `_zod`): keep it as is.
  if ("_zod" in schema || "_def" in schema) return schema;
  return z.object(schema as Record<string, z.ZodType>);
}

function shareToolSchemas(name: string, inputSchema: unknown, outputSchema: unknown, fingerprint?: string): SharedToolSchemas {
  const existing = sharedSchemas.get(name);
  if (existing && existing.fingerprint === fingerprint) return existing;
  const shared: SharedToolSchemas = { fingerprint, inputSchema: toObjectSchema(inputSchema), outputSchema: toObjectSchema(outputSchema) };
  sharedSchemas.set(name, shared);
  return shared;
}

export interface RegisterExposedToolOptions {
  /** Changes whenever the tool's schema changes (upstream tools); omit for built-in tools. */
  schemaFingerprint?: string;
}

function ensureServerSubscription(server: McpServer): ServerRegistrationState {
  const existing = serverStates.get(server);
  if (existing) return existing;

  const state: ServerRegistrationState = {
    handles: new Map<string, RegisteredTool>(),
    unsubscribe: () => {},
    activeToolCalls: 0,
  };
  state.unsubscribe = subscribeToolExposure((name, exposed) => {
    const tool = state.handles.get(name);
    if (!tool) return;
    if (exposed) tool.update({ name, enabled: true });
    else tool.update({ name: null, enabled: false });
  });
  serverStates.set(server, state);
  return state;
}

/** Release the global exposure subscription owned by a server. */
export function disposeRegisteredTools(server: McpServer): void {
  const state = serverStates.get(server);
  if (!state) return;
  state.unsubscribe();
  state.handles.clear();
  serverStates.delete(server);
}

export function getActiveToolCallCount(server: McpServer): number {
  return serverStates.get(server)?.activeToolCalls ?? 0;
}

type ToolDefinition<OutputArgs extends ZodRawShapeCompat | AnySchema, InputArgs extends undefined | ZodRawShapeCompat | AnySchema> = {
  title?: string;
  description?: string;
  inputSchema?: InputArgs;
  outputSchema?: OutputArgs;
  annotations?: ToolAnnotations;
  _meta?: Record<string, unknown>;
};

export function registerExposedTool<OutputArgs extends ZodRawShapeCompat | AnySchema, InputArgs extends undefined | ZodRawShapeCompat | AnySchema = undefined>(
  server: McpServer,
  name: string,
  definition: ToolDefinition<OutputArgs, InputArgs>,
  handler: ToolCallback<InputArgs>,
  options: RegisterExposedToolOptions = {},
): RegisteredTool {
  const serverState = ensureServerSubscription(server);
  const firstRegistration = !sharedSchemas.has(name) || sharedSchemas.get(name)?.fingerprint !== options.schemaFingerprint;
  const schemas = shareToolSchemas(name, definition.inputSchema, definition.outputSchema, options.schemaFingerprint);
  ensureToolConfig(name);
  // The console's form builder reads the raw shape, so register it as declared.
  if (firstRegistration) registerToolInputSchema(name, definition.inputSchema);
  // Build the per-session definition now and let the handler close over only the
  // annotations: a closure over `definition` would keep this session's inline
  // schemas alive and undo the sharing above.
  const annotations = definition.annotations;
  const sharedDefinition = {
    ...definition,
    inputSchema: schemas.inputSchema as InputArgs,
    outputSchema: schemas.outputSchema as OutputArgs,
  };
  type GenericExtra = Parameters<ToolCallback<ZodRawShapeCompat>>[1];
  type GenericHandler = (...args: unknown[]) => ReturnType<ToolCallback<ZodRawShapeCompat>>;
  const genericHandler = handler as unknown as GenericHandler;
  const wrappedHandler = async (...callbackArgs: unknown[]) => {
    const hasArgs = callbackArgs.length === 2;
    const args = hasArgs ? callbackArgs[0] : undefined;
    const extra = (hasArgs ? callbackArgs[1] : callbackArgs[0]) as GenericExtra;
    const startedAt = performance.now();
    let serializedArgs = "{}";
    try { serializedArgs = JSON.stringify(args); } catch { serializedArgs = String(args); }
    let logId: string | undefined;
    serverState.activeToolCalls += 1;
    try {
      const log = recordToolCallLog({
        timestamp: new Date().toISOString(),
        requestId: String(extra.requestId),
        sessionId: extra.sessionId,
        toolName: name,
        status: "waiting_approval",
        approval: null,
        durationMs: null,
        arguments: serializedArgs,
        result: null,
        error: null,
      });
      logId = log.id;
      const risk = annotations?.readOnlyHint ? "low" : (annotations?.openWorldHint || ["bash", "sudo_exec"].includes(name)) ? "high" : "medium";
      const toolPermission = getToolPermission(name, risk);
      const policy = toolPermission.permission;
      const customAction = policy === "custom"
        ? evaluateCustomPermissionRule(toolPermission.customRule, { name, risk, args })
        : null;
      if (policy === "blocked" || customAction === "block") {
        const message = `Tool '${name}' is blocked by the Toolsmith permission policy.`;
        updateToolCallLog(logId, {
          status: "error",
          durationMs: Math.round(performance.now() - startedAt),
          result: JSON.stringify({ error: message, blocked: true }),
          error: message,
        });
        return errorResult(message);
      }
      let whitelistMatch = false;
      if (name === "sudo_exec" && args !== null && typeof args === "object" && "command" in args && "args" in args) {
        whitelistMatch = isRootCommandWhitelisted(args.command, args.args);
      }
      const needsApproval = !whitelistMatch && (policy === "require_approval" || customAction === "require_approval");
      if (needsApproval) {
        const decision = await requestApproval({
          tool: name,
          args: (args && typeof args === "object" ? args : {}) as Record<string, unknown>,
          risk: risk === "high" ? "high" : "medium",
          sessionId: extra.sessionId,
          requestId: extra.requestId,
          signal: extra.signal,
          reason: policy === "custom" ? "Custom permission rule requires approval." : "Tool permission policy requires approval before execution.",
        });
        if (!decision.approved) {
          const message = getApprovalDecisionMessage(decision.status);
          updateToolCallLog(logId, { status: "error", durationMs: Math.round(performance.now() - startedAt), error: message, result: JSON.stringify({ error: message }) });
          return errorResult(message);
        }
      }
      updateToolCallLog(logId, { status: "running" });
      const response = hasArgs ? await genericHandler(args, extra) : await genericHandler(extra);
      let serializedResult = "";
      try { serializedResult = JSON.stringify(response.content); } catch { serializedResult = String(response.content); }
      updateToolCallLog(logId, {
        status: response.isError ? "error" : "success",
        durationMs: Math.round(performance.now() - startedAt),
        result: serializedResult.length > 20000 ? serializedResult.slice(0, 20000) + "…" : serializedResult,
        error: response.isError ? serializedResult : null,
      });
      if (!response.isError) {
        try {
          recordToolActivity({
            tool: name,
            args,
            agent: agentName(server),
            sessionId: extra.sessionId,
            readOnly: Boolean(annotations?.readOnlyHint),
            defaultCwd: config.defaultCwd,
          });
        } catch {
          // Activity is a convenience for the console; never fail the tool.
        }
      }
      return response;
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      if (logId) updateToolCallLog(logId, {
        status: "error",
        durationMs: Math.round(performance.now() - startedAt),
        result: null,
        error: message,
      });
      throw error;
    } finally {
      serverState.activeToolCalls = Math.max(0, serverState.activeToolCalls - 1);
    }
  };
  const tool = server.registerTool(name, sharedDefinition, wrappedHandler as unknown as ToolCallback<InputArgs>);
  serverState.handles.set(name, tool);
  if (!isToolExposed(name)) tool.update({ name: null, enabled: false });
  return tool;
}
