package api

// The coding_clients switches at the two resources (ADR-0064 Amendment 2,
// A2.11, issue 4275), over a real database and the production router: a
// resource that is switched off refuses the very next call of a live session
// with native_auth.resource_disabled, the revocation that follows ends only the
// sessions of that resource, and turning it on again brings none back. The
// device list names the endpoint and the project, and the name only to a person
// who belongs to the project.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

var (
	projectCall = probe{group: "project MCP of A", method: http.MethodPost, path: "/app/00000000-0000-0000-0000-000000000007/mcp", body: adminMCPInitialize}
	modelCall   = probe{group: "llm models", method: http.MethodGet, path: "/llm/v1/models", headers: projectHeader()}
	adminCall   = probe{group: "admin MCP", method: http.MethodPost, path: "/mcp/console", body: adminMCPInitialize}
)

type codingTokens struct{ project, model, admin string }

func (f *codingRig) tokens() codingTokens {
	project, _ := f.session(adminMCPSession{client: codingClient, resource: f.projectResource(codingProjectA),
		scopes: []string{nativeauth.ScopeProjectMCPTools}})
	model, _ := f.session(adminMCPSession{client: codingClient, resource: adminMCPOrigin + "/llm",
		scopes: []string{nativeauth.ScopeModelInvoke}})
	return codingTokens{project: project, model: model, admin: f.goodToken()}
}

func (f *codingRig) expect(t *testing.T, step, token string, p probe, outcome string) {
	t.Helper()
	response := f.send(bearer(token), p)
	if !holds(t, outcome, response) {
		t.Errorf("%s -> %s %s: %d %q, want %s", step, p.method, p.path, response.Code, codeOf(t, response), outcome)
	}
}

// Turning a resource off refuses the next call at once, with no restart and no
// hook: the switch is read at every call. The other resource and the
// administration endpoint are not touched.
func TestASwitchedOffResourceRefusesTheNextCall(t *testing.T) {
	f := newCodingRig(t, true)
	set := wireCodingSettings(t, codingclients.Boot{}, platformconfig.Values{
		codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: true,
	})
	tokens := f.tokens()
	f.expect(t, "both on", tokens.project, projectCall, outAllow)
	f.expect(t, "both on", tokens.model, modelCall, outAllow)

	set(platformconfig.Values{codingclients.KeyProjectMCPEnabled: false, codingclients.KeyModelEnabled: true})
	f.expect(t, "project off", tokens.project, projectCall, outDisabled)
	f.expect(t, "project off", tokens.model, modelCall, outAllow)
	f.expect(t, "project off", tokens.admin, adminCall, outAllow)

	set(platformconfig.Values{codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: false})
	f.expect(t, "model off", tokens.project, projectCall, outAllow)
	f.expect(t, "model off", tokens.model, modelCall, outDisabled)
	f.expect(t, "model off", tokens.admin, adminCall, outAllow)

	// The boot flag closes both whatever is saved.
	wireCodingSettings(t, codingclients.Boot{ForceOff: true}, platformconfig.Values{
		codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: true,
	})
	f.expect(t, "forced off", tokens.project, projectCall, outDisabled)
	f.expect(t, "forced off", tokens.model, modelCall, outDisabled)
	f.expect(t, "forced off", tokens.admin, adminCall, outAllow)
}

func (f *codingRig) revoked(sessionResourceSuffix string) (revoked, live int) {
	f.t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT revoked_at IS NOT NULL, COALESCE(revoke_reason, '') FROM elitea_auth.native_sessions
		WHERE resource LIKE '%' || $1`, sessionResourceSuffix)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var isRevoked bool
		var reason string
		if err := rows.Scan(&isRevoked, &reason); err != nil {
			f.t.Fatal(err)
		}
		switch {
		case isRevoked && reason == nativeauth.ReasonSettingOff:
			revoked++
		case !isRevoked:
			live++
		}
	}
	return revoked, live
}

// The switch-off hook revokes the sessions of the resource that closed
// (reason setting_off) and no other; the switch-on hook revokes what a failed
// cleanup left, so no session from before a switch-off works again.
func TestSwitchOffRevokesOnlyTheSessionsOfThatResource(t *testing.T) {
	f := newCodingRig(t, true)
	tokens := f.tokens()
	f.session(adminMCPSession{client: codingClient, resource: f.projectResource(codingProjectB), scopes: []string{nativeauth.ScopeProjectMCPTools}})
	store := nativeauth.NewStore(f.pool, nativeauth.DefaultConfig())
	ctx := context.Background()

	if err := codingclients.RevokeOnSwitchOff(store, nil)(ctx, codingclients.Narrowing{ProjectMCPOff: true}); err != nil {
		t.Fatal(err)
	}
	if revoked, live := f.revoked("/mcp"); revoked != 2 || live != 0 {
		t.Fatalf("project sessions: %d revoked, %d live; want 2, 0 (every project)", revoked, live)
	}
	if revoked, live := f.revoked("/llm"); revoked != 0 || live != 1 {
		t.Fatalf("model sessions: %d revoked, %d live; want 0, 1", revoked, live)
	}
	if revoked, live := f.revoked("/mcp/console"); revoked != 0 || live != 1 {
		t.Fatalf("administration sessions: %d revoked, %d live; want 0, 1", revoked, live)
	}
	f.expect(t, "after the revocation", tokens.model, modelCall, outAllow)
	f.expect(t, "after the revocation", tokens.admin, adminCall, outAllow)
	if response := f.send(bearer(tokens.project), projectCall); response.Code != http.StatusUnauthorized {
		t.Fatalf("a revoked project session: %d %s, want 401", response.Code, response.Body)
	}

	// Turning it on again brings no session back, even one that a failed
	// switch-off left behind: the save that opens the resource revokes it.
	left, _ := f.session(adminMCPSession{client: codingClient, resource: f.projectResource(codingProjectA),
		scopes: []string{nativeauth.ScopeProjectMCPTools}})
	f.expect(t, "a session a failed switch-off left", left, projectCall, outAllow)
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := codingclients.RevokeBeforeSwitchOn(store)(ctx, tx, codingclients.Opening{ProjectMCP: true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if response := f.send(bearer(left), projectCall); response.Code != http.StatusUnauthorized {
		t.Fatalf("a session from before the switch-off: %d %s, want 401", response.Code, response.Body)
	}
	f.expect(t, "the model session", tokens.model, modelCall, outAllow)

	if err := codingclients.RevokeOnSwitchOff(store, nil)(ctx, codingclients.Narrowing{ModelOff: true}); err != nil {
		t.Fatal(err)
	}
	if revoked, live := f.revoked("/llm"); revoked != 1 || live != 0 {
		t.Fatalf("model sessions: %d revoked, %d live; want 1, 0", revoked, live)
	}
	f.expect(t, "after the model revocation", tokens.admin, adminCall, outAllow)
}

// The device list names the endpoint and the project of a sign-in, and the name
// of the project only to a person who belongs to it.
func TestTheDeviceListNamesTheEndpointAndTheProject(t *testing.T) {
	f := newCodingRig(t, true)
	f.tokens()
	app, _ := f.session(adminMCPSession{client: adminMCPAppClientID})
	type device struct {
		Resource           *string `json:"resource"`
		DefaultProjectID   *string `json:"default_project_id"`
		DefaultProjectName *string `json:"default_project_name"`
	}
	list := func() []device {
		response := f.send(bearer(app), probe{method: http.MethodGet, path: "/api/v2/auth/native/devices"})
		if response.Code != http.StatusOK {
			t.Fatalf("devices: %d %s", response.Code, response.Body)
		}
		var body struct {
			Devices []device `json:"devices"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Devices
	}
	find := func(devices []device, suffix string) *device {
		for i, d := range devices {
			if d.Resource != nil && len(*d.Resource) >= len(suffix) && (*d.Resource)[len(*d.Resource)-len(suffix):] == suffix {
				return &devices[i]
			}
		}
		return nil
	}

	devices := list()
	model := find(devices, "/llm")
	if model == nil || model.DefaultProjectID == nil || *model.DefaultProjectID != codingProject(codingProjectA).String() ||
		model.DefaultProjectName == nil || *model.DefaultProjectName != "project_7" {
		t.Fatalf("the model endpoint device: %+v", model)
	}
	if project := find(devices, "/app/00000000-0000-0000-0000-000000000007/mcp"); project == nil || project.DefaultProjectID != nil || project.DefaultProjectName != nil {
		t.Fatalf("the project MCP device carries no default project: %+v", project)
	}
	var appRow *device
	for i, d := range devices {
		if d.Resource == nil {
			appRow = &devices[i]
		}
	}
	if appRow == nil || appRow.DefaultProjectID != nil || appRow.DefaultProjectName != nil {
		t.Fatalf("the app device: %+v", appRow)
	}

	// The person leaves the project: the row still says which project, and no
	// longer its name.
	f.exec(`DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`, codingProject(codingProjectA), f.person)
	model = find(list(), "/llm")
	if model == nil || model.DefaultProjectID == nil || *model.DefaultProjectID != codingProject(codingProjectA).String() || model.DefaultProjectName != nil {
		t.Fatalf("after leaving the project: %+v", model)
	}
}
