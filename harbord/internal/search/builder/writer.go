package builder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	_ "github.com/mattn/go-sqlite3"

	"github.com/atiannicelli/snug-harbor/harbord/internal/search"
)

const commitEvery = 50000

// writer bulk-loads a new search.sqlite in batched transactions.
type writer struct {
	db    *sql.DB
	path  string
	tx    *sql.Tx
	stmts map[string]*sql.Stmt
	n     int
}

var statements = []string{
	search.InsertPlace, search.InsertPlaceCategory, search.InsertPlaceFTS, search.InsertPlaceRTree,
	search.InsertAddress, search.InsertAddressFTS, search.InsertAddressRTree,
	search.InsertDivision, search.InsertDivisionFTS, search.InsertDivisionRTree,
}

func newWriter(ctx context.Context, path string) (*writer, error) {
	for _, p := range []string{path, path + "-journal", path + "-wal", path + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite3", "file:"+(&url.URL{Path: path}).EscapedPath())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	w := &writer{db: db, path: path}
	for _, s := range []string{"PRAGMA journal_mode = OFF", "PRAGMA synchronous = OFF", "PRAGMA cache_size = -262144",
		"PRAGMA temp_store = FILE", search.DDL} {
		if _, err := db.ExecContext(ctx, s); err != nil {
			db.Close()
			return nil, fmt.Errorf("search.sqlite: %w", err)
		}
	}
	return w, w.begin(ctx)
}

func (w *writer) begin(ctx context.Context) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	w.tx, w.stmts, w.n = tx, map[string]*sql.Stmt{}, 0
	for _, s := range statements {
		st, err := tx.PrepareContext(ctx, s)
		if err != nil {
			tx.Rollback()
			return err
		}
		w.stmts[s] = st
	}
	return nil
}

func (w *writer) exec(ctx context.Context, stmt string, args ...any) error {
	if _, err := w.stmts[stmt].ExecContext(ctx, args...); err != nil {
		return err
	}
	w.n++
	return nil
}

// row ends one logical row, committing the batch when it is full.
func (w *writer) row(ctx context.Context) error {
	if w.n < commitEvery {
		return nil
	}
	if err := w.commit(); err != nil {
		return err
	}
	return w.begin(ctx)
}

func (w *writer) commit() error {
	if w.tx == nil {
		return nil
	}
	for _, st := range w.stmts {
		st.Close()
	}
	err := w.tx.Commit()
	w.tx, w.stmts = nil, nil
	return err
}

// finish writes the meta table and the summary tables, optimizes the indexes and writes the compacted database to
// out.
func (w *writer) finish(ctx context.Context, out string, meta map[string]string, cats map[string]catCount, groups map[string]int) error {
	if err := w.commit(); err != nil {
		return err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for k, v := range meta {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, k, v); err != nil {
			tx.Rollback()
			return err
		}
	}
	for id, c := range cats {
		if _, err := tx.ExecContext(ctx, `INSERT INTO categories (id, grp, count) VALUES (?, ?, ?)`, id, nullable(c.grp), c.n); err != nil {
			tx.Rollback()
			return err
		}
	}
	for id, n := range groups {
		if _, err := tx.ExecContext(ctx, `INSERT INTO groups (id, count) VALUES (?, ?)`, id, n); err != nil {
			tx.Rollback()
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, s := range []string{
		"INSERT INTO places_fts (places_fts) VALUES ('optimize')",
		"INSERT INTO addresses_fts (addresses_fts) VALUES ('optimize')",
		"INSERT INTO divisions_fts (divisions_fts) VALUES ('optimize')",
		search.Indexes,
		"ANALYZE",
	} {
		if _, err := w.db.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("search.sqlite %s: %w", strings.Fields(s)[0], err)
		}
	}
	if err := os.Remove(out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := w.db.ExecContext(ctx, "VACUUM INTO "+sqlString(out)); err != nil {
		return fmt.Errorf("search.sqlite vacuum: %w", err)
	}
	return w.close(true)
}

func (w *writer) close(remove bool) error {
	if w.tx != nil {
		for _, st := range w.stmts {
			st.Close()
		}
		w.tx.Rollback()
		w.tx = nil
	}
	err := w.db.Close()
	if remove {
		if rerr := os.Remove(w.path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) && err == nil {
			err = rerr
		}
	}
	return err
}

type catCount struct {
	grp string
	n   int
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func sqlString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
