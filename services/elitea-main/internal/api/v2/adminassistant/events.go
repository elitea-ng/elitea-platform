package adminassistant

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	executionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/executions"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
)

// EventsPath is the path of the events of a turn below the console group. The
// generic execution events route refuses a person who is not a member of the
// project, and the hidden project has no members, so the turns of the
// assistant are read here and only here.
const EventsPath = "/assistant/turns/{projectID}/{executionID}/events"

// TurnEvents authorizes the event stream of a turn of the console assistant:
// the project is the hidden one, the credential is a browser session, the
// switches are on, and the turn is the caller's own (the person the turn was
// started for). Another administrator, however many permissions they hold, is
// refused.
type TurnEvents struct {
	Pool     *pgxpool.Pool
	Settings func(context.Context) agenticadmin.State
}

var _ executionapi.EventAuthorizer = TurnEvents{}

// AuthorizeExecutionEvents implements executionapi.EventAuthorizer. It is asked
// again at every poll of the stream, so a switch turned off or a session that
// ended closes the stream at the next one.
func (a TurnEvents) AuthorizeExecutionEvents(ctx context.Context, projectID, executionID string) error {
	err := a.authorize(ctx, projectID, executionID)
	if errors.Is(err, executionapi.ErrExecutionEventsForbidden) {
		// A person's own turn is read again at every poll; a refusal is a
		// signal only when a person is named.
		if principal, ok := auth.RuntimePrincipalFromContext(ctx); ok {
			if person, named := principal.OwningUserID(); named {
				emitRefusal(ctx, person, "events_refused")
			}
		}
	}
	return err
}

func (a TurnEvents) authorize(ctx context.Context, projectID, executionID string) error {
	principal, ok := auth.RuntimePrincipalFromContext(ctx)
	if !ok || a.Pool == nil || a.Settings == nil || executionID == "" || len(executionID) > 256 {
		return executionapi.ErrExecutionEventsForbidden
	}
	credential := principal.Credential()
	if (credential.Kind != auth.CredentialKindSession && credential.Kind != auth.CredentialKindForm) || credential.BrowserSessionRef <= 0 {
		return executionapi.ErrExecutionEventsForbidden
	}
	person, ok := principal.OwningUserID()
	if !ok {
		return executionapi.ErrExecutionEventsForbidden
	}
	if state := a.Settings(ctx); !state.Enabled || !state.AssistantEnabled || state.ForcedOff {
		return executionapi.ErrExecutionEventsForbidden
	}
	hidden, ready, err := assistantproject.ID(ctx, a.Pool)
	if err != nil || !ready || hidden.String() != projectID {
		return executionapi.ErrExecutionEventsForbidden
	}
	owner, found, err := assistantgrant.TurnOwner(ctx, a.Pool, executionID)
	if err != nil {
		return err
	}
	if !found || owner != person {
		return executionapi.ErrExecutionEventsForbidden
	}
	return nil
}
