import { describe, expect, it } from "bun:test";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { WebStandardStreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/webStandardStreamableHttp.js";
import {
  DEFAULT_SESSION_IDLE_TIMEOUT_MS,
  HttpSessionManager,
  type ManagedHttpSession,
} from "../src/app/http-session-manager.js";

function makeSession(): ManagedHttpSession {
  return {
    sessionId: "",
    server: {} as McpServer,
    transport: {} as WebStandardStreamableHTTPServerTransport,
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
  idleTimeoutMs?: number;
} = {}) {
  const disposed: Array<{ session: ManagedHttpSession; reason: string }> = [];
  const manager = new HttpSessionManager({
    idleTimeoutMs: options.idleTimeoutMs ?? 1_000,
    sweepIntervalMs: 10_000,
    autoStart: false,
    now: options.now,
    getActiveToolCalls: options.getActiveToolCalls
      ? () => options.getActiveToolCalls!()
      : undefined,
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
