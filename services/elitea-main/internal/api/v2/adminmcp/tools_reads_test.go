package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeGetter struct {
	reply  Reply
	err    error
	routes []string
	paths  []map[string]string
	query  []url.Values
	users  []auth.User
}

func (g *fakeGetter) Get(_ context.Context, user auth.User, route string, path map[string]string, query url.Values) (Reply, error) {
	g.routes, g.paths, g.query, g.users = append(g.routes, route), append(g.paths, path), append(g.query, query), append(g.users, user)
	return g.reply, g.err
}

type readRig struct {
	*handRig
	getter   *fakeGetter
	external bool
	tools    map[string]Tool
}

func newReadRig(t *testing.T, permissions ...string) *readRig {
	t.Helper()
	catalogue, err := reads.Load()
	if err != nil {
		t.Fatal(err)
	}
	base := newHandRig()
	base.resolution.Permissions = permissions
	r := &readRig{handRig: base, getter: &fakeGetter{reply: Reply{Status: http.StatusOK, Body: []byte(`{"rows":[],"total":0}`)}}}
	r.tools = map[string]Tool{}
	for _, tool := range ReadTools(ReadDeps{
		Runner: base.runner, Catalogue: catalogue, Getter: r.getter,
		PersonalDataExternal: func(context.Context) bool { return r.external },
	}) {
		r.tools[tool.Name] = tool
	}
	return r
}

func scopesFor(permission string, extra ...string) []string {
	row, _ := adminaccess.Lookup(permission)
	return append([]string{adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead)}, extra...)
}

func userWith(scopes []string) auth.User {
	user := person(scopes...)
	user.UserID, user.ID = "00000000-0000-0000-0000-000000000007", "7"
	return user
}

func (r *readRig) call(t *testing.T, tool string, user auth.User, arguments string) (map[string]any, error) {
	t.Helper()
	got, err := r.tools[tool].Run(context.Background(), user, json.RawMessage(arguments))
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(got)
	var out map[string]any
	_ = json.Unmarshal(encoded, &out)
	return out, nil
}

func TestEveryCatalogueToolIsABuiltReadTool(t *testing.T) {
	catalogue, _ := reads.Load()
	built, err := NewTools(ReadTools(ReadDeps{Catalogue: catalogue})...)
	if err != nil {
		t.Fatal(err)
	}
	if len(built.names) != len(catalogue.Tools) {
		t.Fatalf("%d tools built for %d groups", len(built.names), len(catalogue.Tools))
	}
	for _, name := range built.names {
		tool := built.byName[name]
		if !tool.Annotations.ReadOnly || tool.Annotations.Destructive || tool.Annotations.OpenWorld {
			t.Errorf("%s: annotations %+v", name, tool.Annotations)
		}
	}
	// A client with no scope sees none; one with an area scope sees the
	// groups that have a view of that area that need no personal data scope.
	if got := built.visible(nil); len(got) != 0 {
		t.Fatalf("no scope lists %d tools", len(got))
	}
	listed := built.visible(scopesFor(adminaccess.SecuritySignalsView))
	if len(listed) != 1 || listed[0]["name"] != "read_security" {
		t.Fatalf("security read scope lists %v", listed)
	}
	if got := built.visible([]string{adminaccess.AgentScopePersonalData}); len(got) != 0 {
		t.Fatal("the personal data scope alone opens nothing")
	}
}

func TestAReadRunsTheRealRouteAsThePersonAndAnswersAProjection(t *testing.T) {
	r := newReadRig(t, adminaccess.AccessRolesView)
	r.getter.reply.Body = []byte(`{"roles":[{"name":"auditor","display_name":"Auditor","built_in":true,` +
		`"secret_extra":"x","areas":[]}]}`)
	user := userWith(scopesFor(adminaccess.AccessRolesView))
	out, err := r.call(t, "read_access", user, `{"view":"role_definitions"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.getter.routes) != 1 || r.getter.routes[0] != "/api/v2/console/access/role-definitions" {
		t.Fatalf("routes = %v", r.getter.routes)
	}
	if r.getter.users[0].CredentialKind != auth.CredentialKindMCP || r.getter.users[0].ID != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("the route ran as %+v", r.getter.users[0])
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "secret_extra") || !strings.Contains(string(raw), `"auditor"`) ||
		out["view"] != "role_definitions" || out["truncated"] != false || out["personal_data"] != false {
		t.Fatalf("answer = %s", raw)
	}
	// One audit row, with the view and the route of the REST call.
	if len(r.audit.events) != 1 || r.audit.events[0].Tool != "read_access" || r.audit.events[0].HTTPRoute != "/api/v2/console/access/role-definitions" {
		t.Fatalf("audit = %+v", r.audit.events)
	}
}

func TestAViewOfAnotherAreaIsRefusedBeforeTheRoute(t *testing.T) {
	r := newReadRig(t, adminaccess.AccessRolesView)
	// The person holds the permission, the client lacks the scope of its area.
	user := userWith(scopesFor(adminaccess.SecuritySignalsView))
	_, err := r.call(t, "read_access", user, `{"view":"role_definitions"}`)
	var refused *steprunner.Refused
	if !errors.As(err, &refused) || refused.Code != adminaccess.CodeScopeMissing || len(r.getter.routes) != 0 {
		t.Fatalf("err = %v, routes = %v", err, r.getter.routes)
	}
	// And a view whose permission the person lacks.
	r = newReadRig(t, adminaccess.SecuritySignalsView)
	_, err = r.call(t, "read_access", userWith(scopesFor(adminaccess.AccessRolesView)), `{"view":"role_definitions"}`)
	if !errors.As(err, &refused) || len(r.getter.routes) != 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestPersonalDataNeedsItsScopeAndTheSettingForAnExternalClient(t *testing.T) {
	r := newReadRig(t, adminaccess.AdminAuthUsers)
	var refused *steprunner.Refused
	// The area scope alone.
	_, err := r.call(t, "read_users", userWith(scopesFor(adminaccess.AdminAuthUsers)), `{"view":"accounts"}`)
	if !errors.As(err, &refused) || refused.Code != string(faults.AdminMcpPersonalDataScopeMissing) || len(r.getter.routes) != 0 {
		t.Fatalf("err = %v, routes %v", err, r.getter.routes)
	}
	// The scope, with the setting off.
	both := userWith(scopesFor(adminaccess.AdminAuthUsers, adminaccess.AgentScopePersonalData))
	_, err = r.call(t, "read_users", both, `{"view":"accounts"}`)
	if !errors.As(err, &refused) || refused.Code != string(faults.AdminMcpPersonalDataExternalOff) || len(r.getter.routes) != 0 {
		t.Fatalf("err = %v, routes %v", err, r.getter.routes)
	}
	// Both.
	r.external = true
	if _, err = r.call(t, "read_users", both, `{"view":"accounts"}`); err != nil || len(r.getter.routes) != 1 {
		t.Fatalf("err = %v, routes %v", err, r.getter.routes)
	}
	// Each refusal left its own audit row with the code.
	if len(r.audit.events) != 3 || r.audit.events[0].EntityName != string(faults.AdminMcpPersonalDataScopeMissing) {
		t.Fatalf("audit = %+v", r.audit.events)
	}
}

func TestPersonalFieldsAreOnlyReturnedWhenAsked(t *testing.T) {
	r := newReadRig(t, adminaccess.AdminAuthUsers)
	r.external = true
	r.getter.reply.Body = []byte(`{"rows":[{"id":1,"name":"Jane","email":"jane@seed.test","admin_roles":["a"],"suspended":false}],"total":1}`)
	user := userWith(scopesFor(adminaccess.AdminAuthUsers, adminaccess.AgentScopePersonalData))
	out, err := r.call(t, "read_users", user, `{"view":"accounts"}`)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "jane@seed.test") || !strings.Contains(string(raw), "Jane") {
		t.Fatalf("default answer: %s", raw)
	}
	out, _ = r.call(t, "read_users", user, `{"view":"accounts","include":["email"]}`)
	if raw, _ := json.Marshal(out); !strings.Contains(string(raw), "jane@seed.test") {
		t.Fatalf("asked answer: %s", raw)
	}
}

// Error answers never carry what the route wrote: a coded refusal or a
// generic failure, with no body text.
func TestErrorAnswersOfTheRouteAreNotPassedOn(t *testing.T) {
	r := newReadRig(t, adminaccess.AccessRolesView)
	user := userWith(scopesFor(adminaccess.AccessRolesView))
	leak := "user jane@seed.test from 203.0.113.9 failed"
	for status, check := range map[int]func(error){
		http.StatusForbidden: func(err error) {
			var refused *steprunner.Refused
			if !errors.As(err, &refused) || strings.Contains(refused.Message, "seed") {
				t.Errorf("403: %v", err)
			}
		},
		http.StatusNotFound: func(err error) {
			var missing *ReadNotFound
			if !errors.As(err, &missing) {
				t.Errorf("404: %v", err)
			}
		},
		http.StatusInternalServerError: func(err error) {
			var failure *RouteFailure
			if !errors.As(err, &failure) || strings.Contains(err.Error(), "seed") || strings.Contains(err.Error(), "203.0") {
				t.Errorf("500: %v", err)
			}
		},
		http.StatusBadRequest: func(err error) {
			var invalid *ArgumentError
			if !errors.As(err, &invalid) {
				t.Errorf("400: %v", err)
			}
		},
	} {
		r.getter.reply = Reply{Status: status, Body: []byte(`{"error":{"code":"admin.permission_not_held","message":"` + leak + `"},"detail":"` + leak + `"}`)}
		_, err := r.call(t, "read_access", user, `{"view":"role_definitions"}`)
		if err == nil {
			t.Fatalf("status %d answered", status)
		}
		check(err)
		if failure, ok := toolFailure(err); ok {
			raw, _ := json.Marshal(failure)
			if strings.Contains(string(raw), "seed") || strings.Contains(string(raw), "203.0") {
				t.Errorf("status %d: the tool result holds the route's text: %s", status, raw)
			}
		}
	}
}

func TestBadArgumentsAreAnAuditedClientError(t *testing.T) {
	r := newReadRig(t, adminaccess.AccessRolesView)
	_, err := r.call(t, "read_access", userWith(scopesFor(adminaccess.AccessRolesView)), `{"view":"role_definitions","x":1}`)
	var invalid *ArgumentError
	if !errors.As(err, &invalid) || len(r.getter.routes) != 0 || len(r.audit.events) != 1 || *r.audit.events[0].StatusCode != 400 {
		t.Fatalf("err = %v, audit = %+v", err, r.audit.events)
	}
}

func TestAnElevatedPersonCannotRead(t *testing.T) {
	r := newReadRig(t, adminaccess.AccessRolesView)
	r.elevated = true
	_, err := r.call(t, "read_access", userWith(scopesFor(adminaccess.AccessRolesView)), `{"view":"role_definitions"}`)
	var refused *steprunner.Refused
	if !errors.As(err, &refused) || refused.Reason != steprunner.ReasonElevationActive || len(r.getter.routes) != 0 {
		t.Fatalf("err = %v", err)
	}
}
