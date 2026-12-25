import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/webStandardStreamableHttp.js";

export const DEFAULT_SESSION_IDLE_TIMEOUT_MS = 60 * 60 * 1_000;
export const DEFAULT_SESSION_SWEEP_INTERVAL_MS = 60 * 1_000;

export interface ManagedHttpSession {
  sessionId: string;
  server: McpServer;
  transport: WebStandardStreamableHTTPServerTransport;
  lastActivityAt: number;
  inFlightRequests: number;
  activeStreams: number;
  closing: boolean;
  closeReason?: string;
  disposalPromise?: Promise<void>;
}

export interface HttpSessionManagerOptions {
  disposeSession: (session: ManagedHttpSession, reason: string) => Promise<void>;
  getActiveToolCalls?: (server: McpServer) => number;
  idleTimeoutMs?: number;
  sweepIntervalMs?: number;
  now?: () => number;
  autoStart?: boolean;
}

/** Owns HTTP MCP session lifetimes and defers disposal while work is active. */
export class HttpSessionManager {
  private readonly sessions = new Map<string, ManagedHttpSession>();
  private readonly closingSessions = new Set<ManagedHttpSession>();
  private readonly disposeSession: HttpSessionManagerOptions["disposeSession"];
  private readonly getActiveToolCalls: NonNullable<HttpSessionManagerOptions["getActiveToolCalls"]>;
  private readonly idleTimeoutMs: number;
  private readonly sweepIntervalMs: number;
  private readonly now: () => number;
  private readonly autoStart: boolean;
  private sweepTimer: ReturnType<typeof setInterval> | undefined;

  constructor(options: HttpSessionManagerOptions) {
    this.disposeSession = options.disposeSession;
    this.getActiveToolCalls = options.getActiveToolCalls ?? (() => 0);
    this.idleTimeoutMs = options.idleTimeoutMs ?? DEFAULT_SESSION_IDLE_TIMEOUT_MS;
    this.sweepIntervalMs = options.sweepIntervalMs ?? DEFAULT_SESSION_SWEEP_INTERVAL_MS;
    this.now = options.now ?? Date.now;
    this.autoStart = options.autoStart ?? true;
  }

  start(): void {
    if (this.sweepTimer) return;
    this.sweepTimer = setInterval(() => {
      void this.sweep();
    }, this.sweepIntervalMs);
  }

  add(sessionId: string, session: ManagedHttpSession): void {
    if (session.closing) return;
    session.sessionId = sessionId;
    session.lastActivityAt = this.now();
    this.sessions.set(sessionId, session);
    if (this.autoStart) this.start();
  }

  get(sessionId: string): ManagedHttpSession | undefined {
    const session = this.sessions.get(sessionId);
    return session && !session.closing ? session : undefined;
  }

  beginRequest(sessionId: string): { session: ManagedHttpSession; release: () => void } | undefined {
    const session = this.get(sessionId);
    if (!session) return undefined;

    session.lastActivityAt = this.now();
    session.inFlightRequests += 1;
    let released = false;

    return {
      session,
      release: () => {
        if (released) return;
        released = true;
        session.inFlightRequests = Math.max(0, session.inFlightRequests - 1);
        void this.drainClosingSessions();
      },
    };
  }

  /** Track a response stream until it closes, errors, or is cancelled by its consumer. */
  trackResponse(session: ManagedHttpSession, response: Response): Response {
    if (!response.body) return response;

    const reader = response.body.getReader();
    session.activeStreams += 1;
    let released = false;
    const release = () => {
      if (released) return;
      released = true;
      session.activeStreams = Math.max(0, session.activeStreams - 1);
      void this.drainClosingSessions();
    };

    const body = new ReadableStream<Uint8Array>({
      async pull(controller) {
        try {
          const result = await reader.read();
          if (result.done) {
            release();
            controller.close();
          } else {
            controller.enqueue(result.value);
          }
        } catch (error) {
          release();
          controller.error(error);
        }
      },
      async cancel(reason) {
        try {
          await reader.cancel(reason);
        } finally {
          release();
        }
      },
    });

    return new Response(body, {
      status: response.status,
      statusText: response.statusText,
      headers: response.headers,
    });
  }

  /** Called after the SDK has closed a transport (including a client DELETE). */
  closeFromTransport(sessionId: string): void {
    const session = this.sessions.get(sessionId);
    if (!session) return;
    this.markClosing(sessionId, session, "client_disconnect");
    void this.drainClosingSessions();
  }

  async sweep(): Promise<void> {
    const cutoff = this.now() - this.idleTimeoutMs;
    for (const [sessionId, session] of this.sessions) {
      if (session.lastActivityAt > cutoff || !this.canDispose(session)) continue;
      this.markClosing(sessionId, session, "idle_timeout");
    }
    await this.drainClosingSessions();
  }

  async closeAll(): Promise<void> {
    if (this.sweepTimer) clearInterval(this.sweepTimer);
    this.sweepTimer = undefined;

    for (const [sessionId, session] of this.sessions) {
      this.markClosing(sessionId, session, "shutdown");
    }

    // Shutdown is an explicit force-close boundary; the HTTP listener is stopped first.
    const pending = [...this.closingSessions].map((session) =>
      this.dispose(session, "shutdown"),
    );
    await Promise.allSettled(pending);
  }

  get size(): number {
    return this.sessions.size;
  }

  private markClosing(sessionId: string, session: ManagedHttpSession, reason: string): void {
    if (session.closing) return;
    session.closing = true;
    session.closeReason = reason;
    this.sessions.delete(sessionId);
    this.closingSessions.add(session);
  }

  private canDispose(session: ManagedHttpSession): boolean {
    return (
      session.inFlightRequests === 0 &&
      session.activeStreams === 0 &&
      this.getActiveToolCalls(session.server) === 0
    );
  }

  private async drainClosingSessions(): Promise<void> {
    const ready = [...this.closingSessions].filter((session) => this.canDispose(session));
    await Promise.allSettled(ready.map((session) => this.dispose(session, session.closeReason ?? "closed")));
    this.stopIfIdle();
  }

  private stopIfIdle(): void {
    if (this.sessions.size > 0 || this.closingSessions.size > 0 || !this.sweepTimer) return;
    clearInterval(this.sweepTimer);
    this.sweepTimer = undefined;
  }

  private dispose(session: ManagedHttpSession, reason: string): Promise<void> {
    if (session.disposalPromise) return session.disposalPromise;
    session.disposalPromise = Promise.resolve()
      .then(() => this.disposeSession(session, reason))
      .finally(() => {
        this.closingSessions.delete(session);
        this.stopIfIdle();
      });
    return session.disposalPromise;
  }
}
