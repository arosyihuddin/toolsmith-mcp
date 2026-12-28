import { describe, expect, test } from "bun:test";
import { Database } from "bun:sqlite";
import { drizzle } from "drizzle-orm/bun-sqlite";
import { migrate } from "drizzle-orm/bun-sqlite/migrator";
import { resolve } from "node:path";
import { repairProjectSearch } from "../src/control-plane/db/repair";

const folder = resolve(import.meta.dir, "../src/control-plane/db/migrations");
const columns = (db: Database, table: string) => db.query<{ name: string }, []>(`SELECT name FROM pragma_table_info('${table}')`).all().map((r) => r.name);

describe("migration 0007 repair", () => {
  test("a database migrated with the 0007 draft gets the final schema; others are left alone", () => {
    const sqlite = new Database(":memory:");
    migrate(drizzle({ client: sqlite }), { migrationsFolder: folder });
    expect(repairProjectSearch(sqlite, folder)).toBe(false);

    // Recreate the draft: search index without `state`, memory without title/status.
    for (const { name } of sqlite.query<{ name: string }, []>("SELECT name FROM sqlite_master WHERE type='trigger' AND name LIKE 'project_search_%'").all()) sqlite.run(`DROP TRIGGER "${name}"`);
    sqlite.run("DROP TABLE project_search");
    sqlite.run("ALTER TABLE brain_memory DROP COLUMN title");
    sqlite.run("ALTER TABLE brain_memory DROP COLUMN status");
    sqlite.run("CREATE VIRTUAL TABLE project_search USING fts5(project UNINDEXED, kind UNINDEXED, ref UNINDEXED, title, body)");
    sqlite.run("INSERT INTO projects(id,name,root,created_at,updated_at) VALUES ('p','Demo','/tmp/demo','2026-01-01','2026-01-01')");
    sqlite.run("INSERT INTO brain_memory(project,id,kind,content,revision,author,updated) VALUES ('p','m','decision','# Pakai SQLite\n\nSatu file.','r','a','2026-01-01')");

    expect(repairProjectSearch(sqlite, folder)).toBe(true);
    expect(columns(sqlite, "brain_memory")).toContain("status");
    expect(columns(sqlite, "project_search")).toContain("state");
    expect(sqlite.query("SELECT title FROM brain_memory WHERE id='m'").get()).toEqual({ title: "Pakai SQLite" });
    expect(sqlite.query("SELECT kind FROM project_search WHERE project_search MATCH '\"sqlite\"*'").all()).toEqual([{ kind: "decision" }]);
    expect(repairProjectSearch(sqlite, folder)).toBe(false);
  });
});
