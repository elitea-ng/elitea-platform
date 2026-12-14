package auditexport

// Releasing a sink's hold through the owner functions of shared 0392
// (issue 3683, follow-up of issue 3673).
//
// The retention sweeps hold back the rows the slowest enabled sink has not
// received. Disabling or deleting a sink record, or deleting its positions,
// releases that hold. With separate database roles the app role has no
// DELETE on the positions or the sink records and no UPDATE of a record's
// enabled column: those writes go through owner functions that refuse
// unless this transaction wrote a security audit event about the sink
// (config.changed, resource audit_export_sink and the sink id). So every
// path that releases a hold writes its event first, in the same
// transaction, then calls the function:
//
//   - an administrator's or a project owner's disable or delete
//     (sinkstore.go);
//   - the removal of a deleted project's sinks (projectsink.go);
//   - the retiring of an operator sink no longer configured
//     (retireOperatorSinks, a "system:" principal);
//   - the release of a sink's signal positions when its signal switch
//     turns off (releaseSwitchedOffPositions, a "system:" principal).
//
// Enabling releases nothing and needs no record (audit_export_sink_enable).
// The positions of a deleted project's signal partition go through
// audit_export_release_gone_partitions, which checks itself that the
// partition's chain head is gone.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	// ActionSinkPositionsReleased is the event of a release of a sink's
	// positions that disables and deletes nothing: the signal switch turned
	// off (one stream), or an operator sink no longer configured that was
	// already disabled (every stream).
	ActionSinkPositionsReleased = "audit_export.sink.positions_released"

	// operatorSinkRetiredPrincipal is the actor of the retiring of an
	// operator sink the configuration no longer names.
	operatorSinkRetiredPrincipal = "system:operator_sink_retired"
	// signalSwitchPrincipal is the actor of the release of a sink's signal
	// positions when its signal switch turns off.
	signalSwitchPrincipal = "system:signal_export_switch"

	reasonOperatorSinkRetired = "operator_sink_retired"
	reasonPositionsReleased   = "positions_released:"
)

const (
	// enableSinksSQL enables the operator records of names ($1) that are
	// disabled (never an internal one).
	enableSinksSQL = `
SELECT elitea_runtime.audit_export_sink_enable(k.id)
  FROM elitea_runtime.audit_export_sinks AS k
 WHERE k.name = ANY($1::text[]) AND NOT k.enabled
   AND k.origin = 'operator' AND k.type <> 'internal'`
	// enableSinksByIDSQL enables one record by id ($1).
	enableSinksByIDSQL  = `SELECT elitea_runtime.audit_export_sink_enable($1::uuid)`
	disableSinkSQL      = `SELECT elitea_runtime.audit_export_sink_disable($1::uuid)`
	deleteSinkSQL       = `SELECT elitea_runtime.audit_export_sink_delete($1::uuid)`
	releasePositionsSQL = `SELECT elitea_runtime.audit_export_positions_release($1::uuid, $2::text)`

	// goneOperatorSinksSQL lists the operator records the configuration
	// ($1 names) no longer names, but the "decode" label ($2), that still
	// hold something: a record no dead letter names (it is deleted), or an
	// enabled record or one with positions (it is disabled and released).
	// A record that is already disabled, has no positions and is named by
	// dead letters is left alone, so a pass writes no event for it again.
	goneOperatorSinksSQL = `
SELECT k.id::text,
       EXISTS (SELECT 1 FROM elitea_runtime.audit_export_dead_letters d WHERE d.sink = k.name)
  FROM elitea_runtime.audit_export_sinks AS k
 WHERE k.origin = 'operator' AND k.name <> $2 AND NOT (k.name = ANY($1::text[]))
   AND (k.enabled
        OR EXISTS (SELECT 1 FROM elitea_runtime.audit_export_cursors c WHERE c.sink_id = k.id)
        OR NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_dead_letters d WHERE d.sink = k.name))
 ORDER BY k.name
   FOR UPDATE OF k`

	// sinkRowByIDSQL reads one record by id for its event.
	sinkRowByIDSQL = `SELECT ` + adminSinkColumns + `
  FROM elitea_runtime.audit_export_sinks WHERE id::text = $1`

	// switchedOffPositionsSQL lists the records of names ($2) with
	// positions on a stream ($1).
	switchedOffPositionsSQL = `
SELECT k.id::text
  FROM elitea_runtime.audit_export_sinks AS k
 WHERE k.name = ANY($2::text[])
   AND EXISTS (SELECT 1 FROM elitea_runtime.audit_export_cursors c WHERE c.sink_id = k.id AND c.stream = $1)
 ORDER BY k.name`
)

// releaseCall runs one of the owner functions and scans its answer.
func releaseCall[T any](ctx context.Context, tx pgx.Tx, sql string, args ...any) (T, error) {
	var out T
	err := tx.QueryRow(ctx, sql, args...).Scan(&out)
	return out, err
}

// retireOperatorSinks retires the operator records the configuration
// (names) no longer names, so a removed sink does not hold the retention
// sweep back forever. A record no dead letter names is deleted, and its
// positions with it. A record dead letters name is kept, disabled, with
// its positions released: the dead letters are operator evidence and keep
// naming a sink record; a later pass deletes it once no dead letter names
// it. Each retiring writes its config.changed event first (the system
// actor), in tx. It answers the records deleted, those disabled and the
// positions released.
func retireOperatorSinks(ctx context.Context, tx pgx.Tx, names []string) (deleted, disabled, released int64, err error) {
	rows, err := tx.Query(ctx, goneOperatorSinksSQL, names, DecodeSinkName)
	if err != nil {
		return 0, 0, 0, err
	}
	type gone struct {
		id    string
		named bool
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (gone, error) {
		var g gone
		return g, r.Scan(&g.id, &g.named)
	})
	if err != nil {
		return 0, 0, 0, err
	}
	for _, g := range list {
		row, err := scanSinkRow(tx.QueryRow(ctx, sinkRowByIDSQL, g.id))
		if err != nil {
			return 0, 0, 0, fmt.Errorf("read the sink record %s: %w", g.id, err)
		}
		before := row.state()
		if !g.named {
			if _, err := appendSinkWrite(ctx, tx, nil, sinkWrite{action: ActionSinkDeleted, before: &before,
				always: true, codes: []string{reasonOperatorSinkRetired}, system: operatorSinkRetiredPrincipal}); err != nil {
				return 0, 0, 0, err
			}
			ok, err := releaseCall[bool](ctx, tx, deleteSinkSQL, g.id)
			if err != nil {
				return 0, 0, 0, fmt.Errorf("delete the sink record %s: %w", row.Name, err)
			}
			if ok {
				deleted++
			}
			continue
		}
		// A record dead letters name is kept. An enabled one is disabled
		// (an event marked control_disabled:sink_disabled, which records the
		// release too); a disabled one only has its positions released (an
		// event with action positions_released).
		after := before
		after.Enabled = false
		action := ActionSinkChanged
		if !before.Enabled {
			action = ActionSinkPositionsReleased
		}
		if _, err := appendSinkWrite(ctx, tx, nil, sinkWrite{action: action, before: &before, after: &after,
			always: true, codes: []string{reasonOperatorSinkRetired}, system: operatorSinkRetiredPrincipal}); err != nil {
			return 0, 0, 0, err
		}
		if before.Enabled {
			ok, err := releaseCall[bool](ctx, tx, disableSinkSQL, g.id)
			if err != nil {
				return 0, 0, 0, fmt.Errorf("disable the sink record %s: %w", row.Name, err)
			}
			if ok {
				disabled++
			}
		}
		n, err := releaseCall[int64](ctx, tx, releasePositionsSQL, g.id, nil)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("release the positions of %s: %w", row.Name, err)
		}
		released += n
	}
	return deleted, disabled, released, nil
}

// releaseSwitchedOffPositions deletes the stream positions of the records
// of names (sinks whose signal switch turned off), each after its
// config.changed event (the system actor), in one transaction. It answers
// the positions released.
func releaseSwitchedOffPositions(ctx context.Context, db DB, stream string, names []string) (int64, error) {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	var released int64
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		released = 0
		rows, err := tx.Query(ctx, switchedOffPositionsSQL, stream, names)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			row, err := scanSinkRow(tx.QueryRow(ctx, sinkRowByIDSQL, id))
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read the sink record %s: %w", id, err)
			}
			state := row.state()
			if _, err := appendSinkWrite(ctx, tx, nil, sinkWrite{action: ActionSinkPositionsReleased, before: &state, after: &state,
				always: true, codes: []string{reasonPositionsReleased + stream}, system: signalSwitchPrincipal}); err != nil {
				return err
			}
			n, err := releaseCall[int64](ctx, tx, releasePositionsSQL, id, stream)
			if err != nil {
				return fmt.Errorf("release the %s positions of %s: %w", stream, row.Name, err)
			}
			released += n
		}
		return nil
	})
	return released, err
}
