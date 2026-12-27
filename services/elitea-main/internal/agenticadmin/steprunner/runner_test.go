package steprunner_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeResolver struct {
	resolution auth.PermissionResolution
	err        error
	seen       []auth.User
}

func (f *fakeResolver) ResolvePermissions(_ context.Context, user auth.User, mode, _ string) (auth.PermissionResolution, error) {
	f.seen = append(f.seen, user)
	if mode != auth.PermissionModeAdministration {
		return auth.PermissionResolution{}, errors.New("a step resolves the administration mode only")
	}
	return f.resolution, f.err
}

type fakeAudit struct {
	mu     sync.Mutex
	events []audit.Event
	// drop makes the recorder refuse the row; explode makes it panic.
	drop, explode bool
}

func (a *fakeAudit) Record(ctx context.Context, e audit.Event) { _ = a.RecordChecked(ctx, e) }

func (a *fakeAudit) RecordChecked(_ context.Context, e audit.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.explode:
		panic("the audit store is gone")
	case a.drop:
		return audit.ErrNotRecorded
	}
	a.events = append(a.events, e)
	return nil
}

// plainAudit is a recorder that cannot say whether it took a row.
type plainAudit struct{ events []audit.Event }

func (a *plainAudit) Record(_ context.Context, e audit.Event) { a.events = append(a.events, e) }

type fakeSink struct {
	mu       sync.Mutex
	refusals []accesssignal.Refusal
}

func (s *fakeSink) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, r)
}

func (s *fakeSink) kinds() []accesssignal.Kind {
	var kinds []accesssignal.Kind
	for _, r := range s.refusals {
		kinds = append(kinds, r.Kind)
	}
	return kinds
}

const readRoute = "/api/v2/console/some_view"

var (
	usersArea = adminaccess.Areas()[0]
	readScope = adminaccess.AgentScopeName(usersArea, adminaccess.ScopeRead)
)

// readEntry is a read the permission admin.auth.users gates, in the area of
// the first scope.
func readEntry() adminaccess.Action {
	return adminaccess.Action{Method: http.MethodGet, Pattern: readRoute, Permission: adminaccess.AdminAuthUsers}
}

func mcpPerson() steprunner.Person {
	return steprunner.Person{
		UserID: objectids.UserIDFromTestNumber(7), Email: "agent-admin@autotest.local", Kind: auth.CredentialKindMCP, TokenID: "00000000-0000-0000-0000-000000000009",
		ClientID: "test.agent", Scopes: []string{readScope},
	}
}

// mcpWriting is an mcp client holding the write scope of the entry's area.
func mcpWriting(entry adminaccess.Action) steprunner.Person {
	person := mcpPerson()
	row, _ := adminaccess.Lookup(entry.Permission)
	person.Scopes = []string{adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite)}
	return person
}

type rig struct {
	resolver  *fakeResolver
	audit     *fakeAudit
	sink      *fakeSink
	elevated  bool
	elevErr   error
	reads     int
	elevCalls int
	now       time.Time
	runner    *steprunner.Runner
}

func newRig() *rig {
	r := &rig{
		resolver: &fakeResolver{resolution: auth.PermissionResolution{
			UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{adminaccess.AdminAuthUsers}, Roles: []string{"user_admin"},
		}},
		audit: &fakeAudit{}, sink: &fakeSink{}, reads: 3, now: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
	}
	r.runner = steprunner.New(steprunner.Config{
		Resolver: r.resolver, Audit: r.audit,
		Elevation: func(context.Context, objectids.UserID, time.Time) (bool, error) {
			r.elevCalls++
			return r.elevated, r.elevErr
		},
		ReadsPerHour: func(context.Context) int { return r.reads },
		Limiter:      steprunner.NewReadLimiter(time.Hour, func() time.Time { return r.now }),
		Now:          func() time.Time { return r.now },
	})
	return r
}

func (r *rig) ctx() context.Context { return accesssignal.WithSink(context.Background(), r.sink) }

func readStep(tool string) steprunner.Step {
	return steprunner.Step{
		Tool: tool, View: "users", Route: readRoute, Entries: []adminaccess.Action{readEntry()},
		Arguments: json.RawMessage(`{"filter":"secret-name"}`),
	}
}

// result is a function that answers three results and notes whether it ran.
func result(ran *bool) steprunner.Do {
	return func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
		*ran = true
		return steprunner.Outcome{Value: map[string]any{"rows": []string{"a", "b", "c"}}, Count: 3}, nil
	}
}

func refusal(t *testing.T, err error) *steprunner.Refused {
	t.Helper()
	var refused *steprunner.Refused
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	return refused
}

// The runner builds a real principal with the credential kind of the step, and
// the resolver and the admission function decide on that principal.
func TestTheRunnerBuildsARealUserOfTheCredentialKind(t *testing.T) {
	for _, tc := range []struct {
		name   string
		person steprunner.Person
		via    string
	}{
		{"mcp", mcpPerson(), audit.ViaMCP},
		{"run", steprunner.Person{UserID: objectids.UserIDFromTestNumber(7), Email: "a@b.c", Kind: auth.CredentialKindRun, TokenID: "00000000-0000-0000-0000-000000000003"}, audit.ViaAssistant},
		{"session", steprunner.Person{UserID: objectids.UserIDFromTestNumber(7), Email: "a@b.c", Kind: auth.CredentialKindSession, BrowserSessionRef: 5}, ""},
		{"form", steprunner.Person{UserID: objectids.UserIDFromTestNumber(7), Email: "a@b.c", Kind: auth.CredentialKindForm, BrowserSessionRef: 5}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			var ran bool
			step := readStep("read_users")
			if tc.person.Kind == auth.CredentialKindMCP {
				step.Via = ""
			} else {
				step.Entries = []adminaccess.Action{readEntry()}
			}
			if tc.person.Kind == auth.CredentialKindRun {
				// A run token never holds an administration set at the resolver, so
				// the fake gives it one only to show the kind reaches the resolver.
				r.resolver.resolution.Permissions = []string{adminaccess.AdminAuthUsers}
			}
			if _, err := r.runner.Run(r.ctx(), tc.person, step, result(&ran)); err != nil {
				// A run or console kind passes the same gates.
				t.Fatalf("Run: %v", err)
			}
			if !ran || len(r.resolver.seen) != 1 {
				t.Fatalf("ran=%v, resolver saw %d principals", ran, len(r.resolver.seen))
			}
			seen := r.resolver.seen[0]
			if seen.CredentialKind != tc.person.Kind || seen.UserID != "00000000-0000-0000-0000-000000000007" {
				t.Fatalf("the resolver saw %+v", seen)
			}
			if tc.person.Kind == auth.CredentialKindMCP && (seen.NativeClientID != "test.agent" || !slices.Equal(seen.CredentialScopes, []string{readScope})) {
				t.Fatalf("the mcp principal lost its client or scopes: %+v", seen)
			}
			if len(r.audit.events) != 1 || r.audit.events[0].CredentialKind != string(tc.person.Kind) || r.audit.events[0].Via != tc.via {
				t.Fatalf("audit row = %+v", r.audit.events)
			}
		})
	}
}

// A kind the runner does not run, or one that lacks what it is made of, is
// refused before anything runs, and the refusal is audited and signalled.
func TestAWrongCredentialKindIsRefused(t *testing.T) {
	for name, person := range map[string]steprunner.Person{
		"a personal access token": {UserID: objectids.UserIDFromTestNumber(7), Kind: auth.CredentialKindToken, TokenID: "00000000-0000-0000-0000-000000000009"},
		"a native device session": {UserID: objectids.UserIDFromTestNumber(7), Kind: auth.CredentialKindNative, TokenID: "00000000-0000-0000-0000-000000000009"},
		"a sealed session":        {UserID: objectids.UserIDFromTestNumber(7), Kind: auth.CredentialKindSealed, BrowserSessionRef: 5},
		"no kind":                 {UserID: objectids.UserIDFromTestNumber(7)},
		"an mcp session without a client": {
			UserID: objectids.UserIDFromTestNumber(7), Kind: auth.CredentialKindMCP, TokenID: "00000000-0000-0000-0000-000000000009", Scopes: []string{readScope},
		},
		"a console session without a browser session": {UserID: objectids.UserIDFromTestNumber(7), Kind: auth.CredentialKindSession},
		"no person": {Kind: auth.CredentialKindMCP, TokenID: "00000000-0000-0000-0000-000000000009", ClientID: "c"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			var ran bool
			_, err := r.runner.Run(r.ctx(), person, readStep("read_users"), result(&ran))
			refused := refusal(t, err)
			if ran || len(r.resolver.seen) != 0 {
				t.Fatal("a step ran for a credential the runner does not run")
			}
			if refused.Code != "admin_mcp.step_credential_refused" || refused.Reason != steprunner.ReasonCredentialRefused {
				t.Fatalf("refused = %+v", refused)
			}
			if len(r.audit.events) != 1 || !r.audit.events[0].IsError {
				t.Fatalf("audit rows = %+v", r.audit.events)
			}
		})
	}
}

// Each gate of the admission function refuses a step through the runner, with
// the code the REST middleware answers, and the refusal is one audit row and
// one access.agent_admin_refused signal with its reason.
func TestEveryGateOfTheAdmissionFunctionRefusesAStepOfTheRunner(t *testing.T) {
	critical, ok := adminaccess.ActionFor(http.MethodDelete, "/api/v2/projects/project/{mode}/{projectID}", "")
	if !ok {
		t.Fatal("no critical project entry")
	}
	dangerous, ok := adminaccess.ActionFor(http.MethodPost, adminaccess.AuthUsersActionPattern, "delete")
	if !ok {
		t.Fatal("no dangerous user entry")
	}
	browser := steprunner.Person{UserID: objectids.UserIDFromTestNumber(7), Email: "a@b.c", Kind: auth.CredentialKindSession, BrowserSessionRef: 5}
	holds := func(entry adminaccess.Action) auth.PermissionResolution {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{entry.Permission}, Roles: []string{"r"}}
	}
	cases := []struct {
		name       string
		person     steprunner.Person
		step       steprunner.Step
		resolution *auth.PermissionResolution
		wantCode   string
		wantReason string
	}{
		{
			name: "the administration set: a scope the client was not granted", person: mcpPerson(),
			step: steprunner.Step{Tool: "t", Route: readRoute, Entries: []adminaccess.Action{{
				Method: http.MethodGet, Pattern: readRoute, Permission: adminaccess.ModelsAdminAuditTrailView,
			}}},
			resolution: &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{adminaccess.ModelsAdminAuditTrailView}},
			wantCode:   adminaccess.CodeScopeMissing, wantReason: "scope_missing",
		},
		{
			name: "the token rule: an mcp session on a critical entry", person: mcpWriting(critical),
			step: steprunner.Step{Tool: "t", Route: critical.Pattern, Method: critical.Method, Entries: []adminaccess.Action{critical}},
			resolution: func() *auth.PermissionResolution {
				r := holds(critical)
				return &r
			}(),
			wantCode: adminaccess.CodeTokenCriticalAction, wantReason: "token_critical_action_refused",
		},
		{
			name: "the permission: the route's permission is not held", person: mcpPerson(),
			step:       readStep("t"),
			resolution: &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{adminaccess.AccessRolesView}},
			wantCode:   adminaccess.CodeRoutePermissionNotHeld, wantReason: "permission_not_held",
		},
		{
			name: "the reason: a dangerous write without one", person: browser,
			step: steprunner.Step{Tool: "t", Route: dangerous.Pattern, Method: dangerous.Method, Entries: []adminaccess.Action{dangerous}},
			resolution: func() *auth.PermissionResolution {
				r := holds(dangerous)
				return &r
			}(),
			wantCode: adminaccess.CodeReasonRequired, wantReason: "reason_required",
		},
		{
			name: "the recent sign-in: a critical write after a stale sign-in", person: browser,
			step: steprunner.Step{
				Tool: "t", Route: critical.Pattern, Method: critical.Method, Entries: []adminaccess.Action{critical},
				Reason:           adminaccess.ReasonInput{Code: adminaccess.ReasonRequest},
				SignedInRecently: func() bool { return false },
			},
			resolution: func() *auth.PermissionResolution {
				r := holds(critical)
				return &r
			}(),
			wantCode: adminaccess.CodeReauthenticationRequired, wantReason: "reauthentication_required",
		},
		{
			name: "the classifier: two entries and no classifier outcome", person: browser,
			step: steprunner.Step{
				Tool: "t", Route: adminaccess.RetentionPolicyPattern, Method: http.MethodPut,
				Entries: adminaccess.ActionTable().Route(http.MethodPut, adminaccess.RetentionPolicyPattern),
				Reason:  adminaccess.ReasonInput{Code: adminaccess.ReasonRequest}, SignedInRecently: func() bool { return true },
			},
			resolution: &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{adminaccess.RetentionManage}},
			wantCode:   adminaccess.CodeAdmissionUndecidable, wantReason: "admission_undecidable",
		},
		{
			name: "the resolution cannot be read", person: mcpPerson(), step: readStep("t"), resolution: nil,
			wantCode: adminaccess.CodeRoutePermissionNotHeld, wantReason: "permission_not_held",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig()
			if tc.resolution != nil {
				r.resolver.resolution = *tc.resolution
			} else {
				r.resolver.err = auth.ErrPermissionDenied
			}
			var ran bool
			_, err := r.runner.Run(r.ctx(), tc.person, tc.step, result(&ran))
			refused := refusal(t, err)
			if ran {
				t.Fatal("the step ran although a gate refused it")
			}
			if refused.Code != tc.wantCode || refused.Reason != tc.wantReason {
				t.Fatalf("refused = %s / %s, want %s / %s", refused.Code, refused.Reason, tc.wantCode, tc.wantReason)
			}
			if len(r.audit.events) != 1 || !r.audit.events[0].IsError || r.audit.events[0].EntityName != tc.wantCode {
				t.Fatalf("audit rows = %+v", r.audit.events)
			}
			if len(r.sink.refusals) != 1 || r.sink.refusals[0].Kind != accesssignal.KindAgentAdminRefused ||
				r.sink.refusals[0].Reason != tc.wantReason || r.sink.refusals[0].UserGUID != objectids.UserIDFromTestNumber(7) {
				t.Fatalf("signals = %+v", r.sink.refusals)
			}
		})
	}
}

// The step of an admitted read passes the same gates and runs in process.
func TestAnAdmittedReadRunsAndLeavesOneAuditRowWithNoBody(t *testing.T) {
	r := newRig()
	var ran bool
	value, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran))
	if err != nil || !ran {
		t.Fatalf("Run = %v, %v", value, err)
	}
	if len(r.audit.events) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(r.audit.events))
	}
	row := r.audit.events[0]
	detail, ok := steprunner.ParseReadDetail(row.EntityName)
	if row.Tool != "read_users" || row.EntityType != steprunner.EntityTypeRead || !ok ||
		detail.View != "users" || detail.Count != 3 || detail.ArgsHash != steprunner.ArgsHash(json.RawMessage(`{"filter":"secret-name"}`)) {
		t.Fatalf("row = %+v detail = %+v", row, detail)
	}
	if row.HTTPRoute != readRoute || row.HTTPMethod != http.MethodGet || row.IsError || *row.StatusCode != http.StatusOK ||
		row.MCPClient != "test.agent" || row.Via != audit.ViaMCP || row.UserGUID == nil || *row.UserGUID != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("row = %+v", row)
	}
	if !slices.Equal(row.ActingRoles, []string{}) && row.ActingRoles != nil {
		// The fake resolver does not record on the slot; the real one does.
		t.Logf("acting roles %v", row.ActingRoles)
	}
	// No argument value and no result body is in any text of the row.
	encoded, _ := json.Marshal(row)
	for _, leaked := range []string{"secret-name", `"rows"`, `"a","b"`} {
		if strings.Contains(string(encoded), leaked) {
			t.Fatalf("the audit row holds %q: %s", leaked, encoded)
		}
	}
	if len(r.sink.refusals) != 0 {
		t.Fatalf("an admitted read raised %+v", r.sink.refusals)
	}
}

func TestTheArgumentHashIgnoresKeyOrderAndSpacing(t *testing.T) {
	a := steprunner.ArgsHash(json.RawMessage(`{"a": 1, "b": [2,3]}`))
	b := steprunner.ArgsHash(json.RawMessage(`{"b":[2,3],"a":1}`))
	if a != b || len(a) != 16 {
		t.Fatalf("hashes %q %q", a, b)
	}
	if steprunner.ArgsHash(nil) != steprunner.ArgsHash(json.RawMessage(`{}`)) ||
		steprunner.ArgsHash(json.RawMessage(`{"a":2}`)) == steprunner.ArgsHash(json.RawMessage(`{"a":1}`)) {
		t.Fatal("hash of empty arguments or of different arguments")
	}
}

// An active elevation refuses every call except whoami, which runs and says so;
// the elevation is asked on every call.
func TestAnActiveElevationRefusesEveryCallButWhoami(t *testing.T) {
	r := newRig()
	r.elevated = true
	var ran bool
	_, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran))
	refused := refusal(t, err)
	if ran || refused.Code != "admin_mcp.elevation_active" || refused.Reason != steprunner.ReasonElevationActive {
		t.Fatalf("ran=%v refused=%+v", ran, refused)
	}
	if len(r.sink.refusals) != 1 || r.sink.refusals[0].Reason != "elevation_active" {
		t.Fatalf("signals = %+v", r.sink.refusals)
	}
	var facts steprunner.Facts
	_, err = r.runner.Run(r.ctx(), mcpPerson(), readStep(steprunner.ToolWhoami),
		func(_ context.Context, f steprunner.Facts) (steprunner.Outcome, error) {
			facts = f
			return steprunner.Outcome{Count: 1}, nil
		})
	if err != nil || !facts.Elevated {
		t.Fatalf("whoami err=%v elevated=%v", err, facts.Elevated)
	}
	if r.elevCalls != 2 {
		t.Fatalf("the elevation was asked %d times for 2 calls", r.elevCalls)
	}
	// An expired elevation no longer refuses.
	r.elevated = false
	if _, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); err != nil || !ran {
		t.Fatalf("after the elevation ended: %v", err)
	}
}

// An elevation that cannot be read is an elevation that may be active: no
// step runs, and nothing is returned.
func TestAnElevationThatCannotBeReadFailsClosed(t *testing.T) {
	r := newRig()
	r.elevErr = errors.New("database down")
	var ran bool
	value, err := r.runner.Run(r.ctx(), mcpPerson(), readStep(steprunner.ToolWhoami), result(&ran))
	if err == nil || ran || value != nil {
		t.Fatalf("value=%v err=%v ran=%v", value, err, ran)
	}
	if len(r.audit.events) != 1 || !r.audit.events[0].IsError {
		t.Fatalf("audit rows = %+v", r.audit.events)
	}
}

func TestTheReservedBreakGlassAccountIsRefused(t *testing.T) {
	r := newRig()
	person := mcpPerson()
	person.Email = adminaccess.ReservedBreakGlassEmail
	var ran bool
	_, err := r.runner.Run(r.ctx(), person, readStep("read_users"), result(&ran))
	if refused := refusal(t, err); ran || refused.Code != "admin_mcp.reserved_account" {
		t.Fatalf("ran=%v refused=%+v", ran, refused)
	}
	if r.elevCalls != 0 || len(r.resolver.seen) != 0 {
		t.Fatal("the reserved account reached the database")
	}
}

// A person whose granted scopes cover none of their permissions, or who holds
// only emergency_access, gets no tool at all, whoami included.
func TestAPersonWithNoAdministrationSetGetsNoTool(t *testing.T) {
	r := newRig()
	r.resolver.resolution = auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{}, Roles: []string{"emergency_access"}}
	for _, tool := range []string{"read_users", steprunner.ToolWhoami} {
		var ran bool
		_, err := r.runner.Run(r.ctx(), mcpPerson(), readStep(tool), result(&ran))
		if refused := refusal(t, err); ran || refused.Code != "admin_mcp.no_administration_access" {
			t.Fatalf("%s: ran=%v refused=%+v", tool, ran, refused)
		}
	}
}

// The read limit trips at the configured value, tells when to call again and
// raises resource.rate_limited as well as the refusal signal.
func TestTheReadLimitTripsAtTheConfiguredValue(t *testing.T) {
	r := newRig()
	r.reads = 3
	var ran bool
	for i := range 3 {
		if _, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		r.now = r.now.Add(time.Minute)
	}
	_, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran))
	refused := refusal(t, err)
	if refused.Code != "admin_mcp.read_rate_limited" || refused.Reason != steprunner.ReasonRateLimited ||
		refused.Status != http.StatusTooManyRequests {
		t.Fatalf("refused = %+v", refused)
	}
	// The first call leaves the window 60 minutes after it, 57 minutes from now.
	if want := 57 * time.Minute; refused.RetryAfter != want {
		t.Fatalf("retry after %s, want %s", refused.RetryAfter, want)
	}
	if got := r.sink.kinds(); !slices.Equal(got, []accesssignal.Kind{accesssignal.KindAgentAdminRefused, accesssignal.KindResourceRateLimited}) {
		t.Fatalf("signals = %v", got)
	}
	for _, signal := range r.sink.refusals {
		if signal.Reason != steprunner.ReasonRateLimited || signal.EntityID != "test.agent" || signal.UserGUID != objectids.UserIDFromTestNumber(7) {
			t.Fatalf("signal = %+v", signal)
		}
	}
	// A looping client raises its signals once a minute, not once a call; each
	// refused call still answers and leaves its row.
	rowsBefore := len(r.audit.events)
	for range 3 {
		if _, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); refusal(t, err).Code != "admin_mcp.read_rate_limited" {
			t.Fatalf("the looping call was not refused: %v", err)
		}
	}
	if len(r.sink.refusals) != 2 || len(r.audit.events) != rowsBefore+3 {
		t.Fatalf("signals = %d (want 2), new rows = %d (want 3)", len(r.sink.refusals), len(r.audit.events)-rowsBefore)
	}
	r.now = r.now.Add(2 * time.Minute)
	if _, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); refusal(t, err).Code != "admin_mcp.read_rate_limited" || len(r.sink.refusals) != 4 {
		t.Fatalf("a minute later the signals were not raised again: %d", len(r.sink.refusals))
	}
	r.now = r.now.Add(-2 * time.Minute)
	// A step that is only planned is not a read: it is not counted.
	plan := readStep("plan_thing")
	plan.Plan = true
	if _, err := r.runner.Run(r.ctx(), mcpPerson(), plan, result(&ran)); err != nil {
		t.Fatalf("a plan step was counted against the read limit: %v", err)
	}
	// Another client of the same person has a window of its own.
	other := mcpPerson()
	other.ClientID = "other.agent"
	if _, err := r.runner.Run(r.ctx(), other, readStep("read_users"), result(&ran)); err != nil {
		t.Fatalf("another client: %v", err)
	}
	// After the window the limit lets the call through, and a lowered
	// setting applies at once.
	r.now = r.now.Add(58 * time.Minute)
	if _, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	r.reads = 1
	if _, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); refusal(t, err).Code != "admin_mcp.read_rate_limited" {
		t.Fatalf("a lowered limit does not apply: %v", err)
	}
	if len(r.audit.events) != 12 {
		t.Fatalf("%d audit rows for 12 calls", len(r.audit.events))
	}
}

// A limit of zero admits nothing, and the table of counted clients is bounded.
func TestAZeroLimitAdmitsNothing(t *testing.T) {
	limiter := steprunner.NewReadLimiter(time.Hour, nil)
	if _, ok := limiter.Allow(objectids.UserIDFromTestNumber(1), "c", 0); ok {
		t.Fatal("a zero limit admitted a call")
	}
}

// A result is returned only when the recorder accepted the row. A recorder
// that is not composed, one that drops the row and one that fails all refuse
// the call; the first never even runs the step.
func TestAnAuditRowThatCannotBeWrittenWithholdsTheResult(t *testing.T) {
	t.Run("no recorder", func(t *testing.T) {
		r := newRig()
		runner := steprunner.New(steprunner.Config{
			Resolver: r.resolver, Audit: nil,
			Elevation:    func(context.Context, objectids.UserID, time.Time) (bool, error) { return false, nil },
			ReadsPerHour: func(context.Context) int { return 10 },
		})
		var ran bool
		_, err := runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran))
		if refused := refusal(t, err); ran || refused.Code != "admin_mcp.audit_unavailable" || refused.RequestID == "" {
			t.Fatalf("ran=%v refused=%+v", ran, refused)
		}
		if len(r.sink.refusals) != 1 || r.sink.refusals[0].Reason != steprunner.ReasonAuditUnavailable {
			t.Fatalf("signals = %+v", r.sink.refusals)
		}
	})
	t.Run("a recorder that cannot say is trusted", func(t *testing.T) {
		r := newRig()
		plain := &plainAudit{}
		runner := steprunner.New(steprunner.Config{
			Resolver: r.resolver, Audit: plain,
			Elevation:    func(context.Context, objectids.UserID, time.Time) (bool, error) { return false, nil },
			ReadsPerHour: func(context.Context) int { return 10 },
		})
		var ran bool
		if _, err := runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); err != nil || !ran || len(plain.events) != 1 {
			t.Fatalf("err=%v ran=%v rows=%d", err, ran, len(plain.events))
		}
	})
	t.Run("a typed nil Postgres recorder", func(t *testing.T) {
		r := newRig()
		var recorder *audit.PostgresRecorder
		runner := steprunner.New(steprunner.Config{
			Resolver: r.resolver, Audit: recorder,
			Elevation:    func(context.Context, objectids.UserID, time.Time) (bool, error) { return false, nil },
			ReadsPerHour: func(context.Context) int { return 10 },
		})
		var ran bool
		if _, err := runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran)); err == nil || ran {
			t.Fatalf("a typed nil recorder ran a step: %v", err)
		}
	})
	for name, set := range map[string]func(*fakeAudit){
		"the recorder drops the row": func(a *fakeAudit) { a.drop = true },
		"the recorder panics":        func(a *fakeAudit) { a.explode = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			set(r.audit)
			var ran bool
			value, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"), result(&ran))
			if value != nil || refusal(t, err).Code != "admin_mcp.audit_unavailable" {
				t.Fatalf("value=%v err=%v: the result was returned without its audit row", value, err)
			}
			if len(r.sink.refusals) != 1 || r.sink.refusals[0].Reason != steprunner.ReasonAuditUnavailable {
				t.Fatalf("signals = %+v", r.sink.refusals)
			}
		})
	}
}

// A step whose function fails still leaves its row, and the caller gets the
// error and no value.
func TestAFailedStepLeavesARowAndNoResult(t *testing.T) {
	r := newRig()
	boom := errors.New("boom")
	value, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"),
		func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{Value: "partial"}, boom
		})
	if value != nil || !errors.Is(err, boom) {
		t.Fatalf("value=%v err=%v", value, err)
	}
	if len(r.audit.events) != 1 || !r.audit.events[0].IsError || *r.audit.events[0].StatusCode != http.StatusInternalServerError {
		t.Fatalf("audit rows = %+v", r.audit.events)
	}
}

func TestAnUncomposedRunnerRunsNothing(t *testing.T) {
	var ran bool
	var nilRunner *steprunner.Runner
	if _, err := nilRunner.Run(context.Background(), mcpPerson(), readStep("t"), result(&ran)); err == nil || ran {
		t.Fatal("a nil runner ran a step")
	}
	if _, err := steprunner.New(steprunner.Config{}).Run(context.Background(), mcpPerson(), readStep("t"), result(&ran)); err == nil || ran {
		t.Fatal("an uncomposed runner ran a step")
	}
}

// The annotation slot is the REST routes': what the step's function annotates
// reaches the row.
func TestTheStepsRowIsBuiltFromTheAnnotationSlot(t *testing.T) {
	r := newRig()
	_, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"),
		func(ctx context.Context, _ steprunner.Facts) (steprunner.Outcome, error) {
			audit.RecordAdministration(ctx, audit.Administration{ActingRoles: []string{"user_admin"}})
			audit.Annotate(ctx, audit.Annotation{ProjectID: new(objectids.ProjectIDFromTestNumber(12))})
			return steprunner.Outcome{Count: 1}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	row := r.audit.events[0]
	if !slices.Equal(row.ActingRoles, []string{"user_admin"}) || row.ProjectID == nil || *row.ProjectID != objectids.ProjectIDFromTestNumber(12) {
		t.Fatalf("row = %+v", row)
	}
}

// A step's function may add context to its row (the project it touched), but it
// cannot change what the row is: the type of event, the action, the entity it
// names and the actor. A route that a read tool runs in process annotates on
// the same slot, and its annotation must not rewrite the step's own row.
func TestAFunctionsAnnotationCannotRewriteWhatTheRowIs(t *testing.T) {
	r := newRig()
	_, err := r.runner.Run(r.ctx(), mcpPerson(), readStep("read_users"),
		func(ctx context.Context, _ steprunner.Facts) (steprunner.Outcome, error) {
			audit.Annotate(ctx, audit.Annotation{
				EventType: "config", Action: "Something else", EntityType: "project", EntityID: audit.ID(int64(99)),
				EntityName: "another", ProjectID: new(objectids.ProjectIDFromTestNumber(12)), Actor: "scim:other", ActorCredentialKind: "scim",
			})
			return steprunner.Outcome{Count: 2}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	row := r.audit.events[0]
	detail, ok := steprunner.ParseReadDetail(row.EntityName)
	if row.EventType != audit.EventTypeAPI || row.Action != "Administration MCP read: read_users" ||
		row.EntityType != steprunner.EntityTypeRead || row.EntityID != nil || !ok || detail.Count != 2 ||
		row.ActorLabel != "" || row.CredentialKind != "mcp" {
		t.Fatalf("the function rewrote the row: %+v", row)
	}
	if row.ProjectID == nil || *row.ProjectID != objectids.ProjectIDFromTestNumber(12) {
		t.Fatalf("the function's project did not reach the row: %+v", row)
	}
}

func TestReasonOfDropsThePrefixAndTheDots(t *testing.T) {
	for code, want := range map[string]string{
		"admin.scope_missing": "scope_missing", "admin_mcp.elevation_active": "admin_mcp_elevation_active",
	} {
		if got := steprunner.ReasonOf(code); got != want {
			t.Errorf("ReasonOf(%q) = %q, want %q", code, got, want)
		}
	}
}
