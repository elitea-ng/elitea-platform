package api_test

// Test 3 of ADR-0064 decision 3, admission parity: for every entry a declared
// write tool can reach, the REST route and the MCP admission function answer
// the same gate with the same refusal code. A gate that fails in turn is one
// scenario each; the scenarios run over adminmcp.WriteDecls(), so a tool that is
// added is held to them without a line here.
//
// The token rule and the recent sign-in gate only critical entries, and no
// declared tool reaches one: the test fails the day one does, until the two
// scenarios are written (see the guard in the test).
//
// What is not parity, and why, is a table below rather than a skipped case: the
// scope gate has no REST twin (a browser session carries no scopes), and an
// active elevation refuses every mcp step but only the restricted entries on
// REST, by design of the break-glass rule.

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// parityMCP is the MCP admission function's answer: "" admitted, else the code.
func parityMCP(entry adminaccess.Action, standing []string, scopes []string, elevated, withReason bool) string {
	resolution := auth.PermissionResolution{UserID: elevationTestUserID, Permissions: slices.Clone(standing)}
	principal := auth.User{
		ID: "00000000-0000-0000-0000-000000000031", UserID: "00000000-0000-0000-0000-000000000031", TokenID: "00000000-0000-0000-0000-000000000009", CredentialKind: auth.CredentialKindMCP, CredentialScopes: scopes,
	}
	request := adminaccess.AdmissionRequest{
		Method: entry.Method, Pattern: entry.Pattern, Entries: []adminaccess.Action{entry},
		Principal: principal, Resolution: &resolution,
		ElevationActive: func(context.Context) (bool, error) { return elevated, nil },
	}
	if withReason {
		request.Reason = adminaccess.ReasonInput{Code: adminaccess.ReasonMaintenance}
	}
	if refusal := adminaccess.Admit(context.Background(), request); refusal != nil {
		return refusal.Code
	}
	return ""
}

// sameRefusal: both refused, with the same code. The route permission gate of
// REST answers a bare 403 with no code (the router's gate, in front of the
// handler); the MCP function names it, so a bare REST refusal is matched on the
// status alone, and the MCP code must then be a 403 one.
func sameRefusal(mcp, rest string) bool {
	if mcp == "" || rest == "" {
		return false
	}
	if rest == "status Forbidden" {
		return mcp == adminaccess.CodeRoutePermissionNotHeld
	}
	return mcp == rest
}

// parityREST is the router's answer to the entry's request from a form
// session: "" admitted, else the refusal code ("status NNN" for a bare one).
func parityREST(t *testing.T, router elevationRouter, entry adminaccess.Action, scenario elevationScenario, withReason bool) string {
	t.Helper()
	path, body := entryRequest(entry)
	header := http.Header{}
	if withReason {
		header.Set(adminaccess.ReasonCodeHeader, adminaccess.ReasonMaintenance)
	}
	status, code, _ := sendWithReason(t, router, scenario, entry.Method, path, body, header)
	if status != http.StatusForbidden && status != http.StatusUnauthorized {
		return ""
	}
	if code == "" {
		return "status " + http.StatusText(status)
	}
	return code
}

func writeScopes(entry adminaccess.Action) []string {
	row, _ := adminaccess.Lookup(entry.Permission)
	return []string{adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite)}
}

func declaredEntries(t *testing.T) []adminaccess.Action {
	t.Helper()
	var entries []adminaccess.Action
	for _, decl := range adminmcp.WriteDecls() {
		for _, declared := range decl.Entries {
			entry, ok := adminaccess.ActionTable().Lookup(declared.Method, declared.Pattern, declared.Name)
			if !ok {
				t.Fatalf("%s declares %s, which is not in the action table", decl.Tool, declared.Key())
			}
			entries = append(entries, entry)
		}
	}
	if len(entries) == 0 {
		t.Fatal("no declared entry: the parity test ran over nothing")
	}
	return entries
}

func TestAdmissionParityOverEveryDeclaredEntry(t *testing.T) {
	router := newElevationRouter(t)
	for _, entry := range declaredEntries(t) {
		t.Run(entry.Key(), func(t *testing.T) {
			// The token rule and the recent sign-in apply to critical entries only.
			// No tool declares one yet; the day one does, this test must grow the
			// two scenarios (the token router of the api package and a stale
			// sign-in), and it fails until it has.
			if entry.Danger == adminaccess.DangerCritical || entry.Token == adminaccess.TokenNever {
				t.Fatalf("%s is critical: add the token rule and the recent sign-in scenarios to this test", entry.Key())
			}
			held := []string{entry.Permission}
			reason := entry.Reason

			// Every gate passes: both admit.
			if mcp, rest := parityMCP(entry, held, writeScopes(entry), false, reason),
				parityREST(t, router, entry, elevationScenario{standing: held}, reason); mcp != "" || rest != "" {
				t.Fatalf("every gate passes: mcp %q, rest %q", mcp, rest)
			}

			// The permission is not held: the same refusal.
			mcp := parityMCP(entry, nil, writeScopes(entry), false, reason)
			rest := parityREST(t, router, entry, elevationScenario{}, reason)
			if !sameRefusal(mcp, rest) {
				t.Errorf("permission not held: mcp %q, rest %q", mcp, rest)
			}

			// The reason is missing where the entry asks for one: the same refusal.
			if entry.Reason {
				mcp := parityMCP(entry, held, writeScopes(entry), false, false)
				rest := parityREST(t, router, entry, elevationScenario{standing: held}, false)
				if !sameRefusal(mcp, rest) {
					t.Errorf("no reason: mcp %q, rest %q", mcp, rest)
				}
			}

			// An active elevation. A restricted entry is refused by both with the
			// restriction's code. An entry that allows it is admitted on REST and
			// refused to every mcp step (the break-glass rule): the one difference.
			mcp = parityMCP(entry, held, writeScopes(entry), true, reason)
			rest = parityREST(t, router, entry, elevationScenario{standing: held, level: adminaccess.ElevationLevelAdmin,
				path: adminaccess.ElevationPathApproved}, reason)
			switch entry.Elevation {
			case adminaccess.ElevationDeny:
				if mcp == "" || rest != adminaccess.CodeElevationRestricted {
					t.Errorf("a restricted entry under an elevation: mcp %q, rest %q", mcp, rest)
				}
			default:
				if mcp == "" || rest != "" {
					t.Errorf("an unrestricted entry under an elevation: mcp %q (must refuse), rest %q (must admit)", mcp, rest)
				}
			}

			// The scope gate has no REST twin: the answer is the scope code.
			if got := parityMCP(entry, held, nil, false, reason); got != adminaccess.CodeScopeMissing {
				t.Errorf("no scope: %q", got)
			}
			if got := parityMCP(entry, held, writeScopes(entry)[:1], false, reason); got != adminaccess.CodeScopeMissing {
				t.Errorf("the read scope on an apply: %q", got)
			}
		})
	}
}
