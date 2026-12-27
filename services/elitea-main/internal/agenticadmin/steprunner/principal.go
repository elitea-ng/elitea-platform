package steprunner

import (
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ErrCredentialKind is returned for a credential kind that cannot run an
// administration step.
var ErrCredentialKind = errors.New("steprunner: this credential kind cannot run an administration step")

// Person is who a step runs for, with the credential it runs under. The
// runner never trusts a bare person id: it builds the auth.User from these
// fields, so the principal carries the credential kind that the permission
// resolver and the admission function decide on.
type Person struct {
	UserID objectids.UserID
	Email  string
	// Kind is `mcp` (an external client), `run` (the assistant's reads and
	// plans) or `session` / `form` (an apply from the console).
	Kind auth.CredentialKind
	// TokenID is the token row of an `mcp` or `run` credential.
	TokenID string
	// ClientID is the registered native client of an `mcp` credential.
	ClientID string
	// Scopes are the scopes granted to an `mcp` credential.
	Scopes []string
	// BrowserSessionRef is the server-side browser session of a `session` or
	// `form` credential.
	BrowserSessionRef int64
	// AssistantGrant is the execution grant a `run` credential acts under
	// (ADR-0064 section 4): the admin assistant's turn. Empty is a run token
	// with no administration set.
	AssistantGrant string
	// AssistantTurn is the turn of that grant: the audit row of each step names
	// it (Event.TurnID).
	AssistantTurn string
}

// PersonOf reads the person out of a principal that authenticated an
// administration MCP call.
func PersonOf(user auth.User) (Person, error) {
	id, ok := user.OwningUserID()
	if !ok {
		return Person{}, fmt.Errorf("%w: the person of the credential cannot be decided on", ErrCredentialKind)
	}
	return Person{
		UserID: id, Email: user.Email, Kind: user.CredentialKind, TokenID: user.TokenID,
		ClientID: user.NativeClientID, Scopes: user.CredentialScopes, BrowserSessionRef: user.BrowserSessionRef,
		AssistantGrant: user.AssistantGrantID, AssistantTurn: user.AssistantTurnID,
	}, nil
}

// User builds the real principal of the person. A kind other than the four of
// the step runner, or a kind that lacks what it is made of, is refused: the
// zero kind resolves nothing, and a token kind with no token row or a browser
// kind with no session is a shape the resolver would refuse anyway.
func (p Person) User() (auth.User, error) {
	if !p.UserID.Valid() {
		return auth.User{}, fmt.Errorf("%w: no person", ErrCredentialKind)
	}
	id := p.UserID.String()
	user := auth.User{ID: id, UserID: id, Email: p.Email, CredentialKind: p.Kind}
	switch p.Kind {
	case auth.CredentialKindMCP:
		if p.TokenID == "" || p.ClientID == "" {
			return auth.User{}, fmt.Errorf("%w: an mcp credential names its token and its client", ErrCredentialKind)
		}
		user.AuthType, user.TokenID, user.NativeClientID = "token", p.TokenID, p.ClientID
		user.CredentialScopes = append([]string(nil), p.Scopes...)
	case auth.CredentialKindRun:
		if p.TokenID == "" {
			return auth.User{}, fmt.Errorf("%w: a run credential names its token", ErrCredentialKind)
		}
		user.AuthType, user.TokenID = "token", p.TokenID
		if p.AssistantGrant != "" {
			// The assistant's turn: the personal data scope of its reads travels
			// with it. They cut nothing; the standing set decides.
			user.AssistantGrantID, user.AssistantTurnID = p.AssistantGrant, p.AssistantTurn
			user.CredentialScopes = append([]string(nil), p.Scopes...)
		}
	case auth.CredentialKindSession, auth.CredentialKindForm:
		if p.BrowserSessionRef <= 0 {
			return auth.User{}, fmt.Errorf("%w: a console credential names its session", ErrCredentialKind)
		}
		user.BrowserSessionRef = p.BrowserSessionRef
	default:
		return auth.User{}, fmt.Errorf("%w: %q", ErrCredentialKind, p.Kind)
	}
	return user, nil
}

// via is the audit `via` of a credential kind: an external client is `mcp`,
// the assistant's own reads are `assistant`. A console apply is the plan's
// own (Step.Via).
func via(kind auth.CredentialKind) string {
	switch kind {
	case auth.CredentialKindMCP:
		return audit.ViaMCP
	case auth.CredentialKindRun:
		return audit.ViaAssistant
	}
	return ""
}
