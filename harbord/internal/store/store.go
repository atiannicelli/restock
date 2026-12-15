// Package store is harbord's SQLite state database (harbord.db). Resources are stored as JSON documents keyed by
// kind and id; ULID ids sort by creation time, so id order is time order and doubles as the paging cursor.
//
// Build with -tags sqlite_fts5: the search index and documents store need FTS5.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Kinds of stored documents.
const (
	KindStore       = "stores"
	KindJob         = "job"
	KindStowPlan    = "stow_plan"
	KindAlert       = "alert"
	KindLogbook     = "logbook" // id is <store_id>/<job_id>
	KindDock        = "dock"
	KindCustomCargo = "custom_cargo"
	KindSeaworthy   = "seaworthy"
	KindAskSession  = "ask_session"
	KindAskMessage  = "ask_message"
	KindDocument    = "document"
	KindTrend       = "storage_trend" // id is <date>/<dock_id>
	KindRetiredItem = "retired_item"  // last manifest definition of a stowed item
)

var ErrNotFound = errors.New("not found")

type DB struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS kv (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS docs (
  kind TEXT NOT NULL,
  id TEXT NOT NULL,
  data TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (kind, id)
);
CREATE TABLE IF NOT EXISTS logs (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  id TEXT NOT NULL,
  at TEXT NOT NULL,
  level TEXT NOT NULL,
  message TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS logs_owner ON logs(kind, id, seq);
`

// Open opens (and creates) the database at path. Use ":memory:" for tests.
func Open(path string) (*DB, error) {
	dsn := "file:" + path + "?_busy_timeout=10000&_journal_mode=WAL&_foreign_keys=on&_synchronous=NORMAL"
	if path == ":memory:" {
		dsn = "file::memory:?cache=shared&_busy_timeout=10000"
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	if err := CheckFTS5(db); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db: db}, nil
}

// CheckFTS5 fails when SQLite was built without FTS5 (a build missing -tags sqlite_fts5).
func CheckFTS5(db *sql.DB) error {
	var n int
	if err := db.QueryRow(`SELECT sqlite_compileoption_used('ENABLE_FTS5')`).Scan(&n); err != nil || n != 1 {
		return errors.New("SQLite was built without FTS5; build with -tags sqlite_fts5")
	}
	return nil
}

func (d *DB) Close() error { return d.db.Close() }

// SQL exposes the underlying database for queries the helpers don't cover.
func (d *DB) SQL() *sql.DB { return d.db }

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// GetKV decodes the value stored under key into v. It returns false when the key is missing.
func (d *DB) GetKV(ctx context.Context, key string, v any) (bool, error) {
	var s string
	err := d.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(s), v)
}

// PutKV stores v as JSON under key.
func (d *DB) PutKV(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = d.db.ExecContext(ctx, `INSERT INTO kv(key, value, updated_at) VALUES(?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, key, string(b), now())
	return err
}

// Stored is implemented by types with a storage encoding different from their API JSON (StoreEntry).
type Stored interface {
	MarshalStored() ([]byte, error)
	UnmarshalStored([]byte) error
}

func encode(v any) ([]byte, error) {
	if s, ok := v.(Stored); ok {
		return s.MarshalStored()
	}
	if v != nil && reflect.TypeOf(v).Kind() != reflect.Pointer {
		pv := reflect.New(reflect.TypeOf(v))
		pv.Elem().Set(reflect.ValueOf(v))
		if s, ok := pv.Interface().(Stored); ok {
			return s.MarshalStored()
		}
	}
	return json.Marshal(v)
}

func decode(b []byte, v any) error {
	if s, ok := v.(Stored); ok {
		return s.UnmarshalStored(b)
	}
	return json.Unmarshal(b, v)
}

// Put inserts or replaces a document.
func (d *DB) Put(ctx context.Context, kind, id string, v any) error {
	b, err := encode(v)
	if err != nil {
		return err
	}
	t := now()
	_, err = d.db.ExecContext(ctx, `INSERT INTO docs(kind, id, data, created_at, updated_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(kind, id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`, kind, id, string(b), t, t)
	return err
}

// Get decodes a document into v, or returns ErrNotFound.
func (d *DB) Get(ctx context.Context, kind, id string, v any) error {
	var s string
	err := d.db.QueryRowContext(ctx, `SELECT data FROM docs WHERE kind = ? AND id = ?`, kind, id).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return decode([]byte(s), v)
}

// Delete removes a document. Deleting a missing document is not an error.
func (d *DB) Delete(ctx context.Context, kind, id string) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM docs WHERE kind = ? AND id = ?`, kind, id)
	return err
}

// DeletePrefix removes every document of kind whose id starts with prefix.
func (d *DB) DeletePrefix(ctx context.Context, kind, prefix string) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM docs WHERE kind = ? AND substr(id, 1, ?) = ?`, kind, len(prefix), prefix)
	return err
}

// Query selects documents of a kind.
type Query struct {
	// Prefix limits results to ids starting with it.
	Prefix string
	// Where is an optional SQL condition on the JSON `data` column, for example
	// "json_extract(data, '$.state') = ?". Args are its parameters.
	Where string
	Args  []any
	// After and Before are exclusive id bounds (cursor paging).
	After  string
	Before string
	// Desc returns newest first.
	Desc  bool
	Limit int
}

// List returns the documents of kind matching q, decoded as T.
func List[T any](ctx context.Context, d *DB, kind string, q Query) ([]T, error) {
	sqlq := `SELECT data FROM docs WHERE kind = ?`
	args := []any{kind}
	if q.Prefix != "" {
		sqlq += ` AND substr(id, 1, ?) = ?`
		args = append(args, len(q.Prefix), q.Prefix)
	}
	if q.After != "" {
		sqlq += ` AND id > ?`
		args = append(args, q.After)
	}
	if q.Before != "" {
		sqlq += ` AND id < ?`
		args = append(args, q.Before)
	}
	if q.Where != "" {
		sqlq += ` AND (` + q.Where + `)`
		args = append(args, q.Args...)
	}
	if q.Desc {
		sqlq += ` ORDER BY id DESC`
	} else {
		sqlq += ` ORDER BY id`
	}
	if q.Limit > 0 {
		sqlq += fmt.Sprintf(` LIMIT %d`, q.Limit)
	}
	rows, err := d.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		var v T
		target := any(&v)
		if rv := reflect.ValueOf(&v).Elem(); rv.Kind() == reflect.Pointer {
			rv.Set(reflect.New(rv.Type().Elem()))
			target = rv.Interface()
		}
		if err := decode([]byte(s), target); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Page returns one page of documents and the cursor for the next page (nil at the end). Results are newest first
// when desc is set; the cursor is the last id returned.
func Page[T any](ctx context.Context, d *DB, kind string, q Query, idOf func(T) string) ([]T, *string, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	q.Limit = limit + 1
	if q.Desc && q.After != "" {
		q.Before, q.After = q.After, ""
	}
	items, err := List[T](ctx, d, kind, q)
	if err != nil {
		return nil, nil, err
	}
	if len(items) > limit {
		items = items[:limit]
		c := idOf(items[limit-1])
		return items, &c, nil
	}
	return items, nil, nil
}

// Count returns how many documents of kind match where.
func (d *DB) Count(ctx context.Context, kind, where string, args ...any) (int, error) {
	q := `SELECT count(*) FROM docs WHERE kind = ?`
	all := []any{kind}
	if where != "" {
		q += ` AND (` + where + `)`
		all = append(all, args...)
	}
	var n int
	err := d.db.QueryRowContext(ctx, q, all...).Scan(&n)
	return n, err
}

// LogLine is one line of a job or service log.
type LogLine struct {
	Seq     int64     `json:"seq"`
	At      time.Time `json:"at"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
}

// AppendLog adds a log line for (kind, id), for example a job's log.
func (d *DB) AppendLog(ctx context.Context, kind, id, level, msg string) error {
	_, err := d.db.ExecContext(ctx, `INSERT INTO logs(kind, id, at, level, message) VALUES(?, ?, ?, ?, ?)`, kind, id, now(), level, msg)
	return err
}

// TailLogs returns the last n log lines for (kind, id), oldest first.
func (d *DB) TailLogs(ctx context.Context, kind, id string, n int) ([]LogLine, error) {
	var after int64
	err := d.db.QueryRowContext(ctx, `SELECT coalesce(min(seq), 0) - 1 FROM (SELECT seq FROM logs WHERE kind = ? AND id = ? ORDER BY seq DESC LIMIT ?)`, kind, id, n).Scan(&after)
	if err != nil {
		return nil, err
	}
	return d.Logs(ctx, kind, id, after, n)
}

// Logs returns log lines for (kind, id) after seq, oldest first.
func (d *DB) Logs(ctx context.Context, kind, id string, after int64, limit int) ([]LogLine, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := d.db.QueryContext(ctx, `SELECT seq, at, level, message FROM logs WHERE kind = ? AND id = ? AND seq > ? ORDER BY seq LIMIT ?`, kind, id, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogLine
	for rows.Next() {
		var l LogLine
		var at string
		if err := rows.Scan(&l.Seq, &at, &l.Level, &l.Message); err != nil {
			return nil, err
		}
		l.At, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, l)
	}
	return out, rows.Err()
}
