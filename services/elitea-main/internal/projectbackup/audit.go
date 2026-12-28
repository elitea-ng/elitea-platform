package projectbackup

import (
	"context"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// AuditAppender is the part of the security audit appender that is used here.
type AuditAppender interface {
	AppendRecord(ctx context.Context, tx pgx.Tx, e securityaudit.SecurityEvent) (securityaudit.Record, error)
}

// ChainAuditor writes backup and restore events to the security audit chain of
// the project. The detail holds fixed codes, ids and counts: the caller never
// passes a value of the archive, a name of a secret or a passphrase.
type ChainAuditor struct {
	pool     *pgxpool.Pool
	appender AuditAppender
}

// NewChainAuditor builds the auditor on a pool.
func NewChainAuditor(pool *pgxpool.Pool) (*ChainAuditor, error) {
	appender, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, err
	}
	return &ChainAuditor{pool: pool, appender: appender}, nil
}

// Event appends one event in its own transaction. A failure is returned: the
// download route refuses to send a byte when this fails.
func (a *ChainAuditor) Event(ctx context.Context, project, person, event string, detail map[string]any) error {
	parsed, err := uuid.Parse(project)
	if err != nil {
		return fmt.Errorf("projectbackup: audit: the project id is not valid")
	}
	reasons := make([]string, 0, len(detail))
	for key, value := range detail {
		reasons = append(reasons, fmt.Sprintf("%s:%v", key, value))
	}
	sort.Strings(reasons)
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = a.appender.AppendRecord(ctx, tx, securityaudit.SecurityEvent{
		Type: securityaudit.TypeConfigChanged, Action: event, Effect: securityaudit.EffectAllow,
		Reasons: reasons, PrincipalRef: person, ResourceType: "project_backup", ResourceID: "project_backup:" + project,
	}.InProject(parsed))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
