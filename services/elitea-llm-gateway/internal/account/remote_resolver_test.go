package account

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/credentialgrant"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ─── a fake ProviderCredentialService ────────────────────────────────────────

// credentialService answers from a fixed secret table, the way elitea-main
// does: per row, in request order, with a material map.
type credentialService struct {
	gatewayv1.UnimplementedProviderCredentialServiceServer

	mu        sync.Mutex
	requests  []*gatewayv1.ResolveProviderCredentialsRequest
	guardrail []*gatewayv1.ResolveGuardrailSecretRequest
	// keys maps configuration id → api_key plaintext.
	keys map[string]string
	// refuse maps configuration id → per-row refusal.
	refuse map[string]gatewayv1.CredentialRefusal
	// grantRefused answers REFUSED for every grant.
	grantRefused bool
	// fail answers this status for every call.
	fail codes.Code
	// during runs inside a ResolveProviderCredentials call, before it
	// answers: a change event that arrives while the fetch is in flight.
	during func()
}

func (s *credentialService) ResolveProviderCredentials(_ context.Context, req *gatewayv1.ResolveProviderCredentialsRequest) (*gatewayv1.ResolveProviderCredentialsResponse, error) {
	s.mu.Lock()
	during := s.during
	s.mu.Unlock()
	if during != nil {
		during()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if s.fail != codes.OK {
		return nil, status.Error(s.fail, "the credential service failed")
	}
	if s.grantRefused {
		return &gatewayv1.ResolveProviderCredentialsResponse{GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_REFUSED}, nil
	}
	out := &gatewayv1.ResolveProviderCredentialsResponse{GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED}
	for _, ref := range req.GetCredentials() {
		entry := &gatewayv1.ResolvedProviderCredential{Credential: ref}
		if refusal, ok := s.refuse[ref.GetConfigurationId()]; ok {
			entry.Refusal = refusal
		} else {
			entry.Material = map[string]string{materialAPIKey: s.keys[ref.GetConfigurationId()]}
		}
		out.Credentials = append(out.Credentials, entry)
	}
	return out, nil
}

func (s *credentialService) ResolveGuardrailSecret(_ context.Context, req *gatewayv1.ResolveGuardrailSecretRequest) (*gatewayv1.ResolveGuardrailSecretResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.guardrail = append(s.guardrail, req)
	if s.fail != codes.OK {
		return nil, status.Error(s.fail, "the credential service failed")
	}
	return &gatewayv1.ResolveGuardrailSecretResponse{
		GrantStatus: gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED,
		Secret:      "guard-" + req.GetField(),
	}, nil
}

func (s *credentialService) calls() []*gatewayv1.ResolveProviderCredentialsRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*gatewayv1.ResolveProviderCredentialsRequest(nil), s.requests...)
}

func (s *credentialService) set(f func(*credentialService)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// ─── mutual TLS on loopback ──────────────────────────────────────────────────

type testPKI struct {
	dir                         string
	caPool                      *x509.CertPool
	serverCert                  tls.Certificate
	clientCert, clientKey, caPE string
	// issue mints a certificate of the CA: PEM certificate and key.
	issue func(serial int64, usage x509.ExtKeyUsage, dns string) ([]byte, []byte)
}

func newTestPKI(t *testing.T) testPKI {
	t.Helper()
	dir := t.TempDir()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test runtime CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	issue := func(serial int64, usage x509.ExtKeyUsage, dns string) ([]byte, []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: dns}, DNSNames: []string{dns},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			ExtKeyUsage: []x509.ExtKeyUsage{usage}, KeyUsage: x509.KeyUsageDigitalSignature,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	}
	serverPEM, serverKey := issue(2, x509.ExtKeyUsageServerAuth, "localhost")
	clientPEM, clientKey := issue(3, x509.ExtKeyUsageClientAuth, "elitea-llm-gateway")
	serverCert, err := tls.X509KeyPair(serverPEM, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	p := testPKI{dir: dir, caPool: pool, serverCert: serverCert, issue: issue,
		clientCert: filepath.Join(dir, "tls.crt"), clientKey: filepath.Join(dir, "tls.key"), caPE: filepath.Join(dir, "ca.crt")}
	for path, data := range map[string][]byte{
		p.clientCert: clientPEM, p.clientKey: clientKey,
		p.caPE: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// startCredentialService serves svc over mutual TLS and returns the
// resolver's client of it.
func startCredentialService(t *testing.T, svc *credentialService) gatewayv1.ProviderCredentialServiceClient {
	t.Helper()
	pki := newTestPKI(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs: pki.caPool, ClientAuth: tls.RequireAndVerifyClientCert,
	})))
	gatewayv1.RegisterProviderCredentialServiceServer(srv, svc)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	_, port, _ := net.SplitHostPort(lis.Addr().String())
	client, conn, err := DialCredentialService(CredentialClientConfig{
		Address: "https://localhost:" + port, CertFile: pki.clientCert, KeyFile: pki.clientKey, CAFile: pki.caPE,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return client
}

// ─── grants and contexts ─────────────────────────────────────────────────────

// testGrant builds a version 3 grant of project that expires at notAfter.
// The MAC is random: the gateway never checks it.
func testGrant(t *testing.T, project int64, notAfter time.Time) string {
	t.Helper()
	raw := make([]byte, 89)
	raw[0] = 3
	put := func(at int, v int64) {
		for i := 7; i >= 0; i-- {
			raw[at+i] = byte(v)
			v >>= 8
		}
	}
	put(1, notAfter.UnixMilli())
	id := objectids.ProjectIDFromTestNumber(uint64(project))
	copy(raw[9:25], id[:])
	user := objectids.UserIDFromTestNumber(5)
	copy(raw[25:41], user[:])
	if _, err := rand.Read(raw[41:]); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// guid is the canonical text of the test project with that number.
func guid(project int64) string {
	return objectids.ProjectIDFromTestNumber(uint64(project)).String()
}

// callCtx is the BifrostContext of one call: the verified project and the
// grant the bridge put on the request context.
func callCtx(project, grant string) *schemas.BifrostContext {
	parent := credentialgrant.WithGrant(context.Background(), grant)
	bc := schemas.NewBifrostContext(parent, schemas.NoDeadline)
	bc.SetValue(schemas.BifrostContextKeyVirtualKey, project)
	return bc
}

func newRemote(t *testing.T, client gatewayv1.ProviderCredentialServiceClient, ttl time.Duration, now func() time.Time) *RemoteResolver {
	t.Helper()
	r, err := NewRemoteResolver(RemoteResolverConfig{Client: client, CacheTTL: ttl, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func remoteAccount(t *testing.T, db *fakeDB, resolver CredentialResolver) *EliteaAccount {
	t.Helper()
	a, err := New(Config{DB: db, Resolver: resolver, ProviderConcurrency: 50})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func twoKeyRows() *fakeDB {
	return &fakeDB{rows: [][]any{
		{"cfg-a", "A", []byte(`{"api_base":"https://api.openai.com/v1","api_key":"{{secret.A}}"}`)},
		{"cfg-b", "B", []byte(`{"api_base":"https://api.openai.com/v1","api_key":"{{secret.B}}"}`)},
	}}
}

// ─── the acceptance tests ────────────────────────────────────────────────────

// One GetKeysForProvider makes ONE batched call, forwards the grant byte for
// byte, and builds the keys from the returned plaintext.
func TestRemoteResolver_OneBatchedCallForwardsTheGrant(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a", "cfg-b": "sk-b"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	a := remoteAccount(t, twoKeyRows(), r)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))

	keys, err := a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0].Value.GetValue() != "sk-a" || keys[1].Value.GetValue() != "sk-b" {
		t.Fatalf("keys = %+v, want sk-a and sk-b", keys)
	}
	calls := svc.calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want ONE batched call", len(calls))
	}
	if calls[0].GetGrant() != grant {
		t.Fatal("the grant did not reach elitea-main byte for byte")
	}
	if got := len(calls[0].GetCredentials()); got != 2 {
		t.Fatalf("batch rows = %d, want 2", got)
	}
	for _, ref := range calls[0].GetCredentials() {
		if ref.GetOwnerProjectId() != guid(7) {
			t.Fatalf("owner project = %s, want %s", ref.GetOwnerProjectId(), guid(7))
		}
	}
}

// A cache hit makes no call; an entry is never served to another grant
// project, nor to a request whose grant names another project than its
// verified identity.
func TestRemoteResolver_CacheIsScopedToTheGrantProject(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "cfg-a"}
	until := time.Now().Add(time.Minute)

	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), []CredentialRef{ref}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, until)), []CredentialRef{ref}); err != nil {
		t.Fatal(err)
	}
	if got := len(svc.calls()); got != 1 {
		t.Fatalf("calls = %d after a cache hit, want 1", got)
	}
	// Project 8 asks for the same public row: its own call, never 7's entry.
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000008", testGrant(t, 8, until)), []CredentialRef{ref}); err != nil {
		t.Fatal(err)
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want another grant project to call again", got)
	}
	// A grant of project 7 on a request verified as project 9 is refused
	// before the cache or the service is consulted.
	_, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000009", testGrant(t, 7, until)), []CredentialRef{ref})
	if !errors.Is(err, ErrCredentialNotPermitted) {
		t.Fatalf("err = %v, want ErrCredentialNotPermitted for a grant of another project", err)
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, a mismatched grant reached elitea-main", got)
	}
	// No grant at all is refused the same way.
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", ""), []CredentialRef{ref}); !errors.Is(err, ErrCredentialNotPermitted) {
		t.Fatalf("err = %v, want ErrCredentialNotPermitted without a grant", err)
	}
}

// An expired entry, a 0 TTL and an entry past the fetching grant's expiry
// each make the next request call again.
func TestRemoteResolver_ExpiryAndZeroTTLCallAgain(t *testing.T) {
	ref := CredentialRef{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}

	t.Run("ttl", func(t *testing.T) {
		svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
		now := time.Now()
		clock := func() time.Time { return now }
		r := newRemote(t, startCredentialService(t, svc), 30*time.Second, clock)
		grant := testGrant(t, 7, now.Add(time.Hour))
		for range 2 {
			if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), []CredentialRef{ref}); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(31 * time.Second)
		if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), []CredentialRef{ref}); err != nil {
			t.Fatal(err)
		}
		if got := len(svc.calls()); got != 2 {
			t.Fatalf("calls = %d, want an expired entry to call again", got)
		}
	})
	t.Run("grant expiry bounds the entry", func(t *testing.T) {
		svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
		now := time.Now()
		clock := func() time.Time { return now }
		r := newRemote(t, startCredentialService(t, svc), 30*time.Second, clock)
		if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, now.Add(5*time.Second))), []CredentialRef{ref}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(6 * time.Second)
		if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, now.Add(time.Hour))), []CredentialRef{ref}); err != nil {
			t.Fatal(err)
		}
		if got := len(svc.calls()); got != 2 {
			t.Fatalf("calls = %d, an entry outlived the grant that fetched it", got)
		}
	})
	t.Run("zero ttl", func(t *testing.T) {
		svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
		r := newRemote(t, startCredentialService(t, svc), 0, nil)
		grant := testGrant(t, 7, time.Now().Add(time.Minute))
		for range 2 {
			if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), []CredentialRef{ref}); err != nil {
				t.Fatal(err)
			}
		}
		if got := len(svc.calls()); got != 2 {
			t.Fatalf("calls = %d, want TTL 0 to disable the cache", got)
		}
	})
}

// A provider 401 with a key drops that key's cached secret: the next request
// reads the rotated secret from elitea-main.
func TestRemoteResolver_ProviderUnauthorizedDropsTheEntry(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-old"}}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	db := &fakeDB{rows: twoKeyRows().rows[:1]}
	a := remoteAccount(t, db, r)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))

	ctx := callCtx("00000000-0000-0000-0000-000000000007", grant)
	keys, err := a.GetKeysForProvider(ctx, schemas.OpenAI)
	if err != nil || len(keys) != 1 || keys[0].Value.GetValue() != "sk-old" {
		t.Fatalf("keys=%+v err=%v", keys, err)
	}
	// The secret rotates in elitea-main; the provider answers 401 to the old
	// key (bifrost's attempt trail).
	svc.set(func(s *credentialService) { s.keys["cfg-a"] = "sk-new" })
	unauthorized := http.StatusUnauthorized
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{
		{Attempt: 0, KeyID: keys[0].ID, StatusCode: &unauthorized},
	})
	DropRejectedCredentials(ctx)

	keys, err = a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI)
	if err != nil || len(keys) != 1 || keys[0].Value.GetValue() != "sk-new" {
		t.Fatalf("keys=%+v err=%v, want the rotated secret after a 401", keys, err)
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want the 401 to make the next request call again", got)
	}

	// A 500 is not a key problem: the entry stays.
	failed := http.StatusInternalServerError
	ctx = callCtx("00000000-0000-0000-0000-000000000007", grant)
	keys, _ = a.GetKeysForProvider(ctx, schemas.OpenAI)
	ctx.SetValue(schemas.BifrostContextKeyAttemptTrail, []schemas.KeyAttemptRecord{{KeyID: keys[0].ID, StatusCode: &failed}})
	DropRejectedCredentials(ctx)
	if _, err := a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI); err != nil {
		t.Fatal(err)
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, a 500 dropped the cached secret", got)
	}
}

// Unavailable, Unimplemented and a refused grant give the typed errors and
// build no key. No refusal is cached.
func TestRemoteResolver_FailuresAreTypedAndBuildNoKey(t *testing.T) {
	cases := []struct {
		name string
		set  func(*credentialService)
		want error
	}{
		{"unavailable", func(s *credentialService) { s.fail = codes.Unavailable }, ErrCredentialResolverUnavailable},
		{"unimplemented", func(s *credentialService) { s.fail = codes.Unimplemented }, ErrCredentialResolverUnavailable},
		{"refused client", func(s *credentialService) { s.fail = codes.PermissionDenied }, ErrCredentialResolverUnavailable},
		{"refused grant", func(s *credentialService) { s.grantRefused = true }, ErrCredentialNotPermitted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a", "cfg-b": "sk-b"}}
			tc.set(svc)
			r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
			a := remoteAccount(t, twoKeyRows(), r)
			grant := testGrant(t, 7, time.Now().Add(time.Minute))
			for range 2 {
				keys, err := a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI)
				if !errors.Is(err, tc.want) || keys != nil {
					t.Fatalf("keys=%v err=%v, want no key and %v", keys, err, tc.want)
				}
				if strings.Contains(err.Error(), grant) || strings.Contains(err.Error(), "sk-") {
					t.Fatalf("the error carries the grant or a secret: %q", err)
				}
			}
			if got := len(svc.calls()); got != 2 {
				t.Fatalf("calls = %d, want a refusal never cached", got)
			}
		})
	}

	t.Run("no client material", func(t *testing.T) {
		r := newRemote(t, nil, DefaultCredentialCacheTTL, nil)
		a := remoteAccount(t, twoKeyRows(), r)
		_, err := a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, time.Now().Add(time.Minute))), schemas.OpenAI)
		if !errors.Is(err, ErrCredentialResolverUnavailable) {
			t.Fatalf("err = %v, want ErrCredentialResolverUnavailable", err)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		pki := newTestPKI(t)
		client, conn, err := DialCredentialService(CredentialClientConfig{
			Address: "https://localhost:1", CertFile: pki.clientCert, KeyFile: pki.clientKey, CAFile: pki.caPE,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		a := remoteAccount(t, twoKeyRows(), newRemote(t, client, DefaultCredentialCacheTTL, nil))
		_, err = a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", testGrant(t, 7, time.Now().Add(time.Minute))), schemas.OpenAI)
		if !errors.Is(err, ErrCredentialResolverUnavailable) {
			t.Fatalf("err = %v, want ErrCredentialResolverUnavailable", err)
		}
	})
}

// A per-row NOT_PERMITTED is skipped when unlinked and not cached; a broken
// secret (SECRET_MISSING) fails the call, as a failed vault read did.
func TestRemoteResolver_RowRefusalIsPerRow(t *testing.T) {
	svc := &credentialService{
		keys:   map[string]string{"cfg-b": "sk-b"},
		refuse: map[string]gatewayv1.CredentialRefusal{"cfg-a": gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED},
	}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	a := remoteAccount(t, twoKeyRows(), r)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	keys, err := a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI)
	if err != nil || len(keys) != 1 || keys[0].ID != "cfg-b" {
		t.Fatalf("keys=%+v err=%v, want only cfg-b", keys, err)
	}
	if _, err := a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI); err != nil {
		t.Fatal(err)
	}
	calls := svc.calls()
	if len(calls) != 2 || len(calls[1].GetCredentials()) != 1 || calls[1].GetCredentials()[0].GetConfigurationId() != "cfg-a" {
		t.Fatalf("second call = %v, want only the refused row asked again", calls)
	}

	svc.set(func(s *credentialService) {
		s.refuse["cfg-a"] = gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_SECRET_MISSING
	})
	keys, err = a.GetKeysForProvider(callCtx("00000000-0000-0000-0000-000000000007", grant), schemas.OpenAI)
	if !errors.Is(err, ErrCredentialSecretUnresolved) || keys != nil {
		t.Fatalf("keys=%v err=%v, want a missing secret to fail the call, not move it to cfg-b", keys, err)
	}
}

// The guardrail path sends row, detector and field, and caches by them.
func TestRemoteResolver_GuardrailSecret(t *testing.T) {
	svc := &credentialService{}
	r := newRemote(t, startCredentialService(t, svc), DefaultCredentialCacheTTL, nil)
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	req := GuardrailSecretRequest{GuardrailID: "6f1c2d4e-0000-4000-8000-000000000001", Detector: "pii", Field: "auth_secret"}
	for range 2 {
		got, err := r.ResolveGuardrailSecret(callCtx("00000000-0000-0000-0000-000000000007", grant), req)
		if err != nil || got != "guard-auth_secret" {
			t.Fatalf("secret=%q err=%v", got, err)
		}
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if len(svc.guardrail) != 1 {
		t.Fatalf("guardrail calls = %d, want 1 (cached)", len(svc.guardrail))
	}
	g := svc.guardrail[0]
	if g.GetGrant() != grant || g.GetGuardrailId() != req.GuardrailID || g.GetDetector() != "pii" || g.GetField() != "auth_secret" {
		t.Fatalf("request = %v", g)
	}
}

func TestRemoteResolver_Construction(t *testing.T) {
	var typedNil gatewayv1.ProviderCredentialServiceClient = (*nilClient)(nil)
	if _, err := NewRemoteResolver(RemoteResolverConfig{Client: typedNil}); err == nil {
		t.Fatal("a typed nil client was accepted")
	}
	r, err := NewRemoteResolver(RemoteResolverConfig{CacheTTL: time.Hour})
	if err != nil || r.ttl != MaxCredentialCacheTTL {
		t.Fatalf("ttl=%v err=%v, want the cap", r.ttl, err)
	}
	for _, addr := range []string{"http://elitea-main:9446", "https://elitea-main", "elitea-main:9446", "https://elitea-main:9446/x", ""} {
		if _, _, err := credentialTarget(addr); err == nil {
			t.Fatalf("address %q was accepted", addr)
		}
	}
	if target, name, err := credentialTarget("https://elitea-main:9446"); err != nil || target != "dns:///elitea-main:9446" || name != "elitea-main" {
		t.Fatalf("target=%q name=%q err=%v", target, name, err)
	}
	if _, _, err := DialCredentialService(CredentialClientConfig{Address: "https://elitea-main:9446", CertFile: "x"}); err == nil {
		t.Fatal("a partial client certificate set was accepted")
	}
}

// The LRU bound evicts the least recently used entry and clears its map.
func TestCredentialCache_Bounded(t *testing.T) {
	c := newCredentialCache(2)
	until := time.Now().Add(time.Minute)
	m := map[string]string{"api_key": "x"}
	k := func(id string) cacheKey {
		return cacheKey{project: "00000000-0000-0000-0000-000000000007", kind: kindRow, a: "7", b: id}
	}
	c.put(k("a"), m, until, c.snapshot())
	c.put(k("b"), m, until, c.snapshot())
	if _, ok := c.get(k("a"), time.Now()); !ok {
		t.Fatal("a missing")
	}
	c.put(k("c"), m, until, c.snapshot())
	if _, ok := c.get(k("b"), time.Now()); ok {
		t.Fatal("the least recently used entry survived")
	}
	if c.order.Len() != 2 || len(c.items) != 2 {
		t.Fatalf("size = %d/%d, want 2", c.order.Len(), len(c.items))
	}
}

type nilClient struct {
	gatewayv1.ProviderCredentialServiceClient
}

// A renewed client certificate is presented on the next handshake of the
// SAME client, without a restart: the gateway reads the pair per handshake.
func TestDialCredentialService_PresentsARenewedCertificate(t *testing.T) {
	pki := newTestPKI(t)
	var mu sync.Mutex
	var serials []string
	serverTLS := &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs: pki.caPool, ClientAuth: tls.RequireAndVerifyClientCert,
		VerifyConnection: func(cs tls.ConnectionState) error {
			mu.Lock()
			defer mu.Unlock()
			serials = append(serials, cs.PeerCertificates[0].SerialNumber.String())
			return nil
		},
	}
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	serve := func(addr string) (*grpc.Server, string) {
		lis, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(serverTLS)))
		gatewayv1.RegisterProviderCredentialServiceServer(srv, svc)
		go func() { _ = srv.Serve(lis) }()
		return srv, lis.Addr().String()
	}
	srv, addr := serve("127.0.0.1:0")
	_, port, _ := net.SplitHostPort(addr)
	client, conn, err := DialCredentialService(CredentialClientConfig{
		Address: "https://localhost:" + port, CertFile: pki.clientCert, KeyFile: pki.clientKey, CAFile: pki.caPE,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	r := newRemote(t, client, 0, nil)
	ref := []CredentialRef{{OwnerProjectID: "00000000-0000-0000-0000-000000000007", ConfigurationID: "cfg-a"}}
	grant := testGrant(t, 7, time.Now().Add(time.Minute))
	if _, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), ref); err != nil {
		t.Fatal(err)
	}

	// cert-manager renews the Secret in place; the connection ends.
	certPEM, keyPEM := pki.issue(99, x509.ExtKeyUsageClientAuth, "elitea-llm-gateway")
	if err := os.WriteFile(pki.clientCert, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pki.clientKey, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	srv.Stop()
	srv, _ = serve(addr)
	defer srv.Stop()
	conn.ResetConnectBackoff()

	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := r.ResolveCredentials(callCtx("00000000-0000-0000-0000-000000000007", grant), ref)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the client did not reconnect: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(serials) < 2 || serials[0] != "3" || serials[len(serials)-1] != "99" {
		t.Fatalf("client certificate serials = %v, want 3 then the renewed 99", serials)
	}
}

// slowService delays each answer so concurrent misses overlap.
type slowService struct {
	*credentialService
	delay time.Duration
}

func (s slowService) ResolveProviderCredentials(ctx context.Context, req *gatewayv1.ResolveProviderCredentialsRequest) (*gatewayv1.ResolveProviderCredentialsResponse, error) {
	time.Sleep(s.delay)
	return s.credentialService.ResolveProviderCredentials(ctx, req)
}

// Concurrent misses of one row for one project make one call; another
// project still makes its own.
func TestRemoteResolver_ConcurrentMissesShareOneCall(t *testing.T) {
	svc := &credentialService{keys: map[string]string{"cfg-a": "sk-a"}}
	pki := newTestPKI(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs: pki.caPool, ClientAuth: tls.RequireAndVerifyClientCert,
	})))
	gatewayv1.RegisterProviderCredentialServiceServer(srv, slowService{svc, 200 * time.Millisecond})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	_, port, _ := net.SplitHostPort(lis.Addr().String())
	client, conn, err := DialCredentialService(CredentialClientConfig{
		Address: "https://localhost:" + port, CertFile: pki.clientCert, KeyFile: pki.clientKey, CAFile: pki.caPE,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	r := newRemote(t, client, DefaultCredentialCacheTTL, nil)
	ref := []CredentialRef{{OwnerProjectID: "00000000-0000-0000-0000-000000000001", ConfigurationID: "cfg-a"}}
	until := time.Now().Add(time.Minute)

	var wg sync.WaitGroup
	errs := make(chan error, 21)
	for i := range 21 {
		project := guid(7)
		if i == 20 {
			project = guid(8)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := int64(7)
			if project == guid(8) {
				p = 8
			}
			got, err := r.ResolveCredentials(callCtx(project, testGrant(t, p, until)), ref)
			if err == nil && got[ref[0]].Material[materialAPIKey] != "sk-a" {
				err = errors.New("wrong material")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := len(svc.calls()); got != 2 {
		t.Fatalf("calls = %d, want one shared call for project 7 and one for project 8", got)
	}
}
