package mcp

// The governed MCP refusals become signals (ADR-0058 E2.3, #2359): one
// access.authn_failed per 401 the resource server answers itself, none for
// a request with no Authorization header, for a credential it hands to the
// platform authentication, or for a user store that did not answer, and no
// signal holds the token or its claims.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	coreoidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const mcpClientKey = "203.0.113.9"

func callWithSink(router http.Handler, sink accesssignal.Sink, path, authorization string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	request.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(router, sink, mcpClientKey).ServeHTTP(recorder, request)
	return recorder
}

func TestEveryGovernedMCPRefusalGivesOneSignal(t *testing.T) {
	for _, test := range []struct {
		name          string
		oauthOnly     bool
		authorization func(h *inboundHarness) string
		status        int
		reason        string // "" = no signal from the resource server
	}{
		{name: "a token for another audience", status: http.StatusUnauthorized, reason: SignalReasonTokenInvalid,
			authorization: func(h *inboundHarness) string {
				return "Bearer " + h.token(t, map[string]any{"aud": "https://other.example.com/mcp"})
			}},
		{name: "a token without the scope", status: http.StatusUnauthorized, reason: SignalReasonTokenInvalid,
			authorization: func(h *inboundHarness) string {
				return "Bearer " + h.token(t, map[string]any{"scope": "profile"})
			}},
		{name: "an unknown or inactive user", status: http.StatusUnauthorized, reason: SignalReasonPrincipalInactive,
			authorization: func(h *inboundHarness) string {
				return "Bearer " + h.token(t, map[string]any{"email": "mallory@example.com"})
			}},
		{name: "a platform credential under OAuth only", oauthOnly: true, status: http.StatusUnauthorized,
			reason: SignalReasonTokenNotAccepted, authorization: func(*inboundHarness) string { return "Bearer pat-ok" }},
		{name: "another scheme under OAuth only", oauthOnly: true, status: http.StatusUnauthorized,
			reason: SignalReasonTokenNotAccepted, authorization: func(*inboundHarness) string { return "Basic dTpw" }},
		{name: "no credential under OAuth only", oauthOnly: true, status: http.StatusUnauthorized,
			authorization: func(*inboundHarness) string { return "" }},
		{name: "no credential", status: http.StatusUnauthorized,
			authorization: func(*inboundHarness) string { return "" }},
		// The platform authentication refuses it and signals it (E2.2).
		{name: "a platform credential", status: http.StatusUnauthorized,
			authorization: func(*inboundHarness) string { return "Bearer pat-wrong" }},
		{name: "a valid token", status: http.StatusOK,
			authorization: func(h *inboundHarness) string { return "Bearer " + h.token(t, nil) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newInboundHarness(t, test.oauthOnly)
			sink := &accesssignaltest.Recorder{}
			recorder := callWithSink(h.router(true), sink, "/app/00000000-0000-0000-0000-000000000007/mcp", test.authorization(h))
			if recorder.Code != test.status {
				t.Fatalf("status %d, want %d", recorder.Code, test.status)
			}
			got := sink.Refusals()
			if test.reason == "" {
				if len(got) != 0 {
					t.Fatalf("signals = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("signals = %+v, want one", got)
			}
			r := got[0]
			if r.Kind != accesssignal.KindAuthnFailed || r.Reason != test.reason || r.Plane != SignalPlane ||
				!r.ProjectID.IsZero() || r.UserGUID != (objectids.UserID{}) || r.ClientKey != mcpClientKey || !slices.Contains(SignalReasons, r.Reason) {
				t.Fatalf("signal = %+v, want %s in the platform partition", r, test.reason)
			}
		})
	}
}

func TestNoGovernedMCPSignalHoldsTheTokenOrItsClaims(t *testing.T) {
	h := newInboundHarness(t, true)
	sink := &accesssignaltest.Recorder{}
	router := h.router(true)
	expired := h.token(t, map[string]any{"aud": "https://hostile.example.com/mcp", "client_id": "hostile-client"})
	inactive := h.token(t, map[string]any{"email": "hostile@example.com", "client_id": "hostile-client"})
	callWithSink(router, sink, "/app/00000000-0000-0000-0000-000000000007/mcp", "Bearer "+expired)
	callWithSink(router, sink, "/app/00000000-0000-0000-0000-000000000007/mcp", "Bearer "+inactive)
	callWithSink(router, sink, "/app/00000000-0000-0000-0000-000000000007/mcp", "Bearer hostile-pat-<script>")
	got := sink.Refusals()
	if len(got) != 3 {
		t.Fatalf("got %d signals, want 3", len(got))
	}
	signature := func(token string) string { return token[strings.LastIndex(token, ".")+1:] }
	if held := accesssignaltest.FieldsHolding(got, expired, inactive, signature(expired), signature(inactive),
		"hostile", "subject-1"); len(held) != 0 {
		t.Fatalf("a signal holds caller text: %v", held)
	}
}

type unavailableUsers struct{}

func (unavailableUsers) ResolveInboundUser(*http.Request, InboundToken) (auth.User, error) {
	return auth.User{}, errors.New("user store did not answer")
}

func TestAGovernedMCPDependencyFaultGivesNoSignal(t *testing.T) {
	h := newInboundHarness(t, false)
	h.guard.users = unavailableUsers{}
	sink := &accesssignaltest.Recorder{}
	recorder := callWithSink(h.router(true), sink, "/app/00000000-0000-0000-0000-000000000007/mcp", "Bearer "+h.token(t, nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", recorder.Code)
	}
	if got := sink.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v, want none for a dependency fault", got)
	}
}

// An issuer whose key set cannot be fetched is a dependency fault: the
// answer is the same 401, and no signal is raised (go-oidc's own remote key
// set against an issuer that answers 503).
func TestAnUnreachableKeySetGivesNoSignal(t *testing.T) {
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer jwks.Close()
	h := newInboundHarness(t, true)
	verifier, err := NewOAuthVerifier(OAuthVerifierConfig{
		Issuers:        map[string]coreoidc.KeySet{tIssuer: coreoidc.NewRemoteKeySet(context.Background(), jwks.URL)},
		RequiredScopes: []string{"mcp"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.guard.verifier = verifier
	sink := &accesssignaltest.Recorder{}
	recorder := callWithSink(h.router(true), sink, "/app/00000000-0000-0000-0000-000000000007/mcp", "Bearer "+h.token(t, nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want the same 401", recorder.Code)
	}
	if got := sink.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v, want none for an unreachable key set", got)
	}
	if _, err := verifier.Verify(context.Background(), h.token(t, nil), tResource); !errors.Is(err, ErrInboundKeysUnavailable) ||
		!errors.Is(err, ErrInboundToken) {
		t.Fatalf("Verify = %v, want the key-set fault, still an ErrInboundToken", err)
	}
}
