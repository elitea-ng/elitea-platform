package dbtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// identityObjects are the kinds of object that the id list
// (migrations/id_columns.json) names for people and their access: users, roles,
// project roles, scopes, groups, tokens, SCIM clients and SCIM group bindings.
var identityObjects = map[string]bool{
	"user": true, "role": true, "project_role": true, "scope": true, "group": true,
	"token": true, "scim_client": true, "scim_group_binding": true,
}

type identityColumn struct {
	Table, Column, Type, Object, Decision string
}

func identityColumns() ([]identityColumn, error) {
	dir, err := moduleDir()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "migrations", "id_columns.json"))
	if err != nil {
		return nil, err
	}
	var all []struct {
		Scope    string `json:"scope"`
		Table    string `json:"table"`
		Column   string `json:"column"`
		Path     string `json:"path"`
		Type     string `json:"type"`
		Object   string `json:"object"`
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	var out []identityColumn
	for _, c := range all {
		if c.Scope != "shared" || c.Path != "" || !identityObjects[c.Object] || c.Decision != "moves" {
			continue
		}
		switch c.Type {
		case "bigint", "integer", "bigint[]", "integer[]":
			out = append(out, identityColumn{Table: c.Table, Column: c.Column, Type: c.Type, Object: c.Object, Decision: c.Decision})
		}
	}
	return out, nil
}

// RetypeIdentityColumns gives the tables of people and their access the type
// the switch gives them, for a test that builds those tables from the
// migration files and so cannot use the converted template. Every shared
// column that migrations/id_columns.json moves, and that names a user, role,
// project role, scope, group, token, SCIM client or SCIM group binding, and is
// still a number column, becomes uuid (uuid[]); an id gets the default of the
// switch, a random GUID. It is the same rule as the
// scheduler's RetypeIDColumns, limited to these tables, and it reads the same
// list. Keys and checks on a moving column are dropped first and its default
// goes; so does a trigger that names the column (the guard of deleted accounts of
// shared/0389). A row keeps its object: number n becomes the test GUID of n. A column that is a uuid already or is not there is left alone.
func RetypeIdentityColumns(ctx context.Context, pool *pgxpool.Pool) error {
	list, err := identityColumns()
	if err != nil {
		return fmt.Errorf("read id_columns.json: %w", err)
	}
	for _, c := range list {
		schema, name, ok := strings.Cut(c.Table, ".")
		if !ok {
			continue
		}
		if err := retypeIdentityColumn(ctx, pool, pgx.Identifier{schema, name}.Sanitize(), c); err != nil {
			return fmt.Errorf("retype %s.%s: %w", c.Table, c.Column, err)
		}
	}
	return nil
}

func retypeIdentityColumn(ctx context.Context, pool *pgxpool.Pool, table string, c identityColumn) error {
	var current *string
	err := pool.QueryRow(ctx, `SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
		WHERE a.attrelid = to_regclass($1) AND a.attname = $2 AND a.attnum > 0 AND NOT a.attisdropped`, table, c.Column).Scan(&current)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if current == nil || (*current != "bigint" && *current != "integer" && *current != "bigint[]" && *current != "integer[]") {
		return nil
	}
	column := pgx.Identifier{c.Column}.Sanitize()
	rows, err := pool.Query(ctx, `SELECT DISTINCT con.conrelid::regclass::text, con.conname FROM pg_constraint con
		WHERE con.contype IN ('f', 'c') AND (
		  (con.conrelid = to_regclass($1) AND (SELECT attnum FROM pg_attribute WHERE attrelid = con.conrelid AND attname = $2) = ANY (con.conkey))
		  OR (con.confrelid = to_regclass($1) AND (SELECT attnum FROM pg_attribute WHERE attrelid = con.confrelid AND attname = $2) = ANY (con.confkey)))`, table, c.Column)
	if err != nil {
		return err
	}
	var statements []string
	for rows.Next() {
		var rel, name string
		if err := rows.Scan(&rel, &name); err != nil {
			rows.Close()
			return err
		}
		statements = append(statements, "ALTER TABLE "+rel+" DROP CONSTRAINT "+pgx.Identifier{name}.Sanitize())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	triggers, err := pool.Query(ctx, `SELECT t.tgname FROM pg_trigger t
		JOIN pg_attribute a ON a.attrelid = t.tgrelid AND a.attname = $2
		WHERE t.tgrelid = to_regclass($1) AND NOT t.tgisinternal AND a.attnum = ANY (t.tgattr::smallint[])`, table, c.Column)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(triggers, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		statements = append(statements, "DROP TRIGGER "+pgx.Identifier{name}.Sanitize()+" ON "+table)
	}
	// A row of the dump keeps its object: number n becomes the test GUID of n.
	target, using := "uuid", "('00000000-0000-0000-0000-' || lpad("+column+"::text, 12, '0'))::uuid"
	if strings.HasSuffix(*current, "[]") {
		target, using = "uuid[]", "CASE WHEN cardinality("+column+") = 0 THEN '{}'::uuid[] END"
	}
	statements = append(statements,
		"ALTER TABLE "+table+" ALTER COLUMN "+column+" DROP IDENTITY IF EXISTS",
		"ALTER TABLE "+table+" ALTER COLUMN "+column+" DROP DEFAULT",
		"ALTER TABLE "+table+" ALTER COLUMN "+column+" TYPE "+target+" USING "+using)
	if c.Column == "id" {
		// A new row names itself, as after the switch.
		statements = append(statements, "ALTER TABLE "+table+" ALTER COLUMN "+column+" SET DEFAULT gen_random_uuid()")
	}
	for _, sql := range statements {
		if _, err := pool.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
	}
	return nil
}
