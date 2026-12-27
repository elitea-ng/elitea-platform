package storage

import (
	"context"
	"errors"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// runtimeContextFieldConsoleAssistantGrant is the accept-list name of the
// console assistant's grant credential.
const runtimeContextFieldConsoleAssistantGrant = "console-assistant-grant"

// runtimeContextStageConsoleAssistant labels a grant that could not be issued.
const runtimeContextStageConsoleAssistant = "console_assistant_grant"

// ConsoleAssistantGrantIssuer issues the grant credential of the console
// assistant's turn (ADR-0064 section 4). It answers hidden=false for every
// project but the assistant's own, and then issues nothing.
type ConsoleAssistantGrantIssuer interface {
	IssueConsoleAssistantGrant(ctx context.Context, project objectids.ProjectID, executionID string, actor objectids.UserID) (credential string, hidden bool, err error)
}

// ErrConsoleAssistantNotIssued is the issuer's refusal of a turn that has no
// open panel (it matches assistantgrant.ErrNotIssued by the issuer's wrapping).
var ErrConsoleAssistantNotIssued = errors.New("storage: the console assistant grant is not issued")

// WithConsoleAssistantGrants lets the service serve the `console_assistant_grant`
// field of a turn of the assistant's hidden project. It is served over the same
// authenticated internal channel as the run token, only to a worker that lists
// the field, and the credential is never stored (its digest is). Without an
// issuer a run of the hidden project is refused.
func (s *EliteaClientTokenService) WithConsoleAssistantGrants(issuer ConsoleAssistantGrantIssuer) *EliteaClientTokenService {
	if s != nil {
		s.consoleGrants = issuer
	}
	return s
}

// resolveConsoleAssistant adds the grant to the value for a run of the hidden
// project, and refuses the redemption of such a run when the worker did not
// accept the field, when no panel is open for the turn, or when nothing can be
// issued. A run of any other project is untouched.
func (s *EliteaClientTokenService) resolveConsoleAssistant(
	ctx context.Context,
	claim ContentClaim,
	authorization RuntimeContextAuthorization,
	accept RuntimeContextAccept,
	value *EliteaClientTokenContext,
) error {
	if s.consoleGrants == nil {
		return nil
	}
	actor, parsed := objectids.Param[objectids.UserID](authorization.ActorID)
	if !parsed {
		return runtimeContextUnavailable(runtimeContextStageConsoleAssistant)
	}
	credential, hidden, err := s.consoleGrants.IssueConsoleAssistantGrant(ctx, authorization.ResourceProjectID, claim.ExecutionID, actor)
	if !hidden && err == nil {
		return nil
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if err != nil {
		if errors.Is(err, ErrConsoleAssistantNotIssued) {
			return ErrContentUnauthorized
		}
		slog.WarnContext(ctx, "the console assistant grant could not be issued",
			"execution_id", claim.ExecutionID, "stage", runtimeContextStageConsoleAssistant)
		return runtimeContextUnavailable(runtimeContextStageConsoleAssistant)
	}
	if !accept.ConsoleAssistantGrant {
		// A worker that cannot carry the grant cannot run the turn.
		return ErrContentUnauthorized
	}
	value.ConsoleAssistantGrant = credential
	return nil
}
