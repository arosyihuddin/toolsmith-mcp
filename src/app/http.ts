import { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/webStandardStreamableHttp.js";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { createServer } from "../modules/mcp/server";
import { disposeRegisteredTools, getActiveToolCallCount } from "../modules/mcp/tools/register.js";
import { disposeLiveServer } from "../modules/mcp/tools/upstream.js";
import { logger } from "../lib/logger";
import { recordActivity, recordConnect, recordDisconnect } from "../control-plane/connections";
import {
  DEFAULT_SESSION_IDLE_TIMEOUT_MS,
  HttpSessionManager,
  type ManagedHttpSession,
} from "./http-session-manager.js";

async function disposeHttpSession(session: ManagedHttpSession, reason: string): Promise<void> {
  try {
    await session.transport.close();
  } catch (error) {
    logger.warn({ error, reason }, "MCP HTTP transport close failed");
  }
  try {
    await session.server.close();
  } catch (error) {
    logger.warn({ error, reason }, "MCP HTTP server close failed");
  } finally {
    // Always release process-wide references, even if a close operation fails.
    disposeRegisteredTools(session.server);
    disposeLiveServer(session.server);
  }
  if (session.sessionId) recordDisconnect(session.sessionId, reason);
  logger.info({ sessionId: session.sessionId, reason, activeSessions: sessions.size }, "MCP HTTP session disposed");
}

const sessions = new HttpSessionManager({
  idleTimeoutMs: DEFAULT_SESSION_IDLE_TIMEOUT_MS,
  getActiveToolCalls: getActiveToolCallCount,
  closeStreams: async (session, reason) => {
    try {
      // End the long-lived standalone SSE stream without interrupting requests
      // or tool calls already running on the previous session.
      session.transport.closeStandaloneSSEStream();
    } catch (error) {
      logger.warn({ error, sessionId: session.sessionId, reason }, "MCP SSE close during session replacement failed");
      throw error;
    }
  },
  disposeSession: disposeHttpSession,
});

function unknownSessionResponse(): Response {
  return new Response(
    JSON.stringify({
      jsonrpc: "2.0",
      error: { code: -32001, message: "Unknown MCP session" },
      id: null,
    }),
    { status: 404, headers: { "content-type": "application/json" } },
  );
}

async function disposeUninitializedServer(
  server: McpServer,
  transport: WebStandardStreamableHTTPServerTransport,
): Promise<void> {
  try {
    await transport.close();
  } catch (error) {
    logger.warn({ error }, "Uninitialized MCP transport close failed");
  }
  try {
    await server.close();
  } catch (error) {
    logger.warn({ error }, "Uninitialized MCP server close failed");
  } finally {
    disposeRegisteredTools(server);
    disposeLiveServer(server);
  }
}

/** Session IDs of the MCP clients connected right now. */
export function activeMcpSessionIds(): Set<string> {
  return new Set(sessions.ids());
}

export async function handleMcpHttpRequest(request: Request, oauthClientId?: string, remoteAddress?: string): Promise<Response> {
  const sessionId = request.headers.get("mcp-session-id");

  const startedAt = performance.now();
  const requestLog = {
    method: request.method,
    path: new URL(request.url).pathname,
    sessionId: sessionId ?? null,
    protocolVersion: request.headers.get("mcp-protocol-version"),
    clientInfo: request.headers.get("user-agent"),
    origin: request.headers.get("origin"),
    oauthClientId: oauthClientId ?? null,
  };
  logger.info(
    { event: "mcp_http_request", ...requestLog },
    "MCP HTTP request received",
  );
  const logResponse = (response: Response, responseSessionId?: string) => {
    logger.info(
      {
        event: "mcp_http_response",
        ...requestLog,
        responseSessionId:
          responseSessionId ?? response.headers.get("mcp-session-id"),
        status: response.status,
        durationMs: Math.round(performance.now() - startedAt),
      },
      "MCP HTTP response sent",
    );
    return response;
  };

  if (sessionId) {
    const requestHandle = sessions.beginRequest(sessionId, oauthClientId);
    if (!requestHandle) return logResponse(unknownSessionResponse());
    recordActivity(sessionId);

    try {
      const response = await requestHandle.session.transport.handleRequest(request);
      return logResponse(
        sessions.trackResponse(requestHandle.session, response),
        sessionId,
      );
    } finally {
      requestHandle.release();
    }
  }

  if (request.method === "GET" || request.method === "DELETE") {
    return logResponse(
      new Response(
        JSON.stringify({
          jsonrpc: "2.0",
          error: { code: -32000, message: "MCP session ID is required" },
          id: null,
        }),
        { status: 400, headers: { "content-type": "application/json" } },
      ),
    );
  }

  const server = await createServer();
  let sessionIdForCleanup: string | undefined;
  let transportClosed = false;
  const session: ManagedHttpSession = {
    sessionId: "",
    ...(oauthClientId ? { oauthClientId } : {}),
    server,
    transport: undefined as unknown as WebStandardStreamableHTTPServerTransport,
    lastActivityAt: Date.now(),
    inFlightRequests: 1,
    activeStreams: 0,
    closing: false,
  };

  const transport = new WebStandardStreamableHTTPServerTransport({
    sessionIdGenerator: () => crypto.randomUUID(),
    onsessioninitialized: (id) => {
      // The SDK invokes this before handleRequest() has finished producing the
      // initialize response. Defer registration/replacement until that response
      // is ready so a concurrent initialize cannot kill a not-yet-delivered session.
      sessionIdForCleanup = id;
    },
    onsessionclosed: (id) => {
      logger.info(
        { event: "mcp_session_closed", sessionId: id },
        "MCP session closed",
      );
    },
  });
  session.transport = transport;

  transport.onclose = () => {
    transportClosed = true;
    if (sessionIdForCleanup) {
      sessions.closeFromTransport(sessionIdForCleanup);
      logger.info(
        { event: "mcp_transport_closed", sessionId: sessionIdForCleanup },
        "MCP transport closed",
      );
    }
  };

  try {
    await server.connect(transport);
    const response = await transport.handleRequest(request);

    if (sessionIdForCleanup) {
      if (!transportClosed) {
        sessions.add(sessionIdForCleanup, session);
        const client = server.server.getClientVersion();
        recordConnect({
          id: sessionIdForCleanup,
          transport: "http",
          clientName: client?.name,
          clientVersion: client?.version,
          protocolVersion: requestLog.protocolVersion ?? request.headers.get("mcp-protocol-version"),
          userAgent: requestLog.clientInfo,
          origin: requestLog.origin,
          remoteAddress: request.headers.get("x-forwarded-for")?.split(",")[0]?.trim() || remoteAddress,
          oauthClientId,
        });
        logger.info(
          {
            event: "mcp_session_initialized",
            ...requestLog,
            createdSessionId: sessionIdForCleanup,
            activeSessions: sessions.size,
          },
          "MCP session initialized",
        );
        return logResponse(sessions.trackResponse(session, response), sessionIdForCleanup);
      }
      // The transport-close callback has already transferred disposal to the manager.
      return logResponse(response, sessionIdForCleanup);
    }

    // Invalid or non-initialization first requests do not create a reusable session.
    await disposeUninitializedServer(server, transport);
    return logResponse(response);
  } catch (error) {
    if (sessionIdForCleanup) {
      // Closing the transport routes cleanup through the session manager.
      try {
        await transport.close();
      } finally {
        sessions.closeFromTransport(sessionIdForCleanup);
      }
    } else {
      await disposeUninitializedServer(server, transport);
    }
    throw error;
  } finally {
    session.inFlightRequests = Math.max(0, session.inFlightRequests - 1);
    if (sessionIdForCleanup) {
      // Also drains a session whose transport closed during the initial request.
      await sessions.sweep();
    }
  }
}

export async function closeMcpHttpSessions(): Promise<void> {
  await sessions.closeAll();
}
