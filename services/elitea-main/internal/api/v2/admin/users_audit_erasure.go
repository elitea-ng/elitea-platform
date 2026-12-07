package admin

// The account delete's Audit Trail erasure step (ADR-0058 decision 7, story
// E11.1c, issue 2710; shared migration 0345). See internal/audit/erasure.go.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// auditErasureTx is the part of a pgx.Tx the step uses.
type auditErasureTx interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// eraseAuditEmails reads each deleted account's email (the account row is
// still there) and erases it from the audit rows in one scan of the table,
// in the delete's transaction. A person an active `user` legal hold names is
// recorded as pending instead (audit.PeopleErasure.Deferred). An id with no
// account still has its own rows erased by id.
func eraseAuditEmails(ctx context.Context, tx auditErasureTx, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	emails := make(map[int64]string, len(ids))
	rows, err := tx.Query(ctx,
		`SELECT id, coalesce(email, '') FROM public.auth_core__user WHERE id = ANY($1::int[])`, ids)
	if err != nil {
		return fmt.Errorf("read the deleted accounts' email: %w", err)
	}
	for rows.Next() {
		var (
			id    int64
			email string
		)
		if err := rows.Scan(&id, &email); err != nil {
			rows.Close()
			return fmt.Errorf("scan a deleted account's email: %w", err)
		}
		emails[id] = email
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the deleted accounts' email: %w", err)
	}
	people := make([]audit.Person, 0, len(ids))
	for _, id := range ids {
		people = append(people, audit.Person{UserID: int64(id), Email: emails[int64(id)]})
	}
	_, err = audit.ErasePeople(ctx, tx, people)
	return err
}
