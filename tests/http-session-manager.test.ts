import { describe, expect, it } from "bun:test";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/webStandardStreamableHttp.js";
import {
  DEFAULT_SESSION_IDLE_TIMEOUT_MS,
  HttpSessionManager,
  type ManagedHttpSession,
} from "../src/app/http-session-manager.js";

function makeSession(oauthClientId?: string): ManagedHttpSession {
  return {
    sessionId: "",
    ...(oauthClientId ? { oauthClientId } : {}),
    server: {} as McpServer,
    transport: { close: async () => undefined } as unknown as WebStandardStreamableHTTPServerTransport,
    lastActivityAt: 0,
    inFlightRequests: 0,
    activeStreams: 0,
    closing: false,
  };
}

function makeManager(options: {
  now?: () => number;
  getActiveToolCalls?: () => number;
  onDispose?: (session: ManagedHttpSession, reason: string) => void | Promise<void>;
  onCloseStreams?: (session: ManagedHttpSession, reason: string) => void | Promise<void>;
  idleTimeoutMs?: number;
  replacementGraceMs?: number;
} = {}) {
  const disposed: Array<{ session: ManagedHttpSession; reason: string }> = [];
  const manager = new HttpSessionManager({
    idleTimeoutMs: options.idleTimeoutMs ?? 1_000,
    replacementGraceMs: options.replacementGraceMs ?? 0,
    sweepIntervalMs: 10_000,
    autoStart: false,
    now: options.now,
    getActiveToolCalls: options.getActiveToolCalls
      ? () => options.getActiveToolCalls!()
      : undefined,
    closeStreams: async (session, reason) => {
      await options.onCloseStreams?.(session, reason);
    },
    disposeSession: async (session, reason) => {
      disposed.push({ session, reason });
      await options.onDispose?.(session, reason);
    },
  });
  return { manager, disposed };
}

describe("HttpSessionManager", () => {
  it("uses a conservative 60-minute default idle timeout", () => {
    expect(DEFAULT_SESSION_IDLE_TIMEOUT_MS).toBe(60 * 60 * 1_000);
  });

  it("expires a session after the idle timeout", async () => {
    let now = 10_000;
    const { manager, disposed } = makeManager({ now: () => now });
    const session = makeSession();
    manager.add("idle", session);

    now += 1_001;
    await manager.sweep();

    expect(manager.size).toBe(0);
    expect(session.closing).toBe(true);
    expect(disposed).toHaveLength(1);
    expect(disposed[0]?.reason).toBe("idle_timeout");
  });

  it("refreshes idle time when a request starts", async () => {
    let now = 10_000;
    const { manager, disposed } = makeManager({ now: () => now });
    const session = makeSession();
    manager.add("active", session);

    now += 900;
    const request = manager.beginRequest("active");
    expect(request).toBeDefined();
    request!.release();

    now += 900;
    await manager.sweep();
    expect(disposed).toHaveLength(0);

    now += 101;
    await manager.sweep();
    expect(disposed).toHaveLength(1);
  });

  it("does not expire a session with an in-flight request", async () => {
    let now = 0;
    const { manager, disposed } = makeManager({ now: () => now });
    const session = makeSession();
    manager.add("request", session);
    const request = manager.beginRequest("request")!;

    now = 2_000;
    await manager.sweep();
    expect(manager.get("request")).toBe(session);
    expect(disposed).toHaveLength(0);

    request.release();
    await manager.sweep();
    expect(disposed).toHaveLength(1);
  });

  it("does not expire a session while an SSE response stream is open", async () => {
    let now = 0;
    const { manager, disposed } = makeManager({ now: () => now });
    const session = makeSession();
    manager.add("stream", session);

    let sourceController!: ReadableStreamDefaultController<Uint8Array>;
    const source = new ReadableStream<Uint8Array>({
      start(controller) {
        sourceController = controller;
        controller.enqueue(new Uint8Array([1]));
      },
    });
    const response = manager.trackResponse(session, new Response(source));
    const reader = response.body!.getReader();
    await reader.read();

    now = 2_000;
    await manager.sweep();
    expect(manager.get("stream")).toBe(session);
    expect(session.activeStreams).toBe(1);
    expect(disposed).toHaveLength(0);

    sourceController.close();
    await reader.read();
    await manager.sweep();
    expect(disposed).toHaveLength(1);
  });

  it("releases an SSE stream when the client cancels it", async () => {
    const { manager, disposed } = makeManager();
    const session = makeSession();
    manager.add("cancelled-stream", session);

    const source = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new Uint8Array([1]));
      },
    });
    const response = manager.trackResponse(session, new Response(source));
    const reader = response.body!.getReader();
    await reader.read();

    manager.closeFromTransport("cancelled-stream");
    expect(disposed).toHaveLength(0);
    await reader.cancel();
    await Promise.resolve();

    expect(session.activeStreams).toBe(0);
    expect(disposed).toHaveLength(1);
  });

  it("rejects new requests once a session enters closing state", () => {
    const { manager } = makeManager();
    manager.add("closing", makeSession());
    manager.closeFromTransport("closing");

    expect(manager.beginRequest("closing")).toBeUndefined();
  });

  it("does not expire a session while a tool call is active", async () => {
    let now = 0;
    let activeToolCalls = 1;
    const { manager, disposed } = makeManager({
      now: () => now,
      getActiveToolCalls: () => activeToolCalls,
    });
    const session = makeSession();
    manager.add("tool", session);

    now = 2_000;
    await manager.sweep();
    expect(manager.get("tool")).toBe(session);
    expect(disposed).toHaveLength(0);

    activeToolCalls = 0;
    await manager.sweep();
    expect(disposed).toHaveLength(1);
  });

  it("removes a transport-closed session immediately but waits for its request to finish before disposal", async () => {
    const { manager, disposed } = makeManager();
    const session = makeSession();
    manager.add("delete", session);
    const request = manager.beginRequest("delete")!;

    manager.closeFromTransport("delete");
    expect(manager.get("delete")).toBeUndefined();
    expect(manager.size).toBe(0);
    expect(disposed).toHaveLength(0);

    request.release();
    await Promise.resolve();
    await Promise.resolve();
    expect(disposed).toHaveLength(1);
  });


  it("replaces only the previous session for the same OAuth client", async () => {
    const closed: string[] = [];
    const { manager, disposed } = makeManager({
      onCloseStreams: (session, reason) => {
        closed.push(`${session.sessionId}:${reason}`);
      },
    });
    const first = makeSession("connector-a");
    const other = makeSession("connector-b");
    const replacement = makeSession("connector-a");

    manager.add("a-old", first);
    manager.add("b-stable", other);
    manager.add("a-new", replacement);
    await Promise.resolve();
    await manager.sweep();

    expect(manager.get("a-old")).toBeUndefined();
    expect(manager.get("a-new")).toBe(replacement);
    expect(manager.get("b-stable")).toBe(other);
    expect(first.closing).toBe(true);
    expect(other.closing).toBe(false);
    expect(closed).toEqual(["a-old:oauth_session_replaced"]);
    expect(disposed).toHaveLength(1);
    expect(disposed[0]?.session).toBe(first);
    expect(disposed[0]?.reason).toBe("oauth_session_replaced");
  });

  it("waits for active requests and tool calls before disposing a replaced session", async () => {
    let activeToolCalls = 1;
    const { manager, disposed } = makeManager({
      getActiveToolCalls: () => activeToolCalls,
    });
    const previous = makeSession("connector-a");
    manager.add("old", previous);
    const request = manager.beginRequest("old", "connector-a")!;

    manager.add("new", makeSession("connector-a"));
    await Promise.resolve();
    await Promise.resolve();
    expect(previous.closing).toBe(true);
    expect(disposed).toHaveLength(0);

    request.release();
    await Promise.resolve();
    await Promise.resolve();
    expect(disposed).toHaveLength(0);

    activeToolCalls = 0;
    await manager.sweep();
    expect(disposed).toHaveLength(1);
  });

  it("does not allow a different OAuth client to reuse another client's session", () => {
    const { manager } = makeManager();
    manager.add("client-a-session", makeSession("connector-a"));

    expect(manager.beginRequest("client-a-session", "connector-b")).toBeUndefined();
    expect(manager.beginRequest("client-a-session", "connector-a")).toBeDefined();
  });

  it("keeps the last successfully registered session when initializations complete concurrently", async () => {
    const { manager } = makeManager();
    const first = makeSession("connector-a");
    const second = makeSession("connector-a");

    await Promise.all([
      Promise.resolve().then(() => manager.add("concurrent-1", first)),
      Promise.resolve().then(() => manager.add("concurrent-2", second)),
    ]);

    expect(manager.get("concurrent-1")).toBeUndefined();
    expect(manager.get("concurrent-2")).toBe(second);
    expect(first.closing).toBe(true);
  });

  it("closes the previous SSE stream during replacement and waits for stream cleanup", async () => {
    let sourceController!: ReadableStreamDefaultController<Uint8Array>;
    const { manager, disposed } = makeManager({
      onCloseStreams: () => {
        sourceController.close();
      },
    });
    const previous = makeSession("connector-a");
    manager.add("sse-old", previous);
    const source = new ReadableStream<Uint8Array>({
      start(controller) {
        sourceController = controller;
        controller.enqueue(new Uint8Array([1]));
      },
    });
    const response = manager.trackResponse(previous, new Response(source));
    const reader = response.body!.getReader();
    await reader.read();
    expect(previous.activeStreams).toBe(1);

    manager.add("sse-new", makeSession("connector-a"));
    await reader.read();
    await Promise.resolve();
    await Promise.resolve();

    expect(previous.activeStreams).toBe(0);
    expect(disposed).toHaveLength(1);
    expect(disposed[0]?.session).toBe(previous);
  });

  it("keeps replaced sessions requestable during the concurrent-initialization handover window", async () => {
    const closed: string[] = [];
    const { manager, disposed } = makeManager({
      replacementGraceMs: 30,
      onCloseStreams: (session) => { closed.push(session.sessionId); },
    });
    const first = makeSession("connector-a");
    const second = makeSession("connector-a");
    const third = makeSession("connector-a");

    await Promise.all([
      Promise.resolve().then(() => manager.add("init-1", first)),
      Promise.resolve().then(() => manager.add("init-2", second)),
      Promise.resolve().then(() => manager.add("init-3", third)),
    ]);

    expect(manager.size).toBe(1);
    expect(manager.get("init-3")).toBe(third);
    expect(manager.get("init-1")).toBe(first);
    expect(manager.get("init-2")).toBe(second);
    expect(first.closing).toBe(false);
    expect(second.closing).toBe(false);

    // Delayed requests belonging to earlier successful initialize responses
    // must still be accepted while the connector fans out parallel calls.
    const firstRequest = manager.beginRequest("init-1", "connector-a");
    const secondRequest = manager.beginRequest("init-2", "connector-a");
    expect(firstRequest).toBeDefined();
    expect(secondRequest).toBeDefined();
    firstRequest!.release();
    secondRequest!.release();

    await new Promise((resolve) => setTimeout(resolve, 50));
    await Promise.resolve();

    expect(manager.get("init-1")).toBeUndefined();
    expect(manager.get("init-2")).toBeUndefined();
    expect(manager.get("init-3")).toBe(third);
    expect(closed.sort()).toEqual(["init-1", "init-2"]);
    expect(disposed.map((entry) => entry.session.sessionId).sort()).toEqual(["init-1", "init-2"]);
  });

  it("extends the handover window while delayed requests keep arriving on a superseded session", async () => {
    const { manager, disposed } = makeManager({ replacementGraceMs: 35 });
    const previous = makeSession("connector-a");
    manager.add("delayed-old", previous);
    manager.add("delayed-new", makeSession("connector-a"));

    await new Promise((resolve) => setTimeout(resolve, 20));
    const delayedRequest = manager.beginRequest("delayed-old", "connector-a");
    expect(delayedRequest).toBeDefined();
    expect(previous.closing).toBe(false);

    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(manager.get("delayed-old")).toBe(previous);
    expect(disposed).toHaveLength(0);

    delayedRequest!.release();
    await new Promise((resolve) => setTimeout(resolve, 25));
    expect(manager.get("delayed-old")).toBeUndefined();
    expect(disposed).toHaveLength(1);
  });

  it("does not dispose replaced sessions until concurrent tool calls have drained", async () => {
    let activeToolCalls = 3;
    const { manager, disposed } = makeManager({
      replacementGraceMs: 20,
      getActiveToolCalls: () => activeToolCalls,
    });
    const previous = makeSession("connector-a");
    manager.add("parallel-old", previous);

    const requests = [1, 2, 3].map(() => manager.beginRequest("parallel-old", "connector-a")!);
    expect(requests.every(Boolean)).toBe(true);
    manager.add("parallel-new", makeSession("connector-a"));

    await new Promise((resolve) => setTimeout(resolve, 35));
    expect(previous.closing).toBe(true);
    expect(disposed).toHaveLength(0);

    // The old session rejects additional requests after the grace boundary,
    // but already-running tool calls retain their server until completion.
    expect(manager.beginRequest("parallel-old", "connector-a")).toBeUndefined();
    activeToolCalls = 0;
    for (const request of requests) request.release();
    await manager.sweep();

    expect(disposed).toHaveLength(1);
    expect(disposed[0]?.session).toBe(previous);
    expect(disposed[0]?.reason).toBe("oauth_session_replaced");
  });

  it("keeps concurrent OAuth clients independent while either client is handing over sessions", async () => {
    const { manager } = makeManager({ replacementGraceMs: 25 });
    const aOld = makeSession("connector-a");
    const aNew = makeSession("connector-a");
    const b = makeSession("connector-b");
    manager.add("a-old-grace", aOld);
    manager.add("b-current", b);
    manager.add("a-new-current", aNew);

    expect(manager.size).toBe(2);
    expect(manager.beginRequest("a-old-grace", "connector-a")).toBeDefined();
    expect(manager.beginRequest("a-new-current", "connector-a")).toBeDefined();
    expect(manager.beginRequest("b-current", "connector-b")).toBeDefined();
    expect(manager.beginRequest("b-current", "connector-a")).toBeUndefined();
  });

  it("disposes a session only once when close events race", async () => {
    const { manager, disposed } = makeManager();
    const session = makeSession();
    manager.add("race", session);

    manager.closeFromTransport("race");
    manager.closeFromTransport("race");
    await manager.sweep();
    await Promise.resolve();

    expect(disposed).toHaveLength(1);
  });
});
