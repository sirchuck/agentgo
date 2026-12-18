package main

// Project-local searchable investigation knowledge. SQLite runs in-process;
// nothing is installed or launched outside the AgentGO executable.
import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type phase6Finding struct {
	Path         string   `json:"path"`
	StartLine    int      `json:"start_line"`
	EndLine      int      `json:"end_line"`
	Symbol       string   `json:"symbol,omitempty"`
	Purpose      string   `json:"purpose"`
	Evidence     string   `json:"evidence,omitempty"`
	Topic        string   `json:"topic,omitempty"`
	Dependencies []string `json:"dependencies,omitempty"`
	SourceHash   string   `json:"source_hash"`
	Status       string   `json:"status"` // complete, partial, stale, unverified
	UpdatedAt    string   `json:"updated_at,omitempty"`
}
type phase6WorkingMemory struct {
	Assignment string            `json:"assignment"`
	Summary    string            `json:"summary"`
	File       string            `json:"file,omitempty"`
	NextLine   int               `json:"next_line,omitempty"`
	SourceHash string            `json:"source_hash,omitempty"`
	OpenScopes []phase6OpenScope `json:"open_scopes,omitempty"`
}
type phase6OpenScope struct {
	File             string `json:"file"`
	Name             string `json:"name"`
	StartLine        int    `json:"start_line"`
	LastObservedLine int    `json:"last_observed_line"`
	SourceHash       string `json:"source_hash"`
	Status           string `json:"status"` // continues or complete
}

func phase6Trim(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) > max {
		return s[:max]
	}
	return s
}
func (a *App) phase6DatabasePath(project string) (string, error) {
	dir, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(dir, "phase6", "knowledge.sqlite")
}
func (a *App) phase6OpenKnowledge(project string) (*sql.DB, error) {
	path, err := a.phase6DatabasePath(project)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if fi, statErr := os.Lstat(path); statErr == nil && !fi.Mode().IsRegular() {
		return nil, errors.New("project knowledge database is not a regular file")
	}
	if f, createErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600); createErr != nil {
		return nil, createErr
	} else {
		f.Close()
	}
	if err = os.Chmod(path, 0600); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	initSQL := []string{
		"PRAGMA busy_timeout=4000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA foreign_keys=ON",
		"PRAGMA cache_size=-2048", // Approx. 2 MiB per connection.
		`CREATE TABLE IF NOT EXISTS source_files (
            path TEXT PRIMARY KEY, sha256 TEXT NOT NULL DEFAULT '', size_bytes INTEGER NOT NULL DEFAULT 0,
            line_count INTEGER NOT NULL DEFAULT 0, indexed_at TEXT NOT NULL DEFAULT '',
            stale INTEGER NOT NULL DEFAULT 1 CHECK(stale IN (0,1)))`,
		`CREATE TABLE IF NOT EXISTS findings (
            id INTEGER PRIMARY KEY, path TEXT NOT NULL, start_line INTEGER NOT NULL,
            end_line INTEGER NOT NULL, symbol TEXT NOT NULL DEFAULT '',
            purpose TEXT NOT NULL, evidence TEXT NOT NULL DEFAULT '', topic TEXT NOT NULL DEFAULT '',
            dependencies_json TEXT NOT NULL DEFAULT '[]', source_sha256 TEXT NOT NULL,
            status TEXT NOT NULL DEFAULT 'complete', updated_at TEXT NOT NULL,
            UNIQUE(path, start_line, end_line, symbol, source_sha256, topic))`,
		`CREATE INDEX IF NOT EXISTS idx_findings_path ON findings(path, source_sha256, status)`,
		`CREATE TABLE IF NOT EXISTS working_memory (
            task_id TEXT PRIMARY KEY, context_json TEXT NOT NULL,
            updated_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS investigation_queue (
            task_id TEXT NOT NULL, path TEXT NOT NULL, source_sha256 TEXT NOT NULL,
            next_line INTEGER NOT NULL DEFAULT 1, status TEXT NOT NULL DEFAULT 'queued',
            updated_at TEXT NOT NULL, PRIMARY KEY(task_id,path))`,
		`CREATE INDEX IF NOT EXISTS idx_queue_task ON investigation_queue(task_id,status,path)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS findings_fts USING fts5(
            path, symbol, purpose, evidence, topic,
            content='findings', content_rowid='id')`,
		`CREATE TRIGGER IF NOT EXISTS findings_ai AFTER INSERT ON findings BEGIN
            INSERT INTO findings_fts(rowid,path,symbol,purpose,evidence,topic)
            VALUES (new.id,new.path,new.symbol,new.purpose,new.evidence,new.topic); END`,
		`CREATE TRIGGER IF NOT EXISTS findings_ad AFTER DELETE ON findings BEGIN
            INSERT INTO findings_fts(findings_fts,rowid,path,symbol,purpose,evidence,topic)
            VALUES('delete',old.id,old.path,old.symbol,old.purpose,old.evidence,old.topic); END`,
		`CREATE TRIGGER IF NOT EXISTS findings_au AFTER UPDATE ON findings BEGIN
            INSERT INTO findings_fts(findings_fts,rowid,path,symbol,purpose,evidence,topic)
            VALUES('delete',old.id,old.path,old.symbol,old.purpose,old.evidence,old.topic);
            INSERT INTO findings_fts(rowid,path,symbol,purpose,evidence,topic)
            VALUES(new.id,new.path,new.symbol,new.purpose,new.evidence,new.topic); END`,
	}
	for _, stmt := range initSQL {
		if _, err = db.Exec(stmt); err != nil {
			db.Close()
			return nil, fmt.Errorf("initialize project knowledge database: %w", err)
		}
	}
	return db, nil
}
func phase6VerifiedFinding(root string, f phase6Finding) (phase6Finding, error) {
	if !phase6AllowedPath(f.Path) || f.StartLine < 1 || f.EndLine < f.StartLine {
		return f, errors.New("invalid finding source location")
	}
	if len(f.Purpose) > 1500 || len(f.Evidence) > 1500 || len(f.Symbol) > 160 || len(f.Topic) > 160 || len(f.Dependencies) > 24 {
		return f, errors.New("finding too large")
	}
	data, hash, err := phase6ReadFile(root, f.Path)
	if err != nil {
		return f, err
	}
	lines, _, err := phase6SourceLines(data)
	if err != nil {
		return f, err
	}
	if f.EndLine > len(lines) {
		return f, errors.New("finding range exceeds actual source file")
	}
	if f.SourceHash != "" && !strings.EqualFold(f.SourceHash, hash) {
		return f, errors.New("finding references an outdated source hash")
	}
	f.SourceHash = hash
	if f.Status == "" {
		f.Status = "complete"
	}
	if f.Status != "complete" && f.Status != "partial" {
		return f, errors.New("finding status must be complete or partial")
	}
	// A packet boundary is not evidence of a defect. Incomplete scopes stay partial.
	f.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return f, nil
}
func (a *App) phase6UpsertFindings(ctx context.Context, project, taskID string, fs []phase6Finding) error {
	if len(fs) == 0 {
		return nil
	}
	if len(fs) > 200 {
		return errors.New("too many findings in one pass")
	}
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return err
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, f := range fs {
		f, err = phase6VerifiedFinding(root, f)
		if err != nil {
			return fmt.Errorf("finding %s:%d: %w", f.Path, f.StartLine, err)
		}
		deps, _ := json.Marshal(f.Dependencies)
		_, err = tx.ExecContext(ctx, `INSERT INTO findings(path,start_line,end_line,symbol,purpose,evidence,topic,dependencies_json,source_sha256,status,updated_at)
             VALUES(?,?,?,?,?,?,?,?,?,?,?)
             ON CONFLICT(path,start_line,end_line,symbol,source_sha256,topic) DO UPDATE SET purpose=excluded.purpose,
             evidence=excluded.evidence,dependencies_json=excluded.dependencies_json,status=excluded.status,updated_at=excluded.updated_at`,
			f.Path, f.StartLine, f.EndLine, f.Symbol, f.Purpose, f.Evidence, f.Topic, string(deps), f.SourceHash, f.Status, f.UpdatedAt)
		if err != nil {
			return err
		}
		// Existing findings for older hashes are retained for history, marked stale.
		if _, err = tx.ExecContext(ctx, `UPDATE findings SET status='stale' WHERE path=? AND source_sha256<>? AND status<>'stale'`, f.Path, f.SourceHash); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func phase6SearchTerms(q string) string {
	q = phase6Trim(q, 200)
	parts := strings.FieldsFunc(q, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_')
	})
	if len(parts) > 8 {
		parts = parts[:8]
	}
	if len(parts) == 0 {
		return ""
	}
	for i := range parts {
		parts[i] = `"` + parts[i] + `"`
	}
	return strings.Join(parts, " OR ")
}
func (a *App) phase6SearchNotes(ctx context.Context, project, query string, limit int) ([]phase6Finding, error) {
	if limit < 1 || limit > 60 {
		limit = 20
	}
	terms := phase6SearchTerms(query)
	if terms == "" {
		return []phase6Finding{}, nil
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// Only bounded records enter AI context; the entire database never does.
	rows, err := db.QueryContext(ctx, `SELECT f.path,f.start_line,f.end_line,f.symbol,f.purpose,f.evidence,f.topic,f.dependencies_json,f.source_sha256,f.status,f.updated_at
      FROM findings_fts s JOIN findings f ON f.id=s.rowid
      WHERE findings_fts MATCH ? ORDER BY bm25(findings_fts) LIMIT ?`, terms, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []phase6Finding{}
	for rows.Next() {
		var f phase6Finding
		var deps string
		if err = rows.Scan(&f.Path, &f.StartLine, &f.EndLine, &f.Symbol, &f.Purpose, &f.Evidence, &f.Topic, &deps, &f.SourceHash, &f.Status, &f.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(deps), &f.Dependencies)
		out = append(out, f)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// Check hashes on retrieval, not just on ingest, to catch out-of-band edits.
	snap := a.persistentAgenticSnapshot()
	taskID := ""
	if snap.Project == project && persistentAgenticActive(snap.Status) {
		taskID = snap.TaskID
	}
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return out, err
	}
	verified := map[string]string{}
	for i := range out {
		if _, ok := verified[out[i].Path]; !ok {
			_, hash, readErr := phase6ReadFile(root, out[i].Path)
			if readErr != nil {
				hash = ""
			}
			verified[out[i].Path] = hash
		}
		if out[i].SourceHash != verified[out[i].Path] {
			out[i].Status = "stale"
		}
	}
	return out, nil
}
func (a *App) phase6SaveWorkingMemory(ctx context.Context, project, taskID string, m phase6WorkingMemory) error {
	if taskID == "" {
		return errors.New("missing Worker task ID")
	}
	m.Summary = phase6Trim(m.Summary, 8000)
	m.Assignment = phase6Trim(m.Assignment, 1800)
	if len(m.OpenScopes) > 32 {
		m.OpenScopes = m.OpenScopes[:32]
	}
	for i := range m.OpenScopes {
		m.OpenScopes[i].Name = phase6Trim(m.OpenScopes[i].Name, 160)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) > 16000 {
		return errors.New("Worker working memory exceeds 16KB")
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `INSERT INTO working_memory(task_id,context_json,updated_at) VALUES(?,?,?)
       ON CONFLICT(task_id) DO UPDATE SET context_json=excluded.context_json,updated_at=excluded.updated_at`, taskID, string(b), time.Now().UTC().Format(time.RFC3339))
	return err
}
func (a *App) phase6LoadWorkingMemory(ctx context.Context, project, taskID string) (phase6WorkingMemory, error) {
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return phase6WorkingMemory{}, err
	}
	defer db.Close()
	var raw string
	err = db.QueryRowContext(ctx, "SELECT context_json FROM working_memory WHERE task_id=?", taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return phase6WorkingMemory{}, nil
	}
	if err != nil {
		return phase6WorkingMemory{}, err
	}
	var m phase6WorkingMemory
	err = json.Unmarshal([]byte(raw), &m)
	return m, err
}
func (a *App) phase6MarkFileChanged(ctx context.Context, project, taskID, rel string) error {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return err
	}
	data, hash, err := phase6ReadFile(root, rel)
	if err != nil {
		return err
	}
	lines, _, err := phase6SourceLines(data)
	if err != nil {
		return err
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err = tx.ExecContext(ctx, `INSERT INTO source_files(path,sha256,size_bytes,line_count,indexed_at,stale)
      VALUES(?,?,?,?,?,1) ON CONFLICT(path) DO UPDATE SET sha256=excluded.sha256,size_bytes=excluded.size_bytes,
      line_count=excluded.line_count,indexed_at=excluded.indexed_at,stale=1`, rel, hash, len(data), len(lines), now); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE findings SET status='stale' WHERE path=? AND source_sha256<>?`, rel, hash); err != nil {
		return err
	}
	if taskID != "" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO investigation_queue(task_id,path,source_sha256,next_line,status,updated_at)
          VALUES(?,?,?,1,'queued',?) ON CONFLICT(task_id,path) DO UPDATE SET source_sha256=excluded.source_sha256,
          next_line=1,status='queued',updated_at=excluded.updated_at`, taskID, rel, hash, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (a *App) phase6IndexFileInventory(ctx context.Context, project, taskID string) (int, error) {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return 0, err
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	count := 0
	now := time.Now().UTC().Format(time.RFC3339)
	err = phase6WalkFiles(ctx, root, func(rel string, info os.FileInfo) error {
		count++
		_, err := tx.ExecContext(ctx, `INSERT INTO source_files(path,size_bytes,indexed_at) VALUES(?,?,?)
          ON CONFLICT(path) DO UPDATE SET size_bytes=excluded.size_bytes`, rel, info.Size(), now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

func (a *App) phase6KnowledgeIsCurrent(ctx context.Context, project, taskID, rel string) bool {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return false
	}
	_, hash, err := phase6ReadFile(root, rel)
	if err != nil {
		return false
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return false
	}
	defer db.Close()
	var recorded string
	var stale int
	if db.QueryRowContext(ctx, "SELECT sha256,stale FROM source_files WHERE path=?", rel).Scan(&recorded, &stale) != nil {
		return false
	}
	return stale == 0 && recorded == hash
}

// A mandatory post-write checkpoint needs at least one current source note;
// a terse 'complete' response without indexed evidence must not make stale
// knowledge look verified to the next cloud Builder request.
func (a *App) phase6HasCurrentFinding(ctx context.Context, project, taskID, rel string) (bool, error) {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return false, err
	}
	data, hash, err := phase6ReadFile(root, rel)
	if err != nil {
		return false, err
	}
	lines, _, err := phase6SourceLines(data)
	if err != nil {
		return false, err
	}
	if len(lines) == 0 {
		return true, nil
	} // Empty file has no valid numbered line to index.
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var n int
	err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM findings WHERE path=? AND source_sha256=? AND status IN ('complete','partial')", rel, hash).Scan(&n)
	return n > 0, err
}

func (a *App) phase6MarkReviewed(ctx context.Context, project, rel string) error {
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, "UPDATE source_files SET stale=0,indexed_at=? WHERE path=?", time.Now().UTC().Format(time.RFC3339), rel)
	return err
}

func (a *App) phase6MarkDeleted(ctx context.Context, project, rel string) error {
	if !phase6AllowedPath(rel) {
		return errors.New("invalid deleted source path")
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE source_files SET sha256='',stale=1,indexed_at=? WHERE path=?", time.Now().UTC().Format(time.RFC3339), rel); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE findings SET status='stale' WHERE path=?", rel); err != nil {
		return err
	}
	return tx.Commit()
}
