package assistantgrant

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
)

// ErrNotIssued is every refusal to issue at a redemption: no turn of a panel
// runs in the execution, the panel is closed or ran out, or the grant of the
// turn was revoked. It names nothing more.
var ErrNotIssued = errors.New("assistantgrant: no grant is issued for this run")

// RunIssuer issues the credential of the console assistant's turn when the
// worker redeems the run's context (the redemption travels over the internal
// gRPC channel, mTLS). It issues only for the hidden project.
type RunIssuer struct{ Pool *pgxpool.Pool }

// IssueConsoleAssistantGrant answers the credential for the turn that runs in
// the execution, and whether the project is the hidden one at all (false means
// the run is any other project's and nothing was issued). A re-claimed turn
// gets a new credential in the same transaction that retires the old one.
func (r RunIssuer) IssueConsoleAssistantGrant(
	ctx context.Context, project objectids.ProjectID, executionID string, actor objectids.UserID,
) (string, bool, error) {
	if r.Pool == nil {
		return "", false, errors.New("assistantgrant: no database to issue from")
	}
	hidden, err := assistantproject.IsHidden(ctx, r.Pool, project)
	if err != nil || !hidden {
		return "", false, err
	}
	var credential string
	err = pgx.BeginFunc(ctx, r.Pool, func(tx pgx.Tx) error {
		var issueErr error
		credential, _, issueErr = IssueForExecution(ctx, tx, executionID, actor)
		return issueErr
	})
	switch {
	case errors.Is(err, ErrNoTurn), errors.Is(err, ErrPanelClosed), errors.Is(err, ErrInvalid):
		return "", true, ErrNotIssued
	case err != nil:
		return "", true, fmt.Errorf("assistantgrant: issue at redemption: %w", err)
	}
	return credential, true, nil
}
