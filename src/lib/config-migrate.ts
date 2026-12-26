import { chmodSync, existsSync, readFileSync, renameSync, statSync, writeFileSync } from "node:fs";

/**
 * One-time, in-place upgrades of an existing config.yml.
 *
 * Currently: `security.sudo_encryption_key` -> `security.encryption_key`.
 * The value is kept byte-for-byte, so every stored secret still decrypts.
 * The edit is textual (only the key name on that line changes) so comments
 * and formatting are preserved, and the write is atomic with the original
 * file mode. When both names are present nothing is touched.
 */
export type ConfigMigrationResult = { changed: boolean; migrations: string[] };

const LEGACY_KEY_LINE = /^([ \t]+)sudo_encryption_key([ \t]*:)/m;
const NEW_KEY_LINE = /^[ \t]+encryption_key[ \t]*:/m;

export function migrateConfigText(text: string): { text: string; migrations: string[] } {
  const migrations: string[] = [];
  if (LEGACY_KEY_LINE.test(text) && !NEW_KEY_LINE.test(text) && inSecurityBlock(text)) {
    text = text.replace(LEGACY_KEY_LINE, "$1encryption_key$2");
    migrations.push("security.sudo_encryption_key -> security.encryption_key");
  }
  return { text, migrations };
}

/** True when the legacy key line sits inside the top-level `security:` mapping. */
function inSecurityBlock(text: string): boolean {
  let block = "";
  for (const line of text.split(/\r?\n/)) {
    const top = /^([A-Za-z_][\w-]*)[ \t]*:/.exec(line);
    if (top) block = top[1]!;
    else if (/^[ \t]+sudo_encryption_key[ \t]*:/.test(line)) return block === "security";
  }
  return false;
}

export function migrateConfigFile(path: string): ConfigMigrationResult {
  if (!existsSync(path)) return { changed: false, migrations: [] };
  const original = readFileSync(path, "utf8");
  const { text, migrations } = migrateConfigText(original);
  if (!migrations.length) return { changed: false, migrations };
  const mode = statSync(path).mode & 0o777;
  const tmp = path + ".migrate.tmp";
  writeFileSync(tmp, text, { mode });
  chmodSync(tmp, mode);
  renameSync(tmp, path);
  return { changed: true, migrations };
}
