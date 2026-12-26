import { randomUUID } from "node:crypto";
import { authorizeBrowserToken } from "../auth/http-auth";
import { logger } from "../../lib/logger";
import type {
  BrowserClientInfo,
  BrowserDispatchOptions,
  BrowserMethod,
  BrowserSocket,
} from "./types";

const DEFAULT_COMMAND_TIMEOUT_MS = 30_000;
const DEFAULT_AUTH_TIMEOUT_MS = 10_000;
const MAX_IDENTITY_LENGTH = 128;

type PendingCommand = {
  method: BrowserMethod;
  resolve: (result: unknown) => void;
  reject: (error: Error) => void;
  timer: ReturnType<typeof setTimeout>;
};

type ClientRecord = {
  info: BrowserClientInfo;
  socket: BrowserSocket;
  pending: Map<string, PendingCommand>;
  /** Monotonic connect order; connectedAt alone can tie within a millisecond. */
  sequence: number;
};

type SocketState = {
  request: Request;
  clientId?: string;
  authTimer?: ReturnType<typeof setTimeout>;
};

export type BrowserClientManagerOptions = {
  /** Token verifier; defaults to the same check MCP HTTP auth uses. */
  verifyToken?: (token: string, request: Request) => Promise<boolean>;
  commandTimeoutMs?: number;
  authTimeoutMs?: number;
};

function envCommandTimeoutMs(): number {
  const raw = Number(process.env.TOOLSMITH_BROWSER_COMMAND_TIMEOUT_MS);
  return Number.isFinite(raw) && raw > 0 ? raw : DEFAULT_COMMAND_TIMEOUT_MS;
}

function identityField(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed ? trimmed.slice(0, MAX_IDENTITY_LENGTH) : undefined;
}

/**
 * Registry of connected Toolsmith browser extensions and the command
 * channel to them. The manager owns every socket it accepts: pending
 * commands have a timeout, disconnects reject in-flight commands, and
 * disposeAll() closes everything on shutdown.
 */
export class BrowserClientManager {
  private clients = new Map<string, ClientRecord>();
  private sockets = new Map<BrowserSocket, SocketState>();
  private nextSequence = 1;
  private readonly verifyToken: (token: string, request: Request) => Promise<boolean>;
  private readonly commandTimeoutMs: number;
  private readonly authTimeoutMs: number;

  constructor(options: BrowserClientManagerOptions = {}) {
    this.verifyToken = options.verifyToken ?? authorizeBrowserToken;
    this.commandTimeoutMs = options.commandTimeoutMs ?? envCommandTimeoutMs();
    this.authTimeoutMs = options.authTimeoutMs ?? DEFAULT_AUTH_TIMEOUT_MS;
  }

  /** Accept an upgraded WebSocket; it must authenticate as its first message. */
  attach(socket: BrowserSocket, request: Request) {
    const state: SocketState = { request };
    state.authTimer = setTimeout(() => {
      if (state.clientId) return;
      this.sendJson(socket, { type: "auth_error", error: "Authentication timed out." });
      this.closeSocket(socket, 1008, "Authentication timed out");
    }, this.authTimeoutMs);
    this.sockets.set(socket, state);
  }

  async handleMessage(socket: BrowserSocket, raw: string | Buffer | ArrayBuffer) {
    const state = this.sockets.get(socket);
    if (!state) return;
    let payload: Record<string, unknown>;
    try {
      const text = typeof raw === "string" ? raw : new TextDecoder().decode(raw as ArrayBuffer);
      const parsed: unknown = JSON.parse(text);
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error("not an object");
      payload = parsed as Record<string, unknown>;
    } catch {
      if (!state.clientId) this.rejectAuth(socket, "First message must be a JSON auth message.");
      return;
    }

    if (payload.type === "ping") {
      this.sendJson(socket, { type: "pong" });
      return;
    }

    if (!state.clientId) {
      await this.handleAuth(socket, state, payload);
      return;
    }

    if (payload.type === "result") this.handleResult(state.clientId, payload);
    // Unknown message types from an authenticated extension are ignored.
  }

  handleClose(socket: BrowserSocket) {
    const state = this.sockets.get(socket);
    this.sockets.delete(socket);
    if (state?.authTimer) clearTimeout(state.authTimer);
    if (!state?.clientId) return;
    const record = this.clients.get(state.clientId);
    // A reconnect with the same clientId replaces the record first; the old
    // socket closing afterwards must not unregister the new connection.
    if (!record || record.socket !== socket) return;
    this.clients.delete(state.clientId);
    this.rejectPending(record, `Browser extension '${record.info.label}' disconnected.`);
    logger.info(
      { event: "browser_client_disconnected", clientId: record.info.clientId, label: record.info.label },
      "Browser extension disconnected",
    );
  }

  listClients(): BrowserClientInfo[] {
    return [...this.clients.values()]
      .sort((a, b) => b.sequence - a.sequence)
      .map((record) => record.info);
  }

  /**
   * Send one command to a connected extension and await its result.
   * Fails closed with a clear error when no extension is connected, the
   * named client is absent, the extension reports an error, disconnects,
   * or does not answer within the timeout.
   */
  async dispatch(method: BrowserMethod, params: Record<string, unknown>, options: BrowserDispatchOptions = {}): Promise<unknown> {
    const record = this.resolveClient(options.client);
    const timeoutMs = options.timeoutMs ?? this.commandTimeoutMs;
    const id = randomUUID();
    const result = new Promise<unknown>((resolve, reject) => {
      const timer = setTimeout(() => {
        record.pending.delete(id);
        logger.warn(
          { event: "browser_command_timeout", clientId: record.info.clientId, method, timeoutMs },
          "Browser command timed out",
        );
        reject(new Error(`Browser command '${method}' timed out after ${timeoutMs}ms waiting for extension '${record.info.label}'.`));
      }, timeoutMs);
      record.pending.set(id, { method, resolve, reject, timer });
    });
    try {
      record.socket.send(JSON.stringify({
        type: "command", id, method, params,
        ...(options.caller ? { caller: options.caller } : {}),
      }));
    } catch {
      const pending = record.pending.get(id);
      if (pending) {
        clearTimeout(pending.timer);
        record.pending.delete(id);
      }
      throw new Error(`Browser extension '${record.info.label}' is not reachable.`);
    }
    return result;
  }

  /** Reject in-flight commands and close every socket. Idempotent. */
  disposeAll() {
    for (const record of this.clients.values()) {
      this.rejectPending(record, "Toolsmith server is shutting down.");
      this.closeSocket(record.socket, 1001, "Toolsmith server is shutting down");
    }
    this.clients.clear();
    for (const [socket, state] of this.sockets) {
      if (state.authTimer) clearTimeout(state.authTimer);
      if (!state.clientId) this.closeSocket(socket, 1001, "Toolsmith server is shutting down");
    }
    this.sockets.clear();
  }

  private async handleAuth(socket: BrowserSocket, state: SocketState, payload: Record<string, unknown>) {
    const clientId = identityField(payload.clientId);
    const token = typeof payload.token === "string" ? payload.token : "";
    if (payload.type !== "auth" || !clientId || !token) {
      this.rejectAuth(socket, "First message must be an auth message with token and clientId.");
      return;
    }
    let authorized = false;
    try {
      authorized = await this.verifyToken(token, state.request);
    } catch {
      authorized = false;
    }
    // The socket may have closed while the token was being verified.
    if (!this.sockets.has(socket)) return;
    if (!authorized) {
      logger.warn({ event: "browser_client_auth_failed", clientId }, "Browser extension authentication failed");
      this.rejectAuth(socket, "Invalid or expired token.");
      return;
    }
    if (state.authTimer) clearTimeout(state.authTimer);
    state.clientId = clientId;
    const info: BrowserClientInfo = {
      clientId,
      label: identityField(payload.label) ?? clientId,
      version: identityField(payload.version) ?? "",
      connectedAt: new Date().toISOString(),
    };
    const previous = this.clients.get(clientId);
    if (previous && previous.socket !== socket) {
      this.rejectPending(previous, `Browser extension '${previous.info.label}' reconnected.`);
      this.closeSocket(previous.socket, 1000, "Replaced by a newer connection");
    }
    this.clients.set(clientId, { info, socket, pending: new Map(), sequence: this.nextSequence++ });
    this.sendJson(socket, { type: "auth_ok" });
    logger.info(
      { event: "browser_client_connected", clientId, label: info.label, version: info.version },
      "Browser extension connected",
    );
  }

  private handleResult(clientId: string, payload: Record<string, unknown>) {
    const record = this.clients.get(clientId);
    const id = typeof payload.id === "string" ? payload.id : "";
    const pending = record?.pending.get(id);
    if (!record || !pending) return;
    record.pending.delete(id);
    clearTimeout(pending.timer);
    if (payload.ok === true) {
      pending.resolve(payload.result ?? null);
    } else {
      const message = typeof payload.error === "string" && payload.error.trim()
        ? payload.error
        : `Browser command '${pending.method}' failed in the extension.`;
      pending.reject(new Error(message));
    }
  }

  private resolveClient(selector?: string): ClientRecord {
    const records = [...this.clients.values()];
    if (selector) {
      const byId = this.clients.get(selector);
      if (byId) return byId;
      const byLabel = records.filter((record) => record.info.label === selector);
      if (byLabel.length === 1) return byLabel[0];
      if (byLabel.length > 1) {
        const ids = byLabel.map((record) => record.info.clientId).join(", ");
        throw new Error(`Browser client label '${selector}' matches multiple connected extensions (${ids}); pass a clientId instead.`);
      }
      const connected = records.length
        ? records.map((record) => `${record.info.label} (${record.info.clientId})`).join(", ")
        : "none";
      throw new Error(`Browser client '${selector}' is not connected. Connected browser clients: ${connected}.`);
    }
    if (records.length === 0) {
      throw new Error("No browser extension is connected to Toolsmith. Open the Toolsmith extension in your browser and enable browser control, then retry.");
    }
    return records.sort((a, b) => b.sequence - a.sequence)[0];
  }

  private rejectPending(record: ClientRecord, message: string) {
    for (const pending of record.pending.values()) {
      clearTimeout(pending.timer);
      pending.reject(new Error(message));
    }
    record.pending.clear();
  }

  private rejectAuth(socket: BrowserSocket, error: string) {
    this.sendJson(socket, { type: "auth_error", error });
    this.closeSocket(socket, 1008, "Authentication failed");
  }

  private sendJson(socket: BrowserSocket, payload: Record<string, unknown>) {
    try {
      socket.send(JSON.stringify(payload));
    } catch {
      // The close handler performs cleanup.
    }
  }

  private closeSocket(socket: BrowserSocket, code: number, reason: string) {
    try {
      socket.close(code, reason);
    } catch {
      // Already closed.
    }
  }
}

export const browserClientManager = new BrowserClientManager();
