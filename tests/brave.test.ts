import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { buildBraveLaunchArgs, findBraveBinary, findBraveContainer, listBraveContainers } from "../src/modules/brave/containers";
import { openBraveContainerTabGrouped } from "../src/modules/mcp/tools/brave";

const temporary: string[] = [];
function configHome() {
  const path = mkdtempSync(join(tmpdir(), "toolsmith-brave-"));
  temporary.push(path);
  return path;
}
function writeProfile(root: string, vendor: string, profile: string, list: unknown) {
  const directory = join(root, "BraveSoftware", vendor, profile);
  mkdirSync(directory, { recursive: true });
  writeFileSync(join(directory, "Preferences"), JSON.stringify({
    account_values: { brave: { containers: { list } } },
  }));
}

afterEach(() => {
  for (const path of temporary.splice(0)) rmSync(path, { recursive: true, force: true });
});

describe("Brave containers", () => {
  test("discovers containers across installed Brave profiles and returns only name and id", async () => {
    const root = configHome();
    writeProfile(root, "Brave-Origin", "Default", [
      { name: "Personal", id: "personal-id", icon: 2, background_color: 123 },
      { name: "Work", id: "work-id" },
      { name: "", id: "invalid" },
      { name: "Missing ID" },
    ]);
    writeProfile(root, "Brave-Browser", "Profile 1", [
      { name: "Personal", id: "personal-id" },
      { name: "Research", id: "research-id" },
    ]);

    expect(await listBraveContainers(root)).toEqual([
      { name: "Personal", id: "personal-id" },
      { name: "Research", id: "research-id" },
      { name: "Work", id: "work-id" },
    ]);
  });

  test("returns an empty list when no Brave profile exists", async () => {
    expect(await listBraveContainers(configHome())).toEqual([]);
  });

  test("reports a clear install instruction when no Brave binary is available", async () => {
    await expect(findBraveBinary("")).rejects.toThrow("Brave is not installed or its executable is not available in PATH. Install Brave first");
  });

  test("validates exact container names and rejects ambiguous names", () => {
    const containers = [
      { name: "Personal", id: "one" },
      { name: "Personal", id: "two" },
    ];
    expect(() => findBraveContainer("Missing", containers)).toThrow("was not found");
    expect(() => findBraveContainer("Personal", containers)).toThrow("ambiguous");
    expect(findBraveContainer("Work", [{ name: "Work", id: "work" }]).id).toBe("work");
  });

  test("builds a separate argv entry for the container switch and URL", () => {
    expect(buildBraveLaunchArgs("Personal", "https://example.com/a?x=1&y=two")).toEqual([
      "--container=Personal",
      "https://example.com/a?x=1&y=two",
    ]);
    expect(() => buildBraveLaunchArgs("Personal", "javascript:alert(1)")).toThrow("Only http");
  });
});

describe("Brave container tab grouping", () => {
  const launch = async (_container: string, url: string) => ({
    binary: "/usr/bin/brave-origin",
    args: ["--container=Personal", new URL(url).href],
    pid: 123,
  });
  const noSleep = async () => {};

  test("groups the one new tab matching the URL, ignoring a pre-existing user tab with the same URL", async () => {
    const lists = [
      [{ tabId: 1, url: "https://example.com/" }],
      [{ tabId: 1, url: "https://example.com/" }],
      [
        { tabId: 1, url: "https://example.com/" },
        { tabId: 2, url: "https://example.com/" },
      ],
    ];
    const grouped: number[] = [];
    const dispatch = async (method: string, params: Record<string, unknown>) => {
      if (method === "tabs.list") return lists.shift() ?? lists[lists.length - 1];
      if (method === "tabs.group") {
        grouped.push(params.tabId as number);
        return { tabId: params.tabId, grouped: true, groupId: 77 };
      }
      throw new Error(`unexpected ${method}`);
    };
    const opened = await openBraveContainerTabGrouped("Personal", "https://example.com", {
      launch, dispatch, sleep: noSleep, pollMs: 1, timeoutMs: 1000,
    });
    expect(opened.grouped).toBe(true);
    expect(opened.tabId).toBe(2);
    expect(opened.groupId).toBe(77);
    expect(grouped).toEqual([2]);
  });

  test("still opens the tab and reports grouped:false when the extension is not connected", async () => {
    let launched = false;
    const opened = await openBraveContainerTabGrouped("Personal", "https://example.com/", {
      launch: async (container, url) => { launched = true; return launch(container, url); },
      dispatch: async () => { throw new Error("No browser extension is connected."); },
      sleep: noSleep,
    });
    expect(launched).toBe(true);
    expect(opened.grouped).toBe(false);
    expect(opened.groupReason).toContain("not connected");
  });

  test("groups none when several new tabs match the URL", async () => {
    let calls = 0;
    const dispatch = async (method: string) => {
      if (method === "tabs.group") throw new Error("must not group");
      calls += 1;
      return calls === 1
        ? []
        : [
            { tabId: 2, url: "https://example.com/" },
            { tabId: 3, url: "https://example.com/" },
          ];
    };
    const opened = await openBraveContainerTabGrouped("Personal", "https://example.com/", {
      launch, dispatch, sleep: noSleep, pollMs: 1, timeoutMs: 1000,
    });
    expect(opened.grouped).toBe(false);
    expect(opened.groupReason).toContain("Several new tabs");
  });

  test("reports the extension reason when grouping is refused, e.g. groupTabs off", async () => {
    let calls = 0;
    const dispatch = async (method: string) => {
      if (method === "tabs.group") return { tabId: 2, grouped: false, reason: "Pengaturan groupTabs mati." };
      calls += 1;
      return calls === 1 ? [] : [{ tabId: 2, url: "https://example.com/" }];
    };
    const opened = await openBraveContainerTabGrouped("Personal", "https://example.com/", {
      launch, dispatch, sleep: noSleep, pollMs: 1, timeoutMs: 1000,
    });
    expect(opened.grouped).toBe(false);
    expect(opened.tabId).toBe(2);
    expect(opened.groupReason).toContain("groupTabs");
  });
});
