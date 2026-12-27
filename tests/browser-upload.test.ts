import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadUploadFiles, UPLOAD_MAX_FILE_BYTES } from "../src/modules/mcp/tools/browser-upload";
import { getToolPermission, setToolPermission } from "../src/control-plane/tools/permissions";

let workspace = "";
let outside = "";

beforeAll(() => {
  workspace = mkdtempSync(join(tmpdir(), "toolsmith-upload-ws-"));
  outside = mkdtempSync(join(tmpdir(), "toolsmith-upload-out-"));
  writeFileSync(join(workspace, "report.pdf"), "%PDF-1.4 test");
  mkdirSync(join(workspace, "docs"));
  writeFileSync(join(workspace, "docs", "notes.txt"), "hello");
  writeFileSync(join(workspace, ".env"), "SECRET=1");
  writeFileSync(join(workspace, ".env.local"), "SECRET=1");
  mkdirSync(join(workspace, ".git"));
  writeFileSync(join(workspace, ".git", "config"), "[core]");
  writeFileSync(join(workspace, "server.pem"), "key");
  writeFileSync(join(workspace, "big.bin"), Buffer.alloc(UPLOAD_MAX_FILE_BYTES + 1));
  writeFileSync(join(outside, "private.txt"), "not yours");
  symlinkSync(join(outside, "private.txt"), join(workspace, "link.txt"));
});

afterAll(() => {
  rmSync(workspace, { recursive: true, force: true });
  rmSync(outside, { recursive: true, force: true });
});

describe("browser_upload_file files", () => {
  test("reads workspace files with name, type and size", async () => {
    const files = await loadUploadFiles(["report.pdf", join(workspace, "docs", "notes.txt")], workspace);
    expect(files.map((f) => [f.name, f.mimeType, f.size])).toEqual([
      ["report.pdf", "application/pdf", 13],
      ["notes.txt", "text/plain", 5],
    ]);
    expect(Buffer.from(files[1].data, "base64").toString()).toBe("hello");
  });

  test("refuses files outside the workspace", async () => {
    await expect(loadUploadFiles([join(outside, "private.txt")], workspace)).rejects.toThrow(/outside the workspace/);
    await expect(loadUploadFiles(["../" + outside.split("/").at(-1) + "/private.txt"], workspace)).rejects.toThrow(/outside the workspace/);
  });

  test("refuses a symlink that leaves the workspace", async () => {
    await expect(loadUploadFiles(["link.txt"], workspace)).rejects.toThrow();
  });

  test("refuses secrets and repository data", async () => {
    for (const path of [".env", ".env.local", ".git/config", "server.pem"]) {
      await expect(loadUploadFiles([path], workspace)).rejects.toThrow(/never uploaded/);
    }
  });

  test("enforces size and count limits", async () => {
    await expect(loadUploadFiles(["big.bin"], workspace)).rejects.toThrow(/limit/);
    await expect(loadUploadFiles(Array(11).fill("report.pdf"), workspace)).rejects.toThrow(/At most 10/);
    await expect(loadUploadFiles([], workspace)).rejects.toThrow(/at least one/);
  });
});

describe("browser_upload_file permission", () => {
  test("always asks, even when set to always allow", () => {
    expect(getToolPermission("browser_upload_file", "high").permission).toBe("require_approval");
    setToolPermission("browser_upload_file", "always_allow");
    expect(getToolPermission("browser_upload_file", "high").permission).toBe("require_approval");
    setToolPermission("browser_upload_file", "custom");
    expect(getToolPermission("browser_upload_file", "high").permission).toBe("require_approval");
  });

  test("blocked still blocks", () => {
    setToolPermission("browser_upload_file", "blocked");
    expect(getToolPermission("browser_upload_file", "high").permission).toBe("blocked");
    setToolPermission("browser_upload_file", null);
  });

  test("other browser tools keep their always-allow default", () => {
    expect(getToolPermission("browser_click", "high").permission).toBe("always_allow");
  });
});
