import { afterAll, describe, expect, test } from "bun:test";
import { listSystemProcesses, parseStat, stopSystemProcess, unitFromCgroup } from "../src/modules/server/processes";
import { saveActionSettings } from "../src/modules/server/actions";

const linux = process.platform === "linux";

describe("proc parsing", () => {
  test("stat with spaces and parens in the name", () => {
    const stat = parseStat("1234 (my (odd) proc) S 1 1234 1234 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 3 0 98765 123456789 2048 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0");
    expect(stat).toMatchObject({ name: "my (odd) proc", state: "S", ppid: 1, ticks: 300, threads: 3, startTicks: 98765, rssPages: 2048 });
  });
  test("cgroup to unit or container", () => {
    expect(unitFromCgroup("0::/system.slice/nginx.service\n")).toEqual({ unit: "nginx.service" });
    expect(unitFromCgroup("0::/system.slice/docker-1abfa013aed08fffd0ed16ea5739164b1166b3b30ba61d4bd3b39fd2b6855612.scope\n")).toEqual({ containerId: "1abfa013aed0" });
    expect(unitFromCgroup("0::/init.scope\n")).toEqual({});
    expect(unitFromCgroup("0::/user.slice/user-1000.slice/session-2.scope\n")).toEqual({ unit: "session-2.scope" });
  });
});

describe.skipIf(!linux)("system processes", () => {
  const child = Bun.spawn(["sleep", "30"]);
  afterAll(() => { try { child.kill("SIGKILL"); } catch {} });

  test("lists this process and marks the core ones as protected", async () => {
    const list = await listSystemProcesses();
    expect(list.supported).toBe(true);
    const self = list.processes.find((item) => item.pid === process.pid)!;
    expect(self.protectedReason).toBeTruthy();
    const init = list.processes.find((item) => item.pid === 1);
    if (init) expect(init.protectedReason).toBeTruthy();
    expect(list.processes.filter((item) => item.kernel).every((item) => item.protectedReason)).toBe(true);
  });

  test("stopping needs the switch, the right start time, and is recorded", async () => {
    const list = await listSystemProcesses();
    const target = list.processes.find((item) => item.pid === child.pid)!;
    expect(target).toBeTruthy();
    saveActionSettings({ enabled: false });
    await expect(stopSystemProcess({ pid: target.pid, startTicks: target.startTicks, signal: "TERM", actor: "test" })).rejects.toMatchObject({ code: "ACTIONS_DISABLED" });
    saveActionSettings({ enabled: true });
    await expect(stopSystemProcess({ pid: target.pid, startTicks: target.startTicks + 1, signal: "TERM", actor: "test" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    await expect(stopSystemProcess({ pid: process.pid, startTicks: list.processes.find((item) => item.pid === process.pid)!.startTicks, signal: "TERM", actor: "test" })).rejects.toMatchObject({ code: "PROCESS_BLOCKED" });
    const result = await stopSystemProcess({ pid: target.pid, startTicks: target.startTicks, signal: "TERM", actor: "test" });
    expect(result.record.ok).toBe(true);
    expect(result.record.action).toBe("terminate");
    saveActionSettings({ enabled: false });
  });
});
