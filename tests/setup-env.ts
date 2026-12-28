/**
 * Preloaded before every test file (see bunfig.toml).
 *
 * Tests import the stores directly, and the database module opens
 * TOOLSMITH_DATA_DIR as soon as it is imported. A shell started from a running
 * Toolsmith (its terminal or an agent's bash tool) inherits that runtime's
 * TOOLSMITH_* and MCP_* variables, so `bun test` used to write test projects,
 * skills and editor sessions into the real ~/.toolsmith data. Every test run
 * now gets its own empty data folder and ignores the inherited settings.
 */
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

for (const key of Object.keys(process.env)) {
  if (key.startsWith("TOOLSMITH_") || key.startsWith("MCP_")) delete process.env[key];
}

const testRoot = mkdtempSync(join(tmpdir(), "toolsmith-test-run-"));
process.env.NODE_ENV = "test";
process.env.TOOLSMITH_DATA_DIR = join(testRoot, "data");
// A config path that never exists, so neither ~/.toolsmith nor the repo's config.yml is read.
process.env.TOOLSMITH_CONFIG = join(testRoot, "config.yml");

process.once("exit", () => {
  try { rmSync(testRoot, { recursive: true, force: true }); } catch {}
});
