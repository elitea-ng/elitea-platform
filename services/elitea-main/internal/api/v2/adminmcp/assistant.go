package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// AssistantRefusal is a call the executor refuses before any tool runs. Its
// code is one of a closed set, registered in the fault registry; none says more
// than the caller needs, and a grant that is unknown, revoked and ended answers
// the same.
type AssistantRefusal struct{ Code faults.Code }

func (r *AssistantRefusal) Error() string {
	return "adminmcp: the assistant call is refused: " + string(r.Code)
}

// RefusalCode is the registered code of the refusal.
func (r *AssistantRefusal) RefusalCode() string { return string(r.Code) }

// AssistantDB is what the executor reads: the grant table and the live state
// of the person. A pool satisfies it.
type AssistantDB interface {
	assistantgrant.Querier
}

// Assistant is the executor of the admin assistant's tool calls (ADR-0064
// section 4). It is the only way a grant credential is accepted: it runs the
// SAME tools as the endpoint, through the same step runner, with a `run`
// principal that names its grant, and it decides again at EVERY call, from the
// database, whatever the grant row says:
//
//   - the grant credential resolves to a live grant (not revoked, not ended),
//     and the grant is of the person the call is made for;
//   - the browser session of the grant is not revoked and not ended;
//   - the person exists and is not suspended;
//   - no elevation of the person is running;
//   - `enabled` and `assistant_enabled` are on;
//   - and the person's standing set decides each tool's own step (never an
//     elevation, and never a claim of the token).
//
// The reads are repeated because a grant can be issued in the same moment as
// the event that should have ended it: the trigger of that event does not see a
// row that is not committed yet.
//
// The dispatcher refuses apply_plan and every other tool that writes, whatever
// the person holds: only the reads are offered, and the step runner's own gate
// (adminaccess.AssistantGate) refuses a step that would change anything even
// for a tool that is not in the list.
type Assistant struct {
	tools    *Tools
	db       AssistantDB
	settings func(context.Context) agenticadmin.State
	now      func() time.Time
}

// NewAssistant builds the executor over the tools of the endpoint. A nil tools
// catalogue, database or settings source refuses every call.
func NewAssistant(tools *Tools, db AssistantDB, settings func(context.Context) agenticadmin.State) *Assistant {
	return &Assistant{tools: tools, db: db, settings: settings, now: time.Now}
}

// offered says whether a tool is in this turn's list: a read that the scopes open.
func offered(tool Tool, scopes []string) bool { return assistantMayCall(tool) && tool.openTo(scopes) }

// assistantList is the list of tool definitions a turn is offered, in the
// catalogue's order. The golden of the assistant's list (testdata/tools) pins it.
func assistantList(tools *Tools, scopes []string) []map[string]any {
	listed := []map[string]any{}
	for _, name := range tools.names {
		if tool := tools.byName[name]; offered(tool, scopes) {
			listed = append(listed, tool.definition())
		}
	}
	return listed
}

// assistantMayCall says whether a tool is one the assistant is offered: a tool
// that reads. Every tool that writes, a plan tool and the three verbs on plans
// (apply_plan, discard_plan and show_plan) included, is refused whatever the
// person holds: a plan row needs the identity of an agent client and a session
// of its own (plans.Create), which an assistant turn has not, and the person
// applies a plan in the console only.
func assistantMayCall(tool Tool) bool { return !tool.Writes }

// admit decides the call for the credential and the person the call is made
// for, and answers the principal the tools run as.
func (a *Assistant) admit(ctx context.Context, credential string, person objectids.UserID) (auth.User, agenticadmin.State, error) {
	var state agenticadmin.State
	if a == nil || a.tools == nil || a.db == nil || a.settings == nil {
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantGrantInvalid}
	}
	grant, err := assistantgrant.Resolve(ctx, a.db, credential, time.Time{})
	if err != nil {
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantGrantInvalid}
	}
	if !person.Valid() || grant.Person != person {
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantWrongPerson}
	}
	state = a.settings(ctx)
	if !state.Enabled || !state.AssistantEnabled || state.ForcedOff {
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantSwitchedOff}
	}
	var email string
	var suspended, sessionLive bool
	err = a.db.QueryRow(ctx, `
SELECT COALESCE(account.email, ''), account.suspended IS NOT FALSE,
       EXISTS (SELECT 1 FROM elitea_auth.browser_sessions AS session
                WHERE session.ref = $2 AND session.user_id = account.id AND session.revoked_at IS NULL
                  AND session.expires_at > now()
                  AND (session.idle_timeout_seconds = 0
                       OR session.last_seen_at + make_interval(secs => session.idle_timeout_seconds) > now()))
  FROM public.auth_core__user AS account
 WHERE account.id = $1`, grant.Person, grant.SessionRef).Scan(&email, &suspended, &sessionLive)
	switch {
	case err != nil:
		// A person who is not found, and a database that cannot answer, both end the call.
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantPersonUnavailable}
	case suspended:
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantPersonUnavailable}
	case !sessionLive:
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantSessionEnded}
	}
	// The elevation is asked the way every step asks it, in any session: an
	// answer that cannot be read refuses.
	if elevated, err := adminaccess.ActiveElevation(ctx, a.db, grant.Person, a.now()); err != nil || elevated {
		return auth.User{}, state, &AssistantRefusal{Code: faults.AdminAssistantElevationActive}
	}
	id := grant.Person.String()
	return auth.User{
		ID: id, UserID: id, Email: email, CredentialKind: auth.CredentialKindRun,
		AuthType: "token", TokenID: grant.ID, AssistantGrantID: grant.ID,
		CredentialScopes: assistantScopes(state),
	}, state, nil
}

// assistantScopes are the scopes the tools of the catalogue are listed by: every
// area's read scope, and the personal data scope while the deployment allows the
// assistant personal data (its model is marked internal, or external clients may
// read it). They cut nothing the person holds: the standing set decides each
// step, and an `mcp` client's scope cut does not apply to a run.
func assistantScopes(state agenticadmin.State) []string {
	scopes := []string{}
	for _, scope := range adminaccess.AgentScopes() {
		if _, access, ok := adminaccess.ParseAgentScope(scope); ok && access == adminaccess.ScopeRead {
			scopes = append(scopes, scope)
		}
	}
	if state.AssistantModelInternal || state.PersonalDataExternal {
		scopes = append(scopes, adminaccess.AgentScopePersonalData)
	}
	return scopes
}

type internalModelKey struct{}

// internalModel reports a call made for an assistant whose model the
// administrator marked internal to the deployment (ADR-0064 decision 7): its
// personal data reads need no external client setting.
func internalModel(ctx context.Context) bool {
	marked, _ := ctx.Value(internalModelKey{}).(bool)
	return marked
}

// ListAdminTools answers the MCP `tools/list` result of this turn: the reads. The
// list the model sees is this one.
func (a *Assistant) ListAdminTools(ctx context.Context, credential string, person objectids.UserID) (json.RawMessage, error) {
	user, _, err := a.admit(ctx, credential, person)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"tools": assistantList(a.tools, user.CredentialScopes)})
}

// CallAdminTool runs one tool of the turn and answers its MCP `tools/call`
// result. A refusal before the tool runs is an *AssistantRefusal.
func (a *Assistant) CallAdminTool(
	ctx context.Context, credential string, person objectids.UserID, name string, arguments json.RawMessage,
) (json.RawMessage, error) {
	user, state, err := a.admit(ctx, credential, person)
	if err != nil {
		return nil, err
	}
	tool, known := a.tools.lookup(name)
	if !known || !offered(tool, user.CredentialScopes) {
		return nil, &AssistantRefusal{Code: faults.AdminAssistantToolNotOffered}
	}
	if state.AssistantModelInternal {
		ctx = context.WithValue(ctx, internalModelKey{}, true)
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	content, err := tool.Run(ctx, user, arguments)
	var step *StepRequired
	if errors.As(err, &step) {
		return json.Marshal(structuredResult(map[string]any{
			"code": string(faults.AdminMcpToolFailed), "message": "this step is taken by the person, in the console",
		}, true))
	}
	if result, ok := toolFailure(err); ok {
		return json.Marshal(result)
	}
	encoded, encodeErr := json.Marshal(content)
	if err = errors.Join(err, encodeErr); err != nil {
		logToolFailure(ctx, tool.Name, faults.AdminMcpToolFailed, err)
		return json.Marshal(codedFailure(faults.AdminMcpToolFailed))
	}
	return json.Marshal(toolResult(string(encoded), encoded, false))
}

// AssistantSlot is the executor's place between the router, which builds the
// tools, and the platform listener, which is composed from the finished router:
// the listener holds the slot, the router fills it. Until it is filled, every
// call is refused as a grant that does not resolve.
type AssistantSlot struct{ assistant atomic.Pointer[Assistant] }

// NewAssistantSlot returns an empty slot.
func NewAssistantSlot() *AssistantSlot { return &AssistantSlot{} }

// Set fills the slot.
func (s *AssistantSlot) Set(assistant *Assistant) { s.assistant.Store(assistant) }

// ListAdminTools is Assistant.ListAdminTools of the filled slot.
func (s *AssistantSlot) ListAdminTools(ctx context.Context, credential string, person objectids.UserID) (json.RawMessage, error) {
	return s.assistant.Load().ListAdminTools(ctx, credential, person)
}

// CallAdminTool is Assistant.CallAdminTool of the filled slot.
func (s *AssistantSlot) CallAdminTool(
	ctx context.Context, credential string, person objectids.UserID, name string, arguments json.RawMessage,
) (json.RawMessage, error) {
	return s.assistant.Load().CallAdminTool(ctx, credential, person, name, arguments)
}
