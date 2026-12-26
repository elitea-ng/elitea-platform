package agentmonitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// roleResolver resolves a fixed permission set per role name, as the project's
// default-mode roles do after shared/0410.
type roleResolver map[string][]string

func (r roleResolver) ResolvePermissions(_ context.Context, user auth.User, _ string, _ string) (auth.PermissionResolution, error) {
	perms, ok := r[user.Name]
	if !ok {
		return auth.PermissionResolution{}, auth.ErrPermissionDenied
	}
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: perms}, nil
}

var roles = roleResolver{
	"admin": {PermissionRead, PermissionManage, PermissionConsent, PermissionAnalyze, PermissionVersionGet},
	// analyst may analyse but may not read an agent version.
	"analyst": {PermissionRead, PermissionAnalyze},
	"editor":  {PermissionRead},
	"viewer":  {"models.applications.evaluation.run.read", PermissionNotice},
}

type fakeStore struct {
	mu       sync.Mutex
	saved    []objectids.ApplicationID
	removed  []objectids.ApplicationID
	consents []string
	notes    []string
	sinces   []time.Time
	viewers  []objectids.UserID
	refusal  error
	err      error
}

func (f *fakeStore) ListWatchedFor(_ context.Context, _ objectids.ProjectID, viewer objectids.UserID) ([]agentmonitoring.Watched, error) {
	f.mu.Lock()
	f.viewers = append(f.viewers, viewer)
	f.mu.Unlock()
	return []agentmonitoring.Watched{{ApplicationID: objectids.ApplicationIDFromTestNumber(5), Name: "Capitals", Mode: "live", UpdatedAt: time.Now()}}, nil
}
func (f *fakeStore) RecentRuns(context.Context, objectids.ProjectID, []objectids.ApplicationID, int) (map[objectids.ApplicationID][]agentmonitoring.RunSummary, error) {
	score, at := 82.5, time.Now()
	return map[objectids.ApplicationID][]agentmonitoring.RunSummary{objectids.ApplicationIDFromTestNumber(5): {{ID: objectids.ObjectIDFromTestNumber(9), Mode: "history", Status: "finished", Outcome: "passed", Headline: &score, FinishedAt: &at, CreatedAt: at, Judged: 12}}}, nil
}
func (f *fakeStore) SaveAgent(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, mode string, _ objectids.UserID, _ int) (agentmonitoring.Watched, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return agentmonitoring.Watched{}, false, f.err
	}
	f.saved = append(f.saved, applicationID)
	return agentmonitoring.Watched{ApplicationID: applicationID, Name: "a", Mode: mode}, true, nil
}
func (f *fakeStore) RemoveAgent(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, _ objectids.UserID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, applicationID)
	return true, nil
}
func (f *fakeStore) AppendConsent(_ context.Context, _ objectids.ProjectID, state string, _ objectids.UserID, note string, since time.Time) (agentmonitoring.ConsentRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consents = append(f.consents, state)
	f.notes = append(f.notes, note)
	f.sinces = append(f.sinces, since)
	return agentmonitoring.ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](1), State: state}, true, nil
}

type fakeGate struct {
	consent  agentmonitoring.Consent
	platform agentmonitoring.PlatformSettings
	err      error
}

func (g fakeGate) Open(context.Context, objectids.ProjectID) (agentmonitoring.Consent, agentmonitoring.PlatformSettings, error) {
	return g.consent, g.platform, g.err
}

func serve(t *testing.T, store *fakeStore, gate fakeGate) chi.Router {
	t.Helper()
	holds := func(r *http.Request, permission string) (bool, error) {
		return apimw.HoldsResolvedPermission(roles, auth.PermissionModeDefault, permission)(r)
	}
	router := chi.NewRouter()
	New(store, gate, holds).Mount(router, func(permission string) func(http.Handler) http.Handler {
		return apimw.RequireResolvedPermissions(roles, auth.PermissionModeDefault, permission)
	})
	return router
}

func call(router http.Handler, method, path, role string, source auth.AuthenticationSource, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	user := auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Name: role, AuthType: "session"}
	if source == auth.AuthenticationSourceToken {
		user.AuthType, user.TokenID = "token", "00000000-0000-0000-0000-000000000099"
	}
	req = req.WithContext(auth.ContextWithAuthenticatedUser(req.Context(), user, source))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func enabledGate() fakeGate {
	return fakeGate{
		platform: agentmonitoring.PlatformSettings{Enabled: true, EnabledSince: time.Now().Add(-48 * time.Hour), Caps: agentmonitoring.DefaultCaps(), ReevaluateDays: 1},
		consent:  agentmonitoring.Consent{PlatformEnabled: true, PlatformEnabledSince: time.Now().Add(-48 * time.Hour), ID: objectids.V4FromTestNumber[objectids.ObjectID](3), Granted: true, GrantedAt: time.Now().Add(-time.Hour)},
	}
}

// Editors are read-only on the server, not only in the UI; a viewer has no
// access at all.
func TestEditorsAreReadOnlyAndViewersAreRefusedOnTheServer(t *testing.T) {
	store := &fakeStore{}
	router := serve(t, store, enabledGate())
	const base = "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring"
	session := auth.AuthenticationSourceSession

	if rec := call(router, http.MethodGet, base, "editor", session, ""); rec.Code != http.StatusOK {
		t.Fatalf("editor read = %d", rec.Code)
	}
	for name, req := range map[string][3]string{
		"watch an agent":  {http.MethodPut, base + "/agents/00000000-0000-0000-0000-000000000005", `{"mode":"live"}`},
		"change the mode": {http.MethodPut, base + "/agents/00000000-0000-0000-0000-000000000005", `{"mode":"history"}`},
		"stop watching":   {http.MethodDelete, base + "/agents/00000000-0000-0000-0000-000000000005", ``},
		"grant":           {http.MethodPut, base + "/consent", `{"granted":true}`},
		"revoke":          {http.MethodPut, base + "/consent", `{"granted":false}`},
	} {
		if rec := call(router, req[0], req[1], "editor", session, req[2]); rec.Code != http.StatusForbidden {
			t.Errorf("editor %s = %d, want 403", name, rec.Code)
		}
		if rec := call(router, req[0], req[1], "viewer", session, req[2]); rec.Code != http.StatusForbidden {
			t.Errorf("viewer %s = %d, want 403", name, rec.Code)
		}
	}
	if rec := call(router, http.MethodGet, base, "viewer", session, ""); rec.Code != http.StatusForbidden {
		t.Errorf("viewer read = %d, want 403", rec.Code)
	}
	if rec := call(router, http.MethodGet, base, "stranger", session, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a non-member read = %d, want 403", rec.Code)
	}
	if len(store.saved)+len(store.removed)+len(store.consents) != 0 {
		t.Fatalf("a refused caller changed something: %+v", store)
	}
	// An editor sees it cannot manage.
	var body Overview
	rec := call(router, http.MethodGet, base, "editor", session, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.CanManage || body.CanConsent {
		t.Fatalf("editor overview = %+v err = %v", body, err)
	}
	rec = call(router, http.MethodGet, base, "admin", session, "")
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.CanManage || !body.CanConsent {
		t.Fatalf("admin overview = %+v err = %v", body, err)
	}
}

// An API token or an MCP client cannot change the consent, whatever it holds.
func TestConsentRefusesEveryCallerThatIsNotABrowserSession(t *testing.T) {
	store := &fakeStore{}
	router := serve(t, store, enabledGate())
	for _, source := range []auth.AuthenticationSource{auth.AuthenticationSourceToken, auth.AuthenticationSourceAPIKey} {
		rec := call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/consent", "admin", source, `{"granted":true}`)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(faults.MonitoringSessionRequired)) {
			t.Fatalf("source %v: %d %s", source, rec.Code, rec.Body)
		}
	}
	if len(store.consents) != 0 {
		t.Fatalf("a token changed the consent: %v", store.consents)
	}
	rec := call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/consent", "admin", auth.AuthenticationSourceSession, `{"granted":true,"note":"ok"}`)
	if rec.Code != http.StatusOK || len(store.consents) != 1 || store.consents[0] != "granted" {
		t.Fatalf("a browser session: %d %s %v", rec.Code, rec.Body, store.consents)
	}
}

func TestConsentCannotBeGrantedWhileThePlatformSwitchIsOffButCanBeWithdrawn(t *testing.T) {
	store := &fakeStore{}
	gate := enabledGate()
	gate.platform.Enabled = false
	router := serve(t, store, gate)
	rec := call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/consent", "admin", auth.AuthenticationSourceSession, `{"granted":true}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), string(faults.MonitoringDisabledByPlatform)) {
		t.Fatalf("grant with the switch off: %d %s", rec.Code, rec.Body)
	}
	rec = call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/consent", "admin", auth.AuthenticationSourceSession, `{"granted":false}`)
	if rec.Code != http.StatusOK || len(store.consents) != 1 || store.consents[0] != "revoked" {
		t.Fatalf("withdraw with the switch off: %d %s %v", rec.Code, rec.Body, store.consents)
	}
	// An unreadable platform setting is off, not open.
	broken := enabledGate()
	broken.err = agentmonitoring.ErrUnavailable
	rec = call(serve(t, &fakeStore{}, broken), http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/consent", "admin", auth.AuthenticationSourceSession, `{"granted":true}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("grant with an unreadable setting: %d", rec.Code)
	}
}

func TestAddRefusalsAnswerTheirRegisteredCodes(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		code   faults.Code
	}{
		agentmonitoring.ErrCapReached:    {http.StatusConflict, faults.MonitoringCapReached},
		agentmonitoring.ErrAgentNotFound: {http.StatusNotFound, faults.MonitoringAgentNotFound},
	} {
		router := serve(t, &fakeStore{err: err}, enabledGate())
		rec := call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000005", "admin", auth.AuthenticationSourceSession, `{"mode":"live"}`)
		if rec.Code != want.status || !strings.Contains(rec.Body.String(), string(want.code)) {
			t.Errorf("%v: %d %s", err, rec.Code, rec.Body)
		}
	}
	router := serve(t, &fakeStore{}, enabledGate())
	for _, body := range []string{`{"mode":"always"}`, `{}`, `{"mode":"live","extra":1}`} {
		if rec := call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000005", "admin", auth.AuthenticationSourceSession, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", body, rec.Code)
		}
	}
}

// No response field can carry the text of a chat; the overview holds figures,
// codes and names of the project's own agents only.
func TestOverviewShowsFiguresAndCodes(t *testing.T) {
	router := serve(t, &fakeStore{}, enabledGate())
	rec := call(router, http.MethodGet, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring", "editor", auth.AuthenticationSourceSession, "")
	var generic map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &generic); err != nil {
		t.Fatal(err)
	}
	agent := generic["agents"].([]any)[0].(map[string]any)
	for _, forbidden := range []string{"rationale", "question", "answer", "text", "finding", "turns", "user"} {
		if _, found := agent[forbidden]; found {
			t.Errorf("the agent row has a %q field", forbidden)
		}
	}
	if agent["status"] != "passed" || agent["score"] != 82.5 || agent["judged_turns"] != float64(12) {
		t.Fatalf("agent row = %v", agent)
	}
	consent := generic["consent"].(map[string]any)
	if consent["active"] != true || consent["state"] != "granted" {
		t.Fatalf("consent = %v", consent)
	}
}

func TestOverviewShowsAnUnreadableConsentAsInactive(t *testing.T) {
	gate := enabledGate()
	gate.consent, gate.err = agentmonitoring.Consent{}, agentmonitoring.ErrUnavailable
	rec := call(serve(t, &fakeStore{}, gate), http.MethodGet, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring", "admin", auth.AuthenticationSourceSession, "")
	var body Overview
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || body.Consent.Active {
		t.Fatalf("%d %+v err = %v", rec.Code, body, err)
	}
}

func TestAHandlerWithoutAStoreAnswers503(t *testing.T) {
	router := chi.NewRouter()
	New(nil, nil, nil).Mount(router, func(string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler { return next }
	})
	if rec := call(router, http.MethodGet, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring", "admin", auth.AuthenticationSourceSession, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
}

// A grant is asked "since when does a grant count": the time the platform switch
// was last turned on. Without it the store cannot tell a grant that still counts
// from one the switch cycle made void, and the project could not renew it.
func TestGrantCarriesTheTimeThePlatformSwitchWasLastTurnedOn(t *testing.T) {
	store := &fakeStore{}
	gate := enabledGate()
	turnedOn := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	gate.platform.EnabledSince = turnedOn
	router := serve(t, store, gate)
	rec := call(router, http.MethodPut, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/consent", "admin", auth.AuthenticationSourceSession, `{"granted":true}`)
	if rec.Code != http.StatusOK || len(store.sinces) != 1 || !store.sinces[0].Equal(turnedOn) {
		t.Fatalf("grant: %d %s since = %v, want %v", rec.Code, rec.Body, store.sinces, turnedOn)
	}
}

// The list is read for the person who asks (an agent in a folder that denies
// them access is left out by the store), so the handler must name that person.
func TestOverviewAndRemoveNameTheCallerToTheStore(t *testing.T) {
	store := &fakeStore{}
	router := serve(t, store, enabledGate())
	if rec := call(router, http.MethodGet, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring", "editor", auth.AuthenticationSourceSession, ""); rec.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", rec.Code, rec.Body)
	}
	if len(store.viewers) != 1 || store.viewers[0] != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("the list was read for %v, want the caller 7", store.viewers)
	}
}

// The people whose chats may be scored are told so: a viewer reads the notice,
// a non-member does not, and an unreadable consent is never answered as "no".
func TestNoticeTellsEveryChatReader(t *testing.T) {
	since := time.Now().Add(-time.Hour)
	open := fakeGate{consent: agentmonitoring.Consent{ID: objectids.V4FromTestNumber[objectids.ObjectID](1), Granted: true, GrantedAt: time.Now(), PlatformEnabled: true, PlatformEnabledSince: since}}
	const path = "/projects/00000000-0000-0000-0000-000000000003/agent_monitoring/notice"
	for name, tc := range map[string]struct {
		gate fakeGate
		role string
		code int
		body string
	}{
		"consent on":         {open, "viewer", http.StatusOK, `{"chat_history_scored":true}`},
		"never decided":      {fakeGate{}, "viewer", http.StatusOK, `{"chat_history_scored":false}`},
		"not a member":       {open, "stranger", http.StatusForbidden, ""},
		"no chat permission": {open, "editor", http.StatusForbidden, ""},
		"unreadable":         {fakeGate{err: agentmonitoring.ErrUnavailable}, "viewer", http.StatusInternalServerError, ""},
	} {
		t.Run(name, func(t *testing.T) {
			rec := call(serve(t, &fakeStore{}, tc.gate), http.MethodGet, path, tc.role, auth.AuthenticationSourceSession, "")
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.code, rec.Body)
			}
			if tc.body != "" && strings.TrimSpace(rec.Body.String()) != tc.body {
				t.Fatalf("body = %s, want %s", rec.Body, tc.body)
			}
		})
	}
}
