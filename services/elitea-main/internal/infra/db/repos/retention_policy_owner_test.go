package repos

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

type ownerStub struct{}

func (ownerStub) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("not used") }

// TestTheOwnerOnlyAnswerIsForTheAppPoolAlone: the 409 that says "no owner
// connection" is given only when the write ran on the app pool. A refusal
// on the owner capability keeps the database's error (issue 3579 review).
func TestTheOwnerOnlyAnswerIsForTheAppPoolAlone(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("retention: store platform policy: %w", &pgconn.PgError{Code: "42501"})
	appOnly := &RetentionPolicyRepo{}
	if got := appOnly.auditPolicyRefused(retention.ClassAdminAudit, refused); !errors.Is(got, errAuditPolicyOwnerOnly) {
		t.Errorf("app pool, admin_audit refused: %v; want the owner-only answer", got)
	}
	if got := appOnly.auditPolicyRefused(retention.ClassConversation, refused); got != nil {
		t.Errorf("app pool, another class: %v; want the database error kept", got)
	}
	withOwner := (&RetentionPolicyRepo{}).WithAuditPolicyOwner(ownerStub{})
	if got := withOwner.auditPolicyRefused(retention.ClassAdminAudit, refused); got != nil {
		t.Errorf("owner capability, refused: %v; want the database error kept", got)
	}
	if got := appOnly.auditPolicyRefused(retention.ClassAdminAudit, errors.New("other")); got != nil {
		t.Errorf("another error: %v; want it kept", got)
	}
}
