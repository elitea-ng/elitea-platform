package llmproxy

// The desktop assembler signature (ADR-0058 E9.11a #2573): the shared vector
// verifies, and every change to what it binds (body, part kinds, device,
// execution) or a missing signature or key leaves the request caller text,
// counted by result.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// desktopVector is conformance/nativeclient/assembler-signature.json, the
// vector the desktop signer (E9.10b) produces. Its seed is a published test
// key, so these tests sign other bodies with it.
type desktopVector struct {
	Seed            string `json:"seed"`
	PublicKey       string `json:"public_key"`
	DeviceID        string `json:"device_id"`
	ExecutionID     string `json:"execution_id"`
	Body            string `json:"body"`
	PartKindsHeader string `json:"part_kinds_header"`
	SignedString    string `json:"signed_string"`
	Signature       string `json:"signature"`
}

func readDesktopVector(t *testing.T) desktopVector {
	t.Helper()
	raw, err := os.ReadFile("../../../../conformance/nativeclient/assembler-signature.json")
	if err != nil {
		t.Fatalf("the shared desktop vector must exist: %v", err)
	}
	var v desktopVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// sign is the desktop's signature over body and kinds with the vector key.
func (v desktopVector) sign(t *testing.T, body, kinds string) string {
	t.Helper()
	seed, err := base64.RawURLEncoding.DecodeString(v.Seed)
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("vector seed: %v", err)
	}
	sum := sha256.Sum256([]byte(body))
	msg := assemblerSignatureContext + "\n" + v.DeviceID + "\n" + v.ExecutionID + "\n" + hex.EncodeToString(sum[:]) + "\n" + kinds
	return base64.RawURLEncoding.EncodeToString(ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte(msg)))
}

// desktopHeaders is what elitea-main sends for a desktop request: the v3
// desktop tuple, the device and key, the signature and the kinds.
func (v desktopVector) headers(signature, kinds string) http.Header {
	h := http.Header{}
	SignIdentityHeadersWithAssembler(h, trustSecret, "42", "00000000-0000-0000-0000-000000000007", "", v.ExecutionID, AssemblerDesktopPrefix+v.DeviceID)
	h.Set(headerAssemblerDevice, v.DeviceID)
	h.Set(headerAssemblerKey, v.PublicKey)
	if signature != "" {
		h.Set(headerAssemblerSignature, signature)
	}
	if kinds != "" {
		h.Set(headerPartKinds, kinds)
	}
	return h
}

func TestTheRustVectorVerifiesInTheGateway(t *testing.T) {
	v := readDesktopVector(t)
	if got := v.sign(t, v.Body, v.PartKindsHeader); got != v.Signature {
		t.Fatalf("Go signs %s, the Rust signer %s: the signed string differs", got, v.Signature)
	}
	a, result, ok := VerifyDesktopRequest(v.headers(v.Signature, v.PartKindsHeader), trustSecret, []byte(v.Body))
	if !ok || result != signatureOK || !a.Verified || a.Device != v.DeviceID || len(a.PartKinds) != 4 {
		t.Fatalf("%+v %s %v", a, result, ok)
	}
}

func TestASignatureBindsTheBodyThePartKindsAndTheDevice(t *testing.T) {
	v := readDesktopVector(t)
	otherKinds := "envelope,user_turn,envelope,envelope"
	cases := []struct {
		name   string
		hdr    http.Header
		body   string
		result string
	}{
		{"a captured signature with a different body", v.headers(v.Signature, v.PartKindsHeader), v.Body + " ", signatureInvalid},
		{"one changed part kind", v.headers(v.Signature, otherKinds), v.Body, signatureInvalid},
		{"a part kind outside the set", v.headers(v.sign(t, v.Body, "user_turn,system"), "user_turn,system"), v.Body, signatureInvalid},
		{"a signed kind list shorter than the messages", v.headers(v.sign(t, v.Body, "user_turn"), "user_turn"), v.Body, signatureInvalid},
		{"a signed kind list longer than the messages", v.headers(v.sign(t, v.Body, v.PartKindsHeader+",envelope"), v.PartKindsHeader+",envelope"), v.Body, signatureInvalid},
		{"no signature", v.headers("", v.PartKindsHeader), v.Body, signatureMissing},
		{"no part kinds", v.headers(v.Signature, ""), v.Body, signatureMissing},
		{"a malformed signature", v.headers("not-a-signature", v.PartKindsHeader), v.Body, signatureInvalid},
	}
	noKey := v.headers(v.Signature, v.PartKindsHeader)
	noKey.Del(headerAssemblerKey)
	otherDevice := v.headers(v.Signature, v.PartKindsHeader)
	otherDevice.Set(headerAssemblerDevice, "00000000-0000-4000-8000-000000000000")
	otherKey := v.headers(v.Signature, v.PartKindsHeader)
	otherKey.Set(headerAssemblerKey, base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.PublicKeySize)))
	cases = append(cases,
		struct {
			name   string
			hdr    http.Header
			body   string
			result string
		}{"no key (a revoked device: elitea-main has none to send)", noKey, v.Body, signatureNoKey},
		struct {
			name   string
			hdr    http.Header
			body   string
			result string
		}{"a key sent for another device", otherDevice, v.Body, signatureNoKey},
		struct {
			name   string
			hdr    http.Header
			body   string
			result string
		}{"another key", otherKey, v.Body, signatureInvalid},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, result, ok := VerifyDesktopRequest(tc.hdr, trustSecret, []byte(tc.body))
			if !ok || result != tc.result || a.Verified || a.PartKinds != nil {
				t.Fatalf("%+v %s %v, want %s and not verified", a, result, ok, tc.result)
			}
		})
	}
}

// Only a verified v3 desktop tuple enables the check: a v2 tuple with the
// four headers riding along (a personal access token at elitea-main never
// gets the desktop tuple) is no desktop request, and a desktop is never a
// trusted assembler.
func TestOnlyAVerifiedDesktopTupleIsChecked(t *testing.T) {
	v := readDesktopVector(t)
	h := v.headers(v.Signature, v.PartKindsHeader)
	SignIdentityHeaders(h, trustSecret, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007", "", v.ExecutionID)
	h.Set(headerAssembler, AssemblerDesktopPrefix+v.DeviceID)
	if _, _, ok := VerifyDesktopRequest(h, trustSecret, []byte(v.Body)); ok {
		t.Fatal("a v2 tuple with a desktop header was checked as a desktop request")
	}
	tampered := v.headers(v.Signature, v.PartKindsHeader)
	tampered.Set(headerAssembler, "desktop:1")
	if _, _, ok := VerifyDesktopRequest(tampered, trustSecret, []byte(v.Body)); ok {
		t.Fatal("a changed assembler verified")
	}
	if a := classifyAssembler(AssemblerDesktopPrefix+v.DeviceID, map[string]bool{"desktop": true}); a.Trusted {
		t.Fatal("a desktop assembler is trusted")
	}
}

// attestRouter records the attestation the chat call reached the router with.
type attestRouter struct {
	trackingRouter
	seen []Attestation
}

func (r *attestRouter) ChatCompletionRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (*schemas.BifrostChatResponse, *schemas.BifrostError) {
	r.seen = append(r.seen, AttestationFromContext(ctx))
	return r.trackingRouter.ChatCompletionRequest(ctx, req)
}

func (r *attestRouter) ChatCompletionStreamRequest(ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError) {
	r.seen = append(r.seen, AttestationFromContext(ctx))
	return r.trackingRouter.ChatCompletionStreamRequest(ctx, req)
}

// The handler counts each check by result and puts the attestation on the
// request context of a chat call.
func TestTheChatHandlerCountsAndAttests(t *testing.T) {
	v := readDesktopVector(t)
	serve := func(hdr http.Header, body string) Attestation {
		t.Helper()
		router := &attestRouter{}
		router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
		h := newTestHandler(router, nil, trustSecret, WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
			WithEgressPolicy(fakeEgressPolicy{allow: true, privateNetwork: true}))
		req := guardPost("/llm/v1/chat/completions", body)
		for name, values := range hdr {
			req.Header[name] = values
		}
		serveLogged(t, h.Chat, req)
		if len(router.seen) != 1 {
			t.Fatalf("%d router calls", len(router.seen))
		}
		return router.seen[0]
	}
	ok0, invalid0 := metrics.AssemblerSignature.Value(signatureOK), metrics.AssemblerSignature.Value(signatureInvalid)
	if a := serve(v.headers(v.Signature, v.PartKindsHeader), v.Body); !a.Verified || a.Device != v.DeviceID {
		t.Fatalf("attestation %+v", a)
	}
	if a := serve(v.headers(v.Signature, v.PartKindsHeader), v.Body+"\n"); a.Verified {
		t.Fatalf("a captured signature with another body attested: %+v", a)
	}
	if metrics.AssemblerSignature.Value(signatureOK) != ok0+1 || metrics.AssemblerSignature.Value(signatureInvalid) != invalid0+1 {
		t.Fatal("the checks were not counted by result")
	}
	// A request that is not a desktop's is not counted and has no attestation.
	plain := http.Header{}
	SignIdentityHeadersWithAssembler(plain, trustSecret, "42", "00000000-0000-0000-0000-000000000007", "", v.ExecutionID, "worker")
	before := metrics.AssemblerSignature.Value(signatureMissing)
	if a := serve(plain, v.Body); a.Verified || a.Device != "" || metrics.AssemblerSignature.Value(signatureMissing) != before {
		t.Fatalf("a worker request: %+v", a)
	}
}
