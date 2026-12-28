import { describe, expect, test } from "bun:test";
import { recordToolCallLog } from "../src/control-plane/logs";
import { emitDashboardEvent } from "../src/modules/dashboard/events";
import { closeStream, normalizeTopic, openStream, setTopics, watchStats } from "../src/modules/dashboard/watch";

type Sent = { event: string; data: { topic: string; data?: unknown; error?: unknown } };
const sink = () => {
  const sent: Sent[] = [];
  return { sent, send: (event: string, data: unknown) => sent.push({ event, data: data as Sent["data"] }) };
};
const settle = (ms = 150) => new Promise((resolve) => setTimeout(resolve, ms));

describe("watched topics over the event stream", () => {
  test("only known read-only paths, in a canonical form", () => {
    expect(normalizeTopic("/api/workspace/git-status?path=/b&a=1").topic).toBe("/api/workspace/git-status?a=1&path=%2Fb");
    expect(() => normalizeTopic("/api/tools/call")).toThrow("tidak bisa dipantau");
    expect(() => normalizeTopic("https://example.com/api/upstream")).toThrow("Topik tidak valid");
  });

  test("streams share one collector, get the current value on join, and it stops with the last watcher", async () => {
    const a = sink();
    const b = sink();
    const first = openStream(a.send);
    const second = openStream(b.send);
    try {
      expect(setTopics(first.id, ["/api/upstream"])).toEqual(["/api/upstream"]);
      await settle();
      expect(a.sent.filter((s) => s.event === "watch.data")).toHaveLength(1);
      expect(a.sent[0]!.data.topic).toBe("/api/upstream");
      expect(a.sent[0]!.data.data).toHaveProperty("servers");

      setTopics(second.id, ["/api/upstream"]);
      expect(b.sent).toHaveLength(1);
      expect(watchStats().collectors).toEqual([{ topic: "/api/upstream", watchers: 2 }]);

      // Unchanged data is not sent again.
      emitDashboardEvent({ type: "tool_call.created" });
      await settle();
      expect(a.sent).toHaveLength(1);

      setTopics(first.id, []);
      expect(watchStats().collectors).toEqual([{ topic: "/api/upstream", watchers: 1 }]);
      closeStream(second);
      expect(watchStats().collectors).toEqual([]);
    } finally {
      closeStream(first);
      closeStream(second);
    }
  });

  test("an event refreshes its topic at once, without waiting for the interval", async () => {
    const a = sink();
    const stream = openStream(a.send);
    try {
      setTopics(stream.id, ["/api/logs?limit=5"]);
      await settle();
      expect(a.sent).toHaveLength(1);
      recordToolCallLog({ timestamp: new Date().toISOString(), toolName: "watch_test_tool", status: "success" } as never);
      await settle();
      expect(a.sent).toHaveLength(2);
      expect(JSON.stringify(a.sent[1]!.data.data)).toContain("watch_test_tool");
    } finally {
      closeStream(stream);
    }
  });

  test("unknown streams and bad input are refused", () => {
    expect(() => setTopics("missing", [])).toThrow("Stream tidak ditemukan");
    const stream = openStream(() => {});
    try {
      expect(() => setTopics(stream.id, "x")).toThrow("Topik harus array");
      expect(() => setTopics(stream.id, Array.from({ length: 17 }, (_, i) => "/api/upstream?i=" + i))).toThrow("maksimal 16");
    } finally {
      closeStream(stream);
    }
  });
});
