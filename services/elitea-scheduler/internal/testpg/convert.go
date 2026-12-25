package testpg

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// The scheduler runs only on converted (GUID) databases, but its tests build
// the few tables they use from the migration files of elitea-main, which carry
// the numbers of before the switch. RetypeIDColumns makes those tables what the
// switch makes them: every column that elitea-main's migrations/id_columns.json
// says moves, and that is a plain number column, becomes uuid (uuid[]). It is
// the one list the upgrade itself uses, so the tests follow it and no test keeps
// a copy of it. Call it when the tables are still empty.

type idColumn struct {
	Scope    string `json:"scope"`
	Table    string `json:"table"`
	Column   string `json:"column"`
	Path     string `json:"path"`
	Type     string `json:"type"`
	Decision string `json:"decision"`
	// OnDeleted "keep-number" says that the column keeps its number beside a
	// new GUID column (a legal hold, for one).
	OnDeleted string `json:"on_deleted"`
}

func idColumns() ([]idColumn, error) {
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "elitea-main", "migrations", "id_columns.json"))
	if err != nil {
		return nil, err
	}
	var all []idColumn
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	var out []idColumn
	for _, c := range all {
		if c.Decision != "moves" || c.Path != "" || c.OnDeleted == "keep-number" {
			continue
		}
		switch c.Type {
		case "bigint", "integer", "bigint[]", "integer[]":
			out = append(out, c)
		}
	}
	return out, nil
}

// RetypeIDColumns retypes the number columns of the list that exist in the
// database: the tables of the shared scope by their name, and the tables of the
// project scope in every schema p_<32 hex digits>. A column that is a uuid
// already, or is not there, is left alone. Keys and checks on a moving column
// are dropped first and its default goes (a number sequence has no meaning for a
// GUID; the id of an object gets gen_random_uuid()). A row that a migration
// seeds gets a new GUID as its id; any other column is retyped with every value
// NULL, so a table that has one must be empty.
func RetypeIDColumns(ctx context.Context, pool *pgxpool.Pool) error {
	list, err := idColumns()
	if err != nil {
		return fmt.Errorf("read id_columns.json: %w", err)
	}
	schemas, err := tenantSchemas(ctx, pool)
	if err != nil {
		return err
	}
	for _, c := range list {
		var tables []string
		if c.Scope == "project" {
			for _, s := range schemas {
				tables = append(tables, pgx.Identifier{s, c.Table}.Sanitize())
			}
		} else {
			schema, table, ok := strings.Cut(c.Table, ".")
			if !ok {
				continue
			}
			tables = append(tables, pgx.Identifier{schema, table}.Sanitize())
		}
		for _, table := range tables {
			if err := retype(ctx, pool, table, c); err != nil {
				return fmt.Errorf("retype %s.%s: %w", table, c.Column, err)
			}
		}
	}
	return nil
}

func tenantSchemas(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT nspname FROM pg_namespace WHERE `+tenantschema.SQLIsSchema("nspname")+` ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if _, ok := tenantschema.ProjectID(s); ok {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

func retype(ctx context.Context, pool *pgxpool.Pool, table string, c idColumn) error {
	var current *string
	if err := pool.QueryRow(ctx, `SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		WHERE a.attrelid = to_regclass($1) AND a.attname = $2 AND a.attnum > 0 AND NOT a.attisdropped`, table, c.Column).Scan(&current); err != nil {
		if err == pgx.ErrNoRows {
			return nil
		}
		return err
	}
	if current == nil || (*current != "bigint" && *current != "integer" && *current != "bigint[]" && *current != "integer[]") {
		return nil
	}
	column := pgx.Identifier{c.Column}.Sanitize()
	// Keys and checks that name the column, in both directions.
	rows, err := pool.Query(ctx, `SELECT DISTINCT con.conrelid::regclass::text, con.conname FROM pg_constraint con
		WHERE con.contype IN ('f', 'c') AND (
		  (con.conrelid = to_regclass($1) AND (SELECT attnum FROM pg_attribute WHERE attrelid = con.conrelid AND attname = $2) = ANY (con.conkey))
		  OR (con.confrelid = to_regclass($1) AND (SELECT attnum FROM pg_attribute WHERE attrelid = con.confrelid AND attname = $2) = ANY (con.confkey)))`, table, c.Column)
	if err != nil {
		return err
	}
	var drops []string
	for rows.Next() {
		var rel, name string
		if err := rows.Scan(&rel, &name); err != nil {
			rows.Close()
			return err
		}
		drops = append(drops, "ALTER TABLE "+rel+" DROP CONSTRAINT "+pgx.Identifier{name}.Sanitize())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	target := "uuid"
	if strings.HasSuffix(*current, "[]") {
		target = "uuid[]"
	}
	value := "NULL"
	if c.Column == "id" && target == "uuid" {
		value = "gen_random_uuid()"
	}
	statements := append(drops,
		"ALTER TABLE "+table+" ALTER COLUMN "+column+" DROP IDENTITY IF EXISTS",
		"ALTER TABLE "+table+" ALTER COLUMN "+column+" DROP DEFAULT",
		"ALTER TABLE "+table+" ALTER COLUMN "+column+" TYPE "+target+" USING "+value)
	if c.Column == "id" && target == "uuid" {
		// The id of the object itself: the switch gives it a new default.
		statements = append(statements, "ALTER TABLE "+table+" ALTER COLUMN id SET DEFAULT gen_random_uuid()")
	}
	for _, sql := range statements {
		if _, err := pool.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
	}
	return nil
}
