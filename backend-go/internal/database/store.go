package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql migrations/meta/_journal.json
var migrationFiles embed.FS

type Store struct {
	db *sql.DB
}

type journal struct {
	Entries []migrationEntry `json:"entries"`
}

type migrationEntry struct {
	Index       int    `json:"idx"`
	When        int64  `json:"when"`
	Tag         string `json:"tag"`
	Breakpoints bool   `json:"breakpoints"`
}

func OpenDataDir(ctx context.Context, directory string) (*Store, error) {
	if directory == "" {
		return nil, errors.New("database directory is required")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	return OpenPath(ctx, filepath.Join(directory, "control-plane.db"))
}

func OpenPath(ctx context.Context, path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		return nil, fmt.Errorf("create database parent: %w", err)
	}
	_, statErr := os.Stat(absolute)
	wasMissing := errors.Is(statErr, os.ErrNotExist)
	dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database: %w", err)
	}
	// SQLite is a single-writer database. A single physical connection also
	// makes connection-scoped PRAGMAs deterministic with database/sql.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	store := &Store{db: db}
	fail := func(cause error) (*Store, error) {
		_ = db.Close()
		return nil, cause
	}
	if err := db.PingContext(ctx); err != nil {
		return fail(fmt.Errorf("ping sqlite database: %w", err))
	}
	if wasMissing {
		if err := os.Chmod(absolute, 0o600); err != nil {
			return fail(fmt.Errorf("secure new database file: %w", err))
		}
	}
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA busy_timeout=5000",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			return fail(fmt.Errorf("configure sqlite (%s): %w", pragma, err))
		}
	}
	if err := store.Migrate(ctx); err != nil {
		return fail(err)
	}
	return store, nil
}

func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) Close() error { return s.db.Close() }

// Migrate applies the same SQL files, timestamps and SHA-256 hashes as the
// TypeScript Drizzle migrator. Existing __drizzle_migrations rows are reused.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS __drizzle_migrations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		hash text NOT NULL,
		created_at numeric
	)`); err != nil {
		return fmt.Errorf("create migration journal: %w", err)
	}
	var last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT created_at FROM __drizzle_migrations ORDER BY created_at DESC LIMIT 1").Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read migration journal: %w", err)
	}
	data, err := migrationFiles.ReadFile("migrations/meta/_journal.json")
	if err != nil {
		return fmt.Errorf("read migration metadata: %w", err)
	}
	var metadata journal
	if err := json.Unmarshal(data, &metadata); err != nil {
		return fmt.Errorf("decode migration metadata: %w", err)
	}
	sort.Slice(metadata.Entries, func(i, j int) bool { return metadata.Entries[i].Index < metadata.Entries[j].Index })
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration transaction: %w", err)
	}
	rollback := func(cause error) error { _ = tx.Rollback(); return cause }
	for _, entry := range metadata.Entries {
		if last.Valid && entry.When <= last.Int64 {
			continue
		}
		sqlBytes, err := migrationFiles.ReadFile("migrations/" + entry.Tag + ".sql")
		if err != nil {
			return rollback(fmt.Errorf("read migration %s: %w", entry.Tag, err))
		}
		if err := executeMigration(ctx, tx, entry, sqlBytes); err != nil {
			return rollback(err)
		}
		hash := sha256.Sum256(sqlBytes)
		if _, err := tx.ExecContext(ctx, "INSERT INTO __drizzle_migrations(hash, created_at) VALUES(?, ?)", hex.EncodeToString(hash[:]), entry.When); err != nil {
			return rollback(fmt.Errorf("record migration %s: %w", entry.Tag, err))
		}
		last = sql.NullInt64{Int64: entry.When, Valid: true}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration transaction: %w", err)
	}
	return s.repairProjectSearch(ctx)
}

func executeMigration(ctx context.Context, tx *sql.Tx, entry migrationEntry, source []byte) error {
	statements := []string{string(source)}
	if entry.Breakpoints {
		statements = strings.Split(string(source), "--> statement-breakpoint")
	}
	for _, statement := range statements {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migration %s: %w", entry.Tag, err)
		}
	}
	return nil
}

// applyMigration is used by migration compatibility tests to construct a
// database at an earlier journal position.
func (s *Store) applyMigration(ctx context.Context, entry migrationEntry, source []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %s: %w", entry.Tag, err)
	}
	if err := executeMigration(ctx, tx, entry, source); err != nil {
		_ = tx.Rollback()
		return err
	}
	hash := sha256.Sum256(source)
	if _, err := tx.ExecContext(ctx, "INSERT INTO __drizzle_migrations(hash, created_at) VALUES(?, ?)", hex.EncodeToString(hash[:]), entry.When); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("record migration %s: %w", entry.Tag, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %s: %w", entry.Tag, err)
	}
	return nil
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info(\""+strings.ReplaceAll(table, "\"", "\"\"")+"\")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, dataType string
		var notNull, primaryKey int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

// repairProjectSearch handles databases created with the early draft of
// migration 0007, matching src/control-plane/db/repair.ts without touching data.
func (s *Store) repairProjectSearch(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin project search repair: %w", err)
	}
	rollback := func(cause error) error { _ = tx.Rollback(); return cause }
	memory, err := tableColumns(ctx, tx, "brain_memory")
	if err != nil {
		return rollback(fmt.Errorf("inspect brain_memory: %w", err))
	}
	if len(memory) == 0 {
		return rollback(nil)
	}
	index, err := tableColumns(ctx, tx, "project_search")
	if err != nil {
		return rollback(fmt.Errorf("inspect project_search: %w", err))
	}
	if memory["title"] && memory["status"] && index["state"] {
		return rollback(nil)
	}
	if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS project_search_memory_ai`); err != nil {
		return rollback(err)
	}
	for _, name := range []string{
		"project_search_memory_au", "project_search_memory_ad",
		"project_search_handoff_ai", "project_search_handoff_au", "project_search_handoff_ad",
		"project_search_todo_ai", "project_search_todo_au", "project_search_todo_ad",
		"project_search_summary_ai", "project_search_summary_au", "project_search_summary_ad",
	} {
		if _, err := tx.ExecContext(ctx, "DROP TRIGGER IF EXISTS \""+name+"\""); err != nil {
			return rollback(err)
		}
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS project_search"); err != nil {
		return rollback(err)
	}
	source, err := migrationFiles.ReadFile("migrations/0007_project_search.sql")
	if err != nil {
		return rollback(err)
	}
	for _, statement := range strings.Split(string(source), "--> statement-breakpoint") {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		if strings.HasPrefix(statement, "ALTER TABLE `brain_memory` ADD `") {
			field := strings.Split(strings.TrimPrefix(statement, "ALTER TABLE `brain_memory` ADD `"), "`")[0]
			if memory[field] {
				continue
			}
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return rollback(fmt.Errorf("repair project search: %w", err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit project search repair: %w", err)
	}
	return nil
}

func (s *Store) IntegrityCheck(ctx context.Context) error {
	var result string
	if err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("sqlite integrity_check: %s", result)
	}
	return nil
}

func (s *Store) CountToolCallsToday(ctx context.Context) (int64, error) {
	return s.CountToolCallsAt(ctx, time.Now())
}

// CountToolCallsAt follows the TypeScript dashboard's Asia/Jakarta day boundary.
func (s *Store) CountToolCallsAt(ctx context.Context, now time.Time) (int64, error) {
	jakarta := time.FixedZone("Asia/Jakarta", 7*60*60)
	local := now.In(jakarta)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, jakarta).UTC()
	end := start.Add(24 * time.Hour)
	format := func(value time.Time) string { return value.UTC().Format("2006-01-02T15:04:05.000Z") }
	var count int64
	err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM tool_call_logs WHERE timestamp >= ? AND timestamp < ?", format(start), format(end)).Scan(&count)
	return count, err
}
