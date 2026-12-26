import { describe, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { migrateConfigFile, migrateConfigText } from "../src/lib/config-migrate";

const legacy = [
  "server:",
  "  port: 48765",
  "security:",
  "  api_token: abc",
  "  # keep this comment",
  "  sudo_encryption_key: " + "k".repeat(64),
  "oauth:",
  "  username: admin",
  "",
].join("\n");

describe("config migration", () => {
  test("renames the legacy key and keeps value, comments and other lines", () => {
    const { text, migrations } = migrateConfigText(legacy);
    expect(migrations).toEqual(["security.sudo_encryption_key -> security.encryption_key"]);
    expect(text).toBe(legacy.replace("  sudo_encryption_key:", "  encryption_key:"));
    expect(text).toContain("# keep this comment");
  });

  test("leaves files alone when already migrated or when both names exist", () => {
    const migrated = legacy.replace("sudo_encryption_key", "encryption_key");
    expect(migrateConfigText(migrated).migrations).toEqual([]);
    const both = legacy.replace("  # keep this comment", "  encryption_key: " + "n".repeat(64));
    expect(migrateConfigText(both)).toEqual({ text: both, migrations: [] });
  });

  test("ignores the name outside the security block", () => {
    const other = "logging:\n  sudo_encryption_key: x\n";
    expect(migrateConfigText(other).migrations).toEqual([]);
  });

  test("rewrites the file atomically and keeps mode 600", () => {
    const dir = mkdtempSync(join(tmpdir(), "ts-migrate-"));
    const file = join(dir, "config.yml");
    writeFileSync(file, legacy);
    chmodSync(file, 0o600);
    expect(migrateConfigFile(file).changed).toBe(true);
    expect(statSync(file).mode & 0o777).toBe(0o600);
    expect(readFileSync(file, "utf8")).toContain("  encryption_key: " + "k".repeat(64));
    expect(migrateConfigFile(file).changed).toBe(false);
    expect(migrateConfigFile(join(dir, "missing.yml")).changed).toBe(false);
  });
});
