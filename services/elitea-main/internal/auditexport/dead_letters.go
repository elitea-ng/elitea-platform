package auditexport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Execer is the slice of a pgx.Tx DeleteUserDeadLetters uses.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// deleteUserDeadLettersSQL deletes the dead letters whose stored envelope
// names one of the accounts $1 (ADR-0058 decision 7, issue 2483): the actor
// or a `user` target by id, the principal reference user:<id> anywhere in
// the envelope (an actor chain, a security record's principal, the stored
// form of an undecodable record), or the account's e-mail address anywhere
// in its text, compared without case. A dead letter written before the switch
// to GUIDs names the account by its old number, which is its seq. The accounts must still exist: the
// statement reads their e-mail addresses.
const deleteUserDeadLettersSQL = `
WITH person AS (
    SELECT a.id::text AS id, a.seq::text AS number, nullif(lower(btrim(a.email)), '') AS email
      FROM public.auth_core__user AS a
     WHERE a.id = ANY($1::uuid[])
), letter AS (
    -- One scan of the table, each envelope's text lowered once, matched
    -- against every deleted account.
    SELECT d.id, d.event, lower(d.event::text) AS text
      FROM elitea_runtime.audit_export_dead_letters AS d
     WHERE EXISTS (SELECT 1 FROM person)
), named AS (
    SELECT DISTINCT l.id
      FROM letter AS l
      JOIN person AS p
        ON (l.event #>> '{actor,type}' = 'user' AND l.event #>> '{actor,id}' IN (p.id, p.number))
        OR (l.event #>> '{target,type}' = 'user' AND l.event #>> '{target,id}' IN (p.id, p.number))
        OR strpos(l.text, '"user:' || p.id || '"') > 0
        OR strpos(l.text, '"user:' || p.number || '"') > 0
        OR (p.email IS NOT NULL AND strpos(l.text, p.email) > 0)
)
DELETE FROM elitea_runtime.audit_export_dead_letters AS d USING named WHERE d.id = named.id`

// DeleteUserDeadLetters deletes, in the caller's transaction, the export dead
// letters that name the accounts being deleted, so a refused copy of an event
// keeps no personal data of a deleted person (issue 2483). Call it before the
// accounts' rows are deleted, in the same transaction: an error must roll the
// account delete back, and a rolled-back delete keeps the dead letters.
//
// The dead letter is a delivery record, not the evidence: the event stays in
// its source table, where a legal hold keeps it, so a hold does not defer
// this delete. It returns how many dead letters it deleted.
func DeleteUserDeadLetters(ctx context.Context, tx Execer, userIDs []objectids.UserID) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	// Every deployment has the table (shared 0196); a database built from
	// part of the history (unit fixtures) may not, and then has nothing to
	// delete.
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.audit_export_dead_letters') IS NOT NULL`).Scan(&present); err != nil {
		return 0, fmt.Errorf("delete the dead letters of deleted users: %w", err)
	}
	if !present {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, deleteUserDeadLettersSQL, userIDs)
	if err != nil {
		return 0, fmt.Errorf("delete the dead letters of deleted users: %w", err)
	}
	return tag.RowsAffected(), nil
}
