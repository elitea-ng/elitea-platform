package adminaccess_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// Every critical entry has a token value, explicit or defaulted, and an entry
// that says allowed has a written reason (ADR-0059 decision 7, R1.2b).
func TestEveryCriticalEntryHasATokenRule(t *testing.T) {
	critical := adminaccess.CriticalEntries()
	if len(critical) == 0 {
		t.Fatal("the action table has no critical entry")
	}
	for _, entry := range critical {
		switch entry.Token {
		case adminaccess.TokenNever:
			if entry.TokenReason != "" {
				t.Errorf("%s says never and carries a token reason", entry.Key())
			}
		case adminaccess.TokenAllowed:
			if strings.TrimSpace(entry.TokenReason) == "" {
				t.Errorf("%s says allowed without a written reason", entry.Key())
			}
		default:
			t.Errorf("%s has no token rule (%q)", entry.Key(), entry.Token)
		}
	}
}

// Token-based repair of an identity provider ended with `inherit` (ADR-0059
// decision 5 and Consequences, story R4.2): no identity trust entry says
// `token: allowed`, and no critical entry does either.
func TestNoIdentityTrustEntryAllowsAToken(t *testing.T) {
	trust := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.Permission == adminaccess.IdentitySSOTrustManage {
			trust++
			if entry.Token == adminaccess.TokenAllowed && entry.TokenReason != "" {
				t.Errorf("%s is an identity trust action and says token: allowed", entry.Key())
			}
		}
		if entry.Danger == adminaccess.DangerCritical && entry.Token == adminaccess.TokenAllowed {
			t.Errorf("%s is critical and says token: allowed", entry.Key())
		}
	}
	if trust == 0 {
		t.Fatal("the action table has no identity trust entry")
	}
	entry, ok := adminaccess.ActionFor(http.MethodPost, adminaccess.AuthUsersActionPattern, "set_admin_role")
	if !ok || entry.Token != adminaccess.TokenNever {
		t.Fatalf("set_admin_role = %+v, %v; want token: never", entry, ok)
	}
}

func TestTheTokenRule(t *testing.T) {
	never, _ := adminaccess.ActionFor(http.MethodPost, adminaccess.AuthUsersActionPattern, "set_admin_role")
	plain, _ := adminaccess.ActionFor(http.MethodPost, adminaccess.AuthUsersActionPattern, "delete")
	trust, _ := adminaccess.ActionFor(http.MethodPut, adminaccess.IdentityProviderSavePattern, adminaccess.OutcomeTrust)
	settings, _ := adminaccess.ActionFor(http.MethodPut, adminaccess.IdentityProviderSavePattern, adminaccess.OutcomeSettings)
	scoped := adminaccess.TokenCaller{Access: adminaccess.TokenAccessScoped}
	// A row an older release wrote as `inherit` (shared 0396 ended them) is not
	// a scoped token: it holds nothing and the rule leaves it to the gate.
	stale := adminaccess.TokenCaller{Access: "inherit"}
	none := adminaccess.TokenCaller{Access: adminaccess.TokenAccessNone}

	for _, tc := range []struct {
		name    string
		entry   adminaccess.Action
		caller  adminaccess.TokenCaller
		refused bool
	}{
		{"never refuses scoped", never, scoped, true},
		{"none is the gate's", never, none, false},
		{"a stale inherit row is the gate's", never, stale, false},
		{"a dangerous action is open", plain, scoped, false},
		{"trust: scoped is refused", trust, scoped, true},
		{"settings is open", settings, scoped, false},
	} {
		refusal := adminaccess.TokenRefusal(tc.entry, tc.caller)
		if (refusal != nil) != tc.refused {
			t.Errorf("%s: refusal = %+v, want refused %v", tc.name, refusal, tc.refused)
		}
		if refusal != nil && refusal.Code != adminaccess.CodeTokenCriticalAction {
			t.Errorf("%s: code = %q", tc.name, refusal.Code)
		}
	}
}

func TestTheHandlerHalfReadsTheCallerTheMiddlewareRecorded(t *testing.T) {
	ctx := context.Background()
	if refusal := adminaccess.CheckTokenRule(ctx, http.MethodPut, adminaccess.IdentityProviderSavePattern,
		adminaccess.OutcomeTrust); refusal != nil {
		t.Fatalf("a request with no token caller was refused: %+v", refusal)
	}
	ctx = adminaccess.ContextWithTokenCaller(ctx, adminaccess.TokenCaller{Access: adminaccess.TokenAccessScoped})
	if adminaccess.CheckTokenRule(ctx, http.MethodPut, adminaccess.IdentityProviderSavePattern,
		adminaccess.OutcomeTrust) == nil {
		t.Fatal("a scoped token reached a trust action")
	}
	if refusal := adminaccess.CheckTokenRule(ctx, http.MethodPut, adminaccess.IdentityProviderSavePattern,
		adminaccess.OutcomeSettings); refusal != nil {
		t.Fatalf("a settings save was refused: %+v", refusal)
	}
	if adminaccess.CheckTokenRule(ctx, http.MethodPut, "/api/v2/console/nowhere", "") == nil {
		t.Fatal("an entry the table does not have was not refused")
	}
	for _, classifier := range []adminaccess.Classifier{adminaccess.ClassifyIdentityProvider,
		adminaccess.ClassifyGovernanceRow, adminaccess.ClassifyGlobalProvider, adminaccess.ClassifyRetention,
		adminaccess.ClassifyNativeClient} {
		if !adminaccess.TokenRuleInHandler[classifier] {
			t.Fatalf("the handler of %s no longer applies the rule itself", classifier)
		}
	}
	// Each route the handlers name has the entries they look up.
	for _, tc := range []struct{ method, pattern, action string }{
		{http.MethodPost, adminaccess.GovernanceCreatePattern, adminaccess.OutcomeGuardrail},
		{http.MethodPut, adminaccess.GovernanceRowPattern, adminaccess.OutcomeOther},
		{http.MethodDelete, adminaccess.GovernanceRowPattern, adminaccess.OutcomeGuardrail},
		{http.MethodPut, adminaccess.GlobalProviderUpdatePattern, adminaccess.OutcomeSettings},
		{http.MethodPut, adminaccess.RetentionPolicyPattern, adminaccess.OutcomeLengthen},
		{http.MethodPut, adminaccess.RetentionProjectPolicyPattern, adminaccess.OutcomeShorten},
		{http.MethodDelete, adminaccess.RetentionProjectPolicyPattern, adminaccess.OutcomeLengthen},
		{http.MethodPut, adminaccess.NativeClientSavePattern, adminaccess.OutcomeWiden},
		{http.MethodPut, adminaccess.NativeClientSavePattern, adminaccess.OutcomeOther},
	} {
		if _, found := adminaccess.ActionFor(tc.method, tc.pattern, tc.action); !found {
			t.Errorf("no entry %s %s %s", tc.method, tc.pattern, tc.action)
		}
	}
}
