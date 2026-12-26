package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrComposedText stops the switch: a text column holds a value that is more
// than an id, and no rewriter was given for it.
var ErrComposedText = fmt.Errorf("%w: a text column holds a key that contains an id and Rules.Text has no rewriter for it", ErrShape)

type convertStep struct{}

func (convertStep) Name() string { return "convert" }

func (convertStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	all := func(*Column) bool { return true }
	return tableUnits(ctx, env, all,
		func(ctx context.Context, tx pgx.Tx, t *Table) (map[string]any, error) {
			return convertTable(ctx, tx, env, t, t.Schema, 0)
		},
		func(ctx context.Context, tx pgx.Tx, n int64, schema string, tables []*Table) (map[string]any, error) {
			detail := map[string]any{}
			for _, t := range tables {
				d, err := convertTable(ctx, tx, env, t, schema, n)
				if err != nil {
					return nil, err
				}
				if len(d) > 0 {
					detail[t.Name] = d
				}
			}
			threads, err := rewriteSessionThreads(ctx, tx, schema, n)
			if err != nil {
				return nil, err
			}
			if threads > 0 {
				detail["session threads"] = threads
			}
			return detail, nil
		})
}

// sqlCtx says how to find the project of a row, in SQL.
type sqlCtx struct {
	project int64  // the project of a project table, else 0
	schema  string // the schema of a project table, else ""
	shared  bool
}

// expand puts the project and the schema of the table being converted into a
// rule of Rules.Scope: $project is the number of the project of the schema (the
// fallback of a row that names no other project), $schema is the quoted name of
// the schema (a rule that reads another table of the same project).
func (ctx sqlCtx) expand(expr string) string {
	if ctx.shared {
		return expr
	}
	expr = strings.ReplaceAll(expr, "$project", strconv.FormatInt(ctx.project, 10))
	return strings.ReplaceAll(expr, "$schema", pgx.Identifier{ctx.schema}.Sanitize())
}

func (c *Column) kindSQL() string {
	if c.KindExpr != "" {
		return "(" + c.KindExpr + ")"
	}
	return "'" + c.Kind + "'"
}

// scopeSQL is the SQL expression for the project number of the row, given the
// expression that holds the id itself. A column with a rule for its kind may
// hold a project in some rows: then the number is the project itself.
func (c *Column) scopeSQL(ctx sqlCtx, self string) string {
	base := c.baseScopeSQL(ctx, self)
	if c.Kind == "" && c.KindExpr != "" {
		// A global kind has no project: a project is its own project, any other
		// global kind has the project 0 in the map.
		others := ""
		if list := otherGlobalKindsSQL(); list != "" {
			others = fmt.Sprintf("WHEN %s IN (%s) THEN 0::bigint ", c.kindSQL(), list)
		}
		return fmt.Sprintf("(CASE WHEN %s = 'project' THEN %s %sELSE %s END)", c.kindSQL(), self, others, base)
	}
	return base
}

func (c *Column) baseScopeSQL(ctx sqlCtx, self string) string {
	switch {
	case c.isSelfScopedKind():
		return self
	case c.isGlobalKind():
		return "0::bigint"
	case c.ScopeExpr != "":
		return "(" + ctx.expand(c.ScopeExpr) + ")"
	case !ctx.shared:
		return strconv.FormatInt(ctx.project, 10)
	case c.ScopeVia != nil:
		return fmt.Sprintf("elitea_switch.scope_via('%s', (%s)::text)", c.ScopeVia.Name, c.ScopeVia.Key)
	}
	return pgx.Identifier{c.ScopeCol}.Sanitize()
}

// convertTable converts the columns of one table, with the triggers off that
// withoutSyncTriggers names.
func convertTable(ctx context.Context, tx pgx.Tx, env *Env, t *Table, schema string, project int64) (map[string]any, error) {
	qualified := t.Qualified(schema)
	if exists, err := tableExists(ctx, tx, qualified); err != nil || !exists {
		return nil, err
	}
	var detail map[string]any
	err := withoutSyncTriggers(ctx, tx, qualified, func() (err error) {
		detail, err = convertTableColumns(ctx, tx, env, t, schema, project)
		return err
	})
	return detail, err
}

// withoutSyncTriggers runs change while the sync triggers of a chat table
// (chat_sync_*) are off: they call functions that still expect the number types
// of the old schema, and a rewrite of a JSON key in a message group would fire
// them against a chat table that is a uuid by then. The clients read all chats
// again after the switch, so nothing is lost by it.
//
// Two guards are off for the same time: one refuses a change of a release gate,
// and one a change of a human score. The switch only writes the same ids in their
// new form, in the transaction that turns the guard on again.
func withoutSyncTriggers(ctx context.Context, tx pgx.Tx, qualified string, change func() error) error {
	rows, err := tx.Query(ctx, `
SELECT tgname FROM pg_trigger
 WHERE tgrelid = $1::regclass AND NOT tgisinternal AND tgenabled = 'O'
   AND (tgname LIKE 'chat\_sync\_%' OR tgname IN ('release_gates_guard', 'eval_human_scores_no_update'))`, qualified)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s DISABLE TRIGGER %s`, qualified, pgx.Identifier{name}.Sanitize())); err != nil {
			return err
		}
	}
	if err := change(); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s ENABLE TRIGGER %s`, qualified, pgx.Identifier{name}.Sanitize())); err != nil {
			return err
		}
	}
	return nil
}

func convertTableColumns(ctx context.Context, tx pgx.Tx, env *Env, t *Table, schema string, project int64) (map[string]any, error) {
	qualified := t.Qualified(schema)
	if exists, err := tableExists(ctx, tx, qualified); err != nil || !exists {
		return nil, err
	}
	sc := sqlCtx{project: project, schema: schema, shared: t.Scope == ScopeShared}
	detail := map[string]any{}
	dropLookups, err := prepareLookups(ctx, tx, t, sc)
	if err != nil {
		return nil, err
	}
	var alters, defaults, sequences, identities []string
	var own *Column
	for _, c := range t.Columns {
		ident := pgx.Identifier{c.Column}.Sanitize()
		var typeNow string
		var notNull bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = $1::regclass AND attname = $2 AND NOT attisdropped), ''),
       COALESCE((SELECT attnotnull FROM pg_attribute WHERE attrelid = $1::regclass AND attname = $2 AND NOT attisdropped), false)`,
			qualified, c.Column).Scan(&typeNow, &notNull); err != nil {
			return nil, err
		}
		if typeNow == "" {
			return nil, fmt.Errorf("%s.%s is not in the database", qualified, c.Column)
		}
		switch c.Class {
		case ClassScalar, ClassArray:
			if typeNow == convertedType(c.Type) {
				continue
			}
			owned, err := ownedSequences(ctx, tx, qualified, c.Column)
			if err != nil {
				return nil, err
			}
			sequences = append(sequences, owned...)
			identities = append(identities, ident)
			if c.Own {
				own = c
				if spec, ok := lookupKind(c.Kind); ok && spec.KeepSeq {
					if err := keepSeq(ctx, tx, qualified, c.Column); err != nil {
						return nil, err
					}
				}
				alters = append(alters, fmt.Sprintf(`ALTER COLUMN %[1]s DROP DEFAULT, ALTER COLUMN %[1]s TYPE uuid USING %[2]s`, ident, pgx.Identifier{guidColumnOf(c.Kind)}.Sanitize()))
				continue
			}
			counts, err := handleOrphans(ctx, tx, qualified, c, sc, notNull)
			if err != nil {
				return nil, err
			}
			for k, v := range counts {
				detail[c.Column+" "+k] = v
			}
			using := c.guidSQL(sc, ident)
			if c.Class == ClassArray {
				using = c.guidsSQL(sc, ident)
			}
			if c.namesPeopleForGood(notNull) {
				using = fmt.Sprintf(`COALESCE(%s, %s)`, using, deletedPersonSQL(ident))
			}
			if notNull && c.Class == ClassScalar {
				// 0 means "no object". A column that cannot be NULL gets the empty GUID.
				using = fmt.Sprintf(`COALESCE(%s, CASE WHEN %s = 0 THEN %s END)`, using, ident, nilGUID)
			}
			value, err := convertedDefault(ctx, tx, qualified, c)
			if err != nil {
				return nil, err
			}
			alters = append(alters, fmt.Sprintf(`ALTER COLUMN %[1]s DROP DEFAULT, ALTER COLUMN %[1]s TYPE %[2]s USING %[3]s`, ident, convertedType(c.Type), using))
			if value != "" {
				defaults = append(defaults, fmt.Sprintf(`ALTER COLUMN %s SET DEFAULT %s`, ident, value))
			}
		case ClassJSON:
			counts, err := rewriteJSON(ctx, tx, qualified, c, sc)
			if err != nil {
				return nil, err
			}
			for k, v := range counts {
				detail[c.Column+" "+c.Path.String()+" "+k] = v
			}
		case ClassText:
			counts, err := rewriteText(ctx, tx, env, qualified, c, sc)
			if err != nil {
				return nil, err
			}
			for k, v := range counts {
				detail[c.Column+" "+k] = v
			}
		}
	}
	if len(alters) == 0 {
		return detail, dropAll(ctx, tx, dropLookups)
	}
	for _, ident := range identities {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN %s DROP IDENTITY IF EXISTS`, qualified, ident)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s %s`, qualified, strings.Join(alters, ", "))); err != nil {
		return nil, fmt.Errorf("change the types in %s: %w", qualified, err)
	}
	if len(defaults) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s %s`, qualified, strings.Join(defaults, ", "))); err != nil {
			return nil, fmt.Errorf("put back the defaults of %s: %w", qualified, err)
		}
	}
	for _, sequence := range sequences {
		if _, err := tx.Exec(ctx, "DROP SEQUENCE IF EXISTS "+sequence); err != nil {
			return nil, err
		}
	}
	if own != nil {
		ident := pgx.Identifier{own.Column}.Sanitize()
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN %s SET DEFAULT gen_random_uuid(), DROP COLUMN %s`, qualified, ident, pgx.Identifier{guidColumnOf(own.Kind)}.Sanitize())); err != nil {
			return nil, fmt.Errorf("drop the uuid column of %s: %w", qualified, err)
		}
	}
	return detail, dropAll(ctx, tx, dropLookups)
}

func dropAll(ctx context.Context, tx pgx.Tx, statements []string) error {
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// keepSeq keeps the old number of an object in the internal column seq, before
// the id of the table changes. The column is added when it is missing (a table
// that a migration gave it already has it). seq gets the old id, and becomes an
// identity that goes on after the largest number, so that a new row has a
// larger seq than every old one. A run that is done again does the same again.
func keepSeq(ctx context.Context, tx pgx.Tx, qualified, idColumn string) error {
	ident := pgx.Identifier{idColumn}.Sanitize()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS seq bigint`, qualified)); err != nil {
		return fmt.Errorf("add seq to %s: %w", qualified, err)
	}
	var identity string
	if err := tx.QueryRow(ctx, `SELECT attidentity::text FROM pg_attribute WHERE attrelid = $1::regclass AND attname = 'seq' AND NOT attisdropped`, qualified).Scan(&identity); err != nil {
		return err
	}
	if identity == "a" {
		// An identity that is always generated refuses a value; the number is the one to keep.
		if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN seq SET GENERATED BY DEFAULT`, qualified)); err != nil {
			return err
		}
	}
	if err := fillSeq(ctx, tx, qualified, ident); err != nil {
		return fmt.Errorf("keep the old numbers of %s in seq: %w", qualified, err)
	}
	var next int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(max(seq), 0) + 1 FROM %s`, qualified)).Scan(&next); err != nil {
		return err
	}
	statements := []string{fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN seq SET NOT NULL`, qualified)}
	var sequence *string
	if identity == "" {
		// A table of a fresh install (shared migration 0435) has the sequence
		// already: it stays, and moves above the highest number.
		if err := tx.QueryRow(ctx, `SELECT pg_get_serial_sequence($1, 'seq')`, qualified).Scan(&sequence); err != nil {
			return err
		}
	}
	if sequence != nil {
		statements = append(statements, fmt.Sprintf(`SELECT setval(%s::regclass, %d, false)`, quoteLiteral(*sequence), next))
	} else if identity == "" {
		statements = append(statements,
			fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN seq DROP DEFAULT`, qualified),
			fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN seq ADD GENERATED BY DEFAULT AS IDENTITY (START WITH %d)`, qualified, next))
	} else {
		statements = append(statements, fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN seq RESTART WITH %d`, qualified, next))
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("make seq of %s an identity: %w", qualified, err)
		}
	}
	return nil
}

// fillSeq writes the old numbers to seq where a row does not have its number
// there. An append-only table (monitoring_consents) refuses every update with a
// trigger, and seq is not a part of its record: the triggers of the table that
// are on are off for this statement only.
func fillSeq(ctx context.Context, tx pgx.Tx, qualified, ident string) error {
	var differ bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE seq IS DISTINCT FROM %s)`, qualified, ident)).Scan(&differ); err != nil || !differ {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT tgname FROM pg_trigger WHERE tgrelid = $1::regclass AND NOT tgisinternal AND tgenabled = 'O' ORDER BY tgname`, qualified)
	if err != nil {
		return err
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	set := func(state string) error {
		for _, name := range triggers {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s %s TRIGGER %s`, qualified, state, pgx.Identifier{name}.Sanitize())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := set("DISABLE"); err != nil {
		return err
	}
	// seq can have a unique index, which PostgreSQL checks row by row. A row whose
	// seq is not its number first gets the negative number, which no row has, so the
	// second statement never meets the number of a row that has not moved yet.
	for _, value := range []string{"-" + ident, ident} {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET seq = %s WHERE seq IS DISTINCT FROM %s`, qualified, value, ident)); err != nil {
			return err
		}
	}
	return set("ENABLE")
}

// convertedDefault is the default of a column after the switch: an empty list
// stays an empty list, and 0 ("no object") becomes the empty GUID. A default of
// a sequence goes with the numbers. Without it, an insert that leaves the column
// out would fail on a NOT NULL column, so any other default is an error.
func convertedDefault(ctx context.Context, tx pgx.Tx, qualified string, c *Column) (string, error) {
	var expr string
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT pg_get_expr(d.adbin, d.adrelid) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
 WHERE a.attrelid = $1::regclass AND a.attname = $2 AND NOT a.attisdropped), '')`, qualified, c.Column).Scan(&expr); err != nil {
		return "", err
	}
	value, _, _ := strings.Cut(expr, "::")
	switch {
	case expr == "", strings.HasPrefix(expr, "NULL"), strings.HasPrefix(expr, "nextval("):
		return "", nil
	case c.Class == ClassArray && value == "'{}'":
		return `'{}'::uuid[]`, nil
	case c.Class == ClassScalar && strings.Trim(value, "()'") == "0":
		return nilGUID, nil
	}
	return "", fmt.Errorf("%s.%s has the default %s, and the switch does not know its GUID form", qualified, c.Column, expr)
}

func ownedSequences(ctx context.Context, tx pgx.Tx, qualified, column string) ([]string, error) {
	rows, err := tx.Query(ctx, `
SELECT format('%I.%I', n.nspname, s.relname)
  FROM pg_depend AS d
  JOIN pg_class AS s ON s.oid = d.objid AND s.relkind = 'S'
  JOIN pg_namespace AS n ON n.oid = s.relnamespace
 WHERE d.classid = 'pg_class'::regclass AND d.refobjid = $1::regclass
   AND d.refobjsubid = (SELECT attnum FROM pg_attribute WHERE attrelid = $1::regclass AND attname = $2)
   AND d.deptype IN ('a', 'i')`, qualified, column)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// handleOrphans applies on_deleted to the numbers of a scalar or array column
// that name no object. It returns the counts for the detail of the unit.
func handleOrphans(ctx context.Context, tx pgx.Tx, qualified string, c *Column, sc sqlCtx, notNull bool) (map[string]int64, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	counts := map[string]int64{}
	var cond string
	if c.Class == ClassArray {
		cond = fmt.Sprintf(`%[1]s IS NOT NULL AND EXISTS (SELECT 1 FROM unnest(%[1]s) AS element WHERE %[2]s IS NULL)`,
			ident, c.guidSQL(sc, "element"))
	} else {
		// 0 is "no object" (the platform, all versions): it becomes NULL and is not
		// a number without an object.
		cond = fmt.Sprintf(`%[1]s IS NOT NULL AND %[1]s <> 0 AND %[2]s IS NULL`, ident, c.guidSQL(sc, ident))
		if c.namesPeopleForGood(notNull) {
			cond += ` AND ` + deletedPersonSQL(ident) + ` IS NULL`
		}
	}
	var orphans int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s`, qualified, cond)).Scan(&orphans); err != nil {
		return nil, fmt.Errorf("count the numbers without an object in %s.%s: %w", qualified, c.Column, err)
	}
	if orphans == 0 {
		return counts, nil
	}
	var statement string
	switch c.OnDeleted {
	case OnRemoveRow:
		statement, counts["rows removed"] = fmt.Sprintf(`DELETE FROM %s WHERE %s`, qualified, cond), orphans
	case OnSetEmpty:
		value := "NULL"
		switch {
		case c.Class == ClassArray:
			value = "'{}'"
		case notNull:
			// A column that cannot be NULL holds 0 for "no object", which becomes the
			// empty GUID with the type (the same rule as for the number 0 itself).
			value = "0"
		}
		statement, counts["set empty"] = fmt.Sprintf(`UPDATE %s SET %s = %s WHERE %s`, qualified, ident, value, cond), orphans
	case OnRemoveElement:
		if c.Class != ClassArray {
			statement, counts["set empty"] = fmt.Sprintf(`UPDATE %s SET %s = NULL WHERE %s`, qualified, ident, cond), orphans
			break
		}
		statement = fmt.Sprintf(`UPDATE %[1]s SET %[2]s = ARRAY(SELECT u.element FROM unnest(%[2]s) WITH ORDINALITY AS u(element, position)
 WHERE %[3]s IS NOT NULL ORDER BY u.position) WHERE %[4]s`, qualified, ident, c.guidSQL(sc, "u.element"), cond)
		counts["rows with an element removed"] = orphans
	default:
		return nil, fmt.Errorf("%w: %s.%s holds numbers that name no object in %d rows, and the list says %q", ErrNumberLeft, qualified, c.Column, orphans, c.OnDeleted)
	}
	if _, err := tx.Exec(ctx, statement); err != nil {
		return nil, fmt.Errorf("apply %s to %s.%s (%d rows): %w", c.OnDeleted, qualified, c.Column, orphans, err)
	}
	return counts, nil
}

/* ── JSON and text ─────────────────────────────────────────────────────── */

// memo resolves numbers through the map. It reads the map for a whole project
// and kind at once (one query for every number of it) and not one number at a
// time.
type memo struct {
	tx     pgx.Tx
	ctx    context.Context
	loaded map[string]map[int64]string
}

func newMemo(ctx context.Context, tx pgx.Tx) *memo {
	return &memo{tx: tx, ctx: ctx, loaded: map[string]map[int64]string{}}
}

func (m *memo) guid(kind string, project, number int64) (string, bool, error) {
	if spec, ok := lookupKind(kind); ok && !spec.InMap && spec.Parent == "" {
		// Too many for the map (lookup.go): one number at a time.
		var guid *string
		if err := m.tx.QueryRow(m.ctx, `SELECT elitea_switch.guid_in_table($1, $2, $3, $4)::text`, project, spec.Table, guidColumnOf(kind), number).Scan(&guid); err != nil {
			return "", false, err
		}
		if guid == nil {
			return "", false, nil
		}
		return *guid, true, nil
	}
	key := kind + ":" + strconv.FormatInt(project, 10)
	query, args := `SELECT old_id, guid::text FROM elitea_switch.guid_map WHERE kind = $1 AND project_id = $2`, []any{kind, project}
	if spec, ok := lookupKind(kind); ok && spec.Global {
		// A global kind has one number space: all of it at once (the projects are
		// few; the other global kinds have the project 0 in the map).
		key = kind
		query, args = `SELECT old_id, guid::text FROM elitea_switch.guid_map WHERE kind = $1`, []any{kind}
	}
	known, ok := m.loaded[key]
	if !ok {
		rows, err := m.tx.Query(m.ctx, query, args...)
		if err != nil {
			return "", false, err
		}
		known = map[int64]string{}
		for rows.Next() {
			var old int64
			var guid string
			if err := rows.Scan(&old, &guid); err != nil {
				rows.Close()
				return "", false, err
			}
			known[old] = guid
		}
		if err := rows.Err(); err != nil {
			return "", false, err
		}
		m.loaded[key] = known
	}
	guid, found := known[number]
	return guid, found, nil
}

func rewriteJSON(ctx context.Context, tx pgx.Tx, qualified string, c *Column, sc sqlCtx) (map[string]int64, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	scope := "0::bigint"
	switch {
	case c.isGlobalKind():
	case !sc.shared && c.ScopeExpr == "":
		scope = strconv.FormatInt(sc.project, 10) + "::bigint"
	default:
		// The project of a row, or the listing of a Marketplace version. A column
		// with a rule for its kind may hold a project in some rows: those are read
		// through the projects, so their scope is not asked.
		scope = "(" + c.baseScopeSQL(sc, "NULL::bigint") + ")::bigint"
	}
	filter, args := ` WHERE `+ident+` IS NOT NULL`, []any{}
	if c.Path.Key != "" {
		filter += ` AND "key" = $1`
		args = append(args, c.Path.Key)
	}
	m := newMemo(ctx, tx)
	var converted, emptied, removedCount, rows int
	const cursor = "guid_json"
	// A column with a rule for its kind: a row whose kind is NULL (a user in a
	// list of participants) holds no id of an object and is left as it is.
	kindColumn := "NULL::text"
	if c.KindExpr != "" {
		kindColumn = "(" + c.KindExpr + ")::text"
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DECLARE %s NO SCROLL CURSOR FOR SELECT ctid::text, %s::text, %s, %s FROM %s%s`, cursor, ident, scope, kindColumn, qualified, filter), args...); err != nil {
		return nil, fmt.Errorf("read %s.%s: %w", qualified, c.Column, err)
	}
	defer func() { _, _ = tx.Exec(context.WithoutCancel(ctx), "CLOSE "+cursor) }()
	type row struct {
		ctid, doc string
		scope     *int64
		kind      *string
	}
	for {
		rs, err := tx.Query(ctx, "FETCH 500 FROM "+cursor)
		if err != nil {
			return nil, err
		}
		batch, err := pgx.CollectRows(rs, func(r pgx.CollectableRow) (row, error) {
			var v row
			err := r.Scan(&v.ctid, &v.doc, &v.scope, &v.kind)
			return v, err
		})
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, r := range batch {
			kind := c.Kind
			if c.KindExpr != "" {
				if r.kind == nil {
					continue
				}
				kind = *r.kind
			}
			rows++
			w := &rewriter{path: c.Path, inner: c.Inner, onDelete: c.OnDeleted, where: fmt.Sprintf("%s.%s %s", qualified, c.Column, c.Path.String())}
			if spec, ok := lookupKind(kind); ok && spec.Global {
				w.resolve = func(number int64) (string, bool, error) { return m.guid(kind, mapProjectOf(spec, 0, number), number) }
			} else {
				w.resolve = func(number int64) (string, bool, error) {
					if r.scope == nil {
						return "", false, nil
					}
					return m.guid(kind, *r.scope, number)
				}
			}
			out, changed, err := w.rewrite([]byte(r.doc))
			if err != nil {
				return nil, err
			}
			converted += w.Converted
			emptied += w.Emptied
			removedCount += w.Removed
			if w.DeleteRow {
				if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE ctid = $1::tid`, qualified), r.ctid); err != nil {
					return nil, err
				}
				continue
			}
			if changed {
				if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $1::jsonb WHERE ctid = $2::tid`, qualified, ident), string(out), r.ctid); err != nil {
					return nil, err
				}
			}
		}
	}
	return map[string]int64{"rows read": int64(rows), "ids converted": int64(converted), "set empty": int64(emptied), "removed": int64(removedCount)}, nil
}

const (
	digitsSQL = `'^[0-9]{1,19}$'`
	guidSQL   = `'^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'`
)

// rewriteText converts a text column: a number becomes the GUID as text, a GUID
// stays, and anything else needs the rewriter of Rules.Text.
func rewriteText(ctx context.Context, tx pgx.Tx, env *Env, qualified string, c *Column, sc sqlCtx) (map[string]int64, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	counts := map[string]int64{}
	number := fmt.Sprintf(`(CASE WHEN %s ~ %s THEN %s::bigint END)`, ident, digitsSQL, ident)
	isNumber := ident + ` ~ ` + digitsSQL
	if c.KindExpr != "" {
		// A row whose kind is NULL holds no id of an object.
		isNumber += ` AND ` + c.kindSQL() + ` IS NOT NULL`
	}
	cond := fmt.Sprintf(`%s AND %s IS NULL`, isNumber, c.guidSQL(sc, number))
	var orphans int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s`, qualified, cond)).Scan(&orphans); err != nil {
		return nil, err
	}
	if orphans > 0 {
		var statement string
		switch c.OnDeleted {
		case OnRemoveRow:
			statement, counts["rows removed"] = fmt.Sprintf(`DELETE FROM %s WHERE %s`, qualified, cond), orphans
		case OnSetEmpty, OnRemoveElement:
			empty, err := emptyText(ctx, tx, qualified, c.Column)
			if err != nil {
				return nil, err
			}
			statement, counts["set empty"] = fmt.Sprintf(`UPDATE %s SET %s = %s WHERE %s`, qualified, ident, empty, cond), orphans
		default:
			return nil, fmt.Errorf("%w: %s.%s holds numbers that name no object in %d rows, and the list says %q", ErrNumberLeft, qualified, c.Column, orphans, c.OnDeleted)
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, err
		}
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = %s::text WHERE %s`,
		qualified, ident, c.guidSQL(sc, number), isNumber))
	if err != nil {
		return nil, err
	}
	counts["numbers converted"] = tag.RowsAffected()

	// What is neither a number nor a GUID nor empty is a composed key.
	other := fmt.Sprintf(`%[1]s IS NOT NULL AND %[1]s <> '' AND %[1]s !~ %[2]s AND %[1]s !~ %[3]s`, ident, digitsSQL, guidSQL)
	var composed int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s`, qualified, other)).Scan(&composed); err != nil {
		return nil, err
	}
	if composed == 0 {
		return counts, nil
	}
	rewrite := env.Options.Rules.Text[c.Key()]
	scoped := env.Options.Rules.TextScoped[c.Key()]
	if rewrite == nil && scoped == nil && c.Kind == KindUser {
		// The text form of a person is "user:<number>" wherever the code writes one.
		rewrite = PrefixedIDRewriter("user:", KindUser)
	}
	if rewrite == nil && scoped == nil {
		return nil, fmt.Errorf("%s.%s, %d rows: %w", qualified, c.Column, composed, ErrComposedText)
	}
	m := newMemo(ctx, tx)
	// Only a rewriter that asks for it reads the project of the row.
	scopeExpr := "NULL::bigint"
	if scoped != nil {
		scopeExpr = "(" + c.scopeSQL(sc, "NULL::bigint") + ")::bigint"
	}
	// The rows are read in pages, so the size of the table does not matter.
	const cursor = "guid_text"
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DECLARE %s NO SCROLL CURSOR FOR SELECT ctid::text, %s, %s FROM %s WHERE %s`, cursor, ident, scopeExpr, qualified, other)); err != nil {
		return nil, fmt.Errorf("read %s.%s: %w", qualified, c.Column, err)
	}
	defer func() { _, _ = tx.Exec(context.WithoutCancel(ctx), "CLOSE "+cursor) }()
	type textRow struct {
		ctid, value string
		project     *int64
	}
	for {
		rows, err := tx.Query(ctx, "FETCH 500 FROM "+cursor)
		if err != nil {
			return nil, err
		}
		batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (textRow, error) {
			var v textRow
			err := r.Scan(&v.ctid, &v.value, &v.project)
			return v, err
		})
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			return counts, nil
		}
		for _, r := range batch {
			var next string
			if scoped != nil {
				var project int64
				if r.project != nil {
					project = *r.project
				}
				next, err = scoped(r.value, project, r.project != nil, m.guid)
			} else {
				next, err = rewrite(r.value, m.guid)
			}
			if errors.Is(err, ErrNoObject) {
				// The key names an object that is gone: the rule of the column decides.
				switch c.OnDeleted {
				case OnRemoveRow:
					if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE ctid = $1::tid`, qualified), r.ctid); err != nil {
						return nil, err
					}
					counts["rows removed"]++
				case OnSetEmpty, OnRemoveElement:
					empty, err := emptyText(ctx, tx, qualified, c.Column)
					if err != nil {
						return nil, err
					}
					if empty != "NULL" {
						// Keep the prefix of the key: "user:<empty GUID>" is a person that is gone.
						head := r.value[:strings.LastIndex(r.value, ":")+1]
						empty = "'" + strings.ReplaceAll(head, "'", "''") + NilGUID + "'"
					}
					if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = %s WHERE ctid = $1::tid`, qualified, ident, empty), r.ctid); err != nil {
						return nil, err
					}
					counts["set empty"]++
				default:
					return nil, fmt.Errorf("%w: %s.%s holds the key %q, which names an object that does not exist, and the list says %q", ErrNumberLeft, qualified, c.Column, r.value, c.OnDeleted)
				}
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", qualified, c.Column, err)
			}
			if next == r.value {
				continue
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $1 WHERE ctid = $2::tid`, qualified, ident), next, r.ctid); err != nil {
				return nil, err
			}
			counts["keys rewritten"]++
		}
	}
}

// emptyText is the SQL value that "no object" has in a text column: NULL, or
// the empty GUID where the column cannot be NULL (the number 0 of a column of
// numbers becomes the empty GUID in the same way).
func emptyText(ctx context.Context, tx pgx.Tx, qualified, column string) (string, error) {
	var notNull bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT attnotnull FROM pg_attribute WHERE attrelid = $1::regclass AND attname = $2 AND NOT attisdropped), false)`,
		qualified, column).Scan(&notNull); err != nil {
		return "", err
	}
	if notNull {
		return "'" + NilGUID + "'", nil
	}
	return "NULL", nil
}
