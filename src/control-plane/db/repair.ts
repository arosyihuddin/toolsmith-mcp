/**
 * Migration 0007 changed while it was being written: a database migrated with
 * the first draft has the search index but not brain_memory.title/status, and
 * drizzle never re-runs a migration it has recorded. Bring such a database to
 * the final schema by replaying 0007 over a dropped index. Fresh and fully
 * migrated databases are left alone.
 */
import type { Database } from "bun:sqlite";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

const columns = (sqlite: Database, table: string) =>
  new Set(sqlite.query<{ name: string }, []>(`SELECT name FROM pragma_table_info('${table}')`).all().map((row) => row.name));

export function repairProjectSearch(sqlite: Database, migrationsFolder: string): boolean {
  const memory = columns(sqlite, "brain_memory");
  if (!memory.size) return false;
  const index = columns(sqlite, "project_search");
  if (memory.has("title") && memory.has("status") && index.has("state")) return false;

  const statements = readFileSync(resolve(migrationsFolder, "0007_project_search.sql"), "utf8")
    .split("--> statement-breakpoint")
    .map((statement) => statement.trim())
    .filter(Boolean);
  sqlite.transaction(() => {
    const triggers = sqlite.query<{ name: string }, []>("SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'project_search_%'").all();
    for (const { name } of triggers) sqlite.run(`DROP TRIGGER IF EXISTS "${name}"`);
    sqlite.run("DROP TABLE IF EXISTS project_search");
    for (const statement of statements) {
      const added = /ALTER TABLE `brain_memory` ADD `(\w+)`/.exec(statement)?.[1];
      if (added && memory.has(added)) continue;
      sqlite.run(statement);
    }
  })();
  return true;
}
