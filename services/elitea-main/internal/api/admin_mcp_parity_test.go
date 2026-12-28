package api_test

// Test 3 of ADR-0064 decision 3, admission parity: for every entry a declared
// write tool can reach, the REST route and the MCP admission function answer
// the same gate with the same refusal code. A gate that fails in turn is one
// scenario each; the scenarios run over adminmcp.WriteDecls(), so a tool that is
// added is held to them without a line here.
//
// The token rule and the recent sign-in gate critical entries (and those that
// say token never), and plan_add_llm_provider reaches one. For such an entry the
// scenarios that admit run as a person of the console with a recent sign-in,
// because a token or an mcp credential is refused on it by design, and two more
// scenarios compare the gates themselves: the token rule (an access token and an
// mcp credential are refused by both sides) and the recent sign-in (a Session and
// a Form person with a stale sign-in are refused by both with the
// re-authentication code, and with a recent one admitted by both). The test still
// fails for a critical entry those scenarios cannot apply to.
//
// What is not parity, and why, is a table below rather than a skipped case: the
// scope gate has no REST twin (a browser session carries no scopes), and an
// active elevation refuses every mcp step but only the restricted entries on
// REST, by design of the break-glass rule.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	v2credentialgovernance "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialgovernance"
	v2retention "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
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

// parityConsole is the admission function's answer for a person of the console,
// a Session or a Form credential, whose sign-in is recent or not.
func parityConsole(entry adminaccess.Action, kind auth.CredentialKind, standing []string, recent, withReason bool) string {
	resolution := auth.PermissionResolution{UserID: elevationTestUserID, Permissions: slices.Clone(standing)}
	principal := auth.User{
		ID: "00000000-0000-0000-0000-000000000031", UserID: "00000000-0000-0000-0000-000000000031",
		CredentialKind: kind, BrowserSessionRef: elevationTestSessionRef,
	}
	request := adminaccess.AdmissionRequest{
		Method: entry.Method, Pattern: entry.Pattern, Entries: []adminaccess.Action{entry},
		Principal: principal, Resolution: &resolution,
		SignedInRecently: func() bool { return recent },
	}
	if withReason {
		request.Reason = adminaccess.ReasonInput{Code: adminaccess.ReasonMaintenance}
	}
	if refusal := adminaccess.Admit(context.Background(), request); refusal != nil {
		return refusal.Code
	}
	return ""
}

// parityTokenAdmit is the admission function's answer for a personal access token
// whose row says scoped.
func parityTokenAdmit(entry adminaccess.Action, standing []string, withReason bool) string {
	resolution := auth.PermissionResolution{
		UserID: elevationTestUserID, Permissions: slices.Clone(standing), TokenAdminAccess: adminaccess.TokenAccessScoped,
	}
	request := adminaccess.AdmissionRequest{
		Method: entry.Method, Pattern: entry.Pattern, Entries: []adminaccess.Action{entry},
		Principal: auth.User{
			ID: "00000000-0000-0000-0000-000000000031", UserID: "00000000-0000-0000-0000-000000000031",
			TokenID: "00000000-0000-0000-0000-000000000005", CredentialKind: auth.CredentialKindToken,
		},
		Resolution: &resolution,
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
	path, body := parityRequest(entry)
	header := http.Header{}
	if withReason {
		header.Set(adminaccess.ReasonCodeHeader, adminaccess.ReasonMaintenance)
	}
	status, code, _ := sendWithReason(t, router, scenario, entry.Method, path, body, header)
	if !refused(status, code) {
		return ""
	}
	if code == "" {
		return "status " + http.StatusText(status)
	}
	return code
}

// refused: the answers of a gate. A missing reason is a 400 with its own code
// on REST; every other gate answers 401 or 403.
func refused(status int, code string) bool {
	return status == http.StatusForbidden || status == http.StatusUnauthorized ||
		status == http.StatusBadRequest && code == adminaccess.CodeReasonRequired
}

// parityRESTAs is the router's answer to the entry's request from a console
// credential of this kind, signed in at the given time.
func parityRESTAs(t *testing.T, router elevationRouter, entry adminaccess.Action, standing []string, kind auth.CredentialKind,
	signedIn time.Time, withReason bool,
) string {
	t.Helper()
	path, body := parityRequest(entry)
	ctx := context.WithValue(context.WithValue(context.Background(), scenarioKey{}, elevationScenario{standing: standing}),
		signedInKey{}, signedIn)
	request := httptest.NewRequestWithContext(ctx, entry.Method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	if withReason {
		request.Header.Set(adminaccess.ReasonCodeHeader, adminaccess.ReasonMaintenance)
	}
	if kind == auth.CredentialKindSession {
		request.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: elevationTestSessionCookie})
	} else {
		request.AddCookie(&http.Cookie{Name: elevationTestFormCookie, Value: "1"})
	}
	w := httptest.NewRecorder()
	router.handler.ServeHTTP(w, request)
	return refusalOf(w)
}

// refusalOf is "" for an answer that is neither 401 nor 403, else the code.
func refusalOf(w *httptest.ResponseRecorder) string {
	var decoded struct {
		Code  string `json:"code"`
		Error any    `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	if nested, ok := decoded.Error.(map[string]any); ok && decoded.Code == "" {
		decoded.Code, _ = nested["code"].(string)
	}
	if !refused(w.Code, decoded.Code) {
		return ""
	}
	if decoded.Code == "" {
		return "status " + http.StatusText(w.Code)
	}
	return decoded.Code
}

// newParityTokenRouter is the production router with a validator that
// authenticates a bearer credential of the kind under test, whose token row says
// scoped, and a resolver that grants exactly the holder's names.
func newParityTokenRouter(t *testing.T, kind auth.CredentialKind, granted []string) http.Handler {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://elevation@127.0.0.1:1/elevation?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	user := auth.User{
		ID: "00000000-0000-0000-0000-000000000031", UserID: "00000000-0000-0000-0000-000000000031", AuthType: "token",
		CredentialKind: kind, TokenID: "00000000-0000-0000-0000-000000000005",
	}
	resolver := parityTokenResolver{granted: granted}
	return api.NewRouter(api.RouterConfig{
		Pool:                      pool,
		AuditRecorder:             &flagRecorder{},
		AuthValidator:             parityTokenValidator{user: user},
		PrincipalValidator:        elevationPrincipalValidator{},
		PermissionResolver:        resolver,
		ProjectPermissionResolver: resolver,
		RetentionAdmin:            v2retention.NewHandler(shorteningStore{}),
		CredentialGovernanceAdmin: &v2credentialgovernance.Handler{},
		NativeClients:             nativeauth.NewRegistry(nil, pool),
		NativeStore:               nativeauth.NewStore(pool, nativeauth.Config{}),
	})
}

const parityBearer = "parity-token"

// parityTokenValidator authenticates the one bearer value as the user.
type parityTokenValidator struct{ user auth.User }

func (v parityTokenValidator) ValidateToken(_ context.Context, token string) (auth.User, error) {
	if token != parityBearer {
		return auth.User{}, errors.New("not the parity token")
	}
	return v.user, nil
}

// parityTokenResolver grants the holder's names in every mode and reports the
// token row's admin_access as scoped, as the administration-mode resolution does.
type parityTokenResolver struct{ granted []string }

func (r parityTokenResolver) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{
		UserID: elevationTestUserID, Permissions: slices.Clone(r.granted), TokenAdminAccess: adminaccess.TokenAccessScoped,
	}, nil
}

func (r parityTokenResolver) ResolveMembershipPermissions(ctx context.Context, user auth.User, mode string) (auth.PermissionResolution, error) {
	return r.ResolvePermissions(ctx, user, mode, "")
}

// parityRESTToken is the answer to the entry's request from a bearer credential.
func parityRESTToken(t *testing.T, router http.Handler, entry adminaccess.Action, withReason bool) string {
	t.Helper()
	path, body := parityRequest(entry)
	request := httptest.NewRequestWithContext(context.Background(), entry.Method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+parityBearer)
	if withReason {
		request.Header.Set(adminaccess.ReasonCodeHeader, adminaccess.ReasonMaintenance)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, request)
	return refusalOf(w)
}

// parityRequest is the entry's request, with a body the handler accepts where the
// handler decides before it reads anything: a binding of a group to an
// administration role is refused by its own rule from the body alone.
func parityRequest(entry adminaccess.Action) (string, string) {
	path, body := entryRequest(entry)
	if strings.Contains(entry.Pattern, "/scim_group_bindings/console") {
		body = `{"display_name":"Parity group","mode":"administration","role_name":"security_auditor"}`
		path = strings.ReplaceAll(path, "{id}", "00000000-0000-0000-0000-0000000000a1")
	}
	if entry.Classifier == adminaccess.ClassifyUserSuspend {
		// The suspension route is told apart by the `suspended` field of its body.
		body = `{"suspended":` + map[bool]string{true: "true", false: "false"}[entry.Name == adminaccess.OutcomeSuspend] + `}`
	}
	return path, body
}

// decidedAfterTheDatabase are the entries whose REST outcome comes from the
// stored state: the identity provider save is classified by comparing the body
// with the stored provider. This test has no database, so the scenarios that need
// the REST answer run over PostgreSQL in
// admin_mcp_plan_sso_postgres_integration_test.go instead.
func decidedAfterTheDatabase(entry adminaccess.Action) bool {
	// The maintenance section is two entries on one request: the route tells them
	// apart from the stored value and the new one (it asks the reason only when
	// the save turns maintenance on), so this test, which has no database,
	// cannot give the REST answer. The journeys over PostgreSQL in
	// admin_mcp_plan_config_postgres_integration_test.go do. The default_secrets
	// section is the same: it asks the reason only when the save turns the
	// requirement of allowed hosts off. So is project_backups: it asks the reason
	// only when the save turns a switch on, which the route tells from the stored
	// value (config_values_postgres_integration_test.go in internal/api/v2/admin).
	return entry.Classifier == adminaccess.ClassifyIdentityProvider || entry.Classifier == adminaccess.ClassifyMaintenance ||
		entry.Classifier == adminaccess.ClassifySecretHostsRequirement ||
		entry.Classifier == adminaccess.ClassifyProjectBackups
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
			// The sections the configuration tool refuses are declared because it
			// reaches their route (every entry of a reached route is declared), and
			// no step is ever made on them: nothing admits them to compare.
			if section, _, _ := strings.Cut(declared.Name, ":"); decl.Tool == adminmcp.ToolPlanConfigSection &&
				adminmcp.RefusedSection(section, adminmcp.SectionEntries(section)) {
				continue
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
			held := []string{entry.Permission}
			if strings.Contains(entry.Pattern, "/scim_group_bindings/console") {
				// The route's own rule: a binding to an administration role needs the
				// trust permission as well as the one the table names.
				held = append(held, adminaccess.IdentitySSOTrustManage)
			}
			reason := entry.Reason
			critical := entry.Danger == adminaccess.DangerCritical || entry.Token == adminaccess.TokenNever
			// The scenarios below need the recent sign-in gate and the token
			// rule to apply to the entry. A critical entry they cannot apply to
			// fails here until the scenario that fits it is written.
			if critical && !adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{entry}, false) {
				t.Fatalf("%s is critical but asks for no recent sign-in: add the scenario that fits it to this test", entry.Key())
			}
			// An entry that a token or an mcp credential is refused is admitted to
			// a person of the console with a recent sign-in; any other to an mcp
			// session with the scopes.
			admit := func(standing []string, withReason bool) string {
				if critical {
					return parityConsole(entry, auth.CredentialKindForm, standing, true, withReason)
				}
				return parityMCP(entry, standing, writeScopes(entry), false, withReason)
			}

			if decidedAfterTheDatabase(entry) {
				// The admission side only; the REST side is in the PostgreSQL test.
				if got := admit(held, reason); got != "" {
					t.Fatalf("every gate passes: mcp %q", got)
				}
				if got := admit(nil, reason); got == "" {
					t.Fatal("the permission is not held and the entry is admitted")
				}
				if critical {
					if got := parityTokenAdmit(entry, held, reason); got != adminaccess.CodeTokenCriticalAction {
						t.Fatalf("an access token: %q", got)
					}
				}
				return
			}

			// Every gate passes: both admit.
			if mcp, rest := admit(held, reason),
				parityREST(t, router, entry, elevationScenario{standing: held}, reason); mcp != "" || rest != "" {
				t.Fatalf("every gate passes: mcp %q, rest %q", mcp, rest)
			}

			// The permission is not held: the same refusal.
			mcp := admit(nil, reason)
			rest := parityREST(t, router, entry, elevationScenario{}, reason)
			if !sameRefusal(mcp, rest) {
				t.Errorf("permission not held: mcp %q, rest %q", mcp, rest)
			}

			// The reason is missing where the entry asks for one: the same refusal.
			if entry.Reason {
				mcp := admit(held, false)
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
				if (entry.Pattern == adminaccess.ConfigurationValuesPattern || entry.Pattern == "/api/v2/console/email/console") && !entry.OwnRecord {
					// A deny entry of a section, or the e-mail save, bars the permission an elevation grants, not a
					// standing holder (adminaccess.DecideElevation): REST admits the
					// standing holder, as it does for an entry that allows one.
					if mcp == "" || rest != "" {
						t.Errorf("a deny entry under an elevation: mcp %q (must refuse), rest %q (must admit a standing holder)", mcp, rest)
					}
					break
				}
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

			if !critical {
				return
			}

			// The token rule. An access token is refused by both sides with the
			// token code. An mcp credential is refused by the admission function
			// with the same code; on REST the token of an mcp client is refused
			// earlier still, as a token that was not issued for the route.
			tokenRouter := newParityTokenRouter(t, auth.CredentialKindToken, held)
			mcp = parityTokenAdmit(entry, held, reason)
			rest = parityRESTToken(t, tokenRouter, entry, reason)
			if mcp != adminaccess.CodeTokenCriticalAction || !sameRefusal(mcp, rest) {
				t.Errorf("an access token: mcp %q, rest %q, want both %q", mcp, rest, adminaccess.CodeTokenCriticalAction)
			}
			mcp = parityMCP(entry, held, writeScopes(entry), false, reason)
			rest = parityRESTToken(t, newParityTokenRouter(t, auth.CredentialKindMCP, held), entry, reason)
			if mcp != adminaccess.CodeTokenCriticalAction || rest != string(faults.AuthMcpTokenNotAccepted) {
				t.Errorf("an mcp credential: mcp %q, rest %q, want %q and %q", mcp, rest,
					adminaccess.CodeTokenCriticalAction, faults.AuthMcpTokenNotAccepted)
			}

			// The recent sign-in. A Session and a Form person with a stale sign-in
			// are refused by both with the re-authentication code; with a recent
			// one both admit.
			stale := time.Now().Add(-browsersession.DefaultReauthenticationMaxAge - time.Minute)
			recent := time.Now().Add(-time.Minute)
			for _, kind := range []auth.CredentialKind{auth.CredentialKindSession, auth.CredentialKindForm} {
				mcp = parityConsole(entry, kind, held, false, reason)
				rest = parityRESTAs(t, router, entry, held, kind, stale, reason)
				if mcp != adminaccess.CodeReauthenticationRequired || rest != apimw.CodeReauthenticationRequired {
					t.Errorf("a stale %s sign-in: mcp %q, rest %q, want %q", kind, mcp, rest, adminaccess.CodeReauthenticationRequired)
				}
				mcp = parityConsole(entry, kind, held, true, reason)
				rest = parityRESTAs(t, router, entry, held, kind, recent, reason)
				if mcp != "" || rest != "" {
					t.Errorf("a recent %s sign-in: mcp %q, rest %q, want both admitted", kind, mcp, rest)
				}
			}
		})
	}
}
