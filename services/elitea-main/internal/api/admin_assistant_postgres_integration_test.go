package api

// The admin assistant's turn through the production router against a real
// database (ADR-0064 section 4; issue 3830): its tools are the admin MCP's own
// tools, run by the executor with the grant credential of the turn, for the
// person of the run, read only, deciding again at every call from the database.
//
// The race tests make the case the revoking triggers cannot: a grant issued
// AFTER the event that should have ended it, which the event's trigger never
// saw. Each of those must be refused by the live reads of the call alone.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
)

// assistantTurn is one person's open assistant turn: the person holds an
// administration role of the reads, signed in with a browser session, and has a
// live grant.
type assistantTurn struct {
	f       *adminMCPFixture
	slot    *adminmcp.AssistantSlot
	person  objectids.UserID
	session int64
}

func (a *assistantTurn) ctx() context.Context { return context.Background() }

func newAssistantTurn(t *testing.T) *assistantTurn {
	t.Helper()
	slot := adminmcp.NewAssistantSlot()
	f := newAdminMCPFixture(t, func(cfg *RouterConfig) { cfg.AdminAssistant = slot })
	f.grant(f.person, "assistant_reads", adminaccess.AdminAuthUsers, adminaccess.AccessRolesView)
	f.setSwitch(agenticadmin.KeyAssistantEnabled, true)
	f.setSwitch(agenticadmin.KeyAssistantModelInternal, true)
	turn := &assistantTurn{f: f, slot: slot, person: f.person}
	turn.session = f.browserSession(f.person)
	return turn
}

// setSwitch writes one boolean of the agentic administration section.
func (f *adminMCPFixture) setSwitch(key string, on bool) {
	f.t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	f.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, key)
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')`, agenticadmin.Section, key, value)
}

// browserSession opens a signed-in browser session of the person and answers
// its non-secret reference.
func (f *adminMCPFixture) browserSession(person objectids.UserID) int64 {
	f.t.Helper()
	var ref int64
	if err := f.pool.QueryRow(context.Background(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`,
		strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", ""), person).Scan(&ref); err != nil {
		f.t.Fatalf("open a browser session: %v", err)
	}
	return ref
}

// issue makes a live grant of the person on the session and answers its credential.
func (a *assistantTurn) issue() string {
	a.f.t.Helper()
	credential, _, err := assistantgrant.Issue(a.ctx(), a.f.pool, assistantgrant.Request{
		TurnID: uuid.NewString(), Person: a.person, SessionRef: a.session,
	})
	if err != nil {
		a.f.t.Fatalf("issue a grant: %v", err)
	}
	return credential
}

// call runs one tool of the turn and answers the MCP result.
func (a *assistantTurn) call(credential, tool, arguments string) (*callAnswer, error) {
	a.f.t.Helper()
	raw, err := a.slot.CallAdminTool(a.ctx(), credential, a.person, tool, json.RawMessage(arguments))
	if err != nil {
		return nil, err
	}
	var answer callAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		a.f.t.Fatalf("the result of %s is not a tool result: %v: %s", tool, err, raw)
	}
	return &answer, nil
}

// refusedWith reports the registered code of an executor refusal.
func refusedWith(err error) string {
	var refusal *adminmcp.AssistantRefusal
	if errors.As(err, &refusal) {
		return refusal.RefusalCode()
	}
	return ""
}

func TestAnAssistantTurnReadsThroughTheRealRoutesAndNeverWrites(t *testing.T) {
	turn := newAssistantTurn(t)
	credential := turn.issue()

	// The reads: the people list (personal data, the model is marked internal)
	// and a view of role definitions.
	users, err := turn.call(credential, "read_users", `{"view":"accounts","limit":10}`)
	if err != nil || users.IsError || users.StructuredContent["personal_data"] != true {
		t.Fatalf("read_users: %+v, %v", users, err)
	}
	access, err := turn.call(credential, "read_access", `{"view":"role_definitions"}`)
	if err != nil || access.IsError {
		t.Fatalf("read_access: %+v, %v", access, err)
	}

	// The list the model sees holds reads only.
	raw, err := turn.slot.ListAdminTools(turn.ctx(), credential, turn.person)
	if err != nil {
		t.Fatal(err)
	}
	listed := string(raw)
	for _, name := range []string{"read_users", "read_access", "whoami"} {
		if !strings.Contains(listed, `"`+name+`"`) {
			t.Errorf("%s is not listed: %s", name, listed)
		}
	}
	for _, name := range []string{"apply_plan", "discard_plan", "show_plan", "plan_set_budget"} {
		if strings.Contains(listed, `"`+name+`"`) {
			t.Errorf("%s is listed for the assistant: %s", name, listed)
		}
	}

	// Every tool that writes, apply_plan first, is refused whatever the person
	// holds, and is not even looked up by what it would write.
	for _, name := range []string{"apply_plan", "discard_plan", "show_plan", "plan_set_budget", "plan_onboard_team", "no_such_tool"} {
		if _, err := turn.call(credential, name, `{}`); refusedWith(err) != string(faults.AdminAssistantToolNotOffered) {
			t.Errorf("%s: %v, want admin_assistant.tool_not_offered", name, err)
		}
	}

	// Another person's grant, and a made-up credential, resolve to nothing.
	other := turn.f.user("someone-else@autotest.local")
	if _, err := turn.slot.CallAdminTool(turn.ctx(), credential, other, "whoami", json.RawMessage(`{}`)); refusedWith(err) != string(faults.AdminAssistantWrongPerson) {
		t.Errorf("another person: %v", err)
	}
	if _, err := turn.call(assistantgrant.CredentialPrefix+"AAAA", "whoami", `{}`); refusedWith(err) != string(faults.AdminAssistantGrantInvalid) {
		t.Errorf("a made-up credential: %v", err)
	}
}

func TestARoleRemovedDuringTheTurnIsGoneAtTheNextCall(t *testing.T) {
	turn := newAssistantTurn(t)
	credential := turn.issue()
	if answer, err := turn.call(credential, "read_users", `{"view":"accounts","limit":5}`); err != nil || answer.IsError {
		t.Fatalf("before: %+v, %v", answer, err)
	}
	turn.f.exec(`DELETE FROM public.auth_core__user_role WHERE user_id = $1`, turn.person)

	// The trigger of the role change ended the grant that was open.
	if _, err := turn.call(credential, "read_users", `{"view":"accounts","limit":5}`); refusedWith(err) != string(faults.AdminAssistantGrantInvalid) {
		t.Fatalf("the old grant: %v", err)
	}
	// And a grant issued after it, which no trigger saw, still holds no set: the
	// standing set is read at the call.
	late := turn.issue()
	if _, err := turn.call(late, "read_users", `{"view":"accounts","limit":5}`); refusedWith(err) != string(faults.AdminAssistantToolNotOffered) {
		t.Fatalf("a grant issued after the role was removed: %v", err)
	}
}

// Every live check of a call, each on a grant issued after its event.
func TestAGrantIssuedAfterTheEventThatShouldEndItIsRefusedByTheCallItself(t *testing.T) {
	for _, event := range []struct {
		name string
		do   func(*assistantTurn)
		want faults.Code
	}{
		{"the browser session is revoked", func(a *assistantTurn) {
			a.f.exec(`UPDATE elitea_auth.browser_sessions SET revoked_at = now() WHERE ref = $1`, a.session)
		}, faults.AdminAssistantSessionEnded},
		{"the browser session is gone", func(a *assistantTurn) {
			a.f.exec(`DELETE FROM elitea_auth.browser_sessions WHERE ref = $1`, a.session)
		}, faults.AdminAssistantSessionEnded},
		{"the person is suspended", func(a *assistantTurn) {
			a.f.exec(`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, a.person)
		}, faults.AdminAssistantPersonUnavailable},
		{"an elevation of the person starts", func(a *assistantTurn) { a.f.elevate(a.person, time.Hour) }, faults.AdminAssistantElevationActive},
		{"agentic administration is switched off", func(a *assistantTurn) {
			a.f.setSwitch(agenticadmin.KeyEnabled, false)
		}, faults.AdminAssistantSwitchedOff},
		{"the assistant is switched off", func(a *assistantTurn) {
			a.f.setSwitch(agenticadmin.KeyAssistantEnabled, false)
		}, faults.AdminAssistantSwitchedOff},
	} {
		t.Run(event.name, func(t *testing.T) {
			turn := newAssistantTurn(t)
			open := turn.issue()
			if answer, err := turn.call(open, "whoami", `{}`); err != nil || answer.IsError {
				t.Fatalf("before the event: %+v, %v", answer, err)
			}
			event.do(turn)
			// The trigger of the event ended the grant that was open ...
			if _, err := turn.call(open, "whoami", `{}`); refusedWith(err) != string(faults.AdminAssistantGrantInvalid) {
				t.Fatalf("the grant that was open: %v", err)
			}
			// ... and the one issued after it, which no trigger can see, is refused
			// by the call's own reads.
			late := turn.issue()
			if _, err := turn.call(late, "whoami", `{}`); refusedWith(err) != string(event.want) {
				t.Fatalf("a grant issued after the event: %v, want %s", err, event.want)
			}
		})
	}
}

func TestTheAssistantHoldsTheStandingSetOfThePersonAndNothingMore(t *testing.T) {
	turn := newAssistantTurn(t)
	// A person with no standing role reads nothing through the assistant: the
	// grant is a way to ask, never a permission.
	turn.f.exec(`DELETE FROM public.auth_core__user_role WHERE user_id = $1`, turn.person)
	credential := turn.issue()
	// The list follows the standing set: nothing is offered, so nothing is run.
	if _, err := turn.call(credential, "read_access", `{"view":"role_definitions"}`); refusedWith(err) != string(faults.AdminAssistantToolNotOffered) {
		t.Fatalf("a person with no standing set: %v", err)
	}
	raw, err := turn.slot.ListAdminTools(turn.ctx(), credential, turn.person)
	if err != nil || strings.Contains(string(raw), `"read_access"`) || strings.Contains(string(raw), `"read_users"`) {
		t.Fatalf("a person with no standing set is offered tools: %s, %v", raw, err)
	}
}

func TestTheGrantCredentialIsRefusedOnEveryRouteOfTheRouter(t *testing.T) {
	turn := newAssistantTurn(t)
	credential := turn.issue()
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/console/auth_users/console"},
		{http.MethodPost, adminMCPPath},
		{http.MethodGet, "/api/v2/mcp/probe"},
		{http.MethodGet, "/healthz"},
		{http.MethodGet, "/"},
	} {
		for name, shape := range map[string]func(*http.Request){
			"bearer":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+credential) },
			"header":   func(r *http.Request) { r.Header.Set("X-Elitea-Admin-Grant", credential) },
			"cookie":   func(r *http.Request) { r.Header.Set("Cookie", "elitea_session="+credential) },
			"query":    func(r *http.Request) { r.URL.RawQuery = "access_token=" + credential },
			"api key":  func(r *http.Request) { r.Header.Set("X-Api-Key", credential) },
			"internal": func(r *http.Request) { r.Header.Set("X-Elitea-Internal-Obo", credential) },
		} {
			request := httptest.NewRequest(route.method, route.path, strings.NewReader(`{}`))
			shape(request)
			recorder := httptest.NewRecorder()
			turn.f.router.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusForbidden || refusalCode(t, recorder) != string(faults.AdminAssistantGrantNotAccepted) {
				t.Errorf("%s %s with the grant as %s: %d %s", route.method, route.path, name, recorder.Code, recorder.Body.String())
			}
		}
	}
	// The credential is still good for the turn: refusing it elsewhere is not
	// spending it.
	if answer, err := turn.call(credential, "whoami", `{}`); err != nil || answer.IsError {
		t.Fatalf("the grant after the refusals: %+v, %v", answer, err)
	}
}

// The row of an assistant read names the turn, the person and the way it came;
// a grant id held as the token id of the principal makes no token label and
// reaches no token table, because the audit table has no token column.
func TestTheRowOfAnAssistantReadNamesTheTurnAndThePerson(t *testing.T) {
	turn := newAssistantTurn(t)
	turnID := uuid.NewString()
	credential, _, err := assistantgrant.Issue(turn.ctx(), turn.f.pool, assistantgrant.Request{
		TurnID: turnID, Person: turn.person, SessionRef: turn.session,
	})
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := turn.call(credential, "read_users", `{"view":"accounts","limit":5}`); err != nil || answer.IsError {
		t.Fatalf("the read: %+v, %v", answer, err)
	}
	var found bool
	for _, event := range turn.f.audit.take() {
		if event.Tool != "read_users" {
			continue
		}
		found = true
		if event.TurnID != turnID || event.Via != "assistant" || event.CredentialKind != "run" ||
			event.UserGUID == nil || *event.UserGUID != turn.person || event.ActorLabel != "" {
			t.Errorf("the row of the read: turn %q via %q kind %q user %v label %q", event.TurnID, event.Via, event.CredentialKind, event.UserGUID, event.ActorLabel)
		}
	}
	if !found {
		t.Fatal("the read left no row")
	}
}

// A refused call leaves a row: the code, the person and, when the credential
// names a grant, the grant and its turn; never the credential or its digest.
func TestARefusedAssistantCallLeavesARowWithoutTheCredential(t *testing.T) {
	turn := newAssistantTurn(t)
	turnID := uuid.NewString()
	credential, grantRow, err := assistantgrant.Issue(turn.ctx(), turn.f.pool, assistantgrant.Request{
		TurnID: turnID, Person: turn.person, SessionRef: turn.session,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turn.call(credential, "plan_set_budget", `{}`); refusedWith(err) != string(faults.AdminAssistantToolNotOffered) {
		t.Fatalf("a plan tool: %v", err)
	}
	other := turn.f.user("someone-else@autotest.local")
	if _, err := turn.slot.CallAdminTool(turn.ctx(), credential, other, "whoami", json.RawMessage(`{}`)); err == nil {
		t.Fatal("another person was admitted")
	}
	if _, err := turn.call(assistantgrant.CredentialPrefix+"AAAA", "whoami", `{}`); err == nil {
		t.Fatal("a made-up credential was admitted")
	}
	want := map[string]bool{
		string(faults.AdminAssistantToolNotOffered): false, string(faults.AdminAssistantWrongPerson): false,
		string(faults.AdminAssistantGrantInvalid): false,
	}
	for _, event := range turn.f.audit.take() {
		if event.EntityType != "admin_refusal" {
			continue
		}
		want[event.EntityName] = true
		if !event.IsError || event.Via != "assistant" || event.UserGUID == nil {
			t.Errorf("a refusal row: %+v", event)
		}
		text := fmt.Sprintf("%+v", event)
		if strings.Contains(text, credential) || strings.Contains(text, assistantgrant.Digest(credential)) {
			t.Errorf("a refusal row holds the credential or its digest: %s", text)
		}
		if event.EntityName == string(faults.AdminAssistantToolNotOffered) && event.TurnID != turnID {
			t.Errorf("the refusal of a tool names turn %q, want %q", event.TurnID, turnID)
		}
	}
	_ = grantRow
	for code, seen := range want {
		if !seen {
			t.Errorf("no row for the refusal %s", code)
		}
	}
}

// A call is refused once the panel of its grant is closed, even when the row of
// the grant was never revoked (a close that raced a redemption, or a
// revoke that failed): the admission of every call asks the panel.
func TestACallIsRefusedAfterTheCloseOfItsPanelEvenWithAGrantThatWasNotRevoked(t *testing.T) {
	turn := newAssistantTurn(t)
	credential := turn.issue()
	panel, err := assistantgrant.OpenPanel(turn.ctx(), turn.f.pool, turn.person, turn.session)
	if err != nil {
		t.Fatal(err)
	}
	turn.f.exec(`UPDATE elitea_auth.admin_assistant_grants SET panel_id = $2::uuid WHERE digest = $1`, assistantgrant.Digest(credential), panel.ID)
	if answer, err := turn.call(credential, "whoami", `{}`); err != nil || answer.IsError {
		t.Fatalf("a call of an open panel: %+v, %v", answer, err)
	}
	turn.f.exec(`UPDATE elitea_auth.admin_assistant_panels SET closed_at = now() WHERE id = $1::uuid`, panel.ID)
	_, err = turn.call(credential, "whoami", `{}`)
	if code := refusedWith(err); code != string(faults.AdminAssistantGrantInvalid) {
		t.Fatalf("a call of a closed panel: %v (code %q)", err, code)
	}
}
