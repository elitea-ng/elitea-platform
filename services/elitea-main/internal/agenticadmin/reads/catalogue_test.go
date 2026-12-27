package reads

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
)

// TestGeneratedSchemasAreCurrent is the generator and its drift check. The
// committed file must be what the contract gives now; UPDATE_GOLDEN=1 rewrites
// it (the same convention as the administration surface file).
func TestGeneratedSchemasAreCurrent(t *testing.T) {
	generated, err := GenerateSchemas(openapi.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile("admin_mcp_reads_schemas.json", generated, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if string(generated) != string(schemasFile) {
		t.Fatal("admin_mcp_reads_schemas.json is not what v2.yaml and admin_mcp_reads.yaml give now; " +
			"regenerate with UPDATE_GOLDEN=1 go test ./internal/agenticadmin/reads -run TestGeneratedSchemasAreCurrent")
	}
}

func mustLoad(t *testing.T) *Catalogue {
	t.Helper()
	catalogue, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

// The generator is deterministic: two runs give the same bytes, and a change
// of the contract that touches a view changes them (drift fails the build).
func TestGeneratorIsDeterministicAndSeesTheContract(t *testing.T) {
	first, err := GenerateSchemas(openapi.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		again, err := GenerateSchemas(openapi.SpecYAML)
		if err != nil || string(again) != string(first) {
			t.Fatalf("the generator is not deterministic (err %v)", err)
		}
	}
	// A new property of a view's response is a new line of the file.
	start := strings.Index(string(openapi.SpecYAML), "    AdminAuthUserRow:\n")
	marker := "      properties:\n"
	at := start + strings.Index(string(openapi.SpecYAML)[start:], marker) + len(marker)
	changed := string(openapi.SpecYAML)[:at] + "        zz_new_field: { type: string }\n" + string(openapi.SpecYAML)[at:]
	drifted, err := GenerateSchemas([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	if string(drifted) == string(first) || !strings.Contains(string(drifted), "zz_new_field") {
		t.Fatal("a change of the contract did not change the generated file")
	}
}

// An operation that is not in the contract, or that is another route, stops
// the generator: test 1 (contract reference).
func TestGeneratorRefusesAViewTheContractDoesNotHave(t *testing.T) {
	source := strings.Replace(string(catalogueFile), "operation: listAdminAuthUsers", "operation: noSuchOperation", 1)
	if _, err := generateFrom([]byte(source), openapi.SpecYAML); err == nil || !strings.Contains(err.Error(), "noSuchOperation") {
		t.Fatalf("err = %v", err)
	}
	source = strings.Replace(string(catalogueFile), "operation: listAdminAuthUsers", "operation: listProjectBudgets", 1)
	if _, err := generateFrom([]byte(source), openapi.SpecYAML); err == nil || !strings.Contains(err.Error(), "not the route") {
		t.Fatalf("err = %v", err)
	}
	source = strings.Replace(string(catalogueFile), "{ name: search, in: query, type: string, max_length: 100, summary: Part of a name. }",
		"{ name: search, in: query, as: no_such, type: string, max_length: 100, summary: Part of a name. }", 1)
	if _, err := generateFrom([]byte(source), openapi.SpecYAML); err == nil || !strings.Contains(err.Error(), "no_such") {
		t.Fatalf("an argument the route does not take: err = %v", err)
	}
}

// A secret-named property of a response stops the generator until a person
// lists it in omit (test 8).
func TestGeneratorStopsAtASecretNamedProperty(t *testing.T) {
	source := strings.Replace(string(catalogueFile), "        omit: [credentials]\n", "", 1)
	if _, err := generateFrom([]byte(source), openapi.SpecYAML); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("err = %v", err)
	}
}

// Fail closed (test 7 and the rules of the file): each broken rule stops Load.
func TestACatalogueThatBreaksARuleDoesNotLoad(t *testing.T) {
	base := string(catalogueFile)
	cases := []struct{ name, from, to, want string }{
		{"no personal data decision", "        personal_data: true\n        path: { mode: administration }\n        arguments:\n          - { name: search",
			"        path: { mode: administration }\n        arguments:\n          - { name: search", "no personal_data decision"},
		{"unknown permission", "permission: modes.users", "permission: no.such.permission", "is not in the registry"},
		{"permission of another area", "permission: models.admin.project_budgets.view", "permission: access.roles.view", "is in area people_access"},
		{"route off the surface", "route: /api/v2/console/access/posture", "route: /api/v2/console/access/not_a_route", "not a route of the administration surface"},
		{"a stream", "route: /api/v2/console/audit/event_types", "route: /api/v2/console/security_signals/stream", "never a read view"},
		{"a re-identification or evidence route", "route: /api/v2/console/audit/event_types", "route: /api/v2/console/security_signals/references/{reference}", "never a read view"},
		{"sealed credentials", "route: /api/v2/console/audit/event_types", "route: /api/v2/console/access/sealed_credentials", "never a read view"},
		{"two views for one route", "route: /api/v2/console/access/role-definitions\n", "route: /api/v2/console/access/posture\n", "twice"},
		{"an unbound path parameter", "          - { name: user_id, in: path, type: string, required: true, max_length: 36, pattern: '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$', summary: The person's GUID. }\n", "", "neither fixed nor an argument"},
		{"a reserved argument name", "name: search, in: query, type: string, max_length: 100, summary: Part of a name.", "name: view, in: query, type: string, max_length: 100, summary: Part of a name.", "reserved"},
		{"paging without items", "paging: { style: offset, limit: limit, offset: offset, max: 100, items: rows, total: total }\n      - name: mode_roles",
			"paging: { style: offset, limit: limit, offset: offset, max: 100 }\n      - name: mode_roles", "names limit, offset, items"},
		{"an unknown key", "    summary: Reads the audit trail and the security signals.\n", "    summary: Reads the audit trail and the security signals.\n    extra: 1\n", "field extra not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(base, c.from) {
				t.Fatalf("the fixture text is not in the file: %q", c.from)
			}
			source := strings.Replace(base, c.from, c.to, 1)
			_, err := parse([]byte(source), schemasFile, true)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	t.Run("a view without a generated schema", func(t *testing.T) {
		var generated map[string]any
		_ = json.Unmarshal(schemasFile, &generated)
		delete(generated["views"].(map[string]any), "read_access/posture")
		trimmed, _ := json.Marshal(generated)
		if _, err := parse(catalogueFile, trimmed, true); err == nil || !strings.Contains(err.Error(), "no generated output schema") {
			t.Fatalf("err = %v", err)
		}
	})
}

// Test 1: every view is a GET route of the administration surface and of the
// contract, with a registry permission that a token can hold and that sits in
// the tool's area, an explicit personal data decision and a schema.
func TestEveryViewIsReviewed(t *testing.T) {
	catalogue := mustLoad(t)
	if len(catalogue.Views()) < 15 {
		t.Fatalf("only %d views", len(catalogue.Views()))
	}
	for _, view := range catalogue.Views() {
		if view.PersonalData == nil || len(view.Schema) == 0 || view.node == nil {
			t.Errorf("%s is not complete", view.Key())
		}
		permission, ok := adminaccess.Lookup(view.Permission)
		if !ok || !permission.Token || string(permission.Area) != string(view.Area) {
			t.Errorf("%s: permission %s", view.Key(), view.Permission)
		}
		if !slices.Contains(adminaccess.AdministrationSurface(), "GET "+view.Route) {
			t.Errorf("%s: %s is off the surface", view.Key(), view.Route)
		}
	}
}

// forbiddenRoutes derives the routes that are never a read view FROM THE ROUTE
// LIST of the administration surface and the action table, not from a list
// written by hand: a stream, an export, the gateway request log, a
// re-identification or an evidence reference, anything sealed or secret, and
// every GET whose action entry is `token: never` or `elevation: deny`.
func forbiddenRoutes() map[string]string {
	found := map[string]string{}
	for _, line := range adminaccess.AdministrationSurface() {
		method, route, _ := strings.Cut(line, " ")
		if method != http.MethodGet {
			continue
		}
		for _, word := range forbiddenRouteWords {
			if strings.Contains(strings.ToLower(route), word) {
				found[route] = word
			}
		}
		for _, entry := range adminaccess.ActionTable().Route(method, route) {
			if entry.Token == adminaccess.TokenNever {
				found[route] = "token: never"
			}
			if entry.Elevation == adminaccess.ElevationDeny {
				found[route] = "elevation: deny"
			}
		}
	}
	return found
}

// Test 7: no listed view is a route of a forbidden kind, proved from the route
// list, and the rule that stops each one is exercised on each.
func TestNoForbiddenRouteIsListed(t *testing.T) {
	catalogue := mustLoad(t)
	forbidden := forbiddenRoutes()
	// The derivation must not be empty: these are the kinds the ADR names.
	for _, route := range []string{
		"/api/v2/console/security_signals/stream",
		"/api/v2/console/gateway/logs",
		"/api/v2/console/access/sealed_credentials",
		"/api/v2/console/security_signals/references/{reference}",
		"/api/v2/elitea_core/audit_export/console",
		"/api/v2/console/audit_export/sinks",
	} {
		if _, ok := forbidden[route]; !ok {
			t.Errorf("%s is not found as a forbidden route: the derivation is blind to it", route)
		}
	}
	if len(forbidden) < 10 {
		t.Fatalf("only %d forbidden routes derived", len(forbidden))
	}
	f := false
	for route, why := range forbidden {
		if _, listed := catalogue.Route(route); listed {
			t.Errorf("%s (%s) is in the catalogue", route, why)
		}
		view := View{Name: "probe", Summary: "s", Route: route, Operation: "op", PersonalData: &f, Tool: "t",
			Area: adminaccess.AreaSecurity, Permission: adminaccess.SecuritySignalsView, Paging: Paging{Style: PagingNone}}
		problems := strings.Join(view.check(), "; ")
		if !strings.Contains(problems, "never a read view") && !strings.Contains(problems, "token: never or elevation: deny") {
			t.Errorf("%s (%s): nothing stops it from being listed: %s", route, why, problems)
		}
	}
}

// Test 8: no secret-named field in any output schema, and every view's
// schema is the generated one.
func TestNoSecretFieldIsInAnOutputSchema(t *testing.T) {
	for _, view := range mustLoad(t).Views() {
		view.Walk(func(name, _ string) {
			if credentialshape.IsSecretKey(name) {
				t.Errorf("%s: the output schema names %q, which the vault classes as secret", view.Key(), name)
			}
		})
	}
}

// No view answers a reference to evidence or to a sealed value: the names are
// checked in every output schema, not only in the route paths.
func TestNoEvidenceOrReferenceFieldIsInAnOutputSchema(t *testing.T) {
	for _, view := range mustLoad(t).Views() {
		view.Walk(func(name, _ string) {
			switch strings.ToLower(name) {
			case "evidence", "ref", "reference", "references", "sealed":
				t.Errorf("%s: the output schema names %q", view.Key(), name)
			}
		})
	}
}

// A view that can return an e-mail address or an IP address is a personal data
// view: the decision cannot be false while the schema names a person's
// contact data.
func TestAViewWithContactFieldsIsAPersonalDataView(t *testing.T) {
	for _, view := range mustLoad(t).Views() {
		contact := false
		view.Walk(func(_, personal string) { contact = contact || personal != "" })
		if contact && !view.Personal() {
			t.Errorf("%s has e-mail or IP fields and is not marked personal_data", view.Key())
		}
	}
}

func TestPersonalKindOfNames(t *testing.T) {
	for name, want := range map[string]string{
		"email": "email", "owner_email": "email", "userEmail": "email", "actor_email": "email", "emails": "email",
		"ip": "ip", "client_ip": "ip", "remote_addr": "ip", "ipAddress": "ip", "ip_address": "ip", "x_forwarded_for": "ip",
		"description": "", "name": "", "recipient": "", "zip": "", "tip": "", "user_id": "",
	} {
		if got := personalKind(name); got != want {
			t.Errorf("personalKind(%q) = %q, want %q", name, got, want)
		}
	}
}
