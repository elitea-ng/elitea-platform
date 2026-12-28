package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// ErrSecretDoesNotOpen stops the switch: a stored secret opens neither with the
// form it was sealed with before the switch nor with the form after it. The
// error names the table and the row, never the value.
var ErrSecretDoesNotOpen = errors.New("guidswitch: a sealed secret does not open")

// ErrSealFormMissing stops the switch: a table holds sealed secrets that name an
// id that moves, and no form is known to seal them again for the GUID. Leaving
// them would strand every one of them.
var ErrSealFormMissing = errors.New("guidswitch: a table holds sealed secrets that name a moving id, and no step seals them again")

// SealerSource gives the sealer of a derivation label, built from the vault key
// ring. The command builds it; a test builds its own.
type SealerSource func(label string) (*vaultseal.Sealer, error)

// SealTarget is one table of sealed secrets whose additional data names ids that
// move to GUIDs.
type SealTarget struct {
	// Table is the store's own description. Its AAD builds the additional data
	// of the old form from the row, with the numbers of the objects.
	Table vaultseal.Table
	// Moving says which fields of Table.Fields hold an id that moves, by position.
	// The value is the kind of the object (KindProject, KindToolkit, ...). The
	// field is read as text, which is the GUID after the conversion.
	Moving map[int]string
	// New builds the additional data of the form after the switch. Its fields
	// are the same as the ones of Table.AAD, with the moving ones as GUID text.
	New func(column string, fields []any) ([]byte, error)
}

// AwaitingForm is a table of sealed secrets that names a moving id and has no
// SealTarget yet. The step stops when such a table holds a secret.
type AwaitingForm struct {
	Table vaultseal.Table
	// Reason says which story defines the form after the switch.
	Reason string
}

// SecretsStep seals the stored secrets again with the additional data of the
// GUIDs (ADR-0068, story 18). It runs after the conversion, while the map of
// numbers to GUIDs still exists.
//
// One unit is one table, and a unit is one transaction that also records
// itself. The rows are locked with FOR UPDATE, so no server writes beside it.
// Each envelope is tried first with the new form: one that opens is already
// done and is left as it is, so a step that runs twice changes nothing the
// second time. One that opens with the old form is opened and sealed again
// under the active key id. One that opens with neither stops the switch
// without a change to any row of its table, and the error names the table and
// the key. A killed command leaves the table either wholly as it was or wholly
// done, and every envelope opens in both cases with the form that matches its
// state. No value, plaintext or key is written to a log or to the detail.
type SecretsStep struct {
	Sealers SealerSource
	Targets []SealTarget
	// Awaiting lists the tables that no target covers yet.
	Awaiting []AwaitingForm
}

// Name implements Step.
func (SecretsStep) Name() string { return "seal" }

// Units implements Step.
func (s SecretsStep) Units(_ context.Context, env *Env) ([]Unit, error) {
	var units []Unit
	for _, target := range s.Targets {
		if err := validateTarget(target); err != nil {
			return nil, err
		}
		units = append(units, Unit{Key: "seal:" + target.Table.Name, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return s.sealTable(ctx, tx, target)
		}})
	}
	for _, awaiting := range s.Awaiting {
		units = append(units, Unit{Key: "await:" + awaiting.Table.Name, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return refuseWhileAnySecret(ctx, tx, awaiting)
		}})
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Key < units[j].Key })
	return units, nil
}

func validateTarget(t SealTarget) error {
	if err := t.Table.Validate(); err != nil {
		return err
	}
	if t.New == nil || len(t.Moving) == 0 {
		return fmt.Errorf("guidswitch: the seal target %q needs the form after the switch and the fields that move", t.Table.Name)
	}
	for i := range t.Moving {
		if i < 0 || i >= len(t.Table.Fields) {
			return fmt.Errorf("guidswitch: the seal target %q names the field %d, which does not exist", t.Table.Name, i)
		}
	}
	return nil
}

// rowQuerier is what a pool and a transaction both give.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CheckAwaiting names the tables that hold a live secret and have no seal form
// yet. The command asks it before the first change, in the check and in the
// confirmed run, so a database that the switch cannot finish is refused while
// it is still all numbers. The unit of the step stays as a second guard.
func CheckAwaiting(ctx context.Context, db rowQuerier, awaiting []AwaitingForm) error {
	var problems []error
	for _, a := range awaiting {
		if _, err := refuseWhileAnySecret(ctx, db, a); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

// refuseWhileAnySecret stops the switch when a table that has no form yet holds
// a secret. An empty table, or one that does not exist, is fine.
func refuseWhileAnySecret(ctx context.Context, tx rowQuerier, a AwaitingForm) (map[string]any, error) {
	if err := a.Table.Validate(); err != nil {
		return nil, err
	}
	exists, err := tableExists(ctx, tx, a.Table.Relation)
	if err != nil || !exists {
		return map[string]any{"rows": 0}, err
	}
	var parts []string
	for _, column := range a.Table.Columns {
		parts = append(parts, column+` IS NOT NULL`)
	}
	live := "true"
	if a.Table.Live != "" {
		live = a.Table.Live
	}
	var rows int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE (%s) AND (%s)`, a.Table.Relation, live, strings.Join(parts, " OR "))).Scan(&rows); err != nil {
		return nil, err
	}
	if rows > 0 {
		return nil, fmt.Errorf("%w: %s holds %d live rows (%s)", ErrSealFormMissing, a.Table.Name, rows, a.Reason)
	}
	return map[string]any{"rows": 0}, nil
}

type sealRow struct {
	key     any
	keyText string
	// live is the store's own test of a row that still matters. A row that is
	// not live is sealed again when it opens, and left as it is when it does not.
	live bool
	// next are the fields as the new form reads them: a moving one is GUID text.
	next    []any
	columns [][]byte
}

// sealPageRows is how many rows one read of a table holds. A table of sealed
// secrets can be very large, so the step reads it by key in pages and keeps
// only one page in memory. The pages are still one transaction, so a kill
// leaves the table wholly old or wholly new.
const sealPageRows = 500

func (s SecretsStep) sealTable(ctx context.Context, tx pgx.Tx, t SealTarget) (map[string]any, error) {
	detail := map[string]any{"rows": 0, "sealed again": 0, "already done": 0, "not live and left": 0}
	if exists, err := tableExists(ctx, tx, t.Table.Relation); err != nil || !exists {
		return detail, err
	}
	var (
		sealer *vaultseal.Sealer
		after  any
		paged  bool
		memo   = map[string]int64{}
		update = sealUpdate(t)
	)
	for {
		batch, err := readSealPage(ctx, tx, t, after, paged, true, true)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			// No secret in the table (or no more): no key is needed for nothing.
			return detail, nil
		}
		if sealer == nil {
			sealer, err = s.sealerFor(t)
			if err != nil {
				return nil, err
			}
		}
		for _, row := range batch {
			changed, err := s.sealRowAgain(ctx, tx, t, sealer, row, memo, detail)
			if err != nil {
				return nil, err
			}
			if !changed {
				continue
			}
			args := []any{row.key}
			for _, c := range row.columns {
				args = append(args, c)
			}
			if _, err := tx.Exec(ctx, update, args...); err != nil {
				return nil, fmt.Errorf("guidswitch: write %s, row %s: %w", t.Table.Name, row.keyText, err)
			}
		}
		after, paged = batch[len(batch)-1].key, true
		if len(batch) < sealPageRows {
			return detail, nil
		}
	}
}

func (s SecretsStep) sealerFor(t SealTarget) (*vaultseal.Sealer, error) {
	sealer, err := s.Sealers(t.Table.Label)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: the sealer of %s: %w", t.Table.Name, err)
	}
	if sealer == nil || sealer.Label() != t.Table.Label {
		return nil, fmt.Errorf("guidswitch: %s needs the sealer of its own label", t.Table.Name)
	}
	return sealer, nil
}

// pageQuerier is what a pool and a transaction both give.
type pageQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// readSealPage reads one page of rows that hold an envelope, after the key of
// the last row of the page before (paged says there was one). lock takes the
// rows for update; movedAsText reads a moving field as the text of its GUID
// (after the conversion), and else as it is (a number, before it).
func readSealPage(ctx context.Context, db pageQuerier, t SealTarget, after any, paged, lock, movedAsText bool) ([]sealRow, error) {
	rows, err := db.Query(ctx, sealSelect(t, paged, lock, movedAsText), pageArgs(after, paged)...)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read %s: %w", t.Table.Name, err)
	}
	defer rows.Close()
	var batch []sealRow
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, fmt.Errorf("guidswitch: read %s: %w", t.Table.Name, err)
		}
		row := sealRow{key: values[0], keyText: fmt.Sprint(values[1])}
		row.live, _ = values[2].(bool)
		row.next = append([]any(nil), values[3:3+len(t.Table.Fields)]...)
		for _, v := range values[3+len(t.Table.Fields):] {
			envelope, _ := v.([]byte)
			row.columns = append(row.columns, envelope)
		}
		batch = append(batch, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("guidswitch: read %s: %w", t.Table.Name, err)
	}
	return batch, nil
}

func pageArgs(after any, paged bool) []any {
	if !paged {
		return nil
	}
	return []any{after}
}

// sealRowAgain seals the envelopes of one row again and reports whether the row
// changed (its columns then hold the new envelopes).
func (s SecretsStep) sealRowAgain(ctx context.Context, tx pgx.Tx, t SealTarget, sealer *vaultseal.Sealer, row sealRow, memo map[string]int64, detail map[string]any) (bool, error) {
	detail["rows"] = detail["rows"].(int) + 1
	left := func() { detail["not live and left"] = detail["not live and left"].(int) + 1 }
	oldFields, err := s.oldFields(ctx, tx, t, row, memo)
	if err != nil {
		if !row.live {
			left()
			return false, nil
		}
		return false, err
	}
	moved := false
	for i, column := range t.Table.Columns {
		envelope := row.columns[i]
		if envelope == nil {
			continue
		}
		// A row that is not live (revoked, expired) is the store's to prune.
		// It is sealed again when it opens, and left as it is when it does
		// not, so that it can never stop the switch.
		newAAD, err := t.New(column, row.next)
		if err != nil {
			if !row.live {
				left()
				continue
			}
			return false, fmt.Errorf("guidswitch: %s, row %s: the form after the switch cannot be built: %w", t.Table.Name, row.keyText, err)
		}
		if plain, err := sealer.Open(envelope, newAAD); err == nil {
			clear(plain)
			detail["already done"] = detail["already done"].(int) + 1
			continue
		}
		oldAAD, err := t.Table.AAD(column, oldFields)
		if err != nil {
			if !row.live {
				left()
				continue
			}
			return false, fmt.Errorf("guidswitch: %s, row %s: the old form cannot be built: %w", t.Table.Name, row.keyText, err)
		}
		plain, err := sealer.Open(envelope, oldAAD)
		if err != nil {
			if !row.live {
				left()
				continue
			}
			return false, fmt.Errorf("%w: %s, column %s, row %s", ErrSecretDoesNotOpen, t.Table.Name, column, row.keyText)
		}
		row.columns[i] = sealer.Seal(plain, newAAD)
		clear(plain)
		moved = true
		detail["sealed again"] = detail["sealed again"].(int) + 1
	}
	return moved, nil
}

// nilGUIDText is the nil GUID as the text of a read column.
const nilGUIDText = "00000000-0000-0000-0000-000000000000"

// oldFields gives the fields of the old form: a moving field is the number that
// the map has for its GUID.
func (s SecretsStep) oldFields(ctx context.Context, tx pgx.Tx, t SealTarget, row sealRow, memo map[string]int64) ([]any, error) {
	out := append([]any(nil), row.next...)
	for i, kind := range t.Moving {
		guid, _ := row.next[i].(string)
		if guid == "" {
			continue
		}
		if guid == nilGUIDText {
			// A column that could not hold NULL turned the number 0 ("no object")
			// into the nil GUID; the map has no row for it, and the old form
			// named 0.
			out[i] = int64(0)
			continue
		}
		cacheKey := kind + ":" + guid
		number, ok := memo[cacheKey]
		if !ok {
			err := tx.QueryRow(ctx, `SELECT old_id FROM elitea_switch.guid_map WHERE kind = $1 AND guid = $2::uuid`, kind, guid).Scan(&number)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, fmt.Errorf("%w: %s, row %s: the GUID in %s is not in the map of %s", ErrSecretDoesNotOpen, t.Table.Name, row.keyText, t.Table.Fields[i], kind)
			}
			if err != nil {
				return nil, err
			}
			memo[cacheKey] = number
		}
		out[i] = number
	}
	return out, nil
}

// sealSelect reads the key (as it is and as text), whether the row is live, the
// fields and the envelope columns of one page, in the order of the key. Every
// row that holds an envelope is read, live or not. A moving field is read as
// text when movedAsText (after the conversion it is a GUID).
func sealSelect(t SealTarget, paged, lock, movedAsText bool) string {
	live := "true"
	if t.Table.Live != "" {
		live = t.Table.Live
	}
	selected := []string{t.Table.Key, t.Table.Key + "::text", "COALESCE((" + live + "), false)"}
	for i, field := range t.Table.Fields {
		if _, moving := t.Moving[i]; moving && movedAsText {
			field = "(" + field + ")::text"
		}
		selected = append(selected, field)
	}
	selected = append(selected, t.Table.Columns...)
	var present []string
	for _, column := range t.Table.Columns {
		present = append(present, column+" IS NOT NULL")
	}
	where := "(" + strings.Join(present, " OR ") + ")"
	if paged {
		where += " AND " + t.Table.Key + " > $1"
	}
	query := fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT %d`,
		strings.Join(selected, ", "), t.Table.Relation, where, t.Table.Relation+"."+t.Table.Key, sealPageRows)
	if lock {
		query += " FOR UPDATE"
	}
	return query
}

func sealUpdate(t SealTarget) string {
	var sets []string
	for i, column := range t.Table.Columns {
		sets = append(sets, fmt.Sprintf("%s = $%d", column, i+2))
	}
	return fmt.Sprintf(`UPDATE %s SET %s WHERE %s = $1`, t.Table.Relation, strings.Join(sets, ", "), t.Table.Key)
}

// MovingFields gives the positions of the fields of a table that read a column
// that moves, as the list says. A field is a plain column, or an expression
// around one ("id::text", "coalesce(key_version, 0)"). The map is empty when
// the AAD of the table names no id that moves, so its secrets need no change.
func MovingFields(entries []Entry, table vaultseal.Table) map[int]string {
	moving := map[string]string{} // column -> kind
	for _, e := range entries {
		if e.Scope == ScopeShared && e.Table == table.Relation && e.Moves() && e.Path == "" {
			moving[e.Column] = e.Object
		}
	}
	out := map[int]string{}
	for i, field := range table.Fields {
		for column, kind := range moving {
			if fieldReads(field, column) {
				out[i] = kind
			}
		}
	}
	return out
}

// fieldReads reports that the SQL expression names the column as a whole word.
func fieldReads(expression, column string) bool {
	for start := 0; ; {
		at := strings.Index(expression[start:], column)
		if at < 0 {
			return false
		}
		from, to := start+at, start+at+len(column)
		before := from == 0 || !isWordByte(expression[from-1])
		after := to == len(expression) || !isWordByte(expression[to])
		if before && after {
			return true
		}
		start = to
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// AwaitingTables lists the tables of sealed secrets whose additional data names
// an id that moves and that no target covers. The reason says what is missing.
func AwaitingTables(entries []Entry, tables []vaultseal.Table, targets []SealTarget, reason string) []AwaitingForm {
	covered := map[string]bool{}
	for _, t := range targets {
		covered[t.Table.Name] = true
	}
	var out []AwaitingForm
	for _, table := range tables {
		// A table whose rows the switch deletes (ShortLivedTables) needs no form.
		if covered[table.Name] || IsShortLived(table.Relation) || len(MovingFields(entries, table)) == 0 {
			continue
		}
		out = append(out, AwaitingForm{Table: table, Reason: reason})
	}
	return out
}
