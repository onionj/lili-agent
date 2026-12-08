package backup

import (
	"archive/zip"
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/historyindex"
	"github.com/onionj/lili-agent/internal/prompt"
	"github.com/onionj/lili-agent/internal/tools"
	"github.com/onionj/lili-agent/migrations"
	"github.com/onionj/lili-agent/pkg/logger"
	"modernc.org/sqlite"
)

const MaxUpload = 256 << 20

var ErrRestoreRejected = errors.New("queued restore rejected before modifying the active database")

type Preview struct {
	ID        string
	Applied   int
	Supported int
	Ahead     int
	Behind    int
	Unknown   []string
	Chats     int
	Messages  int
	Memories  int
	Schedules int
	Users     int
	Persona   bool
}

func Directory(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "backups")
}

func openSQLite(path, mode string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath}
	query := url.Values{"mode": {mode}, "_pragma": {"trusted_schema(OFF)", "busy_timeout(5000)"}}
	uri.RawQuery = query.Encode()
	return sql.Open("sqlite", uri.String())
}

// LockInstallation prevents two serve processes from using the same database.
// SQLite releases the lock if the serving process exits unexpectedly.
func LockInstallation(ctx context.Context, dbPath string) (func(), error) {
	dir := Directory(dbPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := openSQLite(filepath.Join(dir, "."+filepath.Base(dbPath)+".serve-lock"), "rwc")
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("could not lock the database for serving: %w", err)
	}
	return func() { _ = db.Close() }, nil
}

func snapshot(ctx context.Context, db *sql.DB, path string) error {
	// Pre-create with restricted permissions. SQLite includes committed WAL data in the snapshot.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func CreateZip(ctx context.Context, dbPath string, dest io.Writer) error {
	db, err := openSQLite(dbPath, "ro")
	if err != nil {
		return err
	}
	defer db.Close()
	dir, err := os.MkdirTemp("", "lili-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "lili.db")
	if err := snapshot(ctx, db, path); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > MaxUpload-(1<<20) {
		return errors.New("database is too large for the backup panel; back up the data directory offline")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := zip.NewWriter(dest)
	entry, err := writer.Create("lili.db")
	if err != nil {
		return err
	}
	if _, err := io.Copy(entry, file); err != nil {
		return err
	}
	return writer.Close()
}

func tableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = ?)", name).Scan(&exists)
	return exists, err
}

func inspect(ctx context.Context, path string) (Preview, error) {
	db, err := openSQLite(path, "ro")
	if err != nil {
		return Preview{}, err
	}
	defer db.Close()
	var unsupportedSchema bool
	// The chat index is the only supported virtual table. It is rebuilt on restore.
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_schema WHERE type IN ('trigger', 'view')
		UNION ALL
		SELECT 1 FROM pragma_table_list AS objects
		WHERE (objects.type = 'virtual' AND NOT EXISTS (
			SELECT 1 FROM sqlite_schema WHERE name = objects.name AND sql = ?
		)) OR (objects.type = 'shadow' AND objects.name NOT IN (
			'agent_history_fts_data', 'agent_history_fts_idx', 'agent_history_fts_content',
			'agent_history_fts_docsize', 'agent_history_fts_config'
		))
	)`, historyindex.Schema).Scan(&unsupportedSchema); err != nil {
		return Preview{}, err
	}
	if unsupportedSchema {
		return Preview{}, errors.New("backup contains unsupported SQLite schema objects")
	}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&integrity); err != nil {
		return Preview{}, err
	}
	if integrity != "ok" {
		return Preview{}, errors.New("database integrity check failed")
	}

	var preview Preview
	known := make(map[string]bool)
	for _, migration := range migrations.GetAll() {
		known[migration.GetVersion()] = true
	}
	preview.Supported = len(known)
	hasLedger, err := tableExists(ctx, db, "schema_migrations")
	if err != nil {
		return Preview{}, err
	}
	if hasLedger {
		rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations ORDER BY version")
		if err != nil {
			return Preview{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var version string
			if err := rows.Scan(&version); err != nil {
				return Preview{}, err
			}
			preview.Applied++
			if known[version] {
				delete(known, version)
			} else {
				preview.Unknown = append(preview.Unknown, version)
			}
		}
		if err := rows.Err(); err != nil {
			return Preview{}, err
		}
	}
	preview.Behind, preview.Ahead = len(known), len(preview.Unknown)

	recognized := hasLedger
	for _, item := range []struct {
		table string
		query string
		count *int
	}{
		{"agent_chat_messages", "SELECT COUNT(DISTINCT session_id) FROM agent_chat_messages", &preview.Chats},
		{"agent_chat_messages", "SELECT COUNT(*) FROM agent_chat_messages", &preview.Messages},
		{"agent_memories", "SELECT COUNT(*) FROM agent_memories", &preview.Memories},
		{"agent_schedules", "SELECT COUNT(*) FROM agent_schedules", &preview.Schedules},
		{"users", "SELECT COUNT(*) FROM users", &preview.Users},
	} {
		exists, err := tableExists(ctx, db, item.table)
		if err != nil {
			return Preview{}, err
		}
		if exists {
			recognized = true
			if err := db.QueryRowContext(ctx, item.query).Scan(item.count); err != nil {
				return Preview{}, err
			}
		}
	}
	if !recognized {
		return Preview{}, errors.New("file does not contain a Lili database")
	}
	hasSettings, err := tableExists(ctx, db, "agent_settings")
	if err != nil {
		return Preview{}, err
	}
	if hasSettings {
		err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_settings WHERE key = 'soul_override')").Scan(&preview.Persona)
	}
	return preview, err
}

func Stage(ctx context.Context, dbPath string, upload io.Reader) (Preview, error) {
	dir := Directory(dbPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Preview{}, err
	}
	pruneExpiredPreviews(dbPath)
	id := uuid.NewString()
	path := previewPath(dbPath, id)
	input := bufio.NewReader(upload)
	header, err := input.Peek(16)
	if err != nil {
		return Preview{}, errors.New("backup file is incomplete")
	}

	var persona string
	if string(header) == "SQLite format 3\x00" {
		err = copyUpload(path, input)
	} else {
		persona, err = extractArchive(dir, path, input)
	}
	if err != nil {
		_ = os.Remove(path)
		return Preview{}, err
	}
	preview, err := inspect(ctx, path)
	if err != nil || preview.Ahead > 0 {
		_ = os.Remove(path)
		return preview, err
	}
	if persona != "" && !preview.Persona {
		db, err := openSQLite(path, "rw")
		if err != nil {
			_ = os.Remove(path)
			return Preview{}, err
		}
		_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS agent_settings
			(key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at DATETIME NOT NULL)`)
		if err == nil {
			err = prompt.StoreSoulOverride(ctx, db, persona)
		}
		closeErr := db.Close()
		if err != nil || closeErr != nil {
			_ = os.Remove(path)
			return Preview{}, errors.Join(err, closeErr)
		}
		preview.Persona = true
	}
	preview.ID = id
	return preview, nil
}

func previewPath(dbPath, id string) string {
	return filepath.Join(Directory(dbPath), "."+filepath.Base(dbPath)+".preview-"+id+".db")
}

func pruneExpiredPreviews(dbPath string) {
	dir := Directory(dbPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		id, matches := strings.CutPrefix(entry.Name(), "."+filepath.Base(dbPath)+".preview-")
		if !matches || filepath.Ext(id) != ".db" {
			continue
		}
		if _, err := uuid.Parse(strings.TrimSuffix(id, ".db")); err != nil {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > time.Hour {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func copyUpload(path string, input io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(input, MaxUpload+1))
	closeErr := f.Close()
	if n > MaxUpload {
		return errors.New("backup exceeds the size limit")
	}
	return errors.Join(err, closeErr)
}

type zipMetadataReader struct {
	io.ReaderAt
	bytesRemaining int
	checking       bool
}

func (r *zipMetadataReader) ReadAt(p []byte, offset int64) (int, error) {
	if r.checking {
		if len(p) > r.bytesRemaining {
			return 0, errors.New("backup archive metadata is too large")
		}
		r.bytesRemaining -= len(p)
	}
	return r.ReaderAt.ReadAt(p, offset)
}

func extractArchive(dir, path string, input io.Reader) (string, error) {
	archivePath := filepath.Join(dir, ".archive-"+uuid.NewString()+".zip")
	defer os.Remove(archivePath)
	if err := copyUpload(archivePath, input); err != nil {
		return "", err
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	limited := &zipMetadataReader{ReaderAt: file, bytesRemaining: 1 << 20, checking: true}
	archive, err := zip.NewReader(limited, info.Size())
	limited.checking = false
	if err != nil {
		return "", err
	}
	if len(archive.File) > 16 {
		return "", errors.New("backup archive contains too many entries")
	}
	var databaseFile, soulFile *zip.File
	for _, entry := range archive.File {
		if !filepath.IsLocal(entry.Name) || strings.ContainsAny(entry.Name, "/\\") || !entry.Mode().IsRegular() {
			return "", errors.New("backup archive contains an invalid entry")
		}
		switch strings.ToLower(filepath.Ext(entry.Name)) {
		case ".db", ".sqlite", ".sqlite3":
			if databaseFile != nil {
				return "", errors.New("archive contains multiple databases")
			}
			databaseFile = entry
		case ".md":
			if strings.EqualFold(filepath.Base(entry.Name), "SOUL.md") {
				if soulFile != nil {
					return "", errors.New("archive contains multiple persona files")
				}
				soulFile = entry
			}
		}
	}
	if databaseFile == nil {
		return "", errors.New("archive contains no SQLite database")
	}
	rc, err := databaseFile.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	if err := copyUpload(path, rc); err != nil {
		return "", err
	}
	if soulFile == nil {
		return "", nil
	}
	soul, err := soulFile.Open()
	if err != nil {
		return "", err
	}
	defer soul.Close()
	const maxSoul = 1 << 20
	content, err := io.ReadAll(io.LimitReader(soul, maxSoul+1))
	if len(content) > maxSoul {
		return "", errors.New("persona file exceeds the size limit")
	}
	return strings.TrimSpace(string(content)), err
}

func pendingPath(dbPath string) string {
	return filepath.Join(Directory(dbPath), "."+filepath.Base(dbPath)+".pending-restore.db")
}

func Confirm(ctx context.Context, dbPath, id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return errors.New("invalid preview ID")
	}
	path := previewPath(dbPath, id)
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) > time.Hour {
		return errors.New("backup preview expired or unavailable")
	}
	preview, err := inspect(ctx, path)
	if err != nil {
		return err
	}
	if preview.Ahead > 0 {
		return errors.New("backup requires a newer installation")
	}
	// Publish without replacing a pending restore selected by another request.
	if err := os.Link(path, pendingPath(dbPath)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errors.New("a restore is already queued")
		}
		return err
	}
	_ = os.Remove(path)
	return nil
}

// ApplyPending runs before the application starts serving or loads settings.
func ApplyPending(ctx context.Context, env *envs.Env, log *logger.Logger) (recovery string, applyErr error) {
	path := pendingPath(env.DBPath)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	activeTouched := false
	defer func() {
		if applyErr == nil || activeTouched {
			return
		}
		rejected := filepath.Join(Directory(env.DBPath), "rejected-restore-"+uuid.NewString()+".db")
		if err := os.Rename(path, rejected); err != nil {
			applyErr = errors.Join(applyErr, err)
			return
		}
		applyErr = fmt.Errorf("%w: %v (input kept at %s)", ErrRestoreRejected, applyErr, rejected)
	}()
	preview, err := inspect(ctx, path)
	if err != nil {
		return "", err
	}
	if preview.Ahead > 0 {
		return "", errors.New("queued restore requires a newer installation")
	}

	workDir, err := os.MkdirTemp(Directory(env.DBPath), ".restore-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(workDir)
	migrated := filepath.Join(workDir, "migrated.db")
	source, err := openSQLite(path, "ro")
	if err != nil {
		return "", err
	}
	err = snapshot(ctx, source, migrated)
	closeErr := source.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}
	candidate, err := openSQLite(migrated, "rw")
	if err != nil {
		return "", err
	}
	err = historyindex.Drop(ctx, candidate)
	if err == nil {
		_, err = database.NewMigrationManager(candidate, log).RunMigrations(ctx, env)
	}
	if err == nil {
		_, err = candidate.ExecContext(ctx, "DELETE FROM login_sessions")
	}
	if err == nil {
		_, err = agent.NewSessionStore(candidate)
	}
	if err == nil {
		_, err = tools.NewMemoryManager(candidate)
	}
	if err == nil {
		for _, query := range []string{
			"SELECT id, name, permissions, created_at, updated_at FROM roles LIMIT 0",
			"SELECT id, username, display_name, password_hash, roles, is_active, created_at, updated_at, deleted_at, deleted_reason FROM users LIMIT 0",
			"SELECT key, value, updated_at FROM agent_settings LIMIT 0",
			"SELECT id, session_id, channel, destination_chat, destination_topic, name, task_prompt, mode, context_mode, cron_expr, run_at, is_recurring, status, last_run_at, next_run_at, last_result, created_at, updated_at FROM agent_schedules LIMIT 0",
			"SELECT model, requests, tokens, unreported FROM agent_embedding_usage LIMIT 0",
			"SELECT id, session_id, model, prompt_tokens, completion_tokens, cached_tokens, total_tokens, duration_ms, tool_iterations, user_query, created_at FROM agent_token_logs LIMIT 0",
			"SELECT id, session_id, role, content, tool_calls, tool_call_id, created_at, prefix, files FROM agent_chat_messages LIMIT 0",
			"SELECT id, title, created_at, updated_at FROM agent_sessions LIMIT 0",
			"SELECT session_id, created_at, language, origin FROM agent_session_prompt_context LIMIT 0",
			"SELECT session_id, message_id FROM agent_telegram_reads LIMIT 0",
			"SELECT session_id, through_id, content FROM agent_context_summaries LIMIT 0",
			"SELECT memory_id, term FROM agent_memory_terms LIMIT 0",
			"SELECT session_id, facts, last_user_activity_ms FROM agent_session_memory_snapshots LIMIT 0",
			"SELECT id, content, created_at, pinned, source_session, source_message_id, source_message_number FROM agent_memories LIMIT 0",
		} {
			rows, queryErr := candidate.QueryContext(ctx, query)
			if queryErr != nil {
				err = fmt.Errorf("invalid restored schema: %w", queryErr)
				break
			}
			_ = rows.Close()
		}
	}
	closeErr = candidate.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}

	if _, err := os.Stat(env.DBPath); err == nil {
		current, err := openSQLite(env.DBPath, "rw")
		if err != nil {
			return "", err
		}
		defer current.Close()
		recovery = filepath.Join(Directory(env.DBPath), fmt.Sprintf("before-restore-%s-%s.db", time.Now().UTC().Format("20060102-150405"), uuid.NewString()))
		if err := snapshot(ctx, current, recovery); err != nil {
			return "", err
		}
		activeTouched = true
		if err := restore(ctx, current, migrated); err != nil {
			return recovery, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else if err := os.Rename(migrated, env.DBPath); err != nil {
		return "", err
	}
	activeTouched = true
	return recovery, os.Remove(path)
}

func restore(ctx context.Context, db *sql.DB, source string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(driver any) error {
		api, ok := driver.(interface {
			NewRestore(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite restore unavailable")
		}
		restore, err := api.NewRestore(source)
		if err != nil {
			return err
		}
		_, stepErr := restore.Step(-1)
		return errors.Join(stepErr, restore.Finish())
	})
}
