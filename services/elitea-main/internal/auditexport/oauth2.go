package auditexport

// OAuth2 client credentials for the webhook (ADR-0058 section 6 "Sink
// types, formats and authentication", story E4.14, issue 2401).
//
// A webhook sink of auth mode oauth2_client_credentials sends each request
// with "Authorization: Bearer <token>", the token got from the record's
// token endpoint with the client credentials grant (RFC 6749 section
// 4.4). The client authenticates in one of three ways (options.clientAuth):
//
//   - client_secret: a sealed client secret (oauth_client_secret), or the
//     mounted file clientSecretFile of an operator sink;
//   - client_assertion_certificate: a JWT the sink signs with a private
//     key whose certificate the identity provider holds (RFC 7523, RS256 or
//     ES256, the certificate named by its x5t#S256 thumbprint). The key and
//     the certificate are one PEM document: sealed (oauth_client_key) or the
//     mounted file clientKeyFile;
//   - client_assertion_file: a federated workload token read from a file
//     on the pod at every token request (a projected service account token
//     that the identity provider trusts). An operator sink only: an
//     administrator who could name a path could send any file of the pod
//     to a token endpoint.
//
// The token is cached per sink until its expiry less a minute. Concurrent
// batches share one refresh. An intake that answers 401 with a token the
// cache believed valid gets one refresh and one retry; a second 401, and a
// token request the identity provider refuses (400, 401, 403), is
// ErrCredentialRefused (the pause is E4.16), not retried within the Send,
// and remembered for refusedTokenHold so the next batches do not ask the
// identity provider again. An endpoint that cannot be reached or is
// overloaded is a plain transient error.
// The token endpoint is dialled through the sink's guarded client, never
// following a redirect, and for an administrator sink its host must pass
// the target allowlist as the target does, at save and before every send
// (TargetPolicy.Check). The secret, the key, the assertion
// and the token are never logged or returned: they are SecretValues, and
// every error is scrubbed of them.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// AuthModeOAuth2 is the OAuth2 client credentials mode of the webhook.
const AuthModeOAuth2 = "oauth2_client_credentials"

// The client authentications of the OAuth2 mode (options.clientAuth).
const (
	OAuth2ClientSecret          = "client_secret"
	OAuth2ClientAssertionCert   = "client_assertion_certificate"
	OAuth2ClientAssertionFile   = "client_assertion_file"
	oauth2AssertionType         = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	oauth2TokenSafetyMargin     = time.Minute
	oauth2AssertionLifetime     = 5 * time.Minute
	maxOAuth2TokenBytes         = 16 << 10
	maxOAuth2AssertionFileBytes = 64 << 10
	maxOAuth2KeyBytes           = 64 << 10
	maxOAuth2ClientIDLength     = 256
	maxOAuth2ScopeLength        = 1024
)

// The options of the OAuth2 mode. tokenUrl, clientId, scope and
// clientAuth are non-secret; clientSecretFile and clientKeyFile name files
// of the mounted Secret (an operator sink); clientAssertionFile is an
// absolute path on the pod (an operator sink).
const (
	OptionOAuth2TokenURL      = "tokenUrl"
	OptionOAuth2ClientID      = "clientId"
	OptionOAuth2Scope         = "scope"
	OptionOAuth2ClientAuth    = "clientAuth"
	OptionOAuth2AssertionFile = "clientAssertionFile"
	OptionOAuth2SecretFile    = "clientSecretFile"
	OptionOAuth2KeyFile       = "clientKeyFile"
)

// The sealed secrets of the OAuth2 mode.
const (
	// SecretOAuthClientSecret is the client secret, as text.
	SecretOAuthClientSecret = "oauth_client_secret"
	// SecretOAuthClientKey is the PEM private key and its certificate.
	SecretOAuthClientKey = "oauth_client_key"
)

// oauth2OptionKeys are the options only the OAuth2 mode reads.
var oauth2OptionKeys = []string{OptionOAuth2TokenURL, OptionOAuth2ClientID, OptionOAuth2Scope, OptionOAuth2ClientAuth, OptionOAuth2AssertionFile}

// oauth2ClientAuths lists the client authentications.
var oauth2ClientAuths = []string{OAuth2ClientSecret, OAuth2ClientAssertionCert, OAuth2ClientAssertionFile}

// oauth2SecretFiles and oauth2SealedSecrets are what each client
// authentication reads.
var (
	oauth2SecretFiles = map[string][]string{
		OAuth2ClientSecret:        {OptionOAuth2SecretFile},
		OAuth2ClientAssertionCert: {OptionOAuth2KeyFile},
		OAuth2ClientAssertionFile: nil,
	}
	oauth2SealedSecrets = map[string][]string{
		OAuth2ClientSecret:        {SecretOAuthClientSecret},
		OAuth2ClientAssertionCert: {SecretOAuthClientKey},
		OAuth2ClientAssertionFile: nil,
	}
)

// OAuth2Options are the parsed options of the OAuth2 mode.
type OAuth2Options struct {
	TokenURL      string
	ClientID      string
	Scope         string
	ClientAuth    string
	AssertionFile string
}

// checkAuthOptions checks the options of def's auth mode, and refuses
// them on another mode.
func checkAuthOptions(origin string, def *SinkDefinition) error {
	if def.AuthMode != AuthModeOAuth2 {
		for _, key := range oauth2OptionKeys {
			if _, present := def.Options[key]; present {
				return definitionError("options.%s is an option of authMode %s only", key, AuthModeOAuth2)
			}
		}
		return nil
	}
	opts, err := oauth2Options(def.Options)
	if err != nil {
		return err
	}
	if opts.ClientAuth == OAuth2ClientAssertionFile && origin != SinkOriginOperator {
		return definitionError("options.%s %s reads a file on the pod, which only an operator sink may do; use %s or %s", OptionOAuth2ClientAuth, OAuth2ClientAssertionFile, OAuth2ClientSecret, OAuth2ClientAssertionCert)
	}
	return nil
}

// oauth2Options parses and checks the options of the OAuth2 mode. Errors
// name the option, never its value.
func oauth2Options(options map[string]any) (OAuth2Options, error) {
	var out OAuth2Options
	tokenURL := optionString(options, OptionOAuth2TokenURL)
	if err := checkTokenURL(tokenURL); err != nil {
		return OAuth2Options{}, err
	}
	out.TokenURL = tokenURL
	out.ClientID = optionString(options, OptionOAuth2ClientID)
	if out.ClientID == "" || len(out.ClientID) > maxOAuth2ClientIDLength || !validFieldValue(out.ClientID) {
		return OAuth2Options{}, definitionError("options.%s is required for authMode %s: 1 to %d printable characters", OptionOAuth2ClientID, AuthModeOAuth2, maxOAuth2ClientIDLength)
	}
	if raw, present := options[OptionOAuth2Scope]; present {
		s, ok := raw.(string)
		if !ok || s == "" || len(s) > maxOAuth2ScopeLength || !validFieldValue(s) {
			return OAuth2Options{}, definitionError("options.%s must be 1 to %d printable characters", OptionOAuth2Scope, maxOAuth2ScopeLength)
		}
		out.Scope = s
	}
	out.ClientAuth = optionString(options, OptionOAuth2ClientAuth)
	switch out.ClientAuth {
	case OAuth2ClientSecret, OAuth2ClientAssertionCert, OAuth2ClientAssertionFile:
	default:
		return OAuth2Options{}, definitionError("options.%s is required for authMode %s: %s, %s or %s", OptionOAuth2ClientAuth, AuthModeOAuth2, OAuth2ClientSecret, OAuth2ClientAssertionCert, OAuth2ClientAssertionFile)
	}
	raw, present := options[OptionOAuth2AssertionFile]
	if out.ClientAuth != OAuth2ClientAssertionFile {
		if present {
			return OAuth2Options{}, definitionError("options.%s applies only with options.%s %s", OptionOAuth2AssertionFile, OptionOAuth2ClientAuth, OAuth2ClientAssertionFile)
		}
		return out, nil
	}
	path, _ := raw.(string)
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > 1024 {
		return OAuth2Options{}, definitionError("options.%s is required with options.%s %s: an absolute, clean path on the pod (for example a projected service account token)", OptionOAuth2AssertionFile, OptionOAuth2ClientAuth, OAuth2ClientAssertionFile)
	}
	out.AssertionFile = path
	return out, nil
}

// checkTokenURL refuses a token endpoint that is not https or that carries
// credentials, a query or a fragment.
func checkTokenURL(raw string) error {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return definitionError("options.%s is required for authMode %s: an https URL without credentials", OptionOAuth2TokenURL, AuthModeOAuth2)
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "?") || strings.Contains(raw, "#") {
		return definitionError("options.%s must not carry a query string or fragment", OptionOAuth2TokenURL)
	}
	if len(raw) > maxTargetLength {
		return definitionError("options.%s is longer than %d characters", OptionOAuth2TokenURL, maxTargetLength)
	}
	return nil
}

// tokenHost is the host of def's token endpoint, "" when it has none.
func tokenHost(typ, authMode string, options map[string]any) (string, error) {
	if typ != SinkTypeWebhook || authMode != AuthModeOAuth2 {
		return "", nil
	}
	return targetHost(typ, optionString(options, OptionOAuth2TokenURL))
}

// ErrInvalidOAuth2Credential is the base of every refusal of a client
// secret or key document. Its texts never hold a value.
var ErrInvalidOAuth2Credential = errors.New("invalid OAuth2 client credential")

// parseOAuthClientSecret checks a client secret: 8 to 4096 bytes of
// printable text, surrounding white space trimmed.
func parseOAuthClientSecret(raw []byte) (SecretValue, error) {
	secret := strings.TrimSpace(string(raw))
	if len(secret) < minStaticHeaderValue || len(secret) > maxHECTokenBytes {
		return SecretValue{}, fmt.Errorf("%w: the client secret must be %d to %d bytes", ErrInvalidOAuth2Credential, minStaticHeaderValue, maxHECTokenBytes)
	}
	for i := 0; i < len(secret); i++ {
		if c := secret[i]; c < 0x20 || c == 0x7f {
			return SecretValue{}, fmt.Errorf("%w: the client secret holds a control character", ErrInvalidOAuth2Credential)
		}
	}
	return NewSecretValue(secret), nil
}

// ClientKey is a private key and its certificate, for client assertions
// and TLS client certificates. It never prints its key.
type ClientKey struct {
	signer crypto.Signer
	cert   *x509.Certificate
	der    [][]byte
}

// String implements fmt.Stringer: the key never prints.
func (ClientKey) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (ClientKey) GoString() string { return redacted }

// parseClientKey reads one PEM document holding a private key (PKCS #8,
// PKCS #1 RSA or SEC 1 EC) and its certificate, then any intermediate
// certificates, for a client assertion: the key is RSA of at least 2048
// bits or ECDSA P-256 (RS256, ES256), and the first certificate's public
// key is the key's. Errors never hold key material.
func parseClientKey(raw []byte) (ClientKey, error) { return parseKeyDocument(raw, assertionKey) }

// parseTLSClientKey parses the PEM key and certificate a TLS client
// presents (the syslog client certificate): any key crypto/tls signs with
// (RSA of 2048 bits or more, ECDSA P-256, P-384 or P-521, Ed25519).
func parseTLSClientKey(raw []byte) (ClientKey, error) { return parseKeyDocument(raw, tlsKey) }

// parseKeyDocument parses a PEM private key and its certificate; check
// admits the key for its use.
func parseKeyDocument(raw []byte, check func(any) (crypto.Signer, error)) (ClientKey, error) {
	if len(raw) == 0 || len(raw) > maxOAuth2KeyBytes {
		return ClientKey{}, fmt.Errorf("%w: the key document must be 1 to %d bytes of PEM", ErrInvalidOAuth2Credential, maxOAuth2KeyBytes)
	}
	var out ClientKey
	rest := raw
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		switch block.Type {
		case "CERTIFICATE":
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return ClientKey{}, fmt.Errorf("%w: a certificate does not parse", ErrInvalidOAuth2Credential)
			}
			if out.cert == nil {
				out.cert = cert
			}
			out.der = append(out.der, block.Bytes)
		case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY":
			if out.signer != nil {
				return ClientKey{}, fmt.Errorf("%w: the document holds more than one private key", ErrInvalidOAuth2Credential)
			}
			signer, err := parsePrivateKey(block, check)
			if err != nil {
				return ClientKey{}, err
			}
			out.signer = signer
		default:
			return ClientKey{}, fmt.Errorf("%w: a PEM block is neither a private key nor a certificate", ErrInvalidOAuth2Credential)
		}
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		return ClientKey{}, fmt.Errorf("%w: the document holds text that is not PEM", ErrInvalidOAuth2Credential)
	}
	if out.signer == nil || out.cert == nil {
		return ClientKey{}, fmt.Errorf("%w: the document must hold the private key and its certificate", ErrInvalidOAuth2Credential)
	}
	pub, ok := out.signer.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(out.cert.PublicKey) {
		return ClientKey{}, fmt.Errorf("%w: the certificate is not the private key's", ErrInvalidOAuth2Credential)
	}
	return out, nil
}

func parsePrivateKey(block *pem.Block, check func(any) (crypto.Signer, error)) (crypto.Signer, error) {
	var (
		key any
		err error
	)
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: the private key does not parse", ErrInvalidOAuth2Credential)
	}
	return check(key)
}

// assertionKey admits a key that signs an RS256 or ES256 client assertion:
// RSA of 2048 bits or more, or ECDSA P-256.
func assertionKey(key any) (crypto.Signer, error) {
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if k.N.BitLen() < 2048 {
			return nil, fmt.Errorf("%w: an RSA key must have at least 2048 bits", ErrInvalidOAuth2Credential)
		}
		return k, nil
	case *ecdsa.PrivateKey:
		if k.Curve != elliptic.P256() {
			return nil, fmt.Errorf("%w: an EC key must be on P-256", ErrInvalidOAuth2Credential)
		}
		return k, nil
	default:
		return nil, fmt.Errorf("%w: the key must be RSA or ECDSA P-256", ErrInvalidOAuth2Credential)
	}
}

// tlsKey admits a key a TLS 1.2 or 1.3 client signs with: RSA of 2048
// bits or more, ECDSA on P-256, P-384 or P-521, or Ed25519.
func tlsKey(key any) (crypto.Signer, error) {
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if k.N.BitLen() < 2048 {
			return nil, fmt.Errorf("%w: an RSA key must have at least 2048 bits", ErrInvalidOAuth2Credential)
		}
		return k, nil
	case *ecdsa.PrivateKey:
		switch k.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return k, nil
		}
		return nil, fmt.Errorf("%w: an EC key must be on P-256, P-384 or P-521", ErrInvalidOAuth2Credential)
	case ed25519.PrivateKey:
		return k, nil
	default:
		return nil, fmt.Errorf("%w: the key must be RSA, ECDSA or Ed25519", ErrInvalidOAuth2Credential)
	}
}

// signAssertion signs a client assertion (RFC 7523 section 3): iss and sub
// the client id, aud the token endpoint, a unique jti, and an exp at most
// five minutes away. The header names the certificate by x5t#S256.
func (k ClientKey) signAssertion(clientID, tokenURL string, now time.Time) (SecretValue, error) {
	alg := "RS256"
	if _, ok := k.signer.(*ecdsa.PrivateKey); ok {
		alg = "ES256"
	}
	thumb := sha256.Sum256(k.cert.Raw)
	header, err := json.Marshal(map[string]string{"alg": alg, "typ": "JWT", "x5t#S256": base64.RawURLEncoding.EncodeToString(thumb[:])})
	if err != nil {
		return SecretValue{}, err
	}
	var jti [16]byte
	if _, err := rand.Read(jti[:]); err != nil {
		return SecretValue{}, fmt.Errorf("make the assertion id: %w", err)
	}
	claims, err := json.Marshal(map[string]any{
		"iss": clientID, "sub": clientID, "aud": tokenURL, "jti": hex.EncodeToString(jti[:]),
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(oauth2AssertionLifetime).Unix(),
	})
	if err != nil {
		return SecretValue{}, err
	}
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	switch key := k.signer.(type) {
	case *ecdsa.PrivateKey:
		r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
		if err != nil {
			return SecretValue{}, fmt.Errorf("sign the client assertion: %w", err)
		}
		sig = make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
	default:
		sig, err = k.signer.Sign(rand.Reader, digest[:], crypto.SHA256)
		if err != nil {
			return SecretValue{}, fmt.Errorf("sign the client assertion: %w", err)
		}
	}
	return NewSecretValue(input + "." + base64.RawURLEncoding.EncodeToString(sig)), nil
}

// OAuth2Credentials are the client credential sources of the OAuth2
// mode: one is set, the one options.clientAuth names.
type OAuth2Credentials struct {
	// Secret returns the client secret (client_secret).
	Secret func(ctx context.Context) (SecretValue, error)
	// Key returns the private key and certificate
	// (client_assertion_certificate).
	Key func(ctx context.Context) (ClientKey, error)
}

// OAuth2Config configures an OAuth2Authenticator.
type OAuth2Config struct {
	Options     OAuth2Options
	Credentials OAuth2Credentials
	// Client dials the token endpoint: the sink's guarded client, which
	// follows no redirect.
	Client *http.Client
	Now    func() time.Time
}

// OAuth2Authenticator sets "Authorization: Bearer <token>" from a cached
// client credentials token.
type OAuth2Authenticator struct {
	cfg   OAuth2Config
	group singleflight.Group

	mu     sync.Mutex
	token  SecretValue
	expiry time.Time
	// refused, until refusedUntil, is the last refused token request: a
	// wrong credential is not sent to the identity provider again within
	// refusedTokenHold (an account lockout or a rate limit there).
	refused      error
	refusedUntil time.Time
}

// refusedTokenHold is how long a refused token request is answered from
// memory.
const refusedTokenHold = 30 * time.Second

// NewOAuth2Authenticator checks the configuration.
func NewOAuth2Authenticator(cfg OAuth2Config) (*OAuth2Authenticator, error) {
	if cfg.Client == nil {
		return nil, errors.New("oauth2: the token endpoint needs an HTTP client (built on the egress guard)")
	}
	switch cfg.Options.ClientAuth {
	case OAuth2ClientSecret:
		if cfg.Credentials.Secret == nil {
			return nil, errors.New("oauth2: client_secret needs a client secret")
		}
	case OAuth2ClientAssertionCert:
		if cfg.Credentials.Key == nil {
			return nil, errors.New("oauth2: client_assertion_certificate needs a key and certificate")
		}
	case OAuth2ClientAssertionFile:
		if cfg.Options.AssertionFile == "" {
			return nil, errors.New("oauth2: client_assertion_file needs a file")
		}
	default:
		return nil, fmt.Errorf("oauth2: the client authentication must be one of %s", strings.Join(oauth2ClientAuths, ", "))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &OAuth2Authenticator{cfg: cfg}, nil
}

// String implements fmt.Stringer: the authenticator prints its client
// id and token endpoint, never its credential or its cached token (fmt
// walks a struct's fields without their own formatters).
func (a *OAuth2Authenticator) String() string {
	return fmt.Sprintf("oauth2(%s at %s, %s)", a.cfg.Options.ClientID, a.cfg.Options.TokenURL, a.cfg.Options.ClientAuth)
}

// GoString implements fmt.GoStringer.
func (a *OAuth2Authenticator) GoString() string { return a.String() }

// Format implements fmt.Formatter, for every verb.
func (a *OAuth2Authenticator) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }

// Apply implements Authenticator.
func (a *OAuth2Authenticator) Apply(ctx context.Context, req *http.Request) error {
	token, err := a.current(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	return nil
}

// invalidate drops the cached token when it is the one req carried, so the
// next Apply fetches a new one (the intake refused it before its expiry).
func (a *OAuth2Authenticator) invalidate(authorization string) {
	used := strings.TrimPrefix(authorization, "Bearer ")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token.Reveal() != "" && a.token.Reveal() == used {
		a.token, a.expiry = SecretValue{}, time.Time{}
	}
}

// current answers a valid token, fetching one when the cache has none.
// Concurrent callers share one fetch.
func (a *OAuth2Authenticator) current(ctx context.Context) (SecretValue, error) {
	a.mu.Lock()
	if a.token.Reveal() != "" && a.cfg.Now().Before(a.expiry) {
		token := a.token
		a.mu.Unlock()
		return token, nil
	}
	a.mu.Unlock()
	ch := a.group.DoChan("token", func() (any, error) {
		// A caller that waited on the lock may find a fresh token.
		a.mu.Lock()
		if a.token.Reveal() != "" && a.cfg.Now().Before(a.expiry) {
			token := a.token
			a.mu.Unlock()
			return token, nil
		}
		if a.refused != nil && a.cfg.Now().Before(a.refusedUntil) {
			err := a.refused
			a.mu.Unlock()
			return SecretValue{}, err
		}
		a.mu.Unlock()
		token, expiry, err := a.fetch(context.WithoutCancel(ctx))
		a.mu.Lock()
		defer a.mu.Unlock()
		if err != nil {
			if errors.Is(err, ErrCredentialRefused) {
				a.refused, a.refusedUntil = err, a.cfg.Now().Add(refusedTokenHold)
			}
			return SecretValue{}, err
		}
		a.token, a.expiry = token, expiry
		a.refused = nil
		return token, nil
	})
	select {
	case <-ctx.Done():
		return SecretValue{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return SecretValue{}, res.Err
		}
		token, _ := res.Val.(SecretValue)
		return token, nil
	}
}

// tokenFetchTimeout bounds one token request; the caller's context is not
// used, so a batch that gives up does not fail the other batches' shared
// refresh.
const tokenFetchTimeout = 30 * time.Second

// oauth2Refused wraps a token failure the credential causes in
// ErrCredentialRefused: the identity provider refused the client (400, 401
// or 403), or the sink's own secret, key or token file cannot be used.
// what names the step, never a value.
func oauth2Refused(what string, err error) error {
	if err == nil {
		return fmt.Errorf("oauth2 token request: %s: %w", what, ErrCredentialRefused)
	}
	return fmt.Errorf("oauth2 token request: %s: %w: %w", what, ErrCredentialRefused, err)
}

// oauth2Unavailable is a token failure the credential does not cause: the
// endpoint cannot be reached, is overloaded (429, 5xx) or answers what is
// not a token. A plain transient error; the next pass asks again.
func oauth2Unavailable(what string, err error) error {
	if err == nil {
		return fmt.Errorf("oauth2 token request: %s", what)
	}
	return fmt.Errorf("oauth2 token request: %s: %w", what, err)
}

// tokenStatusRefuses reports whether a token endpoint status refuses the
// client (RFC 6749 section 5.2: invalid_client is 400 or 401).
func tokenStatusRefuses(code int) bool {
	return code == http.StatusBadRequest || code == http.StatusUnauthorized || code == http.StatusForbidden
}

// fetch runs one client credentials request and answers the token and
// when the cache stops using it.
func (a *OAuth2Authenticator) fetch(ctx context.Context) (SecretValue, time.Time, error) {
	form, secrets, err := a.form(ctx)
	if err != nil {
		return SecretValue{}, time.Time{}, scrubHeaderValues(err, secrets)
	}
	ctx, cancel := context.WithTimeout(ctx, tokenFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Options.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return SecretValue{}, time.Time{}, oauth2Unavailable("build the request", nil)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "elitea-audit-export/1")
	sent := a.cfg.Now()
	resp, err := a.cfg.Client.Do(req)
	if err != nil {
		return SecretValue{}, time.Time{}, scrubHeaderValues(oauth2Unavailable("the token endpoint could not be reached", err), secrets)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxOAuth2TokenBytes+4096))
	if resp.StatusCode != http.StatusOK {
		// The body may echo what was sent: only the status is kept.
		what := "the token endpoint answered " + strconv.Itoa(resp.StatusCode)
		if tokenStatusRefuses(resp.StatusCode) {
			return SecretValue{}, time.Time{}, oauth2Refused(what, nil)
		}
		return SecretValue{}, time.Time{}, oauth2Unavailable(what, nil)
	}
	var answer struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return SecretValue{}, time.Time{}, oauth2Unavailable("the token answer is not JSON", nil)
	}
	if !strings.EqualFold(answer.TokenType, "Bearer") || !validToken(answer.AccessToken) {
		return SecretValue{}, time.Time{}, oauth2Unavailable("the token answer holds no bearer token", nil)
	}
	return NewSecretValue(answer.AccessToken), tokenExpiry(sent, answer.ExpiresIn), nil
}

// tokenExpiry is when the cache stops using a token: its expires_in (a
// number, or a number as a string, as some providers send) from when the
// request was sent, less the safety margin. A token without one, or one
// that ends within the margin, is used for this request only.
func tokenExpiry(sent time.Time, raw json.RawMessage) time.Time {
	// A number, a string of one, or a fraction ("3599.5"): whole seconds
	// count, the fraction is dropped.
	text := strings.Trim(string(raw), `"`)
	secs, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(secs) || secs < 1 || secs > 86400*366 {
		return sent
	}
	return sent.Add(time.Duration(int64(secs))*time.Second - oauth2TokenSafetyMargin)
}

// validToken reports whether a token can travel in a header: 1 to 16 KiB
// of visible ASCII.
func validToken(t string) bool {
	if t == "" || len(t) > maxOAuth2TokenBytes {
		return false
	}
	for i := 0; i < len(t); i++ {
		if c := t[i]; c <= ' ' || c >= 0x7f {
			return false
		}
	}
	return true
}

// form builds the token request body and answers the secret values in it,
// for the scrub.
func (a *OAuth2Authenticator) form(ctx context.Context) (url.Values, []string, error) {
	o := a.cfg.Options
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {o.ClientID}}
	if o.Scope != "" {
		form.Set("scope", o.Scope)
	}
	switch o.ClientAuth {
	case OAuth2ClientSecret:
		secret, err := a.cfg.Credentials.Secret(ctx)
		if err != nil {
			return nil, nil, oauth2Refused("load the client secret", err)
		}
		form.Set("client_secret", secret.Reveal())
		return form, []string{secret.Reveal()}, nil
	case OAuth2ClientAssertionCert:
		key, err := a.cfg.Credentials.Key(ctx)
		if err != nil {
			return nil, nil, oauth2Refused("load the client key", err)
		}
		assertion, err := key.signAssertion(o.ClientID, o.TokenURL, a.cfg.Now())
		if err != nil {
			return nil, nil, oauth2Refused("sign the client assertion", nil)
		}
		form.Set("client_assertion_type", oauth2AssertionType)
		form.Set("client_assertion", assertion.Reveal())
		return form, []string{assertion.Reveal()}, nil
	default:
		assertion, err := readAssertionFile(o.AssertionFile)
		if err != nil {
			return nil, nil, oauth2Refused("read the federated token file", err)
		}
		form.Set("client_assertion_type", oauth2AssertionType)
		form.Set("client_assertion", assertion.Reveal())
		return form, []string{assertion.Reveal()}, nil
	}
}

// readAssertionFile reads the federated token file, at every request: it
// rotates under the pod. The error names no content.
func readAssertionFile(path string) (SecretValue, error) {
	f, err := os.Open(path)
	if err != nil {
		return SecretValue{}, errors.New("the file cannot be opened")
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxOAuth2AssertionFileBytes+1))
	if err != nil || len(raw) > maxOAuth2AssertionFileBytes {
		return SecretValue{}, errors.New("the file cannot be read or is too large")
	}
	token := strings.TrimSpace(string(raw))
	if !validToken(token) {
		return SecretValue{}, errors.New("the file does not hold one token")
	}
	return NewSecretValue(token), nil
}

// FileOAuthClientSecret reads a client secret file now, to fail fast, and
// again at most every keyReloadInterval; a later failure keeps the last
// good secret.
func FileOAuthClientSecret(path, label string, now func() time.Time) (func(context.Context) (SecretValue, error), error) {
	load := func() (SecretValue, error) {
		raw, err := readSecretFile(path, label, maxHECTokenBytes+64)
		if err != nil {
			return SecretValue{}, err
		}
		v, err := parseOAuthClientSecret(raw)
		if err != nil {
			return SecretValue{}, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
		}
		return v, nil
	}
	return reloading(load, label, now)
}

// FileClientKey reads a key and certificate file now, and again at most
// every keyReloadInterval; a later failure keeps the last good pair.
func FileClientKey(path, label string, now func() time.Time) (func(context.Context) (ClientKey, error), error) {
	return fileKeyDocument(path, label, now, parseClientKey)
}

// FileTLSClientKey is FileClientKey for a TLS client certificate (any key
// type crypto/tls signs with, parseTLSClientKey).
func FileTLSClientKey(path, label string, now func() time.Time) (func(context.Context) (ClientKey, error), error) {
	return fileKeyDocument(path, label, now, parseTLSClientKey)
}

func fileKeyDocument(path, label string, now func() time.Time, parse func([]byte) (ClientKey, error)) (func(context.Context) (ClientKey, error), error) {
	load := func() (ClientKey, error) {
		raw, err := readSecretFile(path, label, maxOAuth2KeyBytes)
		if err != nil {
			return ClientKey{}, err
		}
		k, err := parse(raw)
		if err != nil {
			return ClientKey{}, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
		}
		return k, nil
	}
	return reloading(load, label, now)
}

// readSecretFile reads a mounted secret file of at most limit bytes.
func readSecretFile(path, label string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s cannot be read", ErrInvalidConfig, label)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%w: %s is too large", ErrInvalidConfig, label)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s cannot be read", ErrInvalidConfig, label)
	}
	return raw, nil
}

// reloading wraps load in the 30-second reload of the mounted files.
func reloading[T any](load func() (T, error), label string, now func() time.Time) (func(context.Context) (T, error), error) {
	if now == nil {
		now = time.Now
	}
	first, err := load()
	if err != nil {
		return nil, err
	}
	var (
		mu     sync.Mutex
		cached = first
		loaded = now()
	)
	return func(context.Context) (T, error) {
		mu.Lock()
		defer mu.Unlock()
		if now().Sub(loaded) < keyReloadInterval {
			return cached, nil
		}
		loaded = now()
		fresh, err := load()
		if err != nil {
			logWarnFile(label, err)
			return cached, nil
		}
		cached = fresh
		return cached, nil
	}, nil
}

func logWarnFile(label string, err error) {
	slog.Warn("auditexport: a secret file cannot be used; the last valid value stays in effect", "file", label, "err", err)
}

// oauth2SinkCredentials are the values of an OAuth2 sink a credential
// fingerprint may pin: the client secret, or the certificate (DER) of the
// assertion key. A federated token rotates and is never pinned.
func oauth2SinkCredentials(clientAuth string, secrets map[string][]byte) [][]byte {
	switch clientAuth {
	case OAuth2ClientSecret:
		if v, err := parseOAuthClientSecret(secrets[SecretOAuthClientSecret]); err == nil {
			return [][]byte{[]byte(v.Reveal())}
		}
	case OAuth2ClientAssertionCert:
		if k, err := parseClientKey(secrets[SecretOAuthClientKey]); err == nil {
			return [][]byte{k.cert.Raw}
		}
	}
	return nil
}
