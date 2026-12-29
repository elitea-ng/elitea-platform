package guidswitch

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The order in which saved definitions come back.
const (
	rankCheck = iota + 1
	rankForeignKey
	rankIndex
	rankTrigger
	rankView
)

type savedObject struct {
	rank                int
	kind, schema, table string
	name, ddl           string
	cross               bool
	dropSQL             string
}

// captureAndDrop saves and drops everything whose definition depends on the
// type of the given columns of one table: views (and the views on them),
// triggers that name a column, foreign keys on either side, checks, and indexes
// with a predicate or an expression (a unique one too). Plain indexes and unique keys are rebuilt
// by ALTER COLUMN TYPE. The saved rows are what restore reads.
//
// ownGUID is the column that holds the GUID of the objects of the table until the
// switch, or "". The column goes, and id has the GUID then: a foreign key to it (the
// feedback on a message names the message by its uuid) comes back as a key to id.
func captureAndDrop(ctx context.Context, tx pgx.Tx, schema, table string, columns []string, ownGUID string) (int, error) {
	qualified := pgx.Identifier{schema, table}.Sanitize()
	var oid uint32
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1)::oid`, qualified).Scan(&oid); err != nil {
		return 0, fmt.Errorf("find %s: %w", qualified, err)
	}
	var attnums []int16
	if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(attnum), '{}') FROM pg_attribute WHERE attrelid = $1 AND attname = ANY($2) AND NOT attisdropped`,
		oid, columns).Scan(&attnums); err != nil {
		return 0, err
	}
	if len(attnums) == 0 {
		return 0, nil
	}
	var found []savedObject

	views, err := dependentViews(ctx, tx, oid, attnums)
	if err != nil {
		return 0, err
	}
	found = append(found, views...)

	// The catalog has no index on the table that a foreign key points to, and a read of
	// all constraints for each table of each project is quadratic in the projects.
	// The dependencies have an index: every key and check depends on its tables.
	rows, err := tx.Query(ctx, `
SELECT n.nspname, c.relname, con.conname, con.contype::text, pg_get_constraintdef(con.oid),
       con.contype = 'f' AND (SELECT relnamespace FROM pg_class WHERE oid = con.confrelid) <> c.relnamespace,
       con.contype = 'f' AND con.confrelid = $1 AND con.confkey = ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid = $1 AND attname = $3 AND NOT attisdropped)]
  FROM pg_constraint AS con
  JOIN pg_class AS c ON c.oid = con.conrelid
  JOIN pg_namespace AS n ON n.oid = c.relnamespace
 WHERE con.oid = ANY (ARRAY(SELECT own.oid FROM pg_constraint AS own WHERE own.conrelid = $1
                           UNION
                           SELECT d.objid FROM pg_depend AS d
                            WHERE d.classid = 'pg_constraint'::regclass AND d.refclassid = 'pg_class'::regclass AND d.refobjid = $1))
   AND con.contype IN ('f', 'c')
   AND ((con.conrelid = $1 AND con.conkey && $2::int2[])
     OR (con.contype = 'f' AND con.confrelid = $1 AND con.confkey && $2::int2[])
     OR (con.contype = 'f' AND con.confrelid = $1 AND con.confkey = ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid = $1 AND attname = $3 AND NOT attisdropped)]))
 ORDER BY con.contype DESC, n.nspname, c.relname, con.conname`, oid, attnums, ownGUID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var o savedObject
		var contype, def string
		var toGUID bool
		if err := rows.Scan(&o.schema, &o.table, &o.name, &contype, &def, &o.cross, &toGUID); err != nil {
			rows.Close()
			return 0, err
		}
		if toGUID {
			def = keyToID(def, ownGUID)
		}
		o.kind, o.rank = "check", rankCheck
		if contype == "f" {
			o.kind, o.rank = "fk", rankForeignKey
		}
		on := pgx.Identifier{o.schema, o.table}.Sanitize()
		o.ddl = fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s %s", on, pgx.Identifier{o.name}.Sanitize(), def)
		o.dropSQL = fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT IF EXISTS %s", on, pgx.Identifier{o.name}.Sanitize())
		found = append(found, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	rows, err = tx.Query(ctx, `
SELECT n.nspname, ic.relname, pg_get_indexdef(i.indexrelid)
  FROM pg_index AS i
  JOIN pg_class AS ic ON ic.oid = i.indexrelid
  JOIN pg_namespace AS n ON n.oid = ic.relnamespace
 WHERE i.indrelid = $1 AND (i.indpred IS NOT NULL OR i.indexprs IS NOT NULL)
   AND NOT i.indisprimary
   AND NOT EXISTS (SELECT 1 FROM pg_constraint AS k WHERE k.conrelid = i.indrelid AND k.conindid = i.indexrelid)
   AND EXISTS (SELECT 1 FROM pg_depend AS d
                WHERE d.classid = 'pg_class'::regclass AND d.objid = i.indexrelid
                  AND d.refobjid = i.indrelid AND d.refobjsubid = ANY ($2::int2[]))`, oid, attnums)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		o := savedObject{kind: "index", rank: rankIndex, schema: schema, table: table}
		var indexSchema string
		if err := rows.Scan(&indexSchema, &o.name, &o.ddl); err != nil {
			rows.Close()
			return 0, err
		}
		o.dropSQL = "DROP INDEX IF EXISTS " + pgx.Identifier{indexSchema, o.name}.Sanitize()
		found = append(found, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	rows, err = tx.Query(ctx, `
SELECT t.tgname, pg_get_triggerdef(t.oid)
  FROM pg_trigger AS t
 WHERE t.tgrelid = $1 AND NOT t.tgisinternal
   AND EXISTS (SELECT 1 FROM pg_depend AS d
                WHERE d.classid = 'pg_trigger'::regclass AND d.objid = t.oid
                  AND d.refobjid = t.tgrelid AND d.refobjsubid = ANY ($2::int2[]))`, oid, attnums)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		o := savedObject{kind: "trigger", rank: rankTrigger, schema: schema, table: table}
		if err := rows.Scan(&o.name, &o.ddl); err != nil {
			rows.Close()
			return 0, err
		}
		o.dropSQL = fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s", pgx.Identifier{o.name}.Sanitize(), qualified)
		found = append(found, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	for _, o := range found {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_switch.saved (rank, kind, schema_name, table_name, name, ddl, cross_schema) VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (kind, schema_name, table_name, name) DO NOTHING`, o.rank, o.kind, o.schema, o.table, o.name, o.ddl, o.cross); err != nil {
			return 0, fmt.Errorf("save %s %s: %w", o.kind, o.name, err)
		}
	}
	// Dependent objects go first: views in reverse order of discovery, then
	// triggers, foreign keys, checks and indexes.
	for i := len(found) - 1; i >= 0; i-- {
		if found[i].kind != "view" {
			continue
		}
		if _, err := tx.Exec(ctx, found[i].dropSQL); err != nil {
			return 0, fmt.Errorf("drop %s %s: %w", found[i].kind, found[i].name, err)
		}
	}
	for _, kind := range []string{"trigger", "fk", "check", "index"} {
		for _, o := range found {
			if o.kind != kind {
				continue
			}
			if _, err := tx.Exec(ctx, o.dropSQL); err != nil {
				return 0, fmt.Errorf("drop %s %s: %w", o.kind, o.name, err)
			}
		}
	}
	return len(found), nil
}

// keyToID changes the referenced column of a foreign key definition from the GUID
// column to id: "... REFERENCES p_7.chat_message_group(uuid) ON DELETE CASCADE".
func keyToID(definition, guidColumn string) string {
	head, tail, found := strings.Cut(definition, " REFERENCES ")
	if !found {
		return definition
	}
	return head + " REFERENCES " + strings.Replace(tail, "("+guidColumn+")", "(id)", 1)
}

// dependentViews finds the views that read the columns, and then the views that
// read those, in the order in which they must be created again.
func dependentViews(ctx context.Context, tx pgx.Tx, table uint32, attnums []int16) ([]savedObject, error) {
	var out []savedObject
	seen := map[uint32]bool{}
	sources := []uint32{table}
	for level := 0; level < 8 && len(sources) > 0; level++ {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT v.oid::bigint, n.nspname, v.relname, v.relkind::text
  FROM pg_depend AS d
  JOIN pg_rewrite AS r ON r.oid = d.objid
  JOIN pg_class AS v ON v.oid = r.ev_class
  JOIN pg_namespace AS n ON n.oid = v.relnamespace
 WHERE d.classid = 'pg_rewrite'::regclass AND d.refclassid = 'pg_class'::regclass
   AND d.refobjid = ANY ($1::oid[]) AND ($2 OR d.refobjsubid = ANY ($3::int2[]))
   AND v.oid <> d.refobjid AND v.relkind IN ('v', 'm')`, sources, level > 0, attnums)
		if err != nil {
			return nil, err
		}
		type view struct {
			oid                uint32
			schema, name, kind string
		}
		var level1 []view
		for rows.Next() {
			var v view
			var oid int64
			if err := rows.Scan(&oid, &v.schema, &v.name, &v.kind); err != nil {
				rows.Close()
				return nil, err
			}
			v.oid = uint32(oid)
			if !seen[v.oid] {
				seen[v.oid] = true
				level1 = append(level1, v)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		sources = sources[:0]
		for _, v := range level1 {
			sources = append(sources, v.oid)
			o := savedObject{kind: "view", rank: rankView, schema: v.schema, table: v.name, name: v.name}
			qualified := pgx.Identifier{v.schema, v.name}.Sanitize()
			var def, options, grants *string
			if err := tx.QueryRow(ctx, `
SELECT pg_get_viewdef($1::oid, true), array_to_string(c.reloptions, ','),
       (SELECT string_agg(format('GRANT %s ON %s TO %s', a.privilege_type, $2::text,
                CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(a.grantee)) END), '; ')
          FROM aclexplode(c.relacl) AS a WHERE a.grantee <> c.relowner)
  FROM pg_class AS c WHERE c.oid = $1::oid`, int64(v.oid), qualified).Scan(&def, &options, &grants); err != nil {
				return nil, err
			}
			create := "CREATE VIEW "
			drop := "DROP VIEW IF EXISTS "
			if v.kind == "m" {
				create, drop = "CREATE MATERIALIZED VIEW ", "DROP MATERIALIZED VIEW IF EXISTS "
			}
			o.ddl = create + qualified
			if options != nil && *options != "" {
				o.ddl += " WITH (" + *options + ")"
			}
			o.ddl += " AS " + trimSemicolon(*def)
			if v.kind == "m" {
				o.ddl += " WITH DATA"
			}
			if grants != nil && *grants != "" {
				o.ddl += "; " + *grants
			}
			o.dropSQL = drop + qualified
			out = append(out, o)
		}
	}
	return out, nil
}

func trimSemicolon(s string) string {
	for len(s) > 0 && (s[len(s)-1] == ';' || s[len(s)-1] == '\n' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}
