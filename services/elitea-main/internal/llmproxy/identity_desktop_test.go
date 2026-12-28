package llmproxy

// The desktop assembler on the public /llm route (ADR-0058 E9.11a #2573):
// what reaches the gateway, over the real gRPC hop with mutual TLS, for a
// native desktop with a registered key, and for every caller that must reach
// it with none of the four values.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/llmproxytest"
)

// assemblerVector is conformance/nativeclient/assembler-signature.json, the
// vector the desktop signer (E9.10b) produces.
type assemblerVector struct {
	PublicKey       string `json:"public_key"`
	DeviceID        string `json:"device_id"`
	ExecutionID     string `json:"execution_id"`
	Body            string `json:"body"`
	BodySHA256      string `json:"body_sha256"`
	PartKindsHeader string `json:"part_kinds_header"`
	SignedString    string `json:"signed_string"`
	Signature       string `json:"signature"`
}

func readAssemblerVector(t *testing.T) assemblerVector {
	t.Helper()
	raw, err := os.ReadFile("../../../../conformance/nativeclient/assembler-signature.json")
	if err != nil {
		t.Fatalf("the shared desktop vector must exist: %v", err)
	}
	var v assemblerVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func vectorKey(t *testing.T, v assemblerVector) ed25519.PublicKey {
	t.Helper()
	key, err := base64.RawURLEncoding.DecodeString(v.PublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		t.Fatalf("vector key: %v", err)
	}
	return key
}

// The Rust-produced vector verifies with Go's Ed25519 over the string the
// gateway rebuilds from the body, the device, the execution and the kinds.
func TestTheDesktopVectorVerifiesInGo(t *testing.T) {
	v := readAssemblerVector(t)
	sum := sha256.Sum256([]byte(v.Body))
	if hex.EncodeToString(sum[:]) != v.BodySHA256 {
		t.Fatal("the vector body digest does not match")
	}
	signed := "elitea-assembler-v1\n" + v.DeviceID + "\n" + v.ExecutionID + "\n" + v.BodySHA256 + "\n" + v.PartKindsHeader
	if signed != v.SignedString {
		t.Fatalf("signed string = %q, the vector's %q", signed, v.SignedString)
	}
	sig, err := base64.RawURLEncoding.DecodeString(v.Signature)
	if err != nil || !ed25519.Verify(vectorKey(t, v), []byte(signed), sig) {
		t.Fatal("the desktop vector does not verify in Go")
	}
	if !validSignatureShape(v.Signature) || !validPartKinds(v.PartKindsHeader) || !validDeviceID(v.DeviceID) ||
		!validAssembler(AssemblerDesktopPrefix+v.DeviceID) {
		t.Fatal("the vector's values fail the edge's shape checks")
	}
}

type allowAll struct{}

func (allowAll) VerifyExecution(context.Context, string, string, string, string, string) (bool, error) {
	return true, nil
}

// desktopProxy is a Proxy over the real gRPC hop whose key store holds the
// vector's key for token 70, and the headers and body the gateway got.
func desktopProxy(t *testing.T, v assemblerVector) (*Proxy, *http.Header, *[]byte) {
	t.Helper()
	got, body := new(http.Header), new([]byte)
	backend := llmproxytest.Start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = r.Header.Clone()
		*body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	key := vectorKey(t, v)
	keys := NewDesktopKeys(func(_ context.Context, tokenID string) (DesktopKey, bool, error) {
		if tokenID != "00000000-0000-0000-0000-000000000070" {
			return DesktopKey{}, false, nil
		}
		return DesktopKey{DeviceID: v.DeviceID, PublicKey: key}, true, nil
	})
	p, err := New(Config{Gateway: gatewayTo(t, backend, "sekret"), ExecutionVerifier: allowAll{}, DesktopKeys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return p, got, body
}

func desktopRequest(v assemblerVector, user auth.User, extra map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", strings.NewReader(v.Body))
	req.Header.Set(HeaderExecutionID, v.ExecutionID)
	req.Header.Set(HeaderPartKinds, v.PartKindsHeader)
	req.Header.Set(HeaderAssemblerSignature, v.Signature)
	for name, value := range extra {
		req.Header.Set(name, value)
	}
	ctx := middleware.ContextWithProject(req.Context(), middleware.ProjectContext{ProjectID: pid(42)})
	return req.WithContext(auth.ContextWithUser(ctx, user))
}

var desktopUser = auth.User{ID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", AuthType: "token", NativeClientID: "ai.elitea.desktop", NativePlatform: "macos"}

func TestASignedDesktopTurnReachesTheGatewayWithItsRegisteredKey(t *testing.T) {
	v := readAssemblerVector(t)
	p, got, body := desktopProxy(t, v)
	// A caller-chosen device and key are replaced by the store's.
	forged := map[string]string{HeaderAssemblerDevice: "00000000-0000-4000-8000-000000000000", HeaderAssemblerKey: "forged",
		HeaderAssembler: "desktop:00000000-0000-4000-8000-000000000000"}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, desktopRequest(v, desktopUser, forged))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	h := *got
	assembler, ok := VerifiedIdentityAssembler(h, []byte("sekret"))
	if !ok || assembler != AssemblerDesktopPrefix+v.DeviceID {
		t.Fatalf("assembler %q verified %v", assembler, ok)
	}
	if h.Get(HeaderAssemblerDevice) != v.DeviceID || h.Get(HeaderAssemblerKey) != v.PublicKey ||
		h.Get(HeaderAssemblerSignature) != v.Signature || h.Get(HeaderPartKinds) != v.PartKindsHeader {
		t.Fatalf("desktop metadata %v", h)
	}
	// The exact body bytes the desktop signed reach the gateway, so the
	// signature verifies there.
	if string(*body) != v.Body {
		t.Fatalf("the body changed on the hop: %q", *body)
	}
	sum := sha256.Sum256(*body)
	sig, _ := base64.RawURLEncoding.DecodeString(h.Get(HeaderAssemblerSignature))
	key, _ := base64.RawURLEncoding.DecodeString(h.Get(HeaderAssemblerKey))
	signed := "elitea-assembler-v1\n" + h.Get(HeaderAssemblerDevice) + "\n" + h.Get(HeaderExecutionID) + "\n" +
		hex.EncodeToString(sum[:]) + "\n" + h.Get(HeaderPartKinds)
	if !ed25519.Verify(key, []byte(signed), sig) {
		t.Fatal("what reached the gateway does not verify")
	}
}

func assertNoDesktopValues(t *testing.T, h http.Header) {
	t.Helper()
	if assembler, ok := VerifiedIdentityAssembler(h, []byte("sekret")); !ok || assembler != "" {
		t.Fatalf("assembler %q verified %v", assembler, ok)
	}
	for _, name := range []string{HeaderAssembler, HeaderPartKinds, HeaderAssemblerSignature, HeaderAssemblerDevice, HeaderAssemblerKey} {
		if h.Get(name) != "" {
			t.Fatalf("%s reached the gateway: %q", name, h.Get(name))
		}
	}
}

func TestOnlyANativeDesktopWithAKeyGetsTheDesktopValues(t *testing.T) {
	v := readAssemblerVector(t)
	pat := auth.User{ID: "00000000-0000-0000-0000-000000000007", TokenID: "00000000-0000-0000-0000-000000000070", AuthType: "token"}
	otherDevice := desktopUser
	otherDevice.TokenID = "00000000-0000-0000-0000-000000000071"
	cases := []struct {
		name  string
		user  auth.User
		extra map[string]string
	}{
		{"a personal access token with a made-up desktop assembler and signature", pat,
			map[string]string{HeaderAssembler: "desktop:1", HeaderAssemblerKey: v.PublicKey, HeaderAssemblerDevice: v.DeviceID}},
		{"a native device with no registered key (revoked or never registered)", otherDevice, nil},
		{"a signature that is not one", desktopUser, map[string]string{HeaderAssemblerSignature: "abc"}},
		{"a part kind outside the closed set", desktopUser, map[string]string{HeaderPartKinds: "user_turn,system"}},
		{"no execution id", desktopUser, map[string]string{HeaderExecutionID: ""}},
		{"a signature over another run", desktopUser, map[string]string{HeaderExecutionID: "another-run"}},
		{"one changed part kind", desktopUser, map[string]string{HeaderPartKinds: flipFirstKind(v.PartKindsHeader)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, got, _ := desktopProxy(t, v)
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, desktopRequest(v, tc.user, tc.extra))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d", rec.Code)
			}
			assertNoDesktopValues(t, *got)
		})
	}
}

func flipFirstKind(kinds string) string {
	first, rest, _ := strings.Cut(kinds, ",")
	if first == "user_turn" {
		first = "envelope"
	} else {
		first = "user_turn"
	}
	if rest == "" {
		return first
	}
	return first + "," + rest
}

// A signed body changed on the way is never marked, and the body the
// gateway gets is still the one the caller sent.
func TestAChangedBodyIsNotMarkedAndReachesTheGatewayAsSent(t *testing.T) {
	v := readAssemblerVector(t)
	p, got, body := desktopProxy(t, v)
	req := desktopRequest(v, desktopUser, nil)
	changed := strings.Replace(v.Body, "{", "{ ", 1)
	req.Body = io.NopCloser(strings.NewReader(changed))
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	assertNoDesktopValues(t, *got)
	if string(*body) != changed {
		t.Fatalf("the gateway got %q", *body)
	}
}

// Only a chat completion is marked: the one route a desktop local turn
// calls and the gateway checks.
func TestOnlyAChatCompletionIsMarked(t *testing.T) {
	v := readAssemblerVector(t)
	p, got, _ := desktopProxy(t, v)
	req := desktopRequest(v, desktopUser, nil)
	req.URL.Path = "/llm/v1/responses"
	p.ServeHTTP(httptest.NewRecorder(), req)
	assertNoDesktopValues(t, *got)
}

// A key the device replaced after it was cached is read again: the request
// that the new key signed is marked with the new key.
func TestAReplacedKeyIsReadAgain(t *testing.T) {
	v := readAssemblerVector(t)
	stale, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var lookups int
	keys := NewDesktopKeys(func(context.Context, string) (DesktopKey, bool, error) {
		lookups++
		if lookups == 1 {
			return DesktopKey{DeviceID: v.DeviceID, PublicKey: stale}, true, nil
		}
		return DesktopKey{DeviceID: v.DeviceID, PublicKey: vectorKey(t, v)}, true, nil
	})
	id := identity{projectID: pid(42).String(), userID: "00000000-0000-0000-0000-000000000007", executionID: v.ExecutionID}
	for range 2 {
		req := desktopRequest(v, desktopUser, nil)
		a, err := desktopAttestation(req.Context(), keys, req, rpcChatCompletions, id)
		if err != nil || a == nil || a.PublicKey != v.PublicKey {
			t.Fatalf("attestation %+v %v", a, err)
		}
		if b, _ := io.ReadAll(req.Body); string(b) != v.Body {
			t.Fatalf("the body was not put back: %q", b)
		}
	}
	if lookups != 2 {
		t.Fatalf("%d lookups: one stale, one fresh, then the cache", lookups)
	}
}

// A signed desktop request with no run id is reported, so an edge that
// removes the run id does not silently turn the attestation off.
func TestASignedRequestWithoutARunIsReported(t *testing.T) {
	v := readAssemblerVector(t)
	keys := NewDesktopKeys(func(context.Context, string) (DesktopKey, bool, error) {
		return DesktopKey{DeviceID: v.DeviceID, PublicKey: vectorKey(t, v)}, true, nil
	})
	req := desktopRequest(v, desktopUser, nil)
	a, err := desktopAttestation(req.Context(), keys, req, rpcChatCompletions, identity{projectID: pid(42).String(), userID: "00000000-0000-0000-0000-000000000007"})
	if a != nil || !errors.Is(err, errNoDesktopRun) {
		t.Fatalf("attestation %+v %v", a, err)
	}
}

// A worker call keeps its own assembler: the desktop branch never runs for a
// marked peer.
func TestAWorkerCallIsNeverADesktopCall(t *testing.T) {
	v := readAssemblerVector(t)
	ctx := AssemblerPeers{Worker: "spiffe://w"}.Mark(auth.ContextWithUser(context.Background(), desktopUser), "spiffe://w")
	id := identity{projectID: pid(42).String(), userID: "00000000-0000-0000-0000-000000000007", executionID: v.ExecutionID}
	in := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", strings.NewReader(v.Body))
	in.Header.Set(HeaderPartKinds, v.PartKindsHeader)
	in.Header.Set(HeaderAssemblerSignature, v.Signature)
	keys := NewDesktopKeys(func(context.Context, string) (DesktopKey, bool, error) {
		return DesktopKey{DeviceID: v.DeviceID, PublicKey: vectorKey(t, v)}, true, nil
	})
	if a, _ := desktopAttestation(ctx, keys, in, rpcChatCompletions, id); a != nil {
		t.Fatal("a worker call was marked as a desktop's")
	}
}

// The request head never carries the four names: only the metadata Main
// sets.
func TestTheRequestHeadCarriesNoDesktopHeader(t *testing.T) {
	h := http.Header{}
	for _, name := range []string{HeaderPartKinds, HeaderAssemblerSignature, HeaderAssemblerDevice, HeaderAssemblerKey} {
		h.Set(name, "x")
	}
	for _, wire := range requestHeaders(h, false) {
		if strings.HasPrefix(strings.ToLower(wire.GetName()), "x-elitea-") {
			t.Fatalf("the request head carries %s", wire.GetName())
		}
	}
}

func TestTheKeyCacheHoldsAKeyForAMinuteAndNoFailureOrMiss(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var calls int
	state := "fail"
	keys := NewDesktopKeys(func(context.Context, string) (DesktopKey, bool, error) {
		calls++
		switch state {
		case "fail":
			return DesktopKey{}, false, errors.New("db")
		case "none":
			return DesktopKey{}, false, nil
		}
		return DesktopKey{DeviceID: "d"}, true, nil
	})
	keys.now = func() time.Time { return now }
	if _, _, err := keys.Key(t.Context(), "00000000-0000-0000-0000-000000000070"); err == nil {
		t.Fatal("a failed lookup answered")
	}
	// No key yet (the device registers it right after sign-in): not
	// cached, so the next request finds the key.
	state = "none"
	if _, found, err := keys.Key(t.Context(), "00000000-0000-0000-0000-000000000070"); err != nil || found {
		t.Fatal("a device with no key answered a key")
	}
	state = "found"
	for range 3 {
		if _, found, err := keys.Key(t.Context(), "00000000-0000-0000-0000-000000000070"); err != nil || !found {
			t.Fatal("lookup failed")
		}
	}
	if calls != 3 {
		t.Fatalf("%d lookups; a failure or a miss must not be cached and a key must be", calls)
	}
	now = now.Add(desktopKeyTTL)
	if _, _, _ = keys.Key(t.Context(), "00000000-0000-0000-0000-000000000070"); calls != 4 {
		t.Fatalf("%d lookups: the entry outlived its minute", calls)
	}
}
