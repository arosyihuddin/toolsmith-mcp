package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestFreshDatabaseMigratesDrizzleSchemaAndIndexesFTS(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control-plane.db")
	store, err := OpenPath(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var migrations int
	if err := store.db.QueryRow("SELECT count(*) FROM __drizzle_migrations").Scan(&migrations); err != nil {
		t.Fatal(err)
	}
	if migrations != 11 {
		t.Fatalf("migration count = %d, want 11", migrations)
	}
	var journalMode string
	if err := store.db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil || strings.ToLower(journalMode) != "wal" {
		t.Fatalf("journal_mode=%q err=%v, want wal", journalMode, err)
	}
	var foreignKeys int
	if err := store.db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("foreign_keys=%d err=%v, want 1", foreignKeys, err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second migration pass: %v", err)
	}
	if err := store.db.QueryRow("SELECT count(*) FROM __drizzle_migrations").Scan(&migrations); err != nil || migrations != 11 {
		t.Fatalf("migration count after second pass = %d, err=%v", migrations, err)
	}
	for _, table := range []string{"tool_configs", "projects", "brain_events", "brain_links", "brain_memory", "brain_peers", "project_search", "keyboard_shortcuts", "toolsmith_admin_sessions", "terminal_sessions"} {
		var found string
		if err := store.db.QueryRow("SELECT name FROM sqlite_master WHERE name=?", table).Scan(&found); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}

	const project = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if _, err := store.db.Exec(`INSERT INTO projects(id,name,root,summary,created_at,updated_at)
		VALUES(?,?,?,?,?,?)`, project, "Toolsmith", "/tmp/toolsmith", "Go migration supports FTS5 prefix search", "2026-12-31", "2026-12-31"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO brain_memory(project,id,kind,content,revision,author,updated,title,status)
		VALUES(?,?,?,?,?,?,?,?,?)`, project, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "decision", "Gunakan SQLite FTS5 untuk pencarian memori", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "test", "2026-12-31T00:00:00Z", "Gunakan SQLite FTS5", "active"); err != nil {
		t.Fatal(err)
	}
	hits, err := store.SearchProject(ctx, project, "sqlite pencarian", []string{"decision"}, 20)
	if err != nil {
		t.Fatalf("FTS5 search: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" {
		t.Fatalf("FTS5 prefix search hits = %#v", hits)
	}
	if err := store.IntegrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("database file mode=%o, want 600", info.Mode().Perm())
	}
}

func TestCountToolCallsUsesJakartaDayBoundary(t *testing.T) {
	store, err := OpenPath(context.Background(), filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i, timestamp := range []string{
		"2026-12-30T16:59:59.999Z",
		"2026-12-30T17:00:00.000Z",
		"2026-12-31T16:59:59.999Z",
		"2026-12-31T17:00:00.000Z",
	} {
		if _, err := store.db.Exec("INSERT INTO tool_call_logs(id,timestamp,tool_name,status) VALUES(?,?,?,?)", fmt.Sprintf("log-%d", i), timestamp, "read", "success"); err != nil {
			t.Fatal(err)
		}
	}
	count, err := store.CountToolCallsAt(context.Background(), time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	if err != nil || count != 2 {
		t.Fatalf("Jakarta daily count=%d, err=%v; want 2", count, err)
	}
}

func TestMigrateUpgradesExistingDrizzleDatabaseAndPreservesRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	legacy := &Store{db: db}
	if _, err := db.Exec(`CREATE TABLE __drizzle_migrations (id INTEGER PRIMARY KEY AUTOINCREMENT, hash text NOT NULL, created_at numeric)`); err != nil {
		t.Fatal(err)
	}
	metadataBytes, err := migrationFiles.ReadFile("migrations/meta/_journal.json")
	if err != nil {
		t.Fatal(err)
	}
	var metadata journal
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		t.Fatal(err)
	}
	for _, entry := range metadata.Entries[:5] {
		source, err := migrationFiles.ReadFile("migrations/" + entry.Tag + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if err := legacy.applyMigration(ctx, entry, source); err != nil {
			t.Fatal(err)
		}
	}
	const project = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if _, err := db.Exec(`INSERT INTO projects(id,name,root,summary,created_at,updated_at)
		VALUES(?,?,?,?,?,?)`, project, "Existing project", "/tmp/existing", "preserve me", "2026-01-01", "2026-01-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_notes(id,project_id,kind,agent,summary,pinned,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, "note-1", project, "handoff", "agent", "existing handoff", 1, "2026-01-01", "2026-01-01"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var summary string
	if err := db.QueryRow("SELECT summary FROM projects WHERE id=?", project).Scan(&summary); err != nil || summary != "preserve me" {
		t.Fatalf("existing project summary = %q, err=%v", summary, err)
	}
	var pinned int
	if err := db.QueryRow("SELECT pinned FROM project_notes WHERE id='note-1'").Scan(&pinned); err != nil || pinned != 1 {
		t.Fatalf("existing handoff pinned = %d, err=%v", pinned, err)
	}
	var migrationCount int
	if err := db.QueryRow("SELECT count(*) FROM __drizzle_migrations").Scan(&migrationCount); err != nil || migrationCount != 11 {
		t.Fatalf("migration journal count = %d, err=%v", migrationCount, err)
	}
	if err := legacy.IntegrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
}

func TestRepairRebuildsEarlyDraftProjectSearch(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "draft.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	store := &Store{db: db}
	if _, err := db.Exec(`CREATE TABLE __drizzle_migrations (id INTEGER PRIMARY KEY AUTOINCREMENT, hash text NOT NULL, created_at numeric)`); err != nil {
		t.Fatal(err)
	}
	metadataBytes, err := migrationFiles.ReadFile("migrations/meta/_journal.json")
	if err != nil {
		t.Fatal(err)
	}
	var metadata journal
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		t.Fatal(err)
	}
	for _, entry := range metadata.Entries[:7] {
		source, err := migrationFiles.ReadFile("migrations/" + entry.Tag + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.applyMigration(ctx, entry, source); err != nil {
			t.Fatal(err)
		}
	}
	const project = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if _, err := db.Exec(`INSERT INTO projects(id,name,root,created_at,updated_at) VALUES(?,?,?,?,?)`, project, "Draft", "/tmp/draft", "now", "now"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO brain_memory(project,id,kind,content,revision,author,updated) VALUES(?,?,?,?,?,?,?)`, project, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "decision", "# Early FTS draft\n\nPreserve this body", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "test", "2026-12-31"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE VIRTUAL TABLE project_search USING fts5(project UNINDEXED,kind UNINDEXED,ref UNINDEXED,title,body)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_search(project,kind,ref,title,body) VALUES(?,?,?,?,?)`, project, "decision", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "Early FTS draft", "Preserve this body"); err != nil {
		t.Fatal(err)
	}
	if err := store.repairProjectSearch(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	columns, err := tableColumns(ctx, tx, "brain_memory")
	_ = tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	if !columns["title"] || !columns["status"] {
		t.Fatalf("memory columns not repaired: %#v", columns)
	}
	var title string
	if err := db.QueryRow("SELECT title FROM brain_memory WHERE id=?", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb").Scan(&title); err != nil || title != "Early FTS draft" {
		t.Fatalf("repaired title=%q err=%v", title, err)
	}
	hits, err := store.SearchProject(ctx, project, "preserve bod", []string{"decision"}, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("repaired FTS hits=%#v err=%v", hits, err)
	}
}

func TestEmbeddedMigrationsMatchJournal(t *testing.T) {
	metadataBytes, err := migrationFiles.ReadFile("migrations/meta/_journal.json")
	if err != nil {
		t.Fatal(err)
	}
	var metadata journal
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		t.Fatal(err)
	}
	if len(metadata.Entries) == 0 {
		t.Fatal("embedded migration journal is empty")
	}
	var previousWhen int64
	for i, entry := range metadata.Entries {
		if entry.Tag == "" || (i > 0 && entry.When <= previousWhen) {
			t.Fatalf("invalid migration journal ordering at index %d: %#v", i, entry)
		}
		previousWhen = entry.When
		source, err := migrationFiles.ReadFile("migrations/" + entry.Tag + ".sql")
		if err != nil {
			t.Fatalf("missing embedded migration %s: %v", entry.Tag, err)
		}
		if len(strings.TrimSpace(string(source))) == 0 {
			t.Errorf("embedded migration %s is empty", entry.Tag)
		}
	}
}

func TestMigrationHashesAreRecordedInSQLiteJournal(t *testing.T) {
	ctx := context.Background()
	store, err := OpenPath(ctx, filepath.Join(t.TempDir(), "migration-hashes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	metadataBytes, err := migrationFiles.ReadFile("migrations/meta/_journal.json")
	if err != nil {
		t.Fatal(err)
	}
	var metadata journal
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		t.Fatal(err)
	}
	rows, err := store.DB().QueryContext(ctx, "SELECT hash, created_at FROM __drizzle_migrations ORDER BY created_at ASC")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	index := 0
	for rows.Next() {
		var actualHash string
		var actualWhen int64
		if err := rows.Scan(&actualHash, &actualWhen); err != nil {
			t.Fatal(err)
		}
		if index >= len(metadata.Entries) {
			t.Fatalf("database contains unexpected migration row %d", index)
		}
		entry := metadata.Entries[index]
		source, err := migrationFiles.ReadFile("migrations/" + entry.Tag + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		expectedHash := sha256.Sum256(source)
		if actualHash != hex.EncodeToString(expectedHash[:]) || actualWhen != entry.When {
			t.Errorf("migration %s journal mismatch: hash=%q when=%d", entry.Tag, actualHash, actualWhen)
		}
		index++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if index != len(metadata.Entries) {
		t.Fatalf("migration journal rows=%d, embedded entries=%d", index, len(metadata.Entries))
	}
}

func TestOpenDataDirCreatesPrivateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := OpenDataDir(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("database directory permissions = %o, expected private", info.Mode().Perm())
	}
}

func TestMigrationPreservesTypeScriptAdminSessionTableShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "typescript-admin.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE toolsmith_admin_sessions(token_hash text PRIMARY KEY NOT NULL, expires_at integer NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	store, err := OpenPath(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`INSERT INTO toolsmith_admin_sessions(token_hash,expires_at) VALUES('compat-hash',?)`, time.Now().Unix()+60); err != nil {
		t.Fatalf("TypeScript-compatible session schema: %v", err)
	}
	columns := map[string]bool{}
	rows, err := store.DB().Query("PRAGMA table_info(toolsmith_admin_sessions)")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var def any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &def, &pk); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	rows.Close()
	if !columns["token_hash"] || !columns["expires_at"] || columns["username"] || columns["created_at"] {
		t.Fatalf("admin session schema diverged from TypeScript: %#v", columns)
	}
}
