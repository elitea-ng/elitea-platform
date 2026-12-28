package assistantgrant

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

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
	hidden, err := isHiddenProject(ctx, r.Pool, project)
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

// The hidden project is made once and never changes its id, so the redemption
// of every other project's run does not ask the database each time: the id is
// kept per pool once it is known, and "there is none yet" is kept for a short
// time only.
type hiddenKnown struct {
	id    objectids.ProjectID
	found bool
	until time.Time
}

var hiddenCache sync.Map // *pgxpool.Pool -> hiddenKnown

const hiddenAbsentFor = 15 * time.Second

func isHiddenProject(ctx context.Context, pool *pgxpool.Pool, project objectids.ProjectID) (bool, error) {
	if v, ok := hiddenCache.Load(pool); ok {
		known := v.(hiddenKnown)
		if known.found {
			return known.id == project, nil
		}
		if time.Now().Before(known.until) {
			return false, nil
		}
	}
	id, found, err := assistantproject.Current(ctx, pool)
	if err != nil {
		return false, err
	}
	hiddenCache.Store(pool, hiddenKnown{id: id, found: found, until: time.Now().Add(hiddenAbsentFor)})
	return found && id == project, nil
}
