package llmproxy

// The assembler in the signed tuple (scheme v3, ADR-0058 E1.19 #2567). The
// frozen v3 literal is in identity_signature_version_test.go.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func signedHeaders(executionID, assembler string) http.Header {
	h := http.Header{}
	SignIdentityHeadersWithAssembler(h, []byte(frozenSecret), pid(42).String(), "00000000-0000-0000-0000-000000000007", "tenant-a", executionID, assembler)
	return h
}

func TestSigningIsV3ExactlyWithAnAssembler(t *testing.T) {
	h := signedHeaders("exec-9", "worker")
	if h.Get(HeaderSignature) != frozenV3Digest || h.Get(HeaderAssembler) != "worker" {
		t.Fatalf("worker tuple: %v", h)
	}
	if assembler, ok := VerifiedIdentityAssembler(h, []byte(frozenSecret)); !ok || assembler != "worker" {
		t.Fatalf("verified = %q, %v", assembler, ok)
	}
	// No assembler: the v1/v2 bytes of before.
	if got := signedHeaders("exec-9", "").Get(HeaderSignature); got != frozenV2Digest {
		t.Fatalf("v2 = %s", got)
	}
	if got := signedHeaders("", "").Get(HeaderSignature); got != frozenV1Digest {
		t.Fatalf("v1 = %s", got)
	}
}

// A value outside the bound is not signed: the tuple is v1/v2, no header.
func TestAnAssemblerOutsideTheBoundSignsAsV1OrV2(t *testing.T) {
	for _, bad := range []string{"Worker", "engine:", "engine:Deep", "engine:a b", "engine:x\n", "person", "engine:" + strings.Repeat("a", 49), "engine:aé"} {
		h := signedHeaders("exec-9", bad)
		if h.Get(HeaderAssembler) != "" || h.Get(HeaderSignature) != frozenV2Digest {
			t.Fatalf("%q: %v", bad, h)
		}
	}
	if !validAssembler("engine:deepwiki") || !validAssembler("engine:my_engine-2") {
		t.Fatal("valid engine assemblers were refused")
	}
}

func TestVerificationRules(t *testing.T) {
	secret := []byte(frozenSecret)
	// A changed assembler fails the v3 check.
	h := signedHeaders("exec-9", "worker")
	h.Set(HeaderAssembler, "engine:deepwiki")
	if _, ok := VerifiedIdentityAssembler(h, secret); ok {
		t.Fatal("a changed assembler verified")
	}
	// A v2 tuple with an assembler header riding along: accepted, empty.
	h = signedHeaders("exec-9", "")
	h.Set(HeaderAssembler, "worker")
	if assembler, ok := VerifiedIdentityAssembler(h, secret); !ok || assembler != "" {
		t.Fatalf("v2 with a header = %q, %v", assembler, ok)
	}
	// A v1 tuple likewise.
	h = signedHeaders("", "")
	h.Set(HeaderAssembler, "worker")
	if assembler, ok := VerifiedIdentityAssembler(h, secret); !ok || assembler != "" {
		t.Fatalf("v1 with a header = %q, %v", assembler, ok)
	}
	// A v3 signature over an empty assembler is refused.
	empty := identity{projectID: pid(42).String(), userID: "00000000-0000-0000-0000-000000000007", tenantID: "tenant-a", executionID: "exec-9"}
	h = http.Header{}
	h.Set(HeaderProjectID, pid(42).String())
	h.Set(HeaderUserID, "00000000-0000-0000-0000-000000000007")
	h.Set(HeaderTenantID, "tenant-a")
	h.Set(HeaderExecutionID, "exec-9")
	h.Set(HeaderSignature, empty.signVersion(secret, signatureVersionV3))
	if _, ok := VerifiedIdentityAssembler(h, secret); ok {
		t.Fatal("a v3 signature without an assembler verified")
	}
}

type engineVerifier struct {
	engine    string
	err       error
	asked     int
	callbacks bool
}

func (v *engineVerifier) VerifyExecution(context.Context, string, string, string, string, string) (bool, error) {
	return true, nil
}

func (v *engineVerifier) VerifyCallbackExecution(context.Context, string, string, string, string) (bool, error) {
	return v.callbacks, nil
}

func (v *engineVerifier) CallbackEngine(context.Context, string, string, string) (string, error) {
	v.asked++
	return v.engine, v.err
}

func assemblerCtx(peers AssemblerPeers, peer string) context.Context {
	ctx := middleware.ContextWithProject(context.Background(), middleware.ProjectContext{ProjectID: pid(42)})
	ctx = auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000055"})
	if peer != "-" {
		ctx = peers.Mark(ctx, peer)
	}
	return ctx
}

func TestResolveAssemblerFromTheVerifiedPeerOnly(t *testing.T) {
	peers := AssemblerPeers{Worker: "spiffe://elitea/ns/x/sa/agent-worker", Engine: "dns:elitea-subapp-callback"}
	callback := http.Header{}
	callback.Set(HeaderExecutionID, CallbackExecutionPrefix+"0b9e7a52-58c4-4c3e-9b1e-111111111111")
	forged := callback.Clone()
	forged.Set(HeaderAssembler, "worker")

	cases := []struct {
		name     string
		peer     string
		inbound  http.Header
		verifier *engineVerifier
		want     string
	}{
		{"worker peer", peers.Worker, http.Header{}, &engineVerifier{}, "worker"},
		{"engine peer with a verified callback", peers.Engine, callback, &engineVerifier{engine: "deepwiki", callbacks: true}, "engine:deepwiki"},
		{"engine peer, callback not verified", peers.Engine, callback, &engineVerifier{engine: "deepwiki"}, ""},
		{"engine peer without a callback execution", peers.Engine, http.Header{}, &engineVerifier{engine: "deepwiki", callbacks: true}, ""},
		{"engine peer, grant lookup fails", peers.Engine, callback, &engineVerifier{err: errors.New("db"), callbacks: true}, ""},
		{"engine peer, provider outside the bound", peers.Engine, callback, &engineVerifier{engine: "Deep Wiki", callbacks: true}, ""},
		{"another admitted peer", "dns:other-client", callback, &engineVerifier{engine: "deepwiki", callbacks: true}, ""},
		{"no verified peer (public route)", "-", forged, &engineVerifier{engine: "deepwiki", callbacks: true}, ""},
		{"a forged header is ignored on the public route", "-", forged, &engineVerifier{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := resolveIdentity(assemblerCtx(peers, tc.peer), tc.inbound, tc.verifier)
			if id.assembler != tc.want {
				t.Fatalf("assembler = %q, want %q", id.assembler, tc.want)
			}
		})
	}
}

// An empty peer list maps nobody, even a peer whose identity is "".
func TestEmptyPeersMapNobody(t *testing.T) {
	var peers AssemblerPeers
	for _, peer := range []string{"", "spiffe://elitea/ns/x/sa/agent-worker"} {
		if id := resolveIdentity(assemblerCtx(peers, peer), http.Header{}, &engineVerifier{}); id.assembler != "" {
			t.Fatalf("peer %q: assembler %q", peer, id.assembler)
		}
	}
}
