import { describe, expect, test } from "bun:test";
import { connectUpstream } from "../src/modules/mcp/upstream/client.js";
import { UpstreamFailure, validateUpstreamServerInput } from "../src/modules/mcp/upstream/types.js";
import { handleUpstreamApi } from "../src/modules/dashboard/upstream-api.js";

function stdioConfig(command: string, args: string[] = [], timeoutMs = 3000) {
  const { config } = validateUpstreamServerInput({
    name: "Failure Fixture",
    transport: "stdio",
    command: "/bin/true",
    args,
    timeoutMs,
  });
  return { ...config, command };
}

describe("upstream failure classification", () => {
  test("validation failures map to HTTP 400", () => {
    try {
      validateUpstreamServerInput({ name: "", transport: "stdio", command: "/bin/true" });
      throw new Error("expected validation failure");
    } catch (error) {
      expect(error).toBeInstanceOf(UpstreamFailure);
      expect((error as UpstreamFailure).kind).toBe("validation");
      expect((error as UpstreamFailure).httpStatus).toBe(400);
    }
  });

  test("command resolution failures map to HTTP 400", () => {
    try {
      validateUpstreamServerInput({ name: "Missing command", transport: "stdio", command: "not-a-real-toolsmith-command" });
      throw new Error("expected command resolution failure");
    } catch (error) {
      expect(error).toBeInstanceOf(UpstreamFailure);
      expect((error as UpstreamFailure).kind).toBe("command-resolution");
      expect((error as UpstreamFailure).httpStatus).toBe(400);
    }
  });

  test("process spawn failures map to HTTP 502", async () => {
    await expect(connectUpstream(stdioConfig("/path/that/does/not/exist"))).rejects.toMatchObject({
      kind: "spawn",
      httpStatus: 502,
    });
  });

  test("MCP handshake failures map to HTTP 502", async () => {
    await expect(connectUpstream(stdioConfig("/bin/true"))).rejects.toMatchObject({
      kind: "handshake",
      httpStatus: 502,
    });
  });

  test("MCP handshake timeout maps to HTTP 504", async () => {
    const config = stdioConfig(process.execPath, ["-e", "setInterval(() => {}, 1000)"], 1000);
    await expect(connectUpstream(config)).rejects.toMatchObject({
      kind: "timeout",
      httpStatus: 504,
    });
  });

  test("API reports a spawned process handshake failure as HTTP 502", async () => {
    const url = new URL("http://localhost/api/upstream/test/test");
    const response = await handleUpstreamApi(new Request(url, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ name: "Handshake failure", transport: "stdio", command: "/bin/true", timeoutMs: 3000 }),
    }), url);
    expect(response?.status).toBe(502);
  });

  test("API reports upstream startup timeout as HTTP 504", async () => {
    const url = new URL("http://localhost/api/upstream/test/test");
    const response = await handleUpstreamApi(new Request(url, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ name: "Startup timeout", transport: "stdio", command: process.execPath, args: ["-e", "setInterval(() => {}, 1000)"], timeoutMs: 1000 }),
    }), url);
    expect(response?.status).toBe(504);
  });

  test("API reports invalid payloads and missing commands as HTTP 400", async () => {
    const url = new URL("http://localhost/api/upstream/test/test");
    const invalid = await handleUpstreamApi(new Request(url, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ name: "", transport: "stdio", command: "/bin/true" }),
    }), url);
    expect(invalid?.status).toBe(400);
    const malformed = await handleUpstreamApi(new Request(url, { method: "POST", headers: { "content-type": "application/json" }, body: "{" }), url);
    expect(malformed?.status).toBe(400);
    const missing = await handleUpstreamApi(new Request(url, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ name: "Missing", transport: "stdio", command: "not-a-real-toolsmith-command" }),
    }), url);
    expect(missing?.status).toBe(400);
  });
});
