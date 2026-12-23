package adminmcp

// The tools/list goldens (ADR-0064, CI test 5): what a client is offered, for
// each built-in role and for a token that holds one area's read scope. The list
// varies by authorization only, so a change of a role in the registry, of a
// scope, of a view's permission or of a tool's definition shows up as a diff of
// a golden that a person reviews.
//
// The list is asked of the real handler, over the real tools of the real read
// catalogue, with the scopes that the real consent page would offer the role
// (offerFor): the path a client takes. The assistant's golden joins in M2.2.
//
// UPDATE_GOLDEN=1 go test ./internal/api/v2/adminmcp -run TestToolsListGolden

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// scopesOfferedFor are the scopes the consent page offers a person who holds
// permissions, as a client asks for them without writing: the read scopes and
// the personal data scope. Write scopes add no tool before the plan tools.
func scopesOfferedFor(permissions []string) []string {
	var granted []string
	for _, offered := range offerFor(permissions).Scopes {
		if _, access, ok := adminaccess.ParseAgentScope(offered.Name); ok && access == adminaccess.ScopeWrite {
			continue
		}
		granted = append(granted, offered.Name)
	}
	slices.Sort(granted)
	return granted
}

// toolsListAs asks tools/list of the real handler as a person with permissions
// whose token holds scopes, and answers the result.
func toolsListAs(t *testing.T, permissions, scopes []string) map[string]any {
	t.Helper()
	rig := newReadRig(t, permissions...)
	var all []Tool
	all = append(all, rig.handRig.tools...)
	for _, tool := range rig.tools {
		all = append(all, tool)
	}
	cfg, _ := testConfig(t, all...)
	cfg.Authenticator = fakeAuthenticator{user: person(scopes...)}
	cfg.ToolAccess = func(_ context.Context, _ auth.User) bool { return len(permissions) > 0 }
	body, headers := modern("tools/list", "")
	response := post(cfg, &recorder{}, body, headers)
	if response.Code != http.StatusOK {
		t.Fatalf("tools/list: %d %s", response.Code, response.Body.String())
	}
	result := decode(t, response).Result
	if result["cacheScope"] != "private" || result["ttlMs"] != float64(60000) {
		t.Fatalf("the list is not private and short-lived: %v", result)
	}
	return result
}

func goldenJSON(t *testing.T, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	indented.WriteByte('\n')
	path := filepath.Join("testdata", "tools", name+".golden.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with UPDATE_GOLDEN=1)", path, err)
	}
	if !bytes.Equal(indented.Bytes(), want) {
		t.Errorf("%s drifted: a role, a scope, a permission of a view or a tool definition changed "+
			"(regenerate with UPDATE_GOLDEN=1 and review the diff)", path)
	}
}

func listedNames(result map[string]any) []string {
	var names []string
	for _, tool := range result["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return names
}

func TestToolsListGoldenPerBuiltInRole(t *testing.T) {
	covered := 0
	for _, role := range adminaccess.BuiltInRoles() {
		set := role.Set()
		if len(set) == 0 {
			continue
		}
		covered++
		t.Run(role.Name, func(t *testing.T) {
			scopes := scopesOfferedFor(set)
			result := toolsListAs(t, set, scopes)
			goldenJSON(t, "role_"+role.Name, map[string]any{"role": role.Name, "granted_scopes": scopes, "tools/list": result})
			// Every role that holds any administration permission sees at
			// least the three hand-written reads.
			if len(scopes) > 0 {
				for _, name := range []string{ToolWhoami, ToolCapabilities, ToolExplainRefusal} {
					if !slices.Contains(listedNames(result), name) {
						t.Errorf("%s does not list %s", role.Name, name)
					}
				}
			}
		})
	}
	if covered < 5 {
		t.Fatalf("only %d built-in roles have a golden", covered)
	}
}

// The token of one area: its read scope, and with and without the personal
// data scope.
func TestToolsListGoldenPerOneAreaToken(t *testing.T) {
	people := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)
	security := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)
	superAdmin, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleSuperAdmin)
	for _, token := range []struct {
		name   string
		scopes []string
		listed []string
	}{
		{"token_security_read", []string{security}, []string{"capabilities", "explain_refusal", "read_security", "whoami"}},
		{"token_people_access_read", []string{people}, []string{"capabilities", "explain_refusal", "read_access", "whoami"}},
		{"token_people_access_read_personal_data", []string{people, adminaccess.AgentScopePersonalData},
			[]string{"capabilities", "explain_refusal", "read_access", "read_users", "whoami"}},
	} {
		t.Run(token.name, func(t *testing.T) {
			result := toolsListAs(t, superAdmin.Set(), token.scopes)
			goldenJSON(t, token.name, map[string]any{"granted_scopes": token.scopes, "tools/list": result})
			if got := listedNames(result); !slices.Equal(got, token.listed) {
				t.Errorf("a token of %v lists %v, want %v", token.scopes, got, token.listed)
			}
		})
	}
}

// A change of a role in the registry changes the list, hence its golden.
func TestARoleChangeChangesTheList(t *testing.T) {
	security := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)
	before := listedNames(toolsListAs(t, []string{adminaccess.SecuritySignalsView}, scopesOfferedFor([]string{adminaccess.SecuritySignalsView})))
	extra := []string{adminaccess.SecuritySignalsView, adminaccess.AdminAuthUsers}
	scopes := scopesOfferedFor(extra)
	after := listedNames(toolsListAs(t, extra, scopes))
	if slices.Equal(before, after) || !strings.Contains(strings.Join(scopes, ","), "people_access") {
		t.Fatalf("a role that gains admin.auth.users lists %v, as before %v (scopes %v, security %s)", after, before, scopes, security)
	}
	// A person with no administration permission is offered no tool, whatever
	// the token says.
	if got := listedNames(toolsListAs(t, nil, []string{security})); len(got) != 0 {
		t.Fatalf("a person with no permission is offered %v", got)
	}
}
