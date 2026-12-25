package llmproxy

// The credential grant (issue #2973): GatewayClient attaches it to every
// GatewayService call, and only a grant Main minted, unexpired and unchanged,
// verifies. The gateway holds GATEWAY_IDENTITY_SECRET, so a grant MACed with
// that key must not verify.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/llmproxytest"
)

const (
	grantTestMasterKey = "ZmDfcTF7_60GrrY167zsiPd67pEvs0aGOv2oasOM1Pg="
	grantTestRotated   = "c2VjcmV0LWtleS1mb3ItdGVzdHMtb25seS0zMmJ5dGU="
	grantTestIdentity  = "a-gateway-identity-secret-of-32-bytes-or-more"
)

func grantTestRing(t *testing.T, active string, keys map[string]string) *vaultkey.Ring {
	t.Helper()
	encoded := map[string][]byte{}
	for kid, key := range keys {
		encoded[kid] = []byte(key)
	}
	ring, err := vaultkey.New(active, encoded)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ring.Destroy)
	return ring
}

func grantPair(t *testing.T) (*gatewaygrant.Minter, *gatewaygrant.Verifier) {
	t.Helper()
	ring := grantTestRing(t, vaultkey.LegacyKeyID, map[string]string{vaultkey.LegacyKeyID: grantTestMasterKey})
	minter, err := gatewaygrant.NewMinter(ring)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := gatewaygrant.NewVerifier(ring)
	if err != nil {
		t.Fatal(err)
	}
	return minter, verifier
}

// grantRecorder is a test gateway that records the grant of every call.
type grantRecorder struct {
	mu     sync.Mutex
	grants map[string]string // path -> grant
	scopes map[string]string // path -> scope token
}

func (g *grantRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.grants[r.URL.Path] = r.Header.Get("X-Elitea-Credential-Grant")
	if g.scopes != nil {
		g.scopes[r.URL.Path] = r.Header.Get("X-Elitea-Credential-Scope")
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{}`)
}

func (g *grantRecorder) grant(path string) string { return g.grantFor(path) }

func (g *grantRecorder) grantFor(path string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.grants[path]
}

// scoped verifies the grant of path and applies its scope token.
func (g *grantRecorder) scoped(verifier *gatewaygrant.Verifier, path string) (gatewaygrant.Claims, error) {
	g.mu.Lock()
	grant, token := g.grants[path], g.scopes[path]
	g.mu.Unlock()
	claims, err := verifier.Verify(grant)
	if err != nil {
		return claims, err
	}
	return verifier.ApplyScope(claims, grant, token)
}

func (g *grantRecorder) paths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.grants))
	for path := range g.grants {
		out = append(out, path)
	}
	return out
}

func contextWithOutgoingGrant(ctx context.Context, grant string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, gatewaygrant.MetadataKey, grant)
}

func grantClient(t *testing.T, h http.Handler, minter CredentialGrantMinter) *GatewayClient {
	t.Helper()
	server := llmproxytest.Start(t, h)
	client, err := NewGatewayClient(GatewayClientConfig{
		Target: server.Target, IdentitySecret: grantTestIdentity, TLS: server.ClientTLS(t), CredentialGrants: minter,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestCredentialGrant_MintedByGatewayClientVerifies(t *testing.T) {
	minter, verifier := grantPair(t)
	recorder := &grantRecorder{grants: map[string]string{}}
	client := grantClient(t, recorder, minter)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	resp, err := client.Embeddings(ctx, &Request{Body: strings.NewReader(`{}`), Identity: Identity{ProjectID: pid(7).String(), UserID: uid(3).String()}})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	claims, err := verifier.Verify(recorder.grant("/llm/v1/embeddings"))
	if err != nil {
		t.Fatalf("the grant GatewayClient minted does not verify: %v", err)
	}
	if claims.ProjectID != pid(7) || claims.UserID != uid(3) || len(claims.CallID) != 32 {
		t.Fatalf("claims = %+v", claims)
	}
	// The lifetime is the call's deadline, never more than the cap.
	deadline, _ := ctx.Deadline()
	if claims.NotAfter.After(deadline) || time.Until(claims.NotAfter) > gatewaygrant.MaxLifetime {
		t.Fatalf("not_after %v past the call deadline %v", claims.NotAfter, deadline)
	}
}

func TestCredentialGrant_LifetimeIsCapped(t *testing.T) {
	minter, verifier := grantPair(t)
	grant, _, err := minter.Mint(pid(7), uid(3), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := verifier.Verify(grant)
	if err != nil {
		t.Fatal(err)
	}
	if lifetime := time.Until(claims.NotAfter); lifetime > gatewaygrant.MaxLifetime || lifetime < gatewaygrant.MaxLifetime-time.Minute {
		t.Fatalf("lifetime %v, want about %v", lifetime, gatewaygrant.MaxLifetime)
	}
}

func TestCredentialGrant_Refusals(t *testing.T) {
	minter, verifier := grantPair(t)

	t.Run("expired", func(t *testing.T) {
		grant, _, err := minter.Mint(pid(7), uid(3), time.Now().Add(-time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := verifier.Verify(grant); gatewaygrant.Reason(err) != "expired" {
			t.Fatalf("expired grant = %v", err)
		}
	})

	t.Run("one byte changed", func(t *testing.T) {
		grant, _, err := minter.Mint(pid(7), uid(3), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(grant)
		if err != nil {
			t.Fatal(err)
		}
		for i := range raw {
			changed := bytes.Clone(raw)
			changed[i] ^= 0x01
			if _, err := verifier.Verify(base64.RawURLEncoding.EncodeToString(changed)); err == nil {
				t.Fatalf("a grant with byte %d changed verified", i)
			}
		}
	})

	t.Run("MACed under GATEWAY_IDENTITY_SECRET", func(t *testing.T) {
		grant, _, err := minter.Mint(pid(7), uid(3), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := base64.RawURLEncoding.DecodeString(grant)
		payload := raw[:len(raw)-sha256.Size]
		for _, key := range [][]byte{[]byte(grantTestIdentity), deriveForTest(t, grantTestIdentity)} {
			mac := hmac.New(sha256.New, key)
			mac.Write(payload)
			forged := base64.RawURLEncoding.EncodeToString(append(bytes.Clone(payload), mac.Sum(nil)...))
			if _, err := verifier.Verify(forged); gatewaygrant.Reason(err) != "signature" {
				t.Fatalf("a grant MACed with the identity secret = %v, want a signature refusal", err)
			}
		}
	})

	t.Run("missing and malformed", func(t *testing.T) {
		for encoded, reason := range map[string]string{
			"":                        "missing",
			"not base64!":             "malformed",
			"YWJj":                    "malformed",
			strings.Repeat("A", 4096): "malformed",
			grantStringWithPadding(t): "malformed",
		} {
			if _, err := verifier.Verify(encoded); gatewaygrant.Reason(err) != reason {
				t.Errorf("Verify(%.20q) = %v, want %s", encoded, err, reason)
			}
		}
	})

	t.Run("another deployment's key", func(t *testing.T) {
		other, err := gatewaygrant.NewMinter(grantTestRing(t, "k2", map[string]string{"k2": grantTestRotated}))
		if err != nil {
			t.Fatal(err)
		}
		grant, _, _ := other.Mint(pid(7), uid(3), time.Time{})
		if _, err := verifier.Verify(grant); gatewaygrant.Reason(err) != "signature" {
			t.Fatalf("a grant of another key = %v", err)
		}
	})
}

// A rotation (#2957) keeps grants minted under the previous active key
// valid: Main verifies under every ring key.
func TestCredentialGrant_VerifiesUnderEveryRingKey(t *testing.T) {
	before, err := gatewaygrant.NewMinter(grantTestRing(t, vaultkey.LegacyKeyID, map[string]string{vaultkey.LegacyKeyID: grantTestMasterKey}))
	if err != nil {
		t.Fatal(err)
	}
	grant, _, _ := before.Mint(pid(7), uid(3), time.Time{})
	rotated := grantTestRing(t, "k2", map[string]string{vaultkey.LegacyKeyID: grantTestMasterKey, "k2": grantTestRotated})
	verifier, err := gatewaygrant.NewVerifier(rotated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(grant); err != nil {
		t.Fatalf("a grant of the previous active key = %v", err)
	}
	if _, err := gatewaygrant.NewMinter(nil); err == nil {
		t.Fatal("a minter was built without a ring")
	}
}

// Every GatewayService call carries the grant, and a value already on the
// caller's context never travels.
func TestCredentialGrant_EveryGatewayServiceCallCarriesIt(t *testing.T) {
	minter, verifier := grantPair(t)
	recorder := &grantRecorder{grants: map[string]string{}, scopes: map[string]string{}}
	client := grantClient(t, recorder, minter)
	id := Identity{ProjectID: pid(7).String(), UserID: uid(3).String()}
	body := func() io.Reader { return strings.NewReader(`{"model":"m"}`) }
	calls := map[string]func(context.Context) (*Response, error){
		"/llm/v1/chat/completions": func(ctx context.Context) (*Response, error) {
			return client.ChatCompletions(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/completions": func(ctx context.Context) (*Response, error) {
			return client.Completions(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/messages": func(ctx context.Context) (*Response, error) {
			return client.Messages(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/responses": func(ctx context.Context) (*Response, error) {
			return client.Responses(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/audio/speech": func(ctx context.Context) (*Response, error) {
			return client.Speech(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/messages/count_tokens": func(ctx context.Context) (*Response, error) {
			return client.CountTokens(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/embeddings": func(ctx context.Context) (*Response, error) {
			return client.Embeddings(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/images/generations": func(ctx context.Context) (*Response, error) {
			return client.ImageGenerate(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/images/edits": func(ctx context.Context) (*Response, error) {
			return client.ImageEdit(ctx, &Request{Body: body(), Identity: id, Header: http.Header{"Content-Type": {"multipart/form-data; boundary=x"}}})
		},
		"/llm/v1/audio/transcriptions": func(ctx context.Context) (*Response, error) {
			return client.Transcribe(ctx, &Request{Body: body(), Identity: id, Header: http.Header{"Content-Type": {"multipart/form-data; boundary=x"}}})
		},
		"/llm/v1/models": func(ctx context.Context) (*Response, error) {
			return client.ListModels(ctx, &Request{Identity: id})
		},
		"/llm/v1/models/m": func(ctx context.Context) (*Response, error) {
			return client.GetModel(ctx, &Request{Path: "/llm/v1/models/m", Identity: id})
		},
		"/llm/v1/check_connection": func(ctx context.Context) (*Response, error) {
			return client.CheckConnection(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/list_provider_models": func(ctx context.Context) (*Response, error) {
			return client.ListProviderModels(ctx, &Request{Body: body(), Identity: id})
		},
		"/llm/v1/list_provider_voices": func(ctx context.Context) (*Response, error) {
			return client.ListProviderVoices(ctx, &Request{Body: body(), Identity: id})
		},
		meteredAdmitPath: func(ctx context.Context) (*Response, error) {
			return client.MeteredAdmit(ctx, &Request{Body: body(), Identity: id})
		},
		meteredSettlePath: func(ctx context.Context) (*Response, error) {
			return client.MeteredSettle(ctx, &Request{Body: body(), Identity: id})
		},
	}
	for path, call := range calls {
		// A grant the caller put on its context must be replaced.
		ctx := contextWithOutgoingGrant(context.Background(), "a-grant-from-elsewhere")
		resp, err := call(ctx)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		seen := recorder.grantFor(path)
		if seen == "" {
			t.Errorf("%s: the call carried no grant (recorded paths %v)", path, recorder.paths())
			continue
		}
		claims, err := verifier.Verify(seen)
		if err != nil || claims.ProjectID != pid(7) || claims.UserID != uid(3) {
			t.Errorf("%s: grant %+v, %v", path, claims, err)
		}
		// Issue #3501: a JSON model call binds the body's model; a call that
		// resolves no credential binds nothing; a streamed multipart body
		// keeps the project scope.
		want := gatewaygrant.BindingFor("m")
		switch path {
		case "/llm/v1/models", "/llm/v1/models/m", "/llm/v1/check_connection", "/llm/v1/list_provider_models",
			"/llm/v1/list_provider_voices", meteredAdmitPath, meteredSettlePath:
			want = gatewaygrant.BindNone
		case "/llm/v1/images/edits", "/llm/v1/audio/transcriptions":
			want = gatewaygrant.BindProject
		}
		scoped, err := recorder.scoped(verifier, path)
		if err != nil || scoped.Scope != want.Scope || scoped.Model != want.Model {
			t.Errorf("%s: scope %s model %q (%v), want %s %q", path, scoped.Scope, scoped.Model, err, want.Scope, want.Model)
		}
	}

	t.Run("realtime", func(t *testing.T) {
		session, resp, err := client.Realtime(context.Background(), &Request{Identity: id, RawQuery: "model=m"})
		if err != nil {
			t.Fatal(err)
		}
		if session != nil {
			_ = session.Close(1000, "done")
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		claims, err := recorder.scoped(verifier, "/llm/v1/realtime")
		if err != nil {
			t.Fatalf("the realtime call carried no valid grant: %v", err)
		}
		if claims.Scope != gatewaygrant.ScopeModel || claims.Model != "m" {
			t.Fatalf("the realtime grant binds %s %q, want the query's model", claims.Scope, claims.Model)
		}
	})

	t.Run("an identity that is not numeric carries no grant and says why", func(t *testing.T) {
		logs := &strings.Builder{}
		server := llmproxytest.Start(t, recorder)
		logged, err := NewGatewayClient(GatewayClientConfig{
			Target: server.Target, IdentitySecret: grantTestIdentity, TLS: server.ClientTLS(t), CredentialGrants: minter,
			Logger: slog.New(slog.NewTextHandler(logs, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = logged.Close() }()
		for user, reason := range map[string]string{"svc-principal": "bad_user", "-1": "bad_user", "3": "bad_user", "00000000-0000-0000-0000-00000000000A": "bad_user", "00000000-0000-0000-0000-000000000000": "bad_user"} {
			logs.Reset()
			resp, err := logged.Embeddings(context.Background(), &Request{Body: body(), Identity: Identity{ProjectID: pid(7).String(), UserID: user}})
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if got := recorder.grantFor("/llm/v1/embeddings"); got != "" {
				t.Fatalf("user %q: a grant was attached", user)
			}
			if !strings.Contains(logs.String(), "reason="+reason) || strings.Contains(logs.String(), "svc-principal") {
				t.Fatalf("user %q: log %q", user, logs.String())
			}
		}
	})

	t.Run("no project, no grant", func(t *testing.T) {
		resp, err := client.GovernanceStatus(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if got := recorder.grantFor("/governance/status"); got != "" {
			t.Fatalf("the governance status carried a grant %q", got)
		}
	})
}

// A body that names no model, or is not JSON, binds nothing: the gateway
// refuses such a call before it reads a credential.
func TestModelBinding(t *testing.T) {
	for body, want := range map[string]gatewaygrant.Binding{
		`{"model":"gpt-4o","messages":[]}`: gatewaygrant.BindingFor("gpt-4o"),
		`{"messages":[]}`:                  gatewaygrant.BindNone,
		`not json`:                         gatewaygrant.BindNone,
		`{"model":7}`:                      gatewaygrant.BindNone,
		`{"messages":[{"content":"model"}],"model":"late"}`:                     gatewaygrant.BindingFor("late"),
		`{"model":"first","model":"last"}`:                                      gatewaygrant.BindingFor("last"),
		`{"model":"gpt-4o"} trailing`:                                           gatewaygrant.BindNone,
		`{"model":"gpt-4o"`:                                                     gatewaygrant.BindNone,
		`["model","gpt-4o"]`:                                                    gatewaygrant.BindNone,
		`{"nested":{"model":"inner"},"messages":[]}`:                            gatewaygrant.BindNone,
		`{"model":"` + strings.Repeat("m", gatewaygrant.MaxModelBytes+1) + `"}`: gatewaygrant.BindNone,
	} {
		if got := modelBinding(&gatewayv1.HttpRequest{Body: []byte(body)}); got != want {
			t.Errorf("modelBinding(%.30q) = %+v, want %+v", body, got, want)
		}
	}
}

func deriveForTest(t *testing.T, secret string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func grantStringWithPadding(t *testing.T) string {
	t.Helper()
	minter, _ := grantPair(t)
	grant, _, err := minter.Mint(pid(7), uid(3), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return grant + "=="
}
