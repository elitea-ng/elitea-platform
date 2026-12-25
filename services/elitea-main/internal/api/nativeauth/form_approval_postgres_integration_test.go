package nativeauth_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// withFormApprovalRefused sets the R2.15 rule the router composes from
// adminaccess.FormAdministrationRefused.
func withFormApprovalRefused(refused *bool) stackOption {
	return func(cfg *nativeapi.Config, _ *domain.Config, _ *stackSetup) {
		cfg.FormApprovalRefused = func(context.Context) (bool, error) { return *refused, nil }
	}
}

// signedInAs authenticates every request as the person, with the credential
// kind given: the Form session reader and the single sign-on session differ
// only in it here. Both are read per request.
func signedInAs(userID *objectids.UserID, kind *auth.CredentialKind) stackOption {
	return withAuthenticate(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := strconv.FormatInt(*userID, 10)
			user := auth.User{ID: id, UserID: id, Email: "person@example.test", AuthType: "session", CredentialKind: *kind, BrowserSessionRef: 1}
			next.ServeHTTP(w, r.WithContext(auth.ContextWithAuthenticatedUser(r.Context(), user, auth.AuthenticationSourceSession)))
		})
	})
}

// approve runs authorize, consent and an "allow" decision; it answers the
// decision's status.
func approve(t *testing.T, s *stack) int {
	t.Helper()
	start := s.do(http.MethodGet, authorizeQuery(nil), nil)
	binder := binderFrom(t, start)
	consent := s.do(http.MethodGet, start.Header().Get("Location"), nil, withCookies(binder))
	request := hiddenRequest.FindStringSubmatch(consent.Body.String())
	uid := hiddenUID.FindStringSubmatch(consent.Body.String())
	if request == nil || uid == nil {
		t.Fatalf("no consent page (%d): %s", consent.Code, consent.Body.String())
	}
	form := url.Values{"request": {request[1]}, "uid": {uid[1]}, "decision": {"allow"}}
	return s.do(http.MethodPost, nativeapi.DecisionPath, form, withCookies(binder)).Code
}

// ADR-0059 R2.15: while break_glass.refuse_form_admin applies, a Form
// session does not approve a native sign-in (the native session would hold
// the full permission set). A single sign-on session does, and a Form
// session does once the rule does not apply.
func TestAFormSessionDoesNotApproveANativeSignInWhileFormAdministrationIsRefused(t *testing.T) {
	refused, person, kind := true, int64(0), auth.CredentialKindForm
	s := newStack(t, signedInAs(&person, &kind), withFormApprovalRefused(&refused))
	person = s.seedUser("person@example.test")

	if status := approve(t, s); status != http.StatusForbidden {
		t.Fatalf("a Form session while refused: %d, want 403", status)
	}
	kind = auth.CredentialKindSession
	if status := approve(t, s); status != http.StatusFound {
		t.Fatalf("a single sign-on session while Form is refused: %d, want 302", status)
	}
	kind, refused = auth.CredentialKindForm, false
	if status := approve(t, s); status != http.StatusFound {
		t.Fatalf("a Form session while not refused: %d, want 302", status)
	}
}
