import { closeWatchStreams, handleReplication } from "./modules/brain/hub";
import { startSync } from "./modules/brain/replica";
import { mkdir } from "node:fs/promises";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { handleMcpHttpRequest, closeMcpHttpSessions } from "./app/http";
import { closeStaleConnections, recordConnect, recordDisconnect } from "./control-plane/connections";
import { handleOAuthRequest, isOAuthEndpoint } from "./modules/auth/http";
import { handleDashboardRequest } from "./modules/dashboard";
import { authorizeViewRequest } from "./modules/remote-desktop/view-session";
import { proxyRemoteDesktopView } from "./modules/remote-desktop/proxy";
import { createServer } from "./modules/mcp/server";
import { terminalManager } from "./modules/terminal";
import { browserClientManager } from "./modules/browser";
import { upstreamManager } from "./modules/mcp/upstream/manager.js";
import { stopAllTunnels } from "./modules/tunnels/manager";
import { authorizeHttpRequest } from "./modules/auth/http-auth";
import { config, configFilePath } from "./lib/config";
import { migrateConfigFile } from "./lib/config-migrate";
import { logger } from "./lib/logger";

type SocketData =
  | { kind: "terminal"; terminalId: string }
  | { kind: "browser"; request: Request };

/** Compose and start the MCP transports and the Toolsmith HTTP application. */
export async function startApplication() {
  if (config.nodeEnv !== "test") {
    try {
      const result = migrateConfigFile(configFilePath);
      if (result.changed) logger.info({ config: configFilePath, migrations: result.migrations }, "Toolsmith config upgraded");
    } catch (error) {
      // Never block startup: the old key name keeps working without the rename.
      logger.warn({ config: configFilePath, err: String(error) }, "Toolsmith config upgrade skipped");
    }
  }
  await mkdir(config.defaultCwd, { recursive: true });

  // Sessions left open by the previous run ended with it.
  closeStaleConnections();
  const server = await createServer();
  let httpServer: ReturnType<typeof Bun.serve> | undefined;

  if (config.transport === "stdio" || config.transport === "both") {
    logger.info({ transport: "stdio" }, "Toolsmith server starting");
    const transport = new StdioServerTransport();
    const stdioId = "stdio-" + crypto.randomUUID();
    server.server.oninitialized = () => {
      const client = server.server.getClientVersion();
      recordConnect({ id: stdioId, transport: "stdio", clientName: client?.name, clientVersion: client?.version });
    };
    transport.onclose = () => recordDisconnect(stdioId, "stdio_closed");
    await server.connect(transport);
    logger.info({ transport: "stdio" }, "Toolsmith server connected");
  } else {
    // Register tool schemas at startup even in HTTP-only mode, before the first
    // MCP client connects and the dashboard requests its tool catalog.
    logger.info({ transport: "http", schemas: "initialized" }, "Toolsmith tool schemas initialized");
  }

  if (config.transport === "http" || config.transport === "both") {
    httpServer = Bun.serve({
      hostname: config.httpHost,
      port: config.httpPort,
      async fetch(request) {
        const url = new URL(request.url);
        if (url.pathname.startsWith("/brain/v1/")) return handleReplication(request, url.pathname.slice("/brain/v1/".length));
        if (isOAuthEndpoint(url.pathname)) return handleOAuthRequest(request);

        if (url.pathname === "/browser/ws" && request.method === "GET") {
          // The extension authenticates with its token in the first WebSocket message.
          if (httpServer?.upgrade(request, { data: { kind: "browser", request } })) return;
          return new Response("WebSocket upgrade failed", { status: 400 });
        }

        // The TailRemote viewer in a WebView cannot send the token on its own
        // requests: a one-time ticket turns into a viewer-only cookie.
        const viewer = authorizeViewRequest(request, url);
        if (viewer === "session") return proxyRemoteDesktopView(request, url);
        if (viewer) return viewer;

        const authorization = await authorizeHttpRequest(request, url.pathname === config.httpPath);
        if (authorization.failure) return authorization.failure;

        if (url.pathname === config.httpPath) {
          return handleMcpHttpRequest(request, authorization.oauthClientId, httpServer?.requestIP(request)?.address);
        }

        if (url.pathname === "/api/terminal/socket" && request.method === "GET") {
          const terminalId = url.searchParams.get("id");
          if (!terminalId || !terminalManager.get(terminalId)) return new Response("Unknown terminal", { status: 404 });
          if (httpServer?.upgrade(request, { data: { kind: "terminal", terminalId } })) return;
          return new Response("WebSocket upgrade failed", { status: 400 });
        }

        return handleDashboardRequest(request);
      },
      websocket: {
        open(ws) {
          const data = ws.data as SocketData;
          if (data.kind === "browser") {
            browserClientManager.attach(ws, data.request);
            return;
          }
          terminalManager.attach(ws as Bun.ServerWebSocket<{ terminalId: string }>, data.terminalId);
        },
        message(ws, message) {
          const data = ws.data as SocketData;
          if (data.kind === "browser") {
            void browserClientManager.handleMessage(ws, message);
            return;
          }
          try {
            const payload = JSON.parse(typeof message === "string" ? message : new TextDecoder().decode(message));
            if (payload.type === "ping") ws.send(JSON.stringify({ type: "pong", time: payload.time }));
            else if (payload.type === "input" && typeof payload.data === "string") terminalManager.input(data.terminalId, payload.data);
            else if (payload.type === "resize") terminalManager.resize(data.terminalId, Number(payload.cols), Number(payload.rows));
          } catch {}
        },
        close(ws) {
          const data = ws.data as SocketData;
          if (data.kind === "browser") {
            browserClientManager.handleClose(ws);
            return;
          }
          terminalManager.detach(ws as Bun.ServerWebSocket<{ terminalId: string }>);
        },
        idleTimeout: 0,
      },
      idleTimeout: 120,
    });

    logger.info(
      { transport: "streamable-http", url: `http://${config.httpHost}:${httpServer.port}${config.httpPath}` },
      "Toolsmith MCP Streamable HTTP server listening",
    );
  }

  const stopSync = startSync();
  let shutdownPromise: Promise<void> | undefined;
  const shutdown = (signal: string) => {
    if (shutdownPromise) return shutdownPromise;
    shutdownPromise = (async () => {
      logger.info({ signal }, "Toolsmith server shutting down");
      stopSync();
      closeWatchStreams();
      httpServer?.stop();
      await stopAllTunnels();
      await closeMcpHttpSessions();
      await terminalManager.disposeAll();
      browserClientManager.disposeAll();
      await upstreamManager.disposeAll();
      await server.close();
    })();
    return shutdownPromise;
  };

  return { shutdown, httpServer };
}
