package adminaccess_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The admission function (ADR-0064 decision 5, story F.1). Each case below
// is a request that is admitted as it stands and is refused when exactly one
// gate is made to fail, with the code the router middleware answers today.

// Entries the cases use: one with no danger, one dangerous, two critical.
var (
	plainRoute    = route(http.MethodPut, "/api/v2/console/gateway/default_model", "")
	dangerousUser = route(http.MethodPost, adminaccess.AuthUsersActionPattern, "delete")
	criticalUser  = route(http.MethodPost, adminaccess.AuthUsersActionPattern, "set_admin_role")
	criticalProj  = route(http.MethodDelete, "/api/v2/projects/project/{mode}/{projectID}", "")
	denyElevation = route(http.MethodPost, adminaccess.ElevationsPattern, "")
)

type routeKey struct{ method, pattern, action string }

func route(method, pattern, action string) routeKey { return routeKey{method, pattern, action} }

func (r routeKey) entry(t *testing.T) adminaccess.Action {
	t.Helper()
	entry, ok := adminaccess.ActionFor(r.method, r.pattern, r.action)
	if !ok {
		// A route split by a classifier: its entries share one permission in
		// the cases below.
		group := adminaccess.ActionTable().Route(r.method, r.pattern)
		if len(group) == 0 {
			t.Fatalf("no action-table entry for %v", r)
		}
		return group[0]
	}
	return entry
}

// mcpFor is an admin MCP principal holding the scope of the area the route's
// permission belongs to.
func mcpFor(t *testing.T, r routeKey, access adminaccess.ScopeAccess) auth.User {
	t.Helper()
	row, ok := adminaccess.Lookup(r.entry(t).Permission)
	if !ok {
		t.Fatalf("%v names a permission outside the registry", r)
	}
	return mcpPrincipal(row.Area, access)
}

func browserCaller() auth.User {
	return auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindSession, BrowserSessionRef: 5}
}

func admitted(t *testing.T, r routeKey, principal auth.User) adminaccess.AdmissionRequest {
	t.Helper()
	entry := r.entry(t)
	return adminaccess.AdmissionRequest{
		Method: r.method, Pattern: r.pattern, Action: r.action,
		Principal:        principal,
		Resolution:       &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: []string{entry.Permission}},
		Reason:           adminaccess.ReasonInput{Code: adminaccess.ReasonRequest},
		SignedInRecently: func() bool { return true },
		ElevationActive:  func(context.Context) (bool, error) { return false, nil },
	}
}

func refusalCode(r *adminaccess.Refusal) string {
	if r == nil {
		return ""
	}
	return r.Code
}

func TestAdmitAdmitsARequestThatPassesEveryGate(t *testing.T) {
	for _, r := range []routeKey{plainRoute, dangerousUser, criticalUser, criticalProj, denyElevation} {
		req := admitted(t, r, browserCaller())
		if refusal := adminaccess.Admit(context.Background(), req); refusal != nil {
			t.Errorf("%v: refused with %s: %s", r, refusal.Code, refusal.Message)
		}
	}
}

func TestAdmitRefusesWhenOneGateFailsWithTheCodeTheMiddlewareAnswers(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		gate string
		make func(t *testing.T) adminaccess.AdmissionRequest
		want string
		// status is the HTTP status of the refusal, 0 for 403.
		status int
		// noStatus: the gate carries no status; the router wrapper maps it.
		noStatus bool
	}{
		{
			gate: adminaccess.GateAdministrationSet,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, plainRoute, browserCaller())
				req.Resolution = nil
				return req
			},
			want: adminaccess.CodeRoutePermissionNotHeld,
		},
		{
			gate: adminaccess.GateAdministrationSet + " (mcp scope)",
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, plainRoute, mcpFor(t, plainRoute, adminaccess.ScopeRead))
				return req
			},
			want: adminaccess.CodeScopeMissing,
		},
		{
			gate: adminaccess.GateToken,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, criticalUser, auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), CredentialKind: auth.CredentialKindToken})
				req.Resolution.TokenAdminAccess = adminaccess.TokenAccessScoped
				return req
			},
			want: adminaccess.CodeTokenCriticalAction,
		},
		{
			gate: adminaccess.GateToken + " (mcp)",
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				return admitted(t, criticalProj, mcpFor(t, criticalProj, adminaccess.ScopeWrite))
			},
			want: adminaccess.CodeTokenCriticalAction,
		},
		{
			gate: adminaccess.GateElevation,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, denyElevation, browserCaller())
				perm := req.Resolution.Permissions[0]
				req.Resolution.ElevatedPermissions = []string{perm}
				req.Resolution.ElevationIDs = []string{"e1"}
				return req
			},
			want: adminaccess.CodeElevationRestricted,
		},
		{
			gate: adminaccess.GateElevation + " (person under an elevation, mcp)",
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, plainRoute, mcpFor(t, plainRoute, adminaccess.ScopeWrite))
				req.ElevationActive = func(context.Context) (bool, error) { return true, nil }
				return req
			},
			want: adminaccess.CodeElevationRestricted,
		},
		{
			gate: adminaccess.GateReason,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, dangerousUser, browserCaller())
				req.Reason = adminaccess.ReasonInput{Problem: "reason_code is not a known reason code"}
				return req
			},
			want:   adminaccess.CodeReasonInvalid,
			status: http.StatusBadRequest,
		},
		{
			gate: adminaccess.GateRecentSignIn,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, criticalProj, browserCaller())
				req.SignedInRecently = func() bool { return false }
				return req
			},
			want:     adminaccess.CodeReauthenticationRequired,
			noStatus: true,
		},
		{
			gate: adminaccess.GatePermission,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, plainRoute, browserCaller())
				req.Resolution.Permissions = []string{adminaccess.AdminAuthUsers}
				return req
			},
			want: adminaccess.CodeRoutePermissionNotHeld,
		},
		{
			gate: adminaccess.GateClassifier,
			make: func(t *testing.T) adminaccess.AdmissionRequest {
				req := admitted(t, route(http.MethodPut, adminaccess.RetentionPolicyPattern, ""), browserCaller())
				req.Action = ""
				req.Resolution.Permissions = []string{adminaccess.RetentionManage}
				return req
			},
			want: adminaccess.CodeAdmissionUndecidable,
		},
	}
	seen := map[string]bool{}
	for _, tt := range tests {
		t.Run(tt.gate, func(t *testing.T) {
			refusal := adminaccess.Admit(ctx, tt.make(t))
			if refusal == nil {
				t.Fatalf("admitted, want %s", tt.want)
			}
			if refusal.Code != tt.want {
				t.Fatalf("refused with %s (%s), want %s", refusal.Code, refusal.Message, tt.want)
			}
			if got := refusal.HTTPStatus(); !tt.noStatus && (tt.status == 0 && got != http.StatusForbidden || tt.status != 0 && got != tt.status) {
				t.Fatalf("status %d, want %d", got, tt.status)
			}
		})
		seen[tt.gate] = true
	}
	for _, gate := range adminaccess.AdmissionOrder() {
		if !seen[gate] {
			t.Errorf("gate %q has no case that fails only that gate", gate)
		}
	}
}

// The codes are the ones the router answers: one string each, so a client
// keys on the same code on both paths.
func TestAdmissionCodesAreTheRouterCodes(t *testing.T) {
	if adminaccess.CodeReauthenticationRequired != apimw.CodeReauthenticationRequired {
		t.Errorf("reauthentication code %q differs from the middleware's %q",
			adminaccess.CodeReauthenticationRequired, apimw.CodeReauthenticationRequired)
	}
}

func TestAdmitRunsTheGatesInTheDocumentedOrder(t *testing.T) {
	ctx := context.Background()
	// A request that fails an earlier gate and a later one answers the
	// earlier one.
	t.Run("token before permission", func(t *testing.T) {
		req := admitted(t, criticalUser, auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), CredentialKind: auth.CredentialKindToken})
		req.Resolution.TokenAdminAccess = adminaccess.TokenAccessScoped
		req.Resolution.Permissions = nil
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeTokenCriticalAction {
			t.Errorf("got %q", got)
		}
	})
	t.Run("elevation before reason", func(t *testing.T) {
		req := admitted(t, route(http.MethodPost, adminaccess.ElevationApprovePattern, ""), browserCaller())
		req.Resolution.ElevatedPermissions = []string{adminaccess.AccessBreakglassApprove}
		req.Resolution.ElevationIDs = []string{"e1"}
		req.Reason = adminaccess.ReasonInput{Problem: "bad"}
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeElevationRestricted {
			t.Errorf("got %q", got)
		}
	})
	t.Run("reason before recent sign-in", func(t *testing.T) {
		req := admitted(t, criticalProj, browserCaller())
		req.Reason = adminaccess.ReasonInput{Problem: "bad"}
		req.SignedInRecently = func() bool { return false }
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeReasonInvalid {
			t.Errorf("got %q", got)
		}
	})
	// A caller who may not do the action is refused for that, not asked for
	// a reason or a recent sign-in.
	t.Run("permission before reason and recent sign-in", func(t *testing.T) {
		req := admitted(t, criticalProj, browserCaller())
		req.SignedInRecently = func() bool { return false }
		req.Reason = adminaccess.ReasonInput{}
		req.Resolution.Permissions = nil
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeRoutePermissionNotHeld {
			t.Errorf("got %q", got)
		}
	})
	t.Run("recent sign-in before the classifier", func(t *testing.T) {
		req := admitted(t, criticalProj, browserCaller())
		req.SignedInRecently = func() bool { return false }
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeReauthenticationRequired {
			t.Errorf("got %q", got)
		}
	})
	t.Run("administration set before token", func(t *testing.T) {
		req := admitted(t, criticalUser, mcpPrincipal(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead))
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeScopeMissing {
			t.Errorf("got %q", got)
		}
	})
}

func TestAnUndecidableClassifierOutcomeIsRefused(t *testing.T) {
	ctx := context.Background()
	pattern := adminaccess.RetentionPolicyPattern
	base := func() adminaccess.AdmissionRequest {
		req := admitted(t, route(http.MethodPut, pattern, ""), browserCaller())
		req.Action = ""
		req.Resolution.Permissions = []string{adminaccess.RetentionManage}
		return req
	}
	// No classifier input at all.
	if got := refusalCode(adminaccess.Admit(ctx, base())); got != adminaccess.CodeAdmissionUndecidable {
		t.Errorf("no classifier: got %q", got)
	}
	// A classifier input of another route's classifier.
	wrong := base()
	wrong.Classify = adminaccess.SuspensionInput("platform")
	if got := refusalCode(adminaccess.Admit(ctx, wrong)); got != adminaccess.CodeAdmissionUndecidable {
		t.Errorf("another classifier: got %q", got)
	}
	// The handler's own function decides the entry: lengthening is no danger.
	max20, max10 := 20, 10
	lengthen := base()
	lengthen.Notes = &adminaccess.AdmissionNotes{}
	lengthen.Classify = adminaccess.RetentionInput(
		adminaccess.RetentionBounds{MaxAgeDays: &max10}, adminaccess.RetentionBounds{MaxAgeDays: &max20})
	if refusal := adminaccess.Admit(ctx, lengthen); refusal != nil {
		t.Fatalf("lengthen refused: %v", refusal)
	}
	if len(lengthen.Notes.Entries) != 1 || lengthen.Notes.Entries[0].Name != adminaccess.OutcomeLengthen {
		t.Errorf("admitted as %+v, want the lengthen entry", lengthen.Notes.Entries)
	}
	// Shortening is critical: the recent sign-in gate now decides on it.
	shorten := base()
	shorten.SignedInRecently = func() bool { return false }
	shorten.Classify = adminaccess.RetentionInput(
		adminaccess.RetentionBounds{MaxAgeDays: &max20}, adminaccess.RetentionBounds{MaxAgeDays: &max10})
	if got := refusalCode(adminaccess.Admit(ctx, shorten)); got != adminaccess.CodeReauthenticationRequired {
		t.Errorf("shorten: got %q, want the recent sign-in gate", got)
	}
	// A route nobody knows is undecidable too.
	unknown := base()
	unknown.Pattern = "/api/v2/not/a/route"
	if got := refusalCode(adminaccess.Admit(ctx, unknown)); got != adminaccess.CodeAdmissionUndecidable {
		t.Errorf("unknown route: got %q", got)
	}
}

func TestAdmitLeavesTheNotesOfAnAdmittedRequest(t *testing.T) {
	ctx := context.Background()
	req := admitted(t, dangerousUser, browserCaller())
	req.Reason = adminaccess.ReasonInput{}
	req.Notes = &adminaccess.AdmissionNotes{}
	// A dangerous action without a reason is refused: the warning period
	// ended with the sunset removal.
	if refusal := adminaccess.Admit(ctx, req); refusal == nil || refusal.Code != adminaccess.CodeReasonRequired {
		t.Fatalf("a dangerous action without a reason: refusal = %v, want %s", refusal, adminaccess.CodeReasonRequired)
	}
	req.Reason = adminaccess.ReasonInput{Code: adminaccess.ReasonIncident}
	if refusal := adminaccess.Admit(ctx, req); refusal != nil {
		t.Fatalf("a dangerous action with a reason: %v", refusal)
	}
	if len(req.Notes.Entries) != 1 || req.Notes.Entries[0].Key() != dangerousUser.entry(t).Key() {
		t.Errorf("entries = %+v", req.Notes.Entries)
	}
}

// Every critical entry is refused to an admin MCP session by the token rule
// alone (ADR-0064 decision 4, V3); the one way in is the approval hook. No
// critical entry says `token: allowed` since the identity trust repair by
// token ended (ADR-0059 R4.2).
func TestAnMCPSessionIsRefusedOnEveryCriticalEntry(t *testing.T) {
	critical := adminaccess.CriticalEntries()
	if len(critical) < 20 {
		t.Fatalf("only %d critical entries", len(critical))
	}
	for _, entry := range critical {
		if entry.Token == adminaccess.TokenAllowed {
			t.Errorf("%s is critical and says token: allowed", entry.Key())
		}
		if adminaccess.MCPRefusal(entry, false) == nil {
			t.Errorf("%s is critical and the mcp rule admits it", entry.Key())
		}
		if adminaccess.MCPRefusal(entry, true) != nil && !entry.ConsoleOnly {
			t.Errorf("%s: a consumed approval does not open the exception point", entry.Key())
		}
		// Through Admit with every scope, every permission and a clean
		// request: still refused.
		req := adminaccess.AdmissionRequest{
			Method: entry.Method, Pattern: entry.Pattern, Action: entry.Name,
			Principal: auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), CredentialKind: auth.CredentialKindMCP,
				CredentialScopes: adminaccess.AgentScopes()},
			Resolution:      &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: adminaccess.Names()},
			Reason:          adminaccess.ReasonInput{Code: adminaccess.ReasonRequest},
			ElevationActive: func(context.Context) (bool, error) { return false, nil },
		}
		if refusal := adminaccess.Admit(context.Background(), req); refusal == nil {
			t.Errorf("%s: an mcp session was admitted on a critical entry", entry.Key())
		}
	}
}

func TestTheApprovalHookIsTheOnlyWayInToACriticalEntry(t *testing.T) {
	// A critical entry whose permission a token may hold, so no scope refuses.
	entry := criticalProj.entry(t)
	if row, _ := adminaccess.Lookup(entry.Permission); !row.Token {
		t.Fatalf("%s is not a scope member; pick another entry", entry.Permission)
	}
	req := admitted(t, criticalProj, mcpFor(t, criticalProj, adminaccess.ScopeWrite))
	if got := refusalCode(adminaccess.Admit(context.Background(), req)); got != adminaccess.CodeTokenCriticalAction {
		t.Fatalf("without an approval: got %q", got)
	}
	req.ApprovalConsumed = true
	if refusal := adminaccess.Admit(context.Background(), req); refusal != nil {
		t.Fatalf("with a consumed approval: %v", refusal)
	}
}

func TestAPlanNeedsTheReadScopeAndAnApplyTheWriteScope(t *testing.T) {
	entry := plainRoute.entry(t)
	row, _ := adminaccess.Lookup(entry.Permission)
	read := mcpPrincipal(row.Area, adminaccess.ScopeRead)
	write := mcpPrincipal(row.Area, adminaccess.ScopeWrite)
	ctx := context.Background()

	plan := admitted(t, plainRoute, read)
	plan.Plan = true
	if refusal := adminaccess.Admit(ctx, plan); refusal != nil {
		t.Errorf("a plan with the read scope: %v", refusal)
	}
	apply := admitted(t, plainRoute, read)
	if got := refusalCode(adminaccess.Admit(ctx, apply)); got != adminaccess.CodeScopeMissing {
		t.Errorf("an apply with the read scope: got %q", got)
	}
	planByWriter := admitted(t, plainRoute, write)
	planByWriter.Plan = true
	if got := refusalCode(adminaccess.Admit(ctx, planByWriter)); got != adminaccess.CodeScopeMissing {
		t.Errorf("a plan with the write scope only: got %q (the scopes are separate)", got)
	}
	if refusal := adminaccess.Admit(ctx, admitted(t, plainRoute, write)); refusal != nil {
		t.Errorf("an apply with the write scope: %v", refusal)
	}
}

func mcpPrincipal(area adminaccess.Area, access adminaccess.ScopeAccess) auth.User {
	return auth.User{
		ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), CredentialKind: auth.CredentialKindMCP,
		CredentialScopes: []string{adminaccess.AgentScopeName(area, access)},
	}
}

// The break-glass rule does not depend on the caller remembering it: an
// unset lookup, a failed one and a true answer all refuse.
func TestAnMCPSessionIsRefusedWhenTheElevationCannotBeRead(t *testing.T) {
	ctx := context.Background()
	for name, lookup := range map[string]func(context.Context) (bool, error){
		"unset":  nil,
		"failed": func(context.Context) (bool, error) { return false, context.DeadlineExceeded },
		"active": func(context.Context) (bool, error) { return true, nil },
	} {
		req := admitted(t, plainRoute, mcpFor(t, plainRoute, adminaccess.ScopeWrite))
		req.ElevationActive = lookup
		if got := refusalCode(adminaccess.Admit(ctx, req)); got != adminaccess.CodeElevationRestricted {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// A console-only entry is refused to an mcp session in every phase, a
// consumed approval included (ADR-0064 decision 3).
func TestAConsoleOnlyEntryIsNeverOpenToAnMCPSession(t *testing.T) {
	marked := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if !entry.ConsoleOnly {
			continue
		}
		marked++
		if adminaccess.MCPRefusal(entry, true) == nil || adminaccess.MCPRefusal(entry, false) == nil {
			t.Errorf("%s: the mcp rule admits a console-only entry", entry.Key())
		}
		for _, plan := range []bool{false, true} {
			req := adminaccess.AdmissionRequest{
				Method: entry.Method, Pattern: entry.Pattern, Action: entry.Name,
				Principal: auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), CredentialKind: auth.CredentialKindMCP,
					CredentialScopes: adminaccess.AgentScopes()},
				Resolution:       &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: adminaccess.Names()},
				Reason:           adminaccess.ReasonInput{Code: adminaccess.ReasonRequest},
				ElevationActive:  func(context.Context) (bool, error) { return false, nil },
				ApprovalConsumed: true, Plan: plan,
			}
			refusal := adminaccess.Admit(context.Background(), req)
			// A plan may hold an entry of the identity setup; no client applies it.
			if plan && adminaccess.ConsoleOnlyPlannable(entry) {
				if refusal != nil {
					t.Errorf("%s: a plan of the identity setup was refused: %s", entry.Key(), refusal.Code)
				}
				continue
			}
			if refusal == nil {
				t.Errorf("%s (plan=%v): Admit admitted a console-only entry for an mcp session", entry.Key(), plan)
			}
		}
	}
	if marked == 0 {
		t.Fatal("no entry is console only")
	}
}

// Planning a critical step is allowed (its apply needs the console), and a
// plan does not need the reason the apply does.
func TestAPlanOfACriticalStepIsAdmittedWithTheReadScope(t *testing.T) {
	req := admitted(t, criticalProj, mcpFor(t, criticalProj, adminaccess.ScopeRead))
	req.Plan = true
	req.Reason = adminaccess.ReasonInput{}
	if refusal := adminaccess.Admit(context.Background(), req); refusal != nil {
		t.Errorf("a plan of a critical step: %v", refusal)
	}
	req.Plan = false
	if refusal := adminaccess.Admit(context.Background(), req); refusal == nil {
		t.Error("an apply with the read scope was admitted")
	}
}

// A read that every session may make (the step runner's whoami and
// capabilities) names an entry with no permission: it is open to an `mcp`
// session that holds a scope, to none that holds no scope, and it never skips
// the other gates.
func TestAnEntryWithNoPermissionIsOpenToAnMCPSessionThatHoldsAScope(t *testing.T) {
	ctx := context.Background()
	entry := adminaccess.Action{Method: http.MethodGet, Pattern: "/mcp/console"}
	request := func(principal auth.User) adminaccess.AdmissionRequest {
		return adminaccess.AdmissionRequest{
			Entries: []adminaccess.Action{entry}, Principal: principal,
			Resolution:      &auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: []string{adminaccess.AdminAuthUsers}},
			ElevationActive: func(context.Context) (bool, error) { return false, nil },
		}
	}
	scoped := mcpPrincipal(adminaccess.Areas()[0], adminaccess.ScopeRead)
	if refusal := adminaccess.Admit(ctx, request(scoped)); refusal != nil {
		t.Fatalf("a scoped session was refused: %v", refusal)
	}
	unscoped := scoped
	unscoped.CredentialScopes = nil
	if refusal := refusalCode(adminaccess.Admit(ctx, request(unscoped))); refusal != adminaccess.CodeScopeMissing {
		t.Fatalf("a session with no scope: %q, want %s", refusal, adminaccess.CodeScopeMissing)
	}
	// A scope that is not one of the endpoint's opens nothing, and a read
	// scope does not open an apply.
	foreign := scoped
	foreign.CredentialScopes = []string{"openid"}
	if refusal := refusalCode(adminaccess.Admit(ctx, request(foreign))); refusal != adminaccess.CodeScopeMissing {
		t.Fatalf("a foreign scope: %q", refusal)
	}
	apply := request(scoped)
	apply.Entries = []adminaccess.Action{{Method: http.MethodPost, Pattern: "/mcp/console"}}
	if refusal := refusalCode(adminaccess.Admit(ctx, apply)); refusal != adminaccess.CodeScopeMissing {
		t.Fatalf("an apply with a read scope: %q", refusal)
	}
	noResolution := request(scoped)
	noResolution.Resolution = nil
	if refusal := refusalCode(adminaccess.Admit(ctx, noResolution)); refusal != adminaccess.CodeRoutePermissionNotHeld {
		t.Fatalf("an unread set: %q", refusal)
	}
	elevated := request(scoped)
	elevated.ElevationActive = func(context.Context) (bool, error) { return true, nil }
	if refusal := refusalCode(adminaccess.Admit(ctx, elevated)); refusal != adminaccess.CodeElevationRestricted {
		t.Fatalf("an elevated person: %q", refusal)
	}
}
