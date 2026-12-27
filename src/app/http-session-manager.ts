import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/webStandardStreamableHttp.js";

export const DEFAULT_SESSION_IDLE_TIMEOUT_MS = 60 * 60 * 1_000;
export const DEFAULT_SESSION_SWEEP_INTERVAL_MS = 60 * 1_000;

export interface ManagedHttpSession {
  sessionId: string;
  oauthClientId?: string;
  server: McpServer;
  transport: WebStandardStreamableHTTPServerTransport;
  lastActivityAt: number;
  inFlightRequests: number;
  activeStreams: number;
  closing: boolean;
  /** A newer session is current, but this session remains requestable during handover. */
  superseded?: boolean;
  retirementStarted?: boolean;
  retirementTimer?: ReturnType<typeof setTimeout>;
  closeReason?: string;
  disposalPromise?: Promise<void>;
}

export interface HttpSessionManagerOptions {
  disposeSession: (session: ManagedHttpSession, reason: string) => Promise<void>;
  getActiveToolCalls?: (server: McpServer) => number;
  closeStreams?: (session: ManagedHttpSession, reason: string) => Promise<void>;
  idleTimeoutMs?: number;
  /** Grace period for requests that were dispatched using a just-replaced session. */
  replacementGraceMs?: number;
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
  private readonly closeStreams: NonNullable<HttpSessionManagerOptions["closeStreams"]>;
  private readonly sessionsByOAuthClient = new Map<string, string>();
  private readonly idleTimeoutMs: number;
  private readonly replacementGraceMs: number;
  private readonly sweepIntervalMs: number;
  private readonly now: () => number;
  private readonly autoStart: boolean;
  private sweepTimer: ReturnType<typeof setInterval> | undefined;

  constructor(options: HttpSessionManagerOptions) {
    this.disposeSession = options.disposeSession;
    this.getActiveToolCalls = options.getActiveToolCalls ?? (() => 0);
    this.closeStreams = options.closeStreams ?? (async (session) => session.transport.close());
    this.idleTimeoutMs = options.idleTimeoutMs ?? DEFAULT_SESSION_IDLE_TIMEOUT_MS;
    this.replacementGraceMs = options.replacementGraceMs ?? 5_000;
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

  /** Register a fully initialized session and atomically supersede its OAuth client's prior session. */
  add(sessionId: string, session: ManagedHttpSession): void {
    if (session.closing) return;
    session.sessionId = sessionId;
    session.lastActivityAt = this.now();

    const previousSessionId = session.oauthClientId
      ? this.sessionsByOAuthClient.get(session.oauthClientId)
      : undefined;
    this.sessions.set(sessionId, session);
    if (session.oauthClientId) this.sessionsByOAuthClient.set(session.oauthClientId, sessionId);

    if (previousSessionId && previousSessionId !== sessionId) {
      const previous = this.sessions.get(previousSessionId);
      if (previous) this.markSuperseded(previous);
    }

    if (this.autoStart) this.start();
  }

  get(sessionId: string): ManagedHttpSession | undefined {
    const session = this.sessions.get(sessionId);
    return session && !session.closing ? session : undefined;
  }

  beginRequest(
    sessionId: string,
    oauthClientId?: string,
  ): { session: ManagedHttpSession; release: () => void } | undefined {
    const session = this.get(sessionId);
    if (!session || session.oauthClientId !== oauthClientId) return undefined;

    if (session.retirementStarted) return undefined;
    session.lastActivityAt = this.now();
    if (session.superseded) this.scheduleSupersededRetirement(session);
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

  /** Number of current sessions; superseded sessions are temporary handover leases. */
  /** IDs of sessions that can still take requests. */
  ids(): string[] {
    return [...this.sessions.keys()];
  }

  get size(): number {
    let current = 0;
    for (const session of this.sessions.values()) {
      if (!session.superseded && !session.closing) current += 1;
    }
    return current;
  }

  /**
   * Keep a replaced session routable briefly. Connectors can dispatch tool calls
   * immediately after initialize responses, and parallel initializations may
   * still be using earlier session IDs when a newer initialize completes.
   */
  private markSuperseded(session: ManagedHttpSession): void {
    if (session.closing || session.superseded) return;
    session.superseded = true;
    session.closeReason = "oauth_session_replaced";
    this.scheduleSupersededRetirement(session);
  }

  private scheduleSupersededRetirement(session: ManagedHttpSession): void {
    if (session.closing || session.retirementStarted) return;
    if (session.retirementTimer) clearTimeout(session.retirementTimer);

    if (this.replacementGraceMs <= 0) {
      session.retirementTimer = undefined;
      void this.retireSupersededSession(session);
      return;
    }

    session.retirementTimer = setTimeout(() => {
      session.retirementTimer = undefined;
      void this.retireSupersededSession(session);
    }, this.replacementGraceMs);
  }

  private async retireSupersededSession(session: ManagedHttpSession): Promise<void> {
    if (session.closing || !session.superseded || session.retirementStarted) return;
    session.retirementStarted = true;

    // Let in-flight connector handshakes/tool requests use the old session
    // during the grace period. Only then close its standalone SSE channel.
    try {
      await this.closeStreams(session, "oauth_session_replaced");
    } catch {
      // Disposal must still proceed if the SSE close hook fails.
    }

    if (!session.closing) {
      this.markClosing(session.sessionId, session, "oauth_session_replaced");
    }
    await this.drainClosingSessions();
  }

  private markClosing(sessionId: string, session: ManagedHttpSession, reason: string): void {
    if (session.closing) return;
    if (session.retirementTimer) clearTimeout(session.retirementTimer);
    session.retirementTimer = undefined;
    session.closing = true;
    session.closeReason = reason;
    this.sessions.delete(sessionId);
    if (
      session.oauthClientId &&
      this.sessionsByOAuthClient.get(session.oauthClientId) === sessionId
    ) {
      this.sessionsByOAuthClient.delete(session.oauthClientId);
    }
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
