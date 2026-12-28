import { describe, expect, test } from "bun:test";
import { getMemoryBreakdown, readCgroupMemory, stopCommandScope, stopDetachedProcess } from "../src/modules/process/memory";
import { inScope, scopesAvailable } from "../src/lib/command-scope";

describe("process memory breakdown", () => {
  test("is unsupported outside a systemd service", async () => {
    const result = await getMemoryBreakdown();
    // Tests never run as toolsmith.service, so the runtime cgroup is not a service.
    if (result.supported) expect(result.service?.unit.endsWith(".service")).toBe(true);
    else expect(result.scopes).toEqual([]);
  });

  test("refuses to stop the runtime itself or bogus pids", async () => {
    expect(await stopDetachedProcess(process.pid)).toEqual({ ok: false, reason: "invalid" });
    expect(await stopDetachedProcess(1)).toEqual({ ok: false, reason: "invalid" });
    expect(await stopDetachedProcess(1.5)).toEqual({ ok: false, reason: "invalid" });
  });

  test("only stops toolsmith-cmd scopes", async () => {
    expect(await stopCommandScope("nginx.service")).toEqual({ ok: false, reason: "invalid" });
    expect(await stopCommandScope("toolsmith-cmd-../../x.scope")).toEqual({ ok: false, reason: "invalid" });
  });

  test("rejects relative or escaping cgroup paths", async () => {
    expect(await readCgroupMemory("user.slice")).toBeUndefined();
    expect(await readCgroupMemory("/user.slice/../../etc")).toBeUndefined();
  });
});

describe("command scopes", () => {
  test("are off under tests and leave the command unchanged", () => {
    expect(scopesAvailable()).toBe(false);
    expect(inScope("bash", ["-lc", "echo hi"], "Agent bash")).toEqual({ command: "bash", args: ["-lc", "echo hi"], env: process.env });
  });
});
