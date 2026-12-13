package exporttest

// A mock OAuth2 token endpoint (ADR-0058 E4.14, issue 2401): the client
// credentials grant of RFC 6749 section 4.4, with a client secret or a
// signed client assertion (RFC 7523). It serves over HTTPS on loopback, as
// a real token endpoint does; Client trusts its certificate.

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TokenEndpoint is a mock OAuth2 token endpoint.
type TokenEndpoint struct {
	srv *httptest.Server

	mu sync.Mutex
	// clientID is the only client it serves.
	clientID string
	// secret, when set, is the client secret it requires.
	secret string
	// cert, when set, is the certificate whose key must sign the
	// assertion; requireAssertion refuses a secret.
	cert *x509.Certificate
	// fileToken, when set, is the federated token it accepts as the
	// assertion (a workload token it trusts); checked exactly.
	fileTokens map[string]bool
	expiresIn  int
	status     int
	issued     int
	requests   int
	jtis       map[string]bool
	assertions []string
	tokens     []string
	now        func() time.Time
}

// NewTokenEndpoint starts a mock token endpoint for clientID.
func NewTokenEndpoint(t *testing.T, clientID string) *TokenEndpoint {
	t.Helper()
	e := &TokenEndpoint{clientID: clientID, expiresIn: 3600, jtis: map[string]bool{}, fileTokens: map[string]bool{}, now: time.Now}
	e.srv = httptest.NewTLSServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)
	return e
}

// URL is the token endpoint URL.
func (e *TokenEndpoint) URL() string { return e.srv.URL + "/oauth2/v2.0/token" }

// Client is an HTTP client that trusts the endpoint's certificate.
func (e *TokenEndpoint) Client() *http.Client { return e.srv.Client() }

// Certificate is the endpoint's TLS certificate.
func (e *TokenEndpoint) Certificate() *x509.Certificate { return e.srv.Certificate() }

// RequireSecret makes the endpoint accept only this client secret.
func (e *TokenEndpoint) RequireSecret(secret string) { e.mu.Lock(); e.secret = secret; e.mu.Unlock() }

// RequireAssertion makes the endpoint accept only an assertion signed by
// the key of cert.
func (e *TokenEndpoint) RequireAssertion(cert *x509.Certificate) {
	e.mu.Lock()
	e.cert = cert
	e.mu.Unlock()
}

// TrustFederatedToken makes the endpoint accept token as an assertion.
func (e *TokenEndpoint) TrustFederatedToken(token string) {
	e.mu.Lock()
	e.fileTokens[token] = true
	e.mu.Unlock()
}

// SetExpiresIn sets the expires_in of the next tokens.
func (e *TokenEndpoint) SetExpiresIn(secs int) { e.mu.Lock(); e.expiresIn = secs; e.mu.Unlock() }

// SetStatus makes every answer this status (0: normal).
func (e *TokenEndpoint) SetStatus(code int) { e.mu.Lock(); e.status = code; e.mu.Unlock() }

// SetClock sets the clock that checks an assertion's exp.
func (e *TokenEndpoint) SetClock(now func() time.Time) { e.mu.Lock(); e.now = now; e.mu.Unlock() }

// Issued is how many tokens it issued.
func (e *TokenEndpoint) Issued() int { e.mu.Lock(); defer e.mu.Unlock(); return e.issued }

// Requests is how many token requests it got.
func (e *TokenEndpoint) Requests() int { e.mu.Lock(); defer e.mu.Unlock(); return e.requests }

// Tokens are the tokens it issued, in order.
func (e *TokenEndpoint) Tokens() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.tokens...)
}

// Assertions are the client assertions it accepted, in order.
func (e *TokenEndpoint) Assertions() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.assertions...)
}

func (e *TokenEndpoint) serve(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.requests++
	if r.Method != http.MethodPost || r.ParseForm() != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if e.status != 0 {
		tokenError(w, e.status, "temporarily_unavailable")
		return
	}
	if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != e.clientID {
		tokenError(w, http.StatusBadRequest, "invalid_client")
		return
	}
	if !e.authenticated(r) {
		tokenError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	e.issued++
	token := fmt.Sprintf("mock-access-token-%04d-%s", e.issued, strings.Repeat("x", 16))
	e.tokens = append(e.tokens, token)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": e.expiresIn})
}

func (e *TokenEndpoint) authenticated(r *http.Request) bool {
	assertion := r.PostForm.Get("client_assertion")
	if e.secret != "" {
		got := r.PostForm.Get("client_secret")
		return assertion == "" && subtle.ConstantTimeCompare([]byte(got), []byte(e.secret)) == 1
	}
	if r.PostForm.Get("client_secret") != "" || r.PostForm.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
		return false
	}
	if e.fileTokens[assertion] {
		e.assertions = append(e.assertions, assertion)
		return true
	}
	if e.cert == nil || !e.verifyAssertion(assertion) {
		return false
	}
	e.assertions = append(e.assertions, assertion)
	return true
}

// verifyAssertion checks the JWT: the signature by the certificate's key,
// the x5t#S256 thumbprint, iss = sub = client id, aud = the endpoint URL,
// an exp in the future and at most 10 minutes away, and a jti never seen.
func (e *TokenEndpoint) verifyAssertion(jwt string) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	var header struct {
		Alg string `json:"alg"`
		X5t string `json:"x5t#S256"`
	}
	var claims struct {
		Iss string `json:"iss"`
		Sub string `json:"sub"`
		Aud string `json:"aud"`
		Jti string `json:"jti"`
		Exp int64  `json:"exp"`
	}
	if !decodePart(parts[0], &header) || !decodePart(parts[1], &claims) {
		return false
	}
	thumb := sha256.Sum256(e.cert.Raw)
	if header.X5t != base64.RawURLEncoding.EncodeToString(thumb[:]) {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	switch pub := e.cert.PublicKey.(type) {
	case *rsa.PublicKey:
		if header.Alg != "RS256" || rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig) != nil {
			return false
		}
	case *ecdsa.PublicKey:
		if header.Alg != "ES256" || len(sig) != 64 ||
			!ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			return false
		}
	default:
		return false
	}
	now := e.now()
	exp := time.Unix(claims.Exp, 0)
	if claims.Iss != e.clientID || claims.Sub != e.clientID || claims.Aud != e.URL() || claims.Jti == "" ||
		e.jtis[claims.Jti] || !exp.After(now) || exp.Sub(now) > 10*time.Minute {
		return false
	}
	e.jtis[claims.Jti] = true
	return true
}

func decodePart(part string, v any) bool {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	return err == nil && json.Unmarshal(raw, v) == nil
}

func tokenError(w http.ResponseWriter, code int, kind string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": kind})
}

// BearerIntake is a webhook intake that accepts a request only with a
// bearer token its endpoint issued and that it has not revoked.
type BearerIntake struct {
	*WebhookReceiver
	endpoint *TokenEndpoint
	mu       sync.Mutex
	revoked  map[string]bool
	all      bool
	refused  int
	seen     []string
}

// NewBearerIntake starts an intake that accepts the endpoint's tokens.
func NewBearerIntake(t *testing.T, endpoint *TokenEndpoint) *BearerIntake {
	t.Helper()
	b := &BearerIntake{endpoint: endpoint, revoked: map[string]bool{}}
	b.WebhookReceiver = &WebhookReceiver{keys: map[string][]byte{}, now: time.Now, refuse: map[string]int{}, unsigned: true}
	b.s = start(t, http.HandlerFunc(b.serve))
	return b
}

// Restart brings the intake back on a fresh loopback listener, still
// checking the bearer token; the received set is kept. The URL changes.
// (The promoted WebhookReceiver.Restart would serve without the check.)
func (b *BearerIntake) Restart(t *testing.T) { b.s.Restart(t, http.HandlerFunc(b.serve)) }

// Revoke makes token invalid at the intake (it answers 401), as an
// identity provider that rotated its signing key would.
func (b *BearerIntake) Revoke(token string) { b.mu.Lock(); b.revoked[token] = true; b.mu.Unlock() }

// RevokeAll revokes every token issued so far.
func (b *BearerIntake) RevokeAll() {
	for _, tok := range b.endpoint.Tokens() {
		b.Revoke(tok)
	}
}

// RefuseAll makes the intake answer 401 to every token, issued later or
// not (a credential the intake no longer accepts), until called with
// false.
func (b *BearerIntake) RefuseAll(on bool) { b.mu.Lock(); b.all = on; b.mu.Unlock() }

// Refused is how many requests it answered 401.
func (b *BearerIntake) Refused() int { b.mu.Lock(); defer b.mu.Unlock(); return b.refused }

// SeenTokens are the bearer tokens of every request, in order.
func (b *BearerIntake) SeenTokens() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.seen...)
}

func (b *BearerIntake) serve(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	issued := ok && slices.Contains(b.endpoint.Tokens(), token)
	b.mu.Lock()
	b.seen = append(b.seen, token)
	if !issued || b.revoked[token] || b.all {
		b.refused++
		b.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	b.mu.Unlock()
	b.ServeHTTP(w, r)
}

// ClientCertificate is a fresh P-256 key and its self-signed client
// certificate, as one PEM document (the key, then the certificate: the
// form of a clientKeyFile), and the certificate a TokenEndpoint is told to
// trust with RequireAssertion.
func ClientCertificate(t *testing.T) (string, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "elitea-audit-export"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	_ = pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	return b.String(), cert
}
