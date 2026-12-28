package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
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
// the person holds: only the reads and the tools that make a plan are offered.
// The step runner's own gate (adminaccess.AssistantGate) is the second barrier,
// for a tool that is not in the list: it admits a step that would change
// something only when it is a step of a declared plan tool (the entries of
// WriteDecls), so the gate steps of apply_plan, confirm, discard and approve
// are refused by the gate itself.
type Assistant struct {
	tools       *Tools
	db          AssistantDB
	settings    func(context.Context) agenticadmin.State
	permissions auth.PermissionResolver
	now         func() time.Time
	audit       audit.Recorder
}

// NewAssistant builds the executor over the tools of the endpoint. A nil tools
// catalogue, database, settings source or permission resolver refuses every
// call. The resolver answers the standing set of the person (never an
// elevation), which decides the list and every call. The audit records a call
// that was refused before a tool ran.
func NewAssistant(
	tools *Tools, db AssistantDB, settings func(context.Context) agenticadmin.State, permissions auth.PermissionResolver,
	recorder audit.Recorder,
) *Assistant {
	return &Assistant{tools: tools, db: db, settings: settings, permissions: permissions, now: time.Now, audit: recorder}
}

// offered says whether a tool is in this turn's list: a read that the scopes
// open, and a plan tool while the deployment's writes are on.
func offered(tool Tool, scopes []string, writes bool) bool {
	return assistantMayCall(tool) && tool.openTo(scopes) && (writes || !tool.Writes)
}

// assistantList is the list of tool definitions a turn is offered, in the
// catalogue's order. The goldens of the assistant's list (testdata/tools) pin it.
func assistantList(tools *Tools, scopes []string, writes bool) []map[string]any {
	listed := []map[string]any{}
	for _, name := range tools.names {
		if tool := tools.byName[name]; offered(tool, scopes, writes) {
			listed = append(listed, tool.definition())
		}
	}
	return listed
}

// assistantMakesPlan says whether a tool is one that makes a plan: it writes
// nothing itself, its Declaration names the steps a person may apply later, and
// the person applies them in the console (ADR-0064 section 4). It is decided by
// that property of the tool, never by its name. The three verbs on plans
// (apply_plan, discard_plan and show_plan) have no declaration.
func assistantMakesPlan(tool Tool) bool { return tool.Writes && tool.Declaration != nil }

// assistantMayCall says whether a tool is one the assistant is offered: a tool
// that reads, or one that makes a plan. Every other tool that writes, and the
// three verbs on plans, apply_plan included, is refused whatever the person
// holds: a plan changes nothing until the person applies it in the console.
func assistantMayCall(tool Tool) bool { return !tool.Writes || assistantMakesPlan(tool) }

// assistantCall names the call a refusal row is written for: the RPC and the
// tool (`tools/list` for the listing).
type assistantCall struct{ route, tool string }

const (
	assistantListRoute = "/elitea.runtime.v1.InternalToolService/ListAdminTools"
	assistantCallRoute = "/elitea.runtime.v1.InternalToolService/CallAdminTool"
)

// refuse records the audit row of a call refused before a tool ran and answers
// the refusal. The row names the registered code, the person of the run, and
// the grant when the credential names one (the grant's id and its turn). It
// holds neither the credential nor its digest.
func (a *Assistant) refuse(
	ctx context.Context, person objectids.UserID, grant assistantgrant.Grant, call assistantCall, code faults.Code,
) *AssistantRefusal {
	a.recordRefusal(ctx, person, grant, call, code)
	return &AssistantRefusal{Code: code}
}

func (a *Assistant) recordRefusal(
	ctx context.Context, person objectids.UserID, grant assistantgrant.Grant, call assistantCall, code faults.Code,
) {
	if a == nil || a.audit == nil {
		return
	}
	status, elapsed := int32(http.StatusForbidden), 0.0
	event := audit.Event{
		Timestamp: a.now().UTC(), EventType: audit.EventTypeAPI,
		HTTPMethod: http.MethodPost, HTTPRoute: call.route, StatusCode: &status, DurationMS: &elapsed, IsError: true,
		TraceID: strings.ReplaceAll(uuid.NewString(), "-", ""),
		Tool:    call.tool, Via: audit.ViaAssistant, CredentialKind: audit.CredentialKindRun,
		Action:     "Console assistant call refused: " + string(code),
		EntityType: steprunner.EntityTypeRefusal, EntityName: string(code),
		TurnID: grant.TurnID,
	}
	if person.Valid() {
		event.UserGUID = &person
	}
	if id, err := objectids.ParseObjectID(grant.ID); err == nil {
		event.EntityGUID = &id
	}
	a.audit.Record(ctx, event)
}

// RecordRefusal records the audit row of a call that the transport refused
// before the executor was asked (a grant that is absent or not shaped like one),
// for the person the run's bearer names.
func (a *Assistant) RecordRefusal(ctx context.Context, person objectids.UserID, tool string, code string) {
	route := assistantCallRoute
	if tool == assistantListTool {
		route = assistantListRoute
	}
	a.recordRefusal(ctx, person, assistantgrant.Grant{}, assistantCall{route: route, tool: tool}, faults.Code(code))
}

// assistantListTool is the tool name of the row of a listing.
const assistantListTool = "tools/list"

// admit decides the call for the credential and the person the call is made
// for, and answers the principal the tools run as. Every refusal is recorded.
func (a *Assistant) admit(
	ctx context.Context, credential string, person objectids.UserID, call assistantCall,
) (auth.User, agenticadmin.State, error) {
	var state agenticadmin.State
	if a == nil || a.tools == nil || a.db == nil || a.settings == nil || a.permissions == nil {
		return auth.User{}, state, a.refuse(ctx, person, assistantgrant.Grant{}, call, faults.AdminAssistantGrantInvalid)
	}
	grant, err := assistantgrant.Resolve(ctx, a.db, credential, time.Time{})
	if err != nil {
		// A grant that ended or never was: the row names it when the credential
		// names a grant at all, so the refusals after an event can be told apart.
		known, _ := assistantgrant.Lookup(ctx, a.db, credential)
		return auth.User{}, state, a.refuse(ctx, person, known, call, faults.AdminAssistantGrantInvalid)
	}
	if !person.Valid() || grant.Person != person {
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantWrongPerson)
	}
	state = a.settings(ctx)
	if !state.Enabled || !state.AssistantEnabled || state.ForcedOff {
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantSwitchedOff)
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
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantPersonUnavailable)
	case suspended:
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantPersonUnavailable)
	case !sessionLive:
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantSessionEnded)
	}
	// The elevation is asked the way every step asks it, in any session: an
	// answer that cannot be read refuses.
	if elevated, err := adminaccess.ActiveElevation(ctx, a.db, grant.Person, a.now()); err != nil || elevated {
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantElevationActive)
	}
	id := grant.Person.String()
	user := auth.User{
		ID: id, UserID: id, Email: email, CredentialKind: auth.CredentialKindRun,
		AuthType: "token", TokenID: grant.ID, AssistantGrantID: grant.ID, AssistantTurnID: grant.TurnID,
	}
	// The list and every call follow the person's STANDING set, read now: the
	// areas it holds open their read tools, as the consent page offers an
	// outside client (ADR-0064 section 3). An elevation adds nothing to it.
	standing, err := auth.ResolveStandingAdministration(ctx, a.permissions, user)
	if err != nil {
		return auth.User{}, state, a.refuse(ctx, person, grant, call, faults.AdminAssistantPersonUnavailable)
	}
	user.CredentialScopes = assistantScopes(state, standing.Permissions)
	return user, state, nil
}

// assistantScopes are the scopes the tools of the catalogue are listed by: the
// read scope of every area in which the person's standing set holds a permission
// that a scope admits (the areas the consent page offers an outside client),
// and the personal data scope while the deployment allows the assistant personal
// data (its model is marked internal, or external clients may read it) and the
// person holds any area. They cut nothing the person holds: the standing set
// still decides each step, and an `mcp` client's scope cut does not apply to a run.
func assistantScopes(state agenticadmin.State, standing []string) []string {
	scopes := []string{}
	for _, area := range adminaccess.Areas() {
		read := adminaccess.AgentScopeName(area, adminaccess.ScopeRead)
		members := adminaccess.AgentScopeMembers(read)
		if slices.ContainsFunc(standing, func(name string) bool { return slices.Contains(members, name) }) {
			scopes = append(scopes, read)
		}
	}
	if len(scopes) > 0 && (state.AssistantModelInternal || state.PersonalDataExternal) {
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
	user, state, err := a.admit(ctx, credential, person, assistantCall{route: assistantListRoute, tool: assistantListTool})
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"tools": assistantList(a.tools, user.CredentialScopes, state.WritesEnabled)})
}

// CallAdminTool runs one tool of the turn and answers its MCP `tools/call`
// result. A refusal before the tool runs is an *AssistantRefusal.
func (a *Assistant) CallAdminTool(
	ctx context.Context, credential string, person objectids.UserID, name string, arguments json.RawMessage,
) (json.RawMessage, error) {
	call := assistantCall{route: assistantCallRoute, tool: name}
	user, state, err := a.admit(ctx, credential, person, call)
	if err != nil {
		return nil, err
	}
	tool, known := a.tools.lookup(name)
	if !known || !offered(tool, user.CredentialScopes, state.WritesEnabled) {
		return nil, a.refuse(ctx, person, assistantgrant.Grant{ID: user.AssistantGrantID, TurnID: user.AssistantTurnID},
			call, faults.AdminAssistantToolNotOffered)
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

// RecordRefusal is Assistant.RecordRefusal of the filled slot.
func (s *AssistantSlot) RecordRefusal(ctx context.Context, person objectids.UserID, tool string, code string) {
	s.assistant.Load().RecordRefusal(ctx, person, tool, code)
}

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
