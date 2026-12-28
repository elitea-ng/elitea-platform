package llmproxy

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

const userProject = "00000000-0000-0000-0000-000000000042"

// signedFor signs a request of userProject for the given user header text.
func signedFor(r *http.Request, user string) *http.Request {
	SignIdentityHeaders(r.Header, edgeTestSecret, userProject, user, "", "")
	return r
}

// A user header that is not the GUID of a user is refused, whatever it is.
func TestCheckIdentityRefusesAUserThatCannotBeRead(t *testing.T) {
	for name, user := range map[string]string{
		"an old number":   "7",
		"text":            "user-7",
		"upper case":      "0000000A-0000-0000-0000-000000000007",
		"the nil GUID":    "00000000-0000-0000-0000-000000000000",
		"a padded GUID":   " 00000000-0000-0000-0000-000000000007",
		"a braced GUID":   "{00000000-0000-0000-0000-000000000007}",
		"a GUID and more": "00000000-0000-0000-0000-000000000007,8",
	} {
		h := http.Header{}
		SignIdentityHeaders(h, edgeTestSecret, userProject, user, "", "")
		if _, reason := checkSignature(h, edgeTestSecret); reason != "" {
			t.Fatalf("%s: the fixture does not verify", name)
		}
		assembler, reason := checkIdentity(h, edgeTestSecret)
		if reason != signalpub.EdgeReasonUserUnreadable || assembler != "" {
			t.Errorf("%s: checkIdentity = (%q, %q), want the reason %q", name, assembler, reason, signalpub.EdgeReasonUserUnreadable)
		}
	}
}

// A request that rightly has no user (an empty header) and one with a GUID
// pass the identity check.
func TestCheckIdentityAdmitsNoUserAndAGUID(t *testing.T) {
	for name, user := range map[string]string{
		"no user": "",
		"a user":  "00000000-0000-0000-0000-000000000007",
	} {
		h := http.Header{}
		SignIdentityHeaders(h, edgeTestSecret, userProject, user, "", "")
		if _, reason := checkIdentity(h, edgeTestSecret); reason != "" {
			t.Errorf("%s: refused with %q", name, reason)
		}
	}
}

// An unsigned request is refused for its signature first: the user header of
// a request that is not trusted is never read.
func TestCheckIdentitySignatureComesBeforeTheUser(t *testing.T) {
	h := http.Header{}
	h.Set(headerProjectID, userProject)
	h.Set(headerUserID, "7")
	if _, reason := checkIdentity(h, edgeTestSecret); reason != signalpub.EdgeReasonSignatureMissing {
		t.Fatalf("reason %q, want %q", reason, signalpub.EdgeReasonSignatureMissing)
	}
}

// Every writer of the identity refusal answers 403 user_id_unreadable for a
// signed request whose user is not a GUID, publishes the edge signal with that
// reason, and never repeats the header value.
func TestEveryIdentityWriterRefusesAnUnreadableUser(t *testing.T) {
	const claim = "user-claim-text"
	for _, wr := range identityRefusalWriters {
		t.Run(wr.name, func(t *testing.T) {
			capture := &signalCapture{}
			pub := edgePublisher(capture, roundClock)
			h := NewHandler(nil, nil, edgeTestSecret, WithSignalPublisher(pub))
			rec := httptest.NewRecorder()
			wr.serve(h, rec, signedFor(unsignedRequest("192.0.2.20:4000"), claim))
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), gatewaycodes.CodeUserIDUnreadable) {
				t.Fatalf("answer %d %s, want 403 with code %s", rec.Code, rec.Body.String(), gatewaycodes.CodeUserIDUnreadable)
			}
			if strings.Contains(rec.Body.String(), claim) {
				t.Fatalf("the answer repeats the header: %s", rec.Body.String())
			}
			stopEdgePublisher(t, pub)
			sigs := capture.signals(t)
			if len(sigs) != 1 {
				t.Fatalf("%d signals, want 1", len(sigs))
			}
			if s := sigs[0]; s.Type != signalpub.TypeAuthnFailed || !slices.Contains(s.Labels, signalpub.Label("reason:"+signalpub.EdgeReasonUserUnreadable)) {
				t.Fatalf("signal %+v, want authn failed with reason %s", s, signalpub.EdgeReasonUserUnreadable)
			}
			if strings.Contains(string(capture.msgs[0].Data), claim) {
				t.Fatalf("the signal repeats the header: %s", capture.msgs[0].Data)
			}
		})
	}
}

// A member id that reaches the budget gate unread is refused there too: it is
// never "no member".
func TestMemberVerdictRefusesAnUnreadableUser(t *testing.T) {
	gate := newScopedChecker(allow(), allow())
	h := newHandlerWithScopedGate(&trackingRouter{}, gate, 1)
	req := memberChatRequest(t, userProject, "7")
	rec := httptest.NewRecorder()
	h.Chat(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	for _, call := range gate.checkedScopes() {
		if call.scope == failmode.ScopeUser {
			t.Fatal("the member scope was checked for a user that cannot be read")
		}
	}
}
