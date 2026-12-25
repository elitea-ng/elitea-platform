package llmproxy

// The desktop's run id on the public /llm route (#3454). Every edge now
// forwards X-Elitea-Execution-Id, so the run id a desktop local turn sends
// reaches this edge on every deployment. What makes that safe is that the
// edge believes it only when the ExecutionVerifier finds that run live for the
// same project, caller and device session: a forged id attests nothing and
// moves no cost.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// oneRun admits exactly one run: the vector's, for project 42, user 7 and
// the desktop session anchored on token 70 of the desktop client. It is the
// rule repos.ExecutionAttributionVerifier applies to a local turn.
type oneRun struct{ executionID string }

func (o oneRun) VerifyExecution(_ context.Context, projectID, userID, tokenID, nativeClientID, executionID string) (bool, error) {
	return projectID == pid(42).String() && userID == "00000000-0000-0000-0000-000000000007" && tokenID == "00000000-0000-0000-0000-000000000070" &&
		nativeClientID == desktopUser.NativeClientID && executionID == o.executionID, nil
}

func runProxy(t *testing.T, v assemblerVector) (*Proxy, *http.Header) {
	t.Helper()
	p, got, _ := desktopProxy(t, v)
	p.verifier = oneRun{executionID: v.ExecutionID}
	return p, got
}

// The desktop's own live run: the gateway gets it in the signed tuple, beside
// the desktop values, so the turn is attested and its spend lands on the run.
func TestADesktopTurnWithItsOwnRunIsAttestedAndAttributed(t *testing.T) {
	v := readAssemblerVector(t)
	p, got := runProxy(t, v)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, desktopRequest(v, desktopUser, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	h := *got
	if !VerifyIdentityHeaders(h, []byte("sekret")) || h.Get(HeaderExecutionID) != v.ExecutionID {
		t.Fatalf("the signed run is %q", h.Get(HeaderExecutionID))
	}
	if assembler, _ := VerifiedIdentityAssembler(h, []byte("sekret")); assembler != AssemblerDesktopPrefix+v.DeviceID {
		t.Fatalf("assembler %q", assembler)
	}
}

// A run id the caller does not own, or owns from another device session,
// never reaches the gateway: the call goes on without a run, so it is not
// attested and its cost lands on no run.
func TestAForgedRunIDIsNeitherAttestedNorAttributed(t *testing.T) {
	v := readAssemblerVector(t)
	otherSession := desktopUser
	otherSession.TokenID = "00000000-0000-0000-0000-000000000071"
	pat := auth.User{ID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", AuthType: "token"}
	cases := []struct {
		name  string
		user  auth.User
		extra map[string]string
	}{
		{"another person's run, signed with this device's key", desktopUser,
			map[string]string{HeaderExecutionID: "fedcba9876543210fedcba9876543210"}},
		{"this person's run, sent from another device session", otherSession, nil},
		{"this person's run, sent with a personal access token", pat, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, got := runProxy(t, v)
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, desktopRequest(v, tc.user, tc.extra))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d", rec.Code)
			}
			h := *got
			if run := h.Get(HeaderExecutionID); run != "" {
				t.Fatalf("the gateway got the run %q", run)
			}
			if !VerifyIdentityHeaders(h, []byte("sekret")) {
				t.Fatal("the identity tuple does not verify")
			}
			assertNoDesktopValues(t, h)
		})
	}
}
