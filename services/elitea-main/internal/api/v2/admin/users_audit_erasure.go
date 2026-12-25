package admin

// The account delete's Audit Trail erasure step (ADR-0058 decision 7, story
// E11.1c, issue 2710; shared migration 0345). See internal/audit/erasure.go.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// auditErasureTx is the part of a pgx.Tx the step uses.
type auditErasureTx interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// auditErasurePeople reads each account's email while the account row is
// still there, for eraseAuditEmails after the delete. An id with no account
// gets an empty email: its own rows are still erased by id.
func auditErasurePeople(ctx context.Context, tx auditErasureTx, ids []objectids.UserID) ([]audit.Person, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	emails := make(map[objectids.UserID]string, len(ids))
	rows, err := tx.Query(ctx,
		`SELECT id, coalesce(email, '') FROM public.auth_core__user WHERE id = ANY($1::uuid[])`, objectids.PGs(ids))
	if err != nil {
		return nil, fmt.Errorf("read the deleted accounts' email: %w", err)
	}
	for rows.Next() {
		var (
			id    objectids.UserID
			email string
		)
		if err := rows.Scan(&id, &email); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a deleted account's email: %w", err)
		}
		emails[id] = email
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the deleted accounts' email: %w", err)
	}
	people := make([]audit.Person, 0, len(ids))
	for _, id := range ids {
		people = append(people, audit.Person{UserID: id, Email: emails[id]})
	}
	return people, nil
}

// eraseAuditEmails erases the people's email from the audit rows in one scan
// of the table, in the delete's transaction, AFTER the account rows are
// deleted: shared 0389 refuses the erasure of an account that still exists
// (issue 3579), so the erasure can only follow a delete. A person an active
// `user` legal hold names is recorded as pending instead
// (audit.PeopleErasure.Deferred).
func eraseAuditEmails(ctx context.Context, tx auditErasureTx, people []audit.Person) error {
	if len(people) == 0 {
		return nil
	}
	_, err := audit.ErasePeople(ctx, tx, people)
	return err
}
