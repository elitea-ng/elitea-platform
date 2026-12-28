package auditexport

// OAuth2 client credentials (ADR-0058 E4.14, issue 2401): the token
// endpoint mock of exporttest and a bearer intake, an injected clock.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

const (
	testOAuthClientID = "elitea-audit-export-client"
	testOAuthSecret   = "oauth-client-secret-value-0001"
)

// oauthClock is a settable clock.
type oauthClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *oauthClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *oauthClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// testKeyPEM makes a key and self-signed certificate document.
func testKeyPEM(t *testing.T, ec bool) ([]byte, *x509.Certificate) {
	t.Helper()
	var (
		priv any
		pub  any
		der  []byte
		err  error
	)
	if ec {
		k, kerr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if kerr != nil {
			t.Fatal(kerr)
		}
		priv, pub = k, &k.PublicKey
	} else {
		k, kerr := rsa.GenerateKey(rand.Reader, 2048)
		if kerr != nil {
			t.Fatal(kerr)
		}
		priv, pub = k, &k.PublicKey
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "elitea-audit-export"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	if der, err = x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	_ = pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	return b.Bytes(), cert
}

// oauthHarness is a token endpoint, an intake that accepts its tokens and
// a webhook sink in the OAuth2 mode, on an injected clock.
type oauthHarness struct {
	endpoint *exporttest.TokenEndpoint
	intake   *exporttest.BearerIntake
	auth     *OAuth2Authenticator
	sink     Sink
	clock    *oauthClock
	logs     *bytes.Buffer
	letters  *oauthLetters
}

// oauthLetters records dead letters, to search them for secrets.
type oauthLetters struct {
	mu   sync.Mutex
	rows []string
}

func (l *oauthLetters) RecordDeadLetters(_ context.Context, sink string, events []Event, reason string, _ int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, fmt.Sprintf("%s %s %+v", sink, reason, events))
	return nil
}

func newOAuthHarness(t *testing.T, opts OAuth2Options, creds OAuth2Credentials) *oauthHarness {
	t.Helper()
	endpoint := exporttest.NewTokenEndpoint(t, testOAuthClientID)
	h := &oauthHarness{endpoint: endpoint, intake: exporttest.NewBearerIntake(t, endpoint),
		clock: &oauthClock{t: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}, logs: &bytes.Buffer{}, letters: &oauthLetters{}}
	endpoint.SetClock(h.clock.Now)
	opts.TokenURL, opts.ClientID = endpoint.URL(), testOAuthClientID
	auth, err := NewOAuth2Authenticator(OAuth2Config{Options: opts, Credentials: creds, Client: endpoint.Client(), Now: h.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	h.auth = auth
	logger := slog.New(slog.NewTextHandler(h.logs, nil))
	raw, err := NewWebhookSink(WebhookConfig{URL: h.intake.URL(), Authenticators: []Authenticator{auth}, Client: allowLoopback(t),
		Framing: FramingJSONArray, MaxAttempts: 1, Now: h.clock.Now, Logger: logger,
		Sleep: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	h.sink = Wrap(raw, PipelineConfig{Metrics: NewMetrics(), DeadLetters: h.letters, MaxPermanentAttempts: 1, Logger: logger})
	return h
}

func secretCreds(secret string) OAuth2Credentials {
	return OAuth2Credentials{Secret: func(context.Context) (SecretValue, error) { return NewSecretValue(secret), nil }}
}

// assertNoCredential searches the texts for every credential value.
func assertNoCredential(t *testing.T, where string, values []string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		for _, v := range values {
			if v != "" && strings.Contains(text, v) {
				t.Fatalf("%s carries a credential: %q", where, text)
			}
		}
	}
}

// A mock token endpoint and intake accept the batch; a token inside its
// lifetime is reused; at its expiry less the 60-second margin it is
// refreshed once.
func TestOAuth2TokenIsFetchedCachedAndRefreshedAtExpiry(t *testing.T) {
	h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientSecret, Scope: "https://monitor.azure.com//.default"}, secretCreds(testOAuthSecret))
	h.endpoint.RequireSecret(testOAuthSecret)
	h.endpoint.SetExpiresIn(600)
	ctx := context.Background()
	if err := h.sink.Send(ctx, testEvents(2, 1)); err != nil {
		t.Fatalf("send: %v", err)
	}
	h.clock.Add(8 * time.Minute)
	if err := h.sink.Send(ctx, testEvents(1, 3)); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if got := h.endpoint.Issued(); got != 1 {
		t.Fatalf("a token inside its lifetime was refreshed: %d issued", got)
	}
	// 600 s less the 60 s margin: at 9 minutes and 1 second it is stale.
	h.clock.Add(time.Minute + time.Second)
	if err := h.sink.Send(ctx, testEvents(1, 4)); err != nil {
		t.Fatalf("send after expiry: %v", err)
	}
	if got := h.endpoint.Issued(); got != 2 {
		t.Fatalf("the expired token was refreshed %d times, want once", got-1)
	}
	if h.intake.Refused() != 0 {
		t.Fatalf("the intake refused %d requests", h.intake.Refused())
	}
	tokens := h.endpoint.Tokens()
	seen := h.intake.SeenTokens()
	if seen[len(seen)-1] != tokens[1] {
		t.Fatal("the request after the refresh did not carry the new token")
	}
	for _, id := range []int{1, 2, 3, 4} {
		if h.intake.Delivered(testEvents(1, id)[0].EventID) != 1 {
			t.Fatalf("event %d not delivered once", id)
		}
	}
}

// A 401 to a token the cache believed valid: one refresh, one retry. A
// second 401 is ErrCredentialRefused, transient: nothing is dead-lettered.
func TestOAuth2RefreshesOnceOnA401AndThenRefusesTheCredential(t *testing.T) {
	h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientSecret}, secretCreds(testOAuthSecret))
	h.endpoint.RequireSecret(testOAuthSecret)
	ctx := context.Background()
	if err := h.sink.Send(ctx, testEvents(1, 1)); err != nil {
		t.Fatal(err)
	}
	h.intake.RevokeAll()
	if err := h.sink.Send(ctx, testEvents(1, 2)); err != nil {
		t.Fatalf("a revoked token was not refreshed and retried: %v", err)
	}
	if h.endpoint.Issued() != 2 || h.intake.Refused() != 1 {
		t.Fatalf("issued %d, refused %d; want one refresh after one 401", h.endpoint.Issued(), h.intake.Refused())
	}
	// Every token, the refreshed one too, is refused by the intake.
	h.intake.RefuseAll(true)
	refused, issued := h.intake.Refused(), h.endpoint.Issued()
	err := h.sink.Send(ctx, testEvents(1, 3))
	if !errors.Is(err, ErrCredentialRefused) {
		t.Fatalf("a second 401 = %v, want ErrCredentialRefused", err)
	}
	if h.intake.Refused()-refused != 2 || h.endpoint.Issued()-issued != 1 {
		t.Fatalf("refused %d and refreshed %d, want two 401s around one refresh", h.intake.Refused()-refused, h.endpoint.Issued()-issued)
	}
	var permanent *PermanentError
	if errors.As(err, &permanent) || len(h.letters.rows) != 0 {
		t.Fatalf("a refused credential was permanent or dead-lettered: %v", err)
	}
}

// A failed token request is ErrCredentialRefused, and no credential is in
// a log, an error or a dead letter: a failed token request, a refused
// intake and a transport failure.
func TestOAuth2NeverLeaksTheSecretTheAssertionOrTheToken(t *testing.T) {
	keyPEM, cert := testKeyPEM(t, false)
	key, err := parseClientKey(keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		opts  OAuth2Options
		creds OAuth2Credentials
		setup func(h *oauthHarness)
	}{
		{"client secret", OAuth2Options{ClientAuth: OAuth2ClientSecret}, secretCreds(testOAuthSecret),
			func(h *oauthHarness) { h.endpoint.RequireSecret(testOAuthSecret) }},
		{"certificate", OAuth2Options{ClientAuth: OAuth2ClientAssertionCert},
			OAuth2Credentials{Key: func(context.Context) (ClientKey, error) { return key, nil }},
			func(h *oauthHarness) { h.endpoint.RequireAssertion(cert) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOAuthHarness(t, tc.opts, tc.creds)
			tc.setup(h)
			ctx := context.Background()
			var texts []string
			// 1. A failed token request.
			h.endpoint.SetStatus(http.StatusUnauthorized)
			err := h.sink.Send(ctx, testEvents(1, 1))
			if !errors.Is(err, ErrCredentialRefused) {
				t.Fatalf("a refused token request = %v, want ErrCredentialRefused", err)
			}
			texts = append(texts, err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err))
			h.endpoint.SetStatus(0)
			h.clock.Add(refusedTokenHold + time.Second) // past the remembered refusal
			// 2. A refused intake (every token revoked, twice).
			if err := h.sink.Send(ctx, testEvents(1, 2)); err != nil {
				t.Fatal(err)
			}
			h.intake.RefuseAll(true)
			err = h.sink.Send(ctx, testEvents(1, 3))
			if err == nil {
				t.Fatal("the refused intake accepted the batch")
			}
			texts = append(texts, err.Error(), fmt.Sprintf("%+v", err))
			// 3. A transport failure.
			_ = h.intake.Stop(t) // the server's Close closed the listener already
			err = h.sink.Send(ctx, testEvents(1, 4))
			if err == nil {
				t.Fatal("a stopped intake accepted the batch")
			}
			texts = append(texts, err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%v %+v %#v %s", h.auth, h.auth, h.auth, h.auth.token), fmt.Sprintf("%+v", h.sink), h.logs.String())
			texts = append(texts, h.letters.rows...)
			values := append([]string{testOAuthSecret}, h.endpoint.Tokens()...)
			values = append(values, h.endpoint.Assertions()...)
			for _, a := range h.endpoint.Assertions() {
				// The signature part alone, too.
				if i := strings.LastIndexByte(a, '.'); i > 0 {
					values = append(values, a[i+1:])
				}
			}
			assertNoCredential(t, tc.name, values, texts...)
			if fmt.Sprint(key) != redacted || fmt.Sprintf("%#v", key) != redacted {
				t.Fatal("a client key prints its material")
			}
		})
	}
}

// A mock token endpoint that accepts only a signed client assertion
// issues a token, with a certificate (RSA and EC) and with a federated
// token file; the file is rewritten between two requests and the second
// assertion differs.
func TestOAuth2ClientAssertionWithACertificateAndAFederatedTokenFile(t *testing.T) {
	for _, ec := range []bool{false, true} {
		keyPEM, cert := testKeyPEM(t, ec)
		key, err := parseClientKey(keyPEM)
		if err != nil {
			t.Fatal(err)
		}
		h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientAssertionCert},
			OAuth2Credentials{Key: func(context.Context) (ClientKey, error) { return key, nil }})
		h.endpoint.RequireAssertion(cert)
		h.endpoint.SetExpiresIn(1)
		ctx := context.Background()
		for i := 1; i <= 2; i++ {
			if err := h.sink.Send(ctx, testEvents(1, i)); err != nil {
				t.Fatalf("ec=%v send %d: %v", ec, i, err)
			}
		}
		if a := h.endpoint.Assertions(); len(a) != 2 || a[0] == a[1] {
			t.Fatalf("ec=%v: assertions %d, want two distinct (a new jti each)", ec, len(a))
		}
		// A key whose certificate the endpoint does not hold is refused.
		otherPEM, _ := testKeyPEM(t, ec)
		other, _ := parseClientKey(otherPEM)
		h2 := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientAssertionCert},
			OAuth2Credentials{Key: func(context.Context) (ClientKey, error) { return other, nil }})
		h2.endpoint.RequireAssertion(cert)
		if err := h2.sink.Send(ctx, testEvents(1, 1)); !errors.Is(err, ErrCredentialRefused) {
			t.Fatalf("ec=%v: an assertion by another key = %v", ec, err)
		}
	}

	file := filepath.Join(t.TempDir(), "token")
	h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientAssertionFile, AssertionFile: file}, OAuth2Credentials{})
	h.endpoint.SetExpiresIn(1)
	ctx := context.Background()
	for i, token := range []string{"eyJhbGciOiJSUzI1NiJ9.first-workload-token.sig", "eyJhbGciOiJSUzI1NiJ9.second-workload-token.sig"} {
		h.endpoint.TrustFederatedToken(token)
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := h.sink.Send(ctx, testEvents(1, i+1)); err != nil {
			t.Fatalf("send %d: %v", i+1, err)
		}
	}
	a := h.endpoint.Assertions()
	if len(a) != 2 || a[0] == a[1] || !strings.Contains(a[1], "second") {
		t.Fatalf("the federated token file was not read again: %v", len(a))
	}
	// An untrusted token is refused.
	if err := os.WriteFile(file, []byte("eyJhbGciOiJSUzI1NiJ9.untrusted.sig"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.sink.Send(ctx, testEvents(1, 9)); !errors.Is(err, ErrCredentialRefused) {
		t.Fatalf("an untrusted federated token = %v", err)
	}
}

// Concurrent batches trigger one refresh.
func TestOAuth2ConcurrentBatchesShareOneRefresh(t *testing.T) {
	h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientSecret}, secretCreds(testOAuthSecret))
	h.endpoint.RequireSecret(testOAuthSecret)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- h.sink.Send(ctx, testEvents(1, 100+i))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := h.endpoint.Requests(); got != 1 {
		t.Fatalf("16 concurrent batches made %d token requests, want 1", got)
	}
}

// A token request the identity provider refuses (400, 401, 403) returns
// ErrCredentialRefused, is not retried within the Send and is answered from
// memory for refusedTokenHold, so a wrong secret does not reach the
// identity provider on every batch. An endpoint that is unreachable,
// overloaded (429, 5xx), redirects (never followed) or answers without a
// bearer token is a plain transient error, not a refused credential.
func TestOAuth2AFailedTokenRequestIsARefusedCredential(t *testing.T) {
	h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientSecret}, secretCreds("a-wrong-client-secret"))
	h.endpoint.RequireSecret(testOAuthSecret)
	if _, _, err := h.auth.fetch(context.Background()); !errors.Is(err, ErrCredentialRefused) {
		t.Fatalf("a wrong secret = %v", err)
	}
	for _, code := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
		h.endpoint.SetStatus(code)
		if _, _, err := h.auth.fetch(context.Background()); !errors.Is(err, ErrCredentialRefused) {
			t.Fatalf("a %d = %v", code, err)
		}
	}
	h.endpoint.SetStatus(0)

	// A refused credential through the sink: one token request per
	// refusedTokenHold, however many batches; MaxAttempts does not retry it.
	before := h.endpoint.Requests()
	for i := 0; i < 5; i++ {
		if err := h.sink.Send(context.Background(), testEvents(1, 10+i)); !errors.Is(err, ErrCredentialRefused) {
			t.Fatalf("batch %d = %v", i, err)
		}
	}
	if got := h.endpoint.Requests() - before; got != 1 {
		t.Fatalf("5 batches with a refused credential made %d token requests, want 1", got)
	}
	h.clock.Add(refusedTokenHold + time.Second)
	if err := h.sink.Send(context.Background(), testEvents(1, 20)); !errors.Is(err, ErrCredentialRefused) {
		t.Fatal(err)
	}
	if got := h.endpoint.Requests() - before; got != 2 {
		t.Fatalf("after the hold the token requests = %d, want 2", got)
	}

	for name, handler := range map[string]http.HandlerFunc{
		"no token": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"token_type":"Bearer"}`)) },
		"not json": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`<html>`)) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/token", http.StatusFound)
		},
		"503": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"429": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) },
	} {
		srv := newTLSServer(t, handler)
		auth, err := NewOAuth2Authenticator(OAuth2Config{Options: OAuth2Options{TokenURL: srv.URL + "/token", ClientID: testOAuthClientID,
			ClientAuth: OAuth2ClientSecret}, Credentials: secretCreds(testOAuthSecret), Client: noRedirect(srv.Client())})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := auth.fetch(context.Background()); err == nil || errors.Is(err, ErrCredentialRefused) {
			t.Fatalf("%s = %v, want a transient error that is not a refused credential", name, err)
		}
	}
	auth, err := NewOAuth2Authenticator(OAuth2Config{Options: OAuth2Options{TokenURL: "https://127.0.0.1:1/token", ClientID: testOAuthClientID,
		ClientAuth: OAuth2ClientSecret}, Credentials: secretCreds(testOAuthSecret), Client: allowLoopback(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.fetch(context.Background()); err == nil || errors.Is(err, ErrCredentialRefused) {
		t.Fatalf("an unreachable endpoint = %v", err)
	}
}

// The token endpoint is dialled through the guarded resolver: a
// private-address endpoint is refused by the sink's own guarded client.
func TestOAuth2TokenEndpointDialsThroughTheEgressGuard(t *testing.T) {
	endpoint := exporttest.NewTokenEndpoint(t, testOAuthClientID)
	client, err := guardedClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewOAuth2Authenticator(OAuth2Config{Options: OAuth2Options{TokenURL: endpoint.URL(), ClientID: testOAuthClientID,
		ClientAuth: OAuth2ClientSecret}, Credentials: secretCreds(testOAuthSecret), Client: client})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = auth.fetch(context.Background())
	// The guard's refusal, a transient error: the credential is not at fault.
	if errors.Is(err, ErrCredentialRefused) || !errors.Is(err, egress.ErrDestinationRefused) {
		t.Fatalf("a loopback token endpoint through the guard = %v, want the guard's refusal", err)
	}
	if endpoint.Requests() != 0 {
		t.Fatal("the guard let the token request through")
	}
}

// An administrator sink whose token host is not on the allowlist is
// refused at save and at send; a federated token file is refused on an
// administrator sink.
func TestOAuth2TokenHostMustPassTheAllowlistAtSaveAndAtSend(t *testing.T) {
	svc := newUnitSinkService(t, &SinkSecretSealer{}, true)
	options := map[string]any{OptionOAuth2TokenURL: "https://login.microsoftonline.example/tenant/oauth2/v2.0/token",
		OptionOAuth2ClientID: testOAuthClientID, OptionOAuth2ClientAuth: OAuth2ClientSecret}
	in := SinkInput{Name: "sentinel", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", AuthMode: AuthModeOAuth2,
		Framing: FramingJSONArray, Options: options,
		Secrets: map[string]SinkSecret{SecretOAuthClientSecret: NewSinkSecret([]byte(testOAuthSecret))}}
	_, err := svc.Create(context.Background(), in, SinkActor{UserID: objectids.UserIDFromTestNumber(7)})
	var refusal *SinkError
	if !errors.As(err, &refusal) || refusal.Code != SinkErrTargetNotAllowed || !strings.Contains(err.Error(), "token endpoint") {
		t.Fatalf("a token host off the list at save = %v", err)
	}
	assertNoCredential(t, "the refusal", []string{testOAuthSecret}, err.Error())

	file := maps2(options, OptionOAuth2ClientAuth, OAuth2ClientAssertionFile)
	file[OptionOAuth2AssertionFile] = "/var/run/secrets/tokens/elitea"
	def := SinkDefinition{Name: "sentinel", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", AuthMode: AuthModeOAuth2, Options: file}
	if err := checkDefinitionFor(SinkOriginAdministrator, &def); err == nil || !strings.Contains(err.Error(), "only an operator sink") {
		t.Fatalf("a federated token file on an administrator sink = %v", err)
	}
	def.Options = maps2(file, "", "")
	if err := checkDefinitionFor(SinkOriginOperator, &def); err != nil {
		t.Fatalf("a federated token file on an operator sink = %v", err)
	}

	// At send: the policy is read before every send, so a list that
	// admits the target but not the token host refuses the batch.
	policy := TargetPolicy{Targets: []AllowedTarget{{Host: "siem.acme.example"}}}
	checked := TargetCheckedSink{Sink: nopSink{}, Policy: func() TargetPolicy { return policy }, Target: TargetSink{
		Origin: SinkOriginAdministrator, Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", AuthMode: AuthModeOAuth2, Options: options}}
	if err := checked.Send(context.Background(), testEvents(1, 1)); !errors.Is(err, ErrTargetNotAllowed) {
		t.Fatalf("a token host off the list at send = %v", err)
	}
	policy.Targets = append(policy.Targets, AllowedTarget{Host: "login.microsoftonline.example"})
	if err := checked.Send(context.Background(), testEvents(1, 1)); err != nil {
		t.Fatalf("both hosts on the list: %v", err)
	}
}

// The definition rules of the mode.
func TestOAuth2DefinitionRules(t *testing.T) {
	base := map[string]any{OptionOAuth2TokenURL: "https://idp.acme.example/token", OptionOAuth2ClientID: testOAuthClientID,
		OptionOAuth2ClientAuth: OAuth2ClientSecret, OptionOAuth2SecretFile: "client-secret"}
	for name, tc := range map[string]struct {
		options map[string]any
		want    string
	}{
		"http token url":   {maps2(base, OptionOAuth2TokenURL, "http://idp.acme.example/token"), "https URL"},
		"query":            {maps2(base, OptionOAuth2TokenURL, "https://idp.acme.example/token?x=1"), "query"},
		"no client id":     {maps2(base, OptionOAuth2ClientID, ""), "clientId"},
		"no client auth":   {maps2(base, OptionOAuth2ClientAuth, "magic"), "clientAuth"},
		"relative file":    {maps2(maps2(base, OptionOAuth2ClientAuth, OAuth2ClientAssertionFile), OptionOAuth2AssertionFile, "token"), "absolute"},
		"file without it":  {maps2(base, OptionOAuth2AssertionFile, "/var/run/token"), "applies only"},
		"wrong secret key": {maps2(maps2(base, OptionOAuth2ClientAuth, OAuth2ClientAssertionCert), "", ""), "clientSecretFile is not read"},
	} {
		def := SinkDefinition{Name: "s", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", AuthMode: AuthModeOAuth2, Options: tc.options}
		if err := checkDefinition(&def); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	def := SinkDefinition{Name: "s", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", AuthMode: AuthModeHMAC,
		Options: map[string]any{OptionOAuth2ClientID: "x", OptionKeysFile: "k"}}
	if err := checkDefinition(&def); err == nil || !strings.Contains(err.Error(), "authMode oauth2_client_credentials only") {
		t.Fatalf("an OAuth2 option on hmac: %v", err)
	}
	def = SinkDefinition{Name: "s", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", AuthMode: AuthModeOAuth2, Options: maps2(base, "", "")}
	if err := checkDefinition(&def); err != nil {
		t.Fatalf("a valid definition: %v", err)
	}
	if err := requireSecretFiles(SinkDefinition{Type: SinkTypeWebhook, AuthMode: AuthModeOAuth2,
		Options: maps2(maps2(base, OptionOAuth2SecretFile, nil), "", "")}); err == nil {
		t.Fatal("a client_secret operator sink without clientSecretFile passed")
	}
}

// The token expiry: the margin, a string expires_in, and none.
func TestOAuth2TokenExpiry(t *testing.T) {
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	for raw, want := range map[string]time.Time{
		`3600`: at.Add(59 * time.Minute), `"3600"`: at.Add(59 * time.Minute), ``: at, `0`: at, `"x"`: at,
		`3599.9`: at.Add(58*time.Minute + 59*time.Second), `"3600.0"`: at.Add(59 * time.Minute), `0.5`: at, `NaN`: at,
	} {
		if got := tokenExpiry(at, []byte(raw)); !got.Equal(want) {
			t.Errorf("expires_in %s: %s, want %s", raw, got, want)
		}
	}
}

// The sealed secrets of the mode are checked at save and pinned by
// fingerprint.
func TestOAuth2SealedSecretsAndCredentials(t *testing.T) {
	keyPEM, cert := testKeyPEM(t, true)
	if err := parseSealedSecret(SecretOAuthClientKey, keyPEM); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{SecretOAuthClientSecret: []byte("short"), SecretOAuthClientKey: []byte("not pem")} {
		err := parseSealedSecret(name, raw)
		if err == nil || strings.Contains(err.Error(), string(raw)) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	certOnly := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := parseSealedSecret(SecretOAuthClientKey, certOnly); err == nil {
		t.Fatal("a certificate without its key passed")
	}
	def := SinkDefinition{Type: SinkTypeWebhook, AuthMode: AuthModeOAuth2, Options: map[string]any{OptionOAuth2ClientAuth: OAuth2ClientSecret}}
	got := sinkCredentials(def, map[string][]byte{SecretOAuthClientSecret: []byte(testOAuthSecret), SecretOAuthClientKey: keyPEM})
	if len(got) != 1 || string(got[0]) != testOAuthSecret {
		t.Fatalf("client_secret credentials %d", len(got))
	}
	if !slices2(requiredSealedSecretNames(def), SecretOAuthClientSecret) || !sealedSecretUnread(def, SecretOAuthClientKey) {
		t.Fatal("client_secret reads the wrong sealed secrets")
	}
	def.Options[OptionOAuth2ClientAuth] = OAuth2ClientAssertionCert
	got = sinkCredentials(def, map[string][]byte{SecretOAuthClientKey: keyPEM})
	if len(got) != 1 || !bytes.Equal(got[0], cert.Raw) {
		t.Fatal("the certificate is not the credential of client_assertion_certificate")
	}
}

func maps2(in map[string]any, key string, value any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	if key != "" {
		if value == nil {
			delete(out, key)
		} else {
			out[key] = value
		}
	}
	return out
}

func slices2(list []string, want ...string) bool {
	if len(list) != len(want) {
		return false
	}
	for i := range list {
		if list[i] != want[i] {
			return false
		}
	}
	return true
}

type nopSink struct{}

func (nopSink) Name() string                        { return "nop" }
func (nopSink) Send(context.Context, []Event) error { return nil }

func newTLSServer(t *testing.T, h http.Handler) *tlsTestServer {
	t.Helper()
	srv := httptestNewTLS(h)
	t.Cleanup(srv.Close)
	return srv
}

func noRedirect(c *http.Client) *http.Client {
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

type tlsTestServer = httptest.Server

func httptestNewTLS(h http.Handler) *httptest.Server { return httptest.NewTLSServer(h) }

// The pipeline over an OAuth2 sink (E4.16): an identity provider that is
// down (5xx) is an outage, so the sink is not paused; one that refuses the
// client (401) refuses the credential, so the sink pauses.
func TestAnIdentityProviderOutageDoesNotPauseTheSinkAndARefusalDoes(t *testing.T) {
	for _, c := range []struct {
		status int
		want   FailureClass
	}{
		{http.StatusServiceUnavailable, FailureTransient},
		{http.StatusInternalServerError, FailureTransient},
		{http.StatusUnauthorized, FailureCredentialRefused},
	} {
		h := newOAuthHarness(t, OAuth2Options{ClientAuth: OAuth2ClientSecret}, secretCreds(testOAuthSecret))
		h.endpoint.RequireSecret(testOAuthSecret)
		h.endpoint.SetStatus(c.status)
		health := &observedHealth{}
		raw := h.sink.(*pipeline).inner
		sink := Wrap(raw, PipelineConfig{Health: health, DeadLetters: h.letters, Now: h.clock.Now})
		err := sink.Send(context.Background(), testEvents(1, 1))
		if got := ClassifyFailure(err); got != c.want {
			t.Fatalf("identity provider %d: class %s (%v), want %s", c.status, got, err, c.want)
		}
		if len(health.classes) != 1 || health.classes[0] != c.want {
			t.Fatalf("identity provider %d: observed %v, want %s", c.status, health.classes, c.want)
		}
		if h.intake.Requests() != 0 {
			t.Fatalf("identity provider %d: the intake got %d requests without a token", c.status, h.intake.Requests())
		}
	}
}
