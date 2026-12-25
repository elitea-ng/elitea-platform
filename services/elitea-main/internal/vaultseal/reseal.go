package vaultseal

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Key types a Table's primary key may have.
const (
	KeyUUID  = "uuid"
	KeyText  = "text"
	KeyBytea = "bytea"
)

// DB is what the re-seal and the census need from a pool.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Batch is the outcome of one re-seal transaction of one table.
type Batch struct {
	Table string
	// Resealed counts envelopes moved to the active kid.
	Resealed int
	// Failed counts envelopes that did not open (an unknown kid, or bytes
	// that do not match their row). They are left as they are.
	Failed int
}

// ResealOptions bound one ResealTable call.
type ResealOptions struct {
	// BatchSize is the rows locked per transaction; 0 means 100.
	BatchSize int
	// MaxRows stops after this many rows were examined; 0 means no bound.
	MaxRows int
	// OnBatch runs inside the transaction of each batch that re-sealed a
	// row, after its updates and before its commit, so the batch's evidence
	// commits with it. A batch whose rows only failed changed nothing and
	// does not call it. An error
	// rolls the batch back and stops the call.
	OnBatch func(ctx context.Context, tx pgx.Tx, batch Batch) error
}

// Totals is the sum of a ResealTable call's batches.
type Totals struct {
	Examined int
	Resealed int
	Failed   int
}

// ResealTable moves every live envelope of table that is not on sealer's
// active kid to it, in batches of rows locked with FOR UPDATE SKIP LOCKED,
// walking the table once in primary key order. A row another transaction
// holds is skipped and is picked up by the next call; a writer always seals
// under the active kid, so repeated calls converge. A second call after a
// complete one changes nothing.
func ResealTable(ctx context.Context, db DB, sealer *Sealer, table Table, opts ResealOptions) (Totals, error) {
	var totals Totals
	if err := table.Validate(); err != nil {
		return totals, err
	}
	if sealer == nil || sealer.Label() != table.Label {
		return totals, fmt.Errorf("vaultseal: table %q needs the sealer of its own label", table.Name)
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	selectSQL, updateSQL := resealStatements(table)
	var last any
	first := true
	for {
		if err := ctx.Err(); err != nil {
			return totals, err
		}
		limit := batchSize
		if opts.MaxRows > 0 {
			if totals.Examined >= opts.MaxRows {
				return totals, nil
			}
			limit = min(limit, opts.MaxRows-totals.Examined)
		}
		examined, next, batch, err := resealBatch(ctx, db, sealer, table, opts, selectSQL, updateSQL, first, last, limit)
		if err != nil {
			return totals, err
		}
		totals.Examined += examined
		totals.Resealed += batch.Resealed
		totals.Failed += batch.Failed
		if examined < limit {
			return totals, nil
		}
		first, last = false, next
	}
}

func resealBatch(ctx context.Context, db DB, sealer *Sealer, table Table, opts ResealOptions,
	selectSQL, updateSQL string, first bool, last any, limit int,
) (examined int, next any, batch Batch, err error) {
	batch.Table = table.Name
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, nil, batch, fmt.Errorf("vaultseal: %s: begin: %w", table.Name, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	type update struct {
		key     any
		columns [][]byte
	}
	var updates []update
	rows, err := tx.Query(ctx, selectSQL, first, last, sealer.ActiveKeyID(), limit)
	if err != nil {
		return 0, nil, batch, fmt.Errorf("vaultseal: %s: select: %w", table.Name, err)
	}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			rows.Close()
			return 0, nil, batch, fmt.Errorf("vaultseal: %s: scan: %w", table.Name, err)
		}
		examined++
		next = values[0]
		fields := values[1 : 1+len(table.Fields)]
		envelopes := values[1+len(table.Fields):]
		u := update{key: values[0], columns: make([][]byte, len(table.Columns))}
		changed := false
		for i, column := range table.Columns {
			envelope, _ := envelopes[i].([]byte)
			u.columns[i] = envelope
			if envelope == nil || KeyID(envelope) == sealer.ActiveKeyID() {
				continue
			}
			aad, err := table.AAD(column, fields)
			if err != nil {
				batch.Failed++
				continue
			}
			resealed, moved, err := sealer.Reseal(envelope, aad)
			if err != nil {
				batch.Failed++
				continue
			}
			if moved {
				u.columns[i], changed = resealed, true
				batch.Resealed++
			}
		}
		if changed {
			updates = append(updates, u)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, nil, batch, fmt.Errorf("vaultseal: %s: select: %w", table.Name, err)
	}
	for _, u := range updates {
		args := make([]any, 0, 1+len(u.columns))
		args = append(args, u.key)
		for _, c := range u.columns {
			args = append(args, c)
		}
		if table.KeyIDColumn != "" {
			args = append(args, sealer.ActiveKeyID())
		}
		if _, err := tx.Exec(ctx, updateSQL, args...); err != nil {
			return 0, nil, batch, fmt.Errorf("vaultseal: %s: update: %w", table.Name, err)
		}
	}
	if opts.OnBatch != nil && batch.Resealed > 0 {
		if err := opts.OnBatch(ctx, tx, batch); err != nil {
			return 0, nil, batch, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, batch, fmt.Errorf("vaultseal: %s: commit: %w", table.Name, err)
	}
	return examined, next, batch, nil
}

// keyExpr is the key as it is selected and compared: a uuid as its text,
// which orders the same way.
func keyExpr(table Table) string {
	if table.KeyType == KeyUUID {
		return table.Key + "::text"
	}
	return table.Key
}

func resealStatements(table Table) (selectSQL, updateSQL string) {
	var notActive []string
	for _, column := range table.Columns {
		notActive = append(notActive, fmt.Sprintf("(%s IS NOT NULL AND %s <> $3)", column, KeyIDSQL(column)))
	}
	live := "true"
	if table.Live != "" {
		live = table.Live
	}
	selected := append([]string{keyExpr(table)}, table.Fields...)
	selected = append(selected, table.Columns...)
	selectSQL = fmt.Sprintf(`SELECT %s FROM %s
WHERE (%s) AND ($1 OR %s > $2) AND (%s)
ORDER BY %s
LIMIT $4
FOR UPDATE SKIP LOCKED`,
		strings.Join(selected, ", "), table.Relation, live, keyExpr(table), strings.Join(notActive, " OR "), keyExpr(table))
	var sets []string
	for i, column := range table.Columns {
		sets = append(sets, fmt.Sprintf("%s = $%d", column, i+2))
	}
	if table.KeyIDColumn != "" {
		sets = append(sets, fmt.Sprintf("%s = $%d", table.KeyIDColumn, len(table.Columns)+2))
	}
	cast := ""
	if table.KeyType == KeyUUID {
		cast = "::uuid"
	}
	updateSQL = fmt.Sprintf(`UPDATE %s SET %s WHERE %s = $1%s`,
		table.Relation, strings.Join(sets, ", "), table.Key, cast)
	return selectSQL, updateSQL
}

// Count is the live envelopes of one table column under one kid.
type Count struct {
	Table  string
	Column string
	KeyID  string
	Rows   int64
}

// CensusTable counts table's live envelopes per column and kid. A table
// that does not exist (a database older than the store) counts nothing.
func CensusTable(ctx context.Context, db DB, table Table) ([]Count, error) {
	if err := table.Validate(); err != nil {
		return nil, err
	}
	live := "true"
	if table.Live != "" {
		live = table.Live
	}
	var parts []string
	for _, column := range table.Columns {
		parts = append(parts, fmt.Sprintf(`SELECT '%s'::text, %s, count(*) FROM %s WHERE (%s) AND %s IS NOT NULL GROUP BY 2`,
			column, KeyIDSQL(column), table.Relation, live, column))
	}
	rows, err := db.Query(ctx, strings.Join(parts, " UNION ALL ")+" ORDER BY 1, 2")
	if missingRelation(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("vaultseal: %s: census: %w", table.Name, err)
	}
	defer rows.Close()
	var out []Count
	for rows.Next() {
		c := Count{Table: table.Name}
		if err := rows.Scan(&c.Column, &c.KeyID, &c.Rows); err != nil {
			return nil, fmt.Errorf("vaultseal: %s: census: %w", table.Name, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); missingRelation(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("vaultseal: %s: census: %w", table.Name, err)
	}
	return out, nil
}

// missingRelation reports a table or schema that does not exist.
func missingRelation(err error) bool {
	if err == nil {
		return false
	}
	var coded interface{ SQLState() string }
	if errors.As(err, &coded) {
		switch coded.SQLState() {
		case "42P01", "3F000":
			return true
		}
	}
	return false
}
