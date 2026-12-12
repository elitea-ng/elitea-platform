package auditexport

// Webhook authentication (ADR-0058 section 6 "Sink types, formats and
// authentication", story E4.4, issue 2391).
//
// The webhook runs the Authenticators its record's auth_mode names, in a
// fixed order, on every request, after the body is final:
//
//   - hmac: the X-Elitea-Signature and X-Elitea-Key-Id headers over the
//     exact body bytes (the bytes on the wire are those of before E4.4);
//   - static_header: one to four headers, each a name and a sealed value
//     (an API key, a feed secret);
//   - static_header_hmac: both, the static headers first. A receiver may
//     check both.
//
// E4.14 (#2401) added oauth2_client_credentials (oauth2.go): a bearer
// token from a token endpoint, cached and refreshed. A header value is a secret:
// it is held in a SecretValue, which prints "[redacted]" in every format,
// and an error of the HTTP client is scrubbed of every value an
// authenticator set before it is returned (scrubHeaderValues).
//
// Where the values come from is not decided here: an operator sink reads a
// mounted file (FileStaticHeaderSource), an administrator sink its sealed
// secret "static_headers" (E4.3a, #2390, which builds a StaticHeaderSource
// over its store and passes the values as builtSink.credentials).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Authenticator adds the credentials of one authentication mode to a
// webhook request. The body is final when Apply runs (req.GetBody gives
// its exact bytes). Apply must not log or return a credential; it returns
// an error wrapping ErrCredentialRefused when it knows the credential is
// refused (E4.14: a token endpoint that refused the client).
type Authenticator interface {
	Apply(ctx context.Context, req *http.Request) error
}

// The webhook authentication modes. Shared 0371 checks only their shape.
const (
	AuthModeStaticHeader     = "static_header"
	AuthModeStaticHeaderHMAC = "static_header_hmac"
)

// webhookAuthSecretFiles maps a webhook auth mode to the secret files of an
// operator sink it reads; every one is required, and a secret file the mode
// does not read is refused (never silently ignored).
var webhookAuthSecretFiles = map[string][]string{
	AuthModeHMAC:             {OptionKeysFile},
	AuthModeStaticHeader:     {OptionHeadersFile},
	AuthModeStaticHeaderHMAC: {OptionHeadersFile, OptionKeysFile},
	AuthModeHECToken:         {OptionHECTokenFile},
}

// webhookAuthModes lists the webhook auth modes, the default first.
var webhookAuthModes = []string{AuthModeHMAC, AuthModeStaticHeader, AuthModeStaticHeaderHMAC, AuthModeHECToken, AuthModeOAuth2}

// WebhookCredentials are the sources a webhook's authenticators read.
type WebhookCredentials struct {
	Keys    KeySource
	Headers StaticHeaderSource
	// HECToken is the token of auth mode hec_token (format splunk_hec).
	HECToken HECTokenSource
	// OAuth2 is the configuration of auth mode oauth2_client_credentials
	// (its options, client credential and the guarded client).
	OAuth2 *OAuth2Config
}

// WebhookAuthenticators builds the authenticators of an auth mode, in their
// fixed order: static headers, then the HMAC signature.
func WebhookAuthenticators(mode string, creds WebhookCredentials) ([]Authenticator, error) {
	var out []Authenticator
	switch mode {
	case AuthModeHMAC, AuthModeStaticHeader, AuthModeStaticHeaderHMAC:
	case AuthModeHECToken:
		if creds.HECToken == nil {
			return nil, fmt.Errorf("webhook auth mode %s needs a HEC token", mode)
		}
		return []Authenticator{HECTokenAuthenticator{Token: creds.HECToken}}, nil
	case AuthModeOAuth2:
		if creds.OAuth2 == nil {
			return nil, fmt.Errorf("webhook auth mode %s needs its token endpoint configuration", mode)
		}
		a, err := NewOAuth2Authenticator(*creds.OAuth2)
		if err != nil {
			return nil, err
		}
		return []Authenticator{a}, nil
	default:
		return nil, fmt.Errorf("webhook auth mode must be one of %s", strings.Join(webhookAuthModes, ", "))
	}
	if mode == AuthModeStaticHeader || mode == AuthModeStaticHeaderHMAC {
		if creds.Headers == nil {
			return nil, fmt.Errorf("webhook auth mode %s needs static headers", mode)
		}
		out = append(out, StaticHeaderAuthenticator{Headers: creds.Headers})
	}
	if mode == AuthModeHMAC || mode == AuthModeStaticHeaderHMAC {
		if creds.Keys == nil {
			return nil, fmt.Errorf("webhook auth mode %s needs a signing key source", mode)
		}
		// Now is left nil: NewWebhookSink gives it the sink's clock.
		out = append(out, HMACAuthenticator{Keys: creds.Keys})
	}
	return out, nil
}

// HMACAuthenticator signs the exact body bytes with the newest key.
type HMACAuthenticator struct {
	Keys KeySource
	Now  func() time.Time
}

// Apply implements Authenticator.
func (h HMACAuthenticator) Apply(_ context.Context, req *http.Request) error {
	keys, err := h.Keys()
	if err != nil {
		return fmt.Errorf("load webhook signing keys: %w", err)
	}
	key, err := NewestKey(keys)
	if err != nil {
		return err
	}
	body, err := requestBody(req)
	if err != nil {
		return err
	}
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	req.Header.Set(HeaderSignature, SignatureHeader(key.Secret, now(), body))
	req.Header.Set(HeaderKeyID, key.ID)
	return nil
}

// requestBody reads the request's body bytes without consuming them.
func requestBody(req *http.Request) ([]byte, error) {
	if req.GetBody == nil {
		return nil, nil
	}
	rc, err := req.GetBody()
	if err != nil {
		return nil, fmt.Errorf("read the webhook body to sign: %w", err)
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

// SecretValue holds a credential. Every way to print it prints
// "[redacted]"; Reveal is the only way to read it.
type SecretValue struct {
	v string
}

// NewSecretValue wraps a credential.
func NewSecretValue(v string) SecretValue { return SecretValue{v: v} }

const redacted = "[redacted]"

// Reveal returns the credential, for the request only.
func (s SecretValue) Reveal() string { return s.v }

// String implements fmt.Stringer.
func (SecretValue) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (SecretValue) GoString() string { return redacted }

// Format implements fmt.Formatter, for every verb.
func (SecretValue) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// MarshalJSON implements json.Marshaler.
func (SecretValue) MarshalJSON() ([]byte, error) { return json.Marshal(redacted) }

// LogValue implements slog.LogValuer.
func (SecretValue) LogValue() slog.Value { return slog.StringValue(redacted) }

// StaticHeader is one header of the static_header mode.
type StaticHeader struct {
	Name  string
	Value SecretValue
}

// StaticHeaderSource returns the current headers. The webhook calls it for
// every request, so a rotated value applies at the next request.
type StaticHeaderSource func(ctx context.Context) ([]StaticHeader, error)

// MaxStaticHeaders bounds the static_header mode (ADR-0058: one to four).
const MaxStaticHeaders = 4

// maxStaticHeaderValue bounds one value, and minStaticHeaderValue is its
// least length: a static header carries a credential, and a value that
// short would also make the scrub of an error text (scrubHeaderValues)
// replace unrelated characters.
const (
	maxStaticHeaderValue = 8 << 10
	minStaticHeaderValue = 8
)

// reservedHeaderNames are the names a static header may not take: the
// sink sets them, or they frame the request.
var reservedHeaderNames = []string{
	"Content-Type", "Content-Length", "Content-Encoding", "Host", "Transfer-Encoding", "Connection",
	"User-Agent", "Expect", "Te", "Trailer", "Upgrade", "Keep-Alive", "Proxy-Connection",
}

// reservedHeaderPrefix is the prefix of the webhook's own headers (the
// signature, the delivery and batch ids, the schema).
const reservedHeaderPrefix = "X-Elitea-"

// ErrInvalidStaticHeaders is the base of every refusal of a static header
// set. Its texts name the header by position, never a value; a name is
// named only when it is valid token text.
var ErrInvalidStaticHeaders = errors.New("invalid static headers")

func staticHeadersError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidStaticHeaders, fmt.Sprintf(format, args...))
}

// CheckStaticHeaders validates a header set at save: one to four headers,
// names in the RFC 9110 token grammar, none reserved and none twice
// (case-insensitive), values non-empty, bounded and free of CR, LF, NUL and
// other control characters (header injection).
func CheckStaticHeaders(headers []StaticHeader) error {
	if len(headers) == 0 || len(headers) > MaxStaticHeaders {
		return staticHeadersError("the static_header mode takes 1 to %d headers, not %d", MaxStaticHeaders, len(headers))
	}
	seen := map[string]bool{}
	for i, h := range headers {
		if !isToken(h.Name) {
			return staticHeadersError("header %d: the name is not an HTTP token (RFC 9110: letters, digits and !#$%%&'*+-.^_`|~)", i+1)
		}
		canonical := http.CanonicalHeaderKey(h.Name)
		if slices.Contains(reservedHeaderNames, canonical) || strings.HasPrefix(canonical, reservedHeaderPrefix) {
			return staticHeadersError("header %d (%s): the name is reserved (%s and %s* are set by the sink)", i+1, canonical, strings.Join(reservedHeaderNames, ", "), reservedHeaderPrefix)
		}
		if seen[canonical] {
			return staticHeadersError("header %d (%s): the name is given twice", i+1, canonical)
		}
		seen[canonical] = true
		v := h.Value.Reveal()
		if len(v) < minStaticHeaderValue {
			return staticHeadersError("header %d (%s): the value is shorter than %d bytes (a static header carries a credential)", i+1, canonical, minStaticHeaderValue)
		}
		if len(v) > maxStaticHeaderValue {
			return staticHeadersError("header %d (%s): the value is longer than %d bytes", i+1, canonical, maxStaticHeaderValue)
		}
		if !validFieldValue(v) {
			return staticHeadersError("header %d (%s): the value holds a line break, NUL or another control character", i+1, canonical)
		}
	}
	return nil
}

// isToken reports whether s is an RFC 9110 token.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validFieldValue reports whether v is an RFC 9110 field value with no
// leading or trailing whitespace: visible characters, spaces, tabs and
// obs-text, never CR, LF, NUL or another control character.
func validFieldValue(v string) bool {
	if strings.TrimSpace(v) != v {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\t' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// StaticHeaderAuthenticator sets the static headers.
type StaticHeaderAuthenticator struct {
	Headers StaticHeaderSource
}

// Apply implements Authenticator. A set that fails the check of save is
// not sent (a file edited after the start).
func (s StaticHeaderAuthenticator) Apply(ctx context.Context, req *http.Request) error {
	headers, err := s.Headers(ctx)
	if err != nil {
		return fmt.Errorf("load the webhook static headers: %w", err)
	}
	if err := CheckStaticHeaders(headers); err != nil {
		return err
	}
	for _, h := range headers {
		req.Header.Set(h.Name, h.Value.Reveal())
	}
	return nil
}

// FixedStaticHeaders is a StaticHeaderSource that always returns headers.
func FixedStaticHeaders(headers []StaticHeader) StaticHeaderSource {
	return func(context.Context) ([]StaticHeader, error) { return headers, nil }
}

// staticHeadersReloadInterval is how often a headers file is read again.
const staticHeadersReloadInterval = keyReloadInterval

// FileStaticHeaderSource reads a webhook headers file (a JSON object of
// header names to values, the shape of the OTLP headers file), checks it,
// and reads it again at most every 30 seconds, so a rotated Secret applies
// without a restart. A read that fails after the first keeps the last good
// set. label names the file in errors; no error holds a value.
func FileStaticHeaderSource(path, label string, now func() time.Time) (StaticHeaderSource, error) {
	if now == nil {
		now = time.Now
	}
	load := func() ([]StaticHeader, error) {
		raw, err := readHeadersFileAt(path, label)
		if err != nil {
			return nil, err
		}
		headers := StaticHeadersFromMap(raw)
		if err := CheckStaticHeaders(headers); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
		}
		return headers, nil
	}
	headers, err := load()
	if err != nil {
		return nil, err
	}
	var (
		mu     sync.Mutex
		cached = headers
		loaded = now()
	)
	return func(context.Context) ([]StaticHeader, error) {
		mu.Lock()
		defer mu.Unlock()
		if now().Sub(loaded) < staticHeadersReloadInterval {
			return cached, nil
		}
		loaded = now()
		fresh, err := load()
		if err != nil {
			// The last valid set stays in effect. The error names the file
			// and the header by position, never a value.
			slog.Warn("auditexport: the webhook headers file cannot be used; the last valid headers stay in effect",
				"file", label, "err", err)
			return cached, nil
		}
		cached = fresh
		return cached, nil
	}, nil
}

// StaticHeadersFromMap turns a name-to-value map into headers, sorted by
// name, so they are applied in a stable order.
func StaticHeadersFromMap(m map[string]string) []StaticHeader {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]StaticHeader, 0, len(names))
	for _, name := range names {
		out = append(out, StaticHeader{Name: name, Value: NewSecretValue(m[name])})
	}
	return out
}

// staticHeaderCredentials are the values of headers, for the allowlist's
// credential fingerprint check (builtSink.credentials).
func staticHeaderCredentials(headers []StaticHeader) [][]byte {
	out := make([][]byte, 0, len(headers))
	for _, h := range headers {
		out = append(out, []byte(h.Value.Reveal()))
	}
	return out
}

// scrubHeaderValues returns err with every credential value replaced by
// "[redacted]". The text of a transport error may quote what it was given;
// a credential must never reach a log, an error or a dead letter.
func scrubHeaderValues(err error, values []string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	scrubbed := msg
	for _, v := range values {
		if v != "" {
			scrubbed = strings.ReplaceAll(scrubbed, v, redacted)
		}
	}
	if scrubbed == msg {
		return err
	}
	return scrubbedError{msg: scrubbed, err: err}
}

// scrubbedError keeps the chain (errors.Is still finds a context error or
// ErrCredentialRefused) and prints only the scrubbed text.
type scrubbedError struct {
	msg string
	err error
}

func (e scrubbedError) Error() string { return e.msg }
func (e scrubbedError) Unwrap() error { return e.err }
