import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { buildBraveLaunchArgs, findBraveBinary, findBraveContainer, listBraveContainers } from "../src/modules/brave/containers";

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
