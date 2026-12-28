package adminmcp

// plan_user_lifecycle (ADR-0064 decision 3; story M2.6, issue 3834), without a
// database. The same rules over the real router and PostgreSQL are in
// internal/api (admin_mcp_plan_users_postgres_integration_test.go).

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consolemode"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
)

type fakeUserFacts struct {
	rows        map[objectids.UserID]UserRow
	lastAdmin   *adminaccess.Refusal
	lastAdminOf [][]objectids.UserID
}

func (f *fakeUserFacts) User(_ context.Context, ref UserRef) (UserRow, bool, error) {
	for _, row := range f.rows {
		if ref.ID.Valid() && row.ID == ref.ID || ref.Email != "" && strings.EqualFold(row.Email, ref.Email) {
			return row, true, nil
		}
	}
	return UserRow{}, false, nil
}

func (f *fakeUserFacts) LastAdministrator(_ context.Context, ids []objectids.UserID) (*adminaccess.Refusal, error) {
	f.lastAdminOf = append(f.lastAdminOf, ids)
	return f.lastAdmin, nil
}

var (
	selfID  = objectids.UserIDFromTestNumber(7)
	aliceID = objectids.UserIDFromTestNumber(21)
	bobID   = objectids.UserIDFromTestNumber(22)
	carolID = objectids.UserIDFromTestNumber(23)
)

type userRig struct {
	*writeRig
	deps  UserDeps
	facts *fakeUserFacts
	// personalScope and personalExternal are the two rules of ADR-0064 decision 7;
	// both hold unless a test turns one off.
	personalScope, personalExternal bool
}

func newUserRig(t *testing.T) *userRig {
	t.Helper()
	r := &userRig{writeRig: newWriteRig(t), facts: &fakeUserFacts{rows: map[objectids.UserID]UserRow{
		selfID:  {ID: selfID, Name: "Self Person", Email: "self@example.org"},
		aliceID: {ID: aliceID, Name: "Alice Example", Email: "alice@example.org"},
		bobID:   {ID: bobID, Name: "Bob Example", Email: "bob@example.org", Suspended: true},
		carolID: {ID: carolID, Name: "Platform", Email: "system_user_9@centry.user", System: true},
	}}}
	r.personalScope, r.personalExternal = true, true
	r.deps = UserDeps{Runner: r.runner, Plans: r.maker, Facts: r.facts, Routes: r.caller, Writes: func(context.Context) bool { return r.writes },
		PersonalDataExternal: func(context.Context) bool { return r.personalExternal }}
	return r
}

func (r *userRig) plan(t *testing.T, arguments string) (map[string]any, error) {
	t.Helper()
	scopes := declScopes(UserLifecycleDecl)
	if r.personalScope {
		scopes = append(scopes, adminaccess.AgentScopePersonalData)
	}
	got, err := UserTools(r.deps)[0].Run(context.Background(), userWith(scopes), json.RawMessage(arguments))
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(got)
	var out map[string]any
	_ = json.Unmarshal(encoded, &out)
	return out, nil
}

func (r *userRig) planned(t *testing.T, arguments string) plans.NewPlan {
	t.Helper()
	if _, err := r.plan(t, arguments); err != nil {
		t.Fatalf("%s: %v", arguments, err)
	}
	if len(r.maker.made) == 0 {
		t.Fatalf("%s: no plan", arguments)
	}
	return r.maker.made[len(r.maker.made)-1]
}

func (r *userRig) refusedFor(t *testing.T, arguments, argument string) {
	t.Helper()
	before := len(r.maker.made)
	_, err := r.plan(t, arguments)
	var refused *ArgumentError
	if !errors.As(err, &refused) || refused.Argument != argument {
		t.Fatalf("%s: got %v, want the argument %q", arguments, err, argument)
	}
	if len(r.maker.made) != before {
		t.Fatalf("%s: a plan was made", arguments)
	}
}

func (r *userRig) kind(t *testing.T, name string) plans.Kind {
	t.Helper()
	return kindNamed(t, UserKinds(r.deps), name)
}

func userArg(id objectids.UserID) string { return `{"user_id":"` + id.String() + `"}` }

// A suspension is dangerous, a reactivation is not, a removal is dangerous: each
// step is on the entry of its action, and a client cannot apply a dangerous one.
func TestEachActionIsPlannedOnItsOwnEntryAndLevel(t *testing.T) {
	r := newUserRig(t)
	cases := []struct {
		action, entry string
		level         plans.Level
		method        string
		route         string
	}{
		{"suspend", adminaccess.OutcomeSuspend, plans.LevelDangerous, http.MethodPut, userSuspendRoute},
		{"reactivate", adminaccess.OutcomeUnsuspend, plans.LevelNone, http.MethodPut, userSuspendRoute},
		{"remove", userDeleteAction, plans.LevelDangerous, http.MethodPost, authUsersRoute},
	}
	for _, c := range cases {
		target := aliceID
		if c.action == "reactivate" {
			target = bobID
		}
		made := r.planned(t, `{"action":"`+c.action+`","users":[`+userArg(target)+`]}`)
		step := made.Steps[0]
		if len(step.Entries) != 1 || step.Entries[0].Method != c.method || step.Entries[0].Pattern != c.route || step.Entries[0].Name != c.entry {
			t.Errorf("%s: %+v", c.action, step.Entries)
		}
		if level, console := LevelOfSpecs(made.Steps); level != c.level || console {
			t.Errorf("%s: level %s console %v", c.action, level, console)
		}
	}
	made := r.planned(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	out, calls := r.applyFromClient(t, r.planOf(made), UserLifecycleDecl)
	if out["status"] != "confirmation_required" || len(calls) != 0 && calls[len(calls)-1] == "apply" {
		t.Fatalf("%v %v", out, calls)
	}
}

// The set_admin_role entry is declared, because the tool reaches its route, and no
// plan is ever made on it: the entry is critical and console only.
func TestNoPlanIsEverMadeOnTheAssignmentOfAnAdministratorRole(t *testing.T) {
	entry, ok := UserLifecycleDecl.Entry(http.MethodPost, authUsersRoute, userSetAdminRoleAction)
	if !ok || !entry.ConsoleOnly || entry.Confirmation != plans.LevelCritical {
		t.Fatalf("%+v", entry)
	}
	r := newUserRig(t)
	for _, action := range []string{"suspend", "reactivate", "remove", "set_admin_role", "grant"} {
		_, err := r.plan(t, `{"action":"`+action+`","users":[`+userArg(aliceID)+`]}`)
		for _, made := range r.maker.made {
			for _, step := range made.Steps {
				if step.Entries[0].Name == userSetAdminRoleAction {
					t.Fatalf("%s: a plan on set_admin_role: %v", action, err)
				}
			}
		}
	}
	var refused *ArgumentError
	if _, err := r.plan(t, `{"action":"set_admin_role","users":[`+userArg(aliceID)+`]}`); !errors.As(err, &refused) {
		t.Fatalf("%v", err)
	}
}

// Who the plan can name: by id or by address, never both, nobody unknown, the
// reserved account or the platform's own accounts, and nobody twice.
func TestOnlyPeopleTheConsoleActsOnAreNamed(t *testing.T) {
	r := newUserRig(t)
	r.facts.rows[objectids.UserIDFromTestNumber(30)] = UserRow{ID: objectids.UserIDFromTestNumber(30), Email: "break-glass@example.org", Reserved: true}
	r.planned(t, `{"action":"suspend","users":[{"email":"Alice@Example.org"}]}`)
	r.refusedFor(t, `{"action":"suspend","users":[{"user_id":"`+aliceID.String()+`","email":"alice@example.org"}]}`, "users")
	r.refusedFor(t, `{"action":"suspend","users":[{}]}`, "users")
	r.refusedFor(t, `{"action":"suspend","users":[{"user_id":"not-an-id"}]}`, "users")
	r.refusedFor(t, `{"action":"suspend","users":[{"email":"nobody@example.org"}]}`, "users")
	r.refusedFor(t, `{"action":"suspend","users":[`+userArg(carolID)+`]}`, "users")
	r.refusedFor(t, `{"action":"suspend","users":[`+userArg(objectids.UserIDFromTestNumber(30))+`]}`, "users")
	r.refusedFor(t, `{"action":"remove","users":[`+userArg(aliceID)+`,`+userArg(aliceID)+`]}`, "users")
	r.refusedFor(t, `{"action":"remove","users":[{"email":"Person <alice@example.org>"}]}`, "users")
	// A suspension of a suspended account, a reactivation of an active one: nothing to do.
	r.refusedFor(t, `{"action":"suspend","users":[`+userArg(bobID)+`]}`, "users")
	r.refusedFor(t, `{"action":"reactivate","users":[`+userArg(aliceID)+`]}`, "users")
	r.refusedFor(t, `{"action":"dismiss","users":[`+userArg(aliceID)+`]}`, "action")
	r.refusedFor(t, `{"action":"suspend","users":[]}`, "users")
}

// The question the routes ask: a plan that would take the last administrator is
// refused while planning, with the route's own code, and no plan is made.
func TestTheLastAdministratorIsRefusedWithTheRoutesOwnCode(t *testing.T) {
	r := newUserRig(t)
	r.facts.lastAdmin = adminaccess.LastAdministrator()
	for _, action := range []string{"suspend", "remove"} {
		before := len(r.maker.made)
		_, err := r.plan(t, `{"action":"`+action+`","users":[`+userArg(aliceID)+`]}`)
		var refused *steprunner.Refused
		if !errors.As(err, &refused) || refused.Code != adminaccess.CodeLastAdministrator || refused.Status != http.StatusConflict ||
			!strings.Contains(refused.Message, "no administrator") {
			t.Fatalf("%s: %v", action, err)
		}
		if len(r.maker.made) != before {
			t.Fatalf("%s: a plan was made", action)
		}
	}
	if len(r.facts.lastAdminOf) != 2 {
		t.Fatalf("the question was asked %d times", len(r.facts.lastAdminOf))
	}
	// A reactivation takes nobody away: the question is not asked.
	r.facts.lastAdmin = nil
	r.facts.lastAdminOf = nil
	r.planned(t, `{"action":"reactivate","users":[`+userArg(bobID)+`]}`)
	if len(r.facts.lastAdminOf) != 0 {
		t.Fatal("a reactivation asked who the administrators are")
	}
}

// The planning person's own account is planned, last, and says what it does.
func TestTheOwnAccountIsLastAndTheSentenceSaysWhatEndsWithIt(t *testing.T) {
	r := newUserRig(t)
	made := r.planned(t, `{"action":"suspend","users":[`+userArg(selfID)+`,`+userArg(aliceID)+`]}`)
	if len(made.Steps) != 2 {
		t.Fatalf("%d steps", len(made.Steps))
	}
	var first, last userSuspendParams
	_ = json.Unmarshal(made.Steps[0].Params, &first)
	_ = json.Unmarshal(made.Steps[1].Params, &last)
	if first.UserID != aliceID || last.UserID != selfID {
		t.Fatalf("the order is %s then %s", first.UserID, last.UserID)
	}
	if !strings.Contains(made.Summary, "open plans end") {
		t.Fatalf("the summary does not say so: %q", made.Summary)
	}
	other := r.planned(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	if strings.Contains(other.Summary, "open plans end") {
		t.Fatalf("%q", other.Summary)
	}
}

// Names and addresses are personal data: in the diff, marked so, and nowhere
// else of the plan.
func TestNamesAndAddressesAreMarkedPersonalAndNeverInTheSummary(t *testing.T) {
	r := newUserRig(t)
	for _, arguments := range []string{
		`{"action":"suspend","users":[` + userArg(aliceID) + `]}`,
		`{"action":"remove","users":[` + userArg(aliceID) + `]}`,
	} {
		made := r.planned(t, arguments)
		marked := false
		for _, field := range made.Diff {
			if strings.HasSuffix(field.Field, ".account") {
				marked = field.Redaction == plans.RedactPersonal
			} else if field.Redaction != "" {
				t.Errorf("%s is marked and holds no personal data", field.Field)
			}
		}
		if !marked {
			t.Errorf("%s: the account is not marked personal: %+v", arguments, made.Diff)
		}
		text := made.Summary + string(made.Steps[0].Params) + made.Target.Name
		for _, personal := range []string{"Alice", "alice@example.org"} {
			if strings.Contains(text, personal) {
				t.Errorf("%s: %q is in the summary, the target or the parameters of a step", arguments, personal)
			}
		}
	}
}

// A step calls the console's route for its action, as the person, with the body
// the route reads; a removal is one call for all the accounts.
func TestTheStepsCallTheConsolesRoutes(t *testing.T) {
	r := newUserRig(t)
	made := r.planned(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	if _, err := r.kind(t, KindUserSuspend).Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params); err != nil {
		t.Fatal(err)
	}
	call := r.caller.calls[0]
	if call.Method != http.MethodPut || call.Route != userSuspendRoute || call.Path["mode"] != consolemode.URLModeAdministration ||
		call.Path["userID"] != aliceID.String() || string(call.Body) != `{"suspended":true}` {
		t.Fatalf("%+v %s", call, call.Body)
	}
	r.facts.rows[bobID] = UserRow{ID: bobID, Name: "Bob", Email: "bob@example.org"}
	removal := r.planned(t, `{"action":"remove","users":[`+userArg(aliceID)+`,`+userArg(bobID)+`]}`)
	if len(removal.Steps) != 1 {
		t.Fatalf("%d steps for a removal", len(removal.Steps))
	}
	if _, err := r.kind(t, KindUserRemove).Run(context.Background(), steprunnerFacts(nil), removal.Steps[0].Params); err != nil {
		t.Fatal(err)
	}
	call = r.caller.calls[1]
	var body struct {
		Action string              `json:"action"`
		Users  []map[string]string `json:"users"`
	}
	_ = json.Unmarshal(call.Body, &body)
	if call.Method != http.MethodPost || call.Route != authUsersRoute || body.Action != "delete" || len(body.Users) != 2 {
		t.Fatalf("%+v %s", call, call.Body)
	}
}

// What the route refuses at the apply is a failed step with the route's code: the
// last administrator is a stale state (409), and the step does nothing else.
func TestARefusalOfTheRouteIsTheFailureOfTheStep(t *testing.T) {
	r := newUserRig(t)
	made := r.planned(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	r.caller.reply = Reply{Status: http.StatusConflict, Body: []byte(`{"code":"last_administrator","error":"this change would leave the deployment with no administrator"}`)}
	_, err := r.kind(t, KindUserSuspend).Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params)
	var failure interface{ RouteReason() string }
	if err == nil || !errors.As(err, &failure) || failure.RouteReason() != adminaccess.CodeLastAdministrator {
		t.Fatalf("%v", err)
	}
}

// The step is decided again when it runs: an account that changed, became a
// system account, or is gone is not suspended or removed by a plan that read it
// as something else.
func TestAStepIsNotRunOnAnAccountThatChanged(t *testing.T) {
	r := newUserRig(t)
	made := r.planned(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	removal := r.planned(t, `{"action":"remove","users":[`+userArg(aliceID)+`]}`)
	kind := r.kind(t, KindUserSuspend)
	at := stateOf(t, pinnedKind(kind), made.Steps[0].Params)
	if stateOf(t, kind, made.Steps[0].Params) != at {
		t.Fatal("nothing changed and the state did")
	}
	row := r.facts.rows[aliceID]
	row.Suspended = true
	r.facts.rows[aliceID] = row
	if stateOf(t, kind, made.Steps[0].Params) == at {
		t.Fatal("an account that was suspended meanwhile is not stale")
	}
	if _, err := kind.Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params); err == nil {
		t.Fatal("a suspension ran on a suspended account")
	}
	row.Suspended, row.System = false, true
	r.facts.rows[aliceID] = row
	if _, err := kind.Run(context.Background(), steprunnerFacts(nil), made.Steps[0].Params); err == nil {
		t.Fatal("a suspension ran on a system account")
	}
	if _, err := r.kind(t, KindUserRemove).Run(context.Background(), steprunnerFacts(nil), removal.Steps[0].Params); err == nil {
		t.Fatal("a removal ran on a system account")
	}
	delete(r.facts.rows, aliceID)
	if _, err := kind.State(context.Background(), made.Steps[0].Params); err == nil {
		t.Fatal("the state of a gone account is a hash")
	}
	if len(r.caller.calls) != 0 {
		t.Fatalf("%d route calls", len(r.caller.calls))
	}
}

// The permission of the entry decides at plan: a holder of the permission that
// lists people but not the one that changes them is refused, and nothing is
// written while planning.
func TestPlanUserLifecycleNeedsThePermissionAndWritesNothing(t *testing.T) {
	r := newUserRig(t)
	r.planned(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	if len(r.caller.calls) != 0 {
		t.Fatal("planning called a route")
	}
	r.resolution.Permissions = []string{adminaccess.AccessRolesView}
	before := len(r.maker.made)
	if _, err := r.plan(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`); err == nil || len(r.maker.made) != before {
		t.Fatalf("a person without the permission planned: %v", err)
	}
	r.resolution.Permissions = []string{adminaccess.AdminAuthUsers}
	r.writes = false
	if _, err := r.plan(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`); err == nil || len(r.maker.made) != before {
		t.Fatalf("writes are off and the plan went on: %v", err)
	}
}

// The removal of the planning person's own account is refused while planning, in
// words: the person could not finish the receipts of a plan that ends the account.
// Its suspension stays possible (the test above).
func TestTheRemovalOfTheOwnAccountIsRefusedWhilePlanning(t *testing.T) {
	r := newUserRig(t)
	before := len(r.maker.made)
	_, err := r.plan(t, `{"action":"remove","users":[`+userArg(aliceID)+`,`+userArg(selfID)+`]}`)
	var refused *steprunner.Refused
	if !errors.As(err, &refused) || !strings.Contains(refused.Message, "your own account") || refused.Status != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
	if len(r.maker.made) != before {
		t.Fatal("a plan was made")
	}
}

// The tool finds people by address and by id, so it asks the decision of the
// read tools first, before any lookup: a client without the scope, or with the
// setting off, gets the refusal the reads give, the same for an account that
// exists and one that does not.
func TestThePlanOfPeopleAsksThePersonalDataDecisionBeforeAnyLookup(t *testing.T) {
	r := newUserRig(t)
	r.personalScope = false
	for _, who := range []string{"alice@example.org", "nobody@example.org"} {
		_, err := r.plan(t, `{"action":"suspend","users":[{"email":"`+who+`"}]}`)
		var refused *steprunner.Refused
		if !errors.As(err, &refused) || refused.Code != string(faults.AdminMcpPersonalDataScopeMissing) {
			t.Fatalf("%s without the scope: %v", who, err)
		}
	}
	r.personalScope, r.personalExternal = true, false
	_, err := r.plan(t, `{"action":"suspend","users":[`+userArg(aliceID)+`]}`)
	var refused *steprunner.Refused
	if !errors.As(err, &refused) || refused.Code != string(faults.AdminMcpPersonalDataExternalOff) {
		t.Fatalf("with the setting off: %v", err)
	}
	if len(r.maker.made) != 0 {
		t.Fatal("a refused call made a plan")
	}
}

// A person who gets or loses a role is not the person the plan was made for.
func TestAPlanGoesStaleWhenThePersonGetsOrLosesARole(t *testing.T) {
	row := UserRow{ID: aliceID}
	base := userSuspendHash(row)
	row.Roles = []string{"role-3"}
	if userSuspendHash(row) == base {
		t.Fatal("a role did not change the state of a suspension")
	}
	if userRemoveHash([]UserRow{{ID: aliceID}}) == userRemoveHash([]UserRow{{ID: aliceID, Roles: []string{"role-3"}}}) {
		t.Fatal("a role did not change the state of a removal")
	}
	if userSuspendHash(UserRow{ID: aliceID, Roles: []string{"role-4", "role-3"}}) != userSuspendHash(UserRow{ID: aliceID, Roles: []string{"role-3", "role-4"}}) {
		t.Fatal("the order of the roles changes the state")
	}
}

// A plan that closed because its person's account ended is stale for the client
// that applies it, not an unknown failure.
func TestAPlanClosedWithItsPersonIsAnsweredAsStale(t *testing.T) {
	err := endedFailure(plans.Plan{OutcomeCode: plans.CodePersonSuspended})
	var failure *PlanFailure
	if !errors.As(err, &failure) || failure.Code != faults.AdminMcpPlanStale {
		t.Fatalf("%v", err)
	}
}
