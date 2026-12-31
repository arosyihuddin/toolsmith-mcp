import { describe, expect, test } from "bun:test";
import { createShortcut, deleteShortcut, findShortcut, updateShortcut } from "../src/modules/computer/shortcuts";
import { handleShortcutsApi } from "../src/modules/dashboard/shortcuts-api";

const unique = `t-${crypto.randomUUID().slice(0, 8)}`;

describe("saved shortcuts", () => {
  test("creates, finds by name ignoring case, updates and deletes", () => {
    const item = createShortcut({ name: ` ${unique} `, keys: "Super + Enter" });
    expect(item).toMatchObject({ name: unique, keys: "super+enter" });
    expect(findShortcut(unique.toUpperCase())?.id).toBe(item.id);
    expect(() => createShortcut({ name: unique.toUpperCase(), keys: "f5" })).toThrow("sudah dipakai");
    expect(updateShortcut(item.id, { keys: "ctrl++" }).keys).toBe("ctrl++");
    deleteShortcut(item.id);
    expect(findShortcut(unique)).toBeNull();
    expect(() => deleteShortcut(item.id)).toThrow("tidak ditemukan");
  });

  test("never stores an invalid combination", () => {
    for (const keys of ["", "super+", "+t", "ctrl++t", "hyper+x", "ctrl+banana", "super", "constructor"]) {
      expect(() => createShortcut({ name: `${unique}-bad`, keys })).toThrow();
    }
    expect(findShortcut(`${unique}-bad`)).toBeNull();
  });

  test("API returns 400 for invalid keys and ignores other paths", async () => {
    const url = new URL("http://x/api/shortcuts");
    const response = await handleShortcutsApi(new Request(url, { method: "POST", body: JSON.stringify({ name: `${unique}-api`, keys: "nope+x" }) }), url);
    expect(response?.status).toBe(400);
    expect(await handleShortcutsApi(new Request("http://x/api/skills"), new URL("http://x/api/skills"))).toBeNull();
  });
});
