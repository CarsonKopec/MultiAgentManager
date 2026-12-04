package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

// Moving a run between databases: crew migrate moves each run from the old
// shared database into its repository's own.

// HasRun reports whether the run is in this database.
func (s *Store) HasRun(runID string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE id=?`, runID).Scan(&n)
	return n > 0, err
}

// Backup writes a consistent copy of the database to path.
func (s *Store) Backup(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

// runTables lists the tables holding run records in dependency order:
// runs first, then every table with a run_id column.
func runTables(ctx context.Context, conn *sql.Conn, schema string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM `+schema+`.sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name<>'schema_migrations' ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	out := []string{"runs"}
	for _, n := range names {
		if n == "runs" {
			continue
		}
		cols, _, err := tableColumns(ctx, conn, schema, n)
		if err != nil {
			return nil, err
		}
		for _, c := range cols {
			if c == "run_id" {
				out = append(out, n)
				break
			}
		}
	}
	return out, nil
}

// tableColumns returns a table's columns and its INTEGER PRIMARY KEY
// column (a rowid alias), if any.
func tableColumns(ctx context.Context, conn *sql.Conn, schema, table string) ([]string, string, error) {
	rows, err := conn.QueryContext(ctx, `PRAGMA `+schema+`.table_info(`+quoteIdent(table)+`)`)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var cols, pks []string
	var rowid string
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var def sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &def, &pk); err != nil {
			return nil, "", err
		}
		cols = append(cols, name)
		if pk > 0 {
			pks = append(pks, name)
			if strings.EqualFold(typ, "INTEGER") {
				rowid = name
			}
		}
	}
	if len(pks) != 1 {
		rowid = ""
	}
	return cols, rowid, rows.Err()
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// withRawConn runs fn on a dedicated connection with foreign keys off, so
// rows can be copied or removed table by table; they are back on after.
func (s *Store) withRawConn(fn func(ctx context.Context, conn *sql.Conn) error) error {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`)
	return fn(ctx, conn)
}

// ImportRun copies one run and all its records from the database at src.
// Rows keep their ids; event and delivery numbers are assigned anew, in
// their original order (nothing refers to them).
func (s *Store) ImportRun(src, runID string) error {
	return s.withRawConn(func(ctx context.Context, conn *sql.Conn) error {
		abs, _ := filepath.Abs(src)
		if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS src`, abs); err != nil {
			return fmt.Errorf("open %s: %w", src, err)
		}
		defer conn.ExecContext(ctx, `DETACH DATABASE src`)
		tables, err := runTables(ctx, conn, "main")
		if err != nil {
			return err
		}
		type copyStmt struct{ table, sql string }
		var stmts []copyStmt
		for _, t := range tables {
			cols, rowid, err := tableColumns(ctx, conn, "main", t)
			if err != nil {
				return err
			}
			srcCols, _, err := tableColumns(ctx, conn, "src", t)
			if err != nil {
				return err
			}
			if len(srcCols) == 0 {
				continue // a table the source predates
			}
			have := map[string]bool{}
			for _, c := range srcCols {
				have[c] = true
			}
			var list []string
			for _, c := range cols {
				if have[c] && c != rowid {
					list = append(list, quoteIdent(c))
				}
			}
			key := "run_id"
			if t == "runs" {
				key = "id"
			}
			cl := strings.Join(list, ",")
			stmts = append(stmts, copyStmt{t, fmt.Sprintf(`INSERT INTO main.%s(%s) SELECT %s FROM src.%s WHERE %s=? ORDER BY rowid`,
				quoteIdent(t), cl, cl, quoteIdent(t), key)})
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, st := range stmts {
			if _, err := tx.ExecContext(ctx, st.sql, runID); err != nil {
				return fmt.Errorf("copy %s: %w", st.table, err)
			}
		}
		return tx.Commit()
	})
}

// DeleteRun removes a run and all its records.
func (s *Store) DeleteRun(runID string) error {
	return s.withRawConn(func(ctx context.Context, conn *sql.Conn) error {
		tables, err := runTables(ctx, conn, "main")
		if err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for i := len(tables) - 1; i >= 0; i-- { // records before the run they belong to
			key := "run_id"
			if tables[i] == "runs" {
				key = "id"
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s=?`, quoteIdent(tables[i]), key), runID); err != nil {
				return fmt.Errorf("delete from %s: %w", tables[i], err)
			}
		}
		return tx.Commit()
	})
}

// RewriteRunPaths points a run's recorded files (its worktree, artifacts)
// at a new run directory after the directory moved.
func (s *Store) RewriteRunPaths(runID, oldDir, newDir string) error {
	move := func(p string) (string, bool) {
		if p == "" || len(p) < len(oldDir) {
			return "", false
		}
		head, rest := p[:len(oldDir)], p[len(oldDir):]
		same := head == oldDir || (runtime.GOOS == "windows" && strings.EqualFold(head, oldDir))
		if !same || (rest != "" && rest[0] != '/' && rest[0] != '\\') {
			return "", false
		}
		return newDir + rest, true
	}
	return s.Tx(func(tx *Tx) error {
		var wt string
		if err := tx.ex.QueryRowContext(tx.ctx, `SELECT worktree_path FROM runs WHERE id=?`, runID).Scan(&wt); err != nil {
			if err == sql.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		if np, ok := move(wt); ok {
			if _, err := tx.exec(`UPDATE runs SET worktree_path=? WHERE id=?`, np, runID); err != nil {
				return err
			}
		}
		rows, err := tx.ex.QueryContext(tx.ctx, `SELECT id, path FROM artifacts WHERE run_id=?`, runID)
		if err != nil {
			return err
		}
		type art struct{ id, path string }
		var arts []art
		for rows.Next() {
			var a art
			if err := rows.Scan(&a.id, &a.path); err != nil {
				rows.Close()
				return err
			}
			arts = append(arts, a)
		}
		rows.Close()
		for _, a := range arts {
			if np, ok := move(a.path); ok {
				if _, err := tx.exec(`UPDATE artifacts SET path=? WHERE id=?`, np, a.id); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// CountRuns returns how many runs the database holds.
func (s *Store) CountRuns() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&n)
	return n, err
}
