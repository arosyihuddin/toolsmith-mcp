import { expect, test } from "bun:test";
import { Database } from "bun:sqlite";
import { drizzle } from "drizzle-orm/bun-sqlite";
import { migrate } from "drizzle-orm/bun-sqlite/migrator";
import { cpSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";

test("upgrade the previous control plane twice, restore a consistent copy and preserve its project data", () => {
  const root = mkdtempSync(join(tmpdir(), "brain-migration-"));
  const source = join(import.meta.dir, "../src/control-plane/db/migrations");
  const old = join(root, "old");
  cpSync(source, old, { recursive: true });
  const journal = join(old, "meta/_journal.json");
  const metadata = JSON.parse(readFileSync(journal, "utf8"));
  metadata.entries = metadata.entries.filter((entry: { idx: number }) => entry.idx < 5);
  writeFileSync(journal, JSON.stringify(metadata));
  const sqlite = new Database(join(root, "test.db"));
  const db = drizzle(sqlite);
  migrate(db, { migrationsFolder: old });
  sqlite.run(
    "INSERT INTO projects(id,name,root,summary,created_at,updated_at) VALUES('p','Test','/repo','old','1','1')",
  );
  sqlite.run(
    "INSERT INTO project_notes(id,project_id,kind,agent,summary,pinned,created_at,updated_at) VALUES('n','p','handoff','A','pinned',1,'1','1')",
  );
  const backup = sqlite.serialize();
  migrate(db, { migrationsFolder: source });
  migrate(db, { migrationsFolder: source });
  expect(sqlite.query("SELECT count(*) n FROM brain_links").get()).toEqual({ n: 0 });
  const restored = Database.deserialize(backup);
  for (const conn of [sqlite, restored]) {
    expect(conn.query("SELECT id,summary FROM projects").all()).toEqual([{ id: "p", summary: "old" }]);
    expect(conn.query("SELECT id,pinned FROM project_notes").all()).toEqual([{ id: "n", pinned: 1 }]);
    expect(conn.query("PRAGMA integrity_check").get()).toEqual({ integrity_check: "ok" });
    conn.close();
  }
});
