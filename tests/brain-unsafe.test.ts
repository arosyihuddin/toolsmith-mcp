import { expect, test } from "bun:test";
import { unsafe } from "../src/modules/brain/journal";

test("paths and routes are shared, credentials are held back", () => {
  for (const text of ["GET /api/processes/memory", "~/.toolsmith/data", "Selesai / Semua", "../toolsmith-console/src/App.svelte", "$ bun test"])
    expect(unsafe(text)).toBe(false);
  for (const text of ["token=abcd1234efgh", "https://user:pass@example.com", "-----BEGIN RSA PRIVATE KEY-----"])
    expect(unsafe(text)).toBe(true);
});
