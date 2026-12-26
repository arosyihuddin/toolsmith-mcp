import { expect, test } from "bun:test";
import { listToolCallLogPage, recordToolCallLog } from "../src/control-plane/logs";

test("tool call logs are paged newest first with a total, and filtered in the database", () => {
  const base = Date.parse("2026-01-01T00:00:00.000Z");
  for (let i = 0; i < 23; i++) {
    recordToolCallLog({
      timestamp: new Date(base + i * 1000).toISOString(),
      toolName: i % 5 === 0 ? "page_test_write" : "page_test_read",
      status: i % 4 === 0 ? "error" : "success",
      sessionId: i === 7 ? "sess%special_7" : "sess-" + i,
      requestId: null, approval: null, durationMs: 1, arguments: null, error: null, result: null,
    });
  }
  const first = listToolCallLogPage({ page: 1, pageSize: 10, query: "page_test" });
  expect(first.total).toBe(23);
  expect(first.pages).toBe(3);
  expect(first.logs).toHaveLength(10);
  expect(first.logs[0]!.timestamp > first.logs[9]!.timestamp).toBe(true);
  const last = listToolCallLogPage({ page: 3, pageSize: 10, query: "page_test" });
  expect(last.logs).toHaveLength(3);
  expect(listToolCallLogPage({ page: 99, pageSize: 10, query: "page_test" }).page).toBe(3);
  const ids = new Set([...first.logs, ...listToolCallLogPage({ page: 2, pageSize: 10, query: "page_test" }).logs, ...last.logs].map((l) => l.id));
  expect(ids.size).toBe(23);

  expect(listToolCallLogPage({ pageSize: 50, query: "page_test_write" }).total).toBe(5);
  expect(listToolCallLogPage({ pageSize: 50, query: "page_test", status: "error" }).total).toBe(6);
  // LIKE wildcards in the search are literal.
  expect(listToolCallLogPage({ pageSize: 50, query: "sess%special_7" }).total).toBe(1);
  expect(listToolCallLogPage({ pageSize: 50, query: "page%test" }).total).toBe(0);
  expect(listToolCallLogPage({ pageSize: 50, query: "page_test", status: "bogus" }).total).toBe(23);
});
