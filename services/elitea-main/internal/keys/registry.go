// Package keys is elitea-main's registry of signing keys, one per purpose
// (issue 2972).
//
// APPLICATION_SECRET_KEY used to be read in a dozen places, and every
// credential below was keyed by it, some through a derivation label, some
// directly. Knowing it meant knowing all of them, and none could be rotated
// without rotating every other one. This package is now the only reader of
// APPLICATION_SECRET_KEY (a source test holds that), and each consumer asks
// it for the key of its own purpose:
//
//	pat                 validation of legacy-format personal access tokens
//	                    (nothing signs them since issue 2961; no file entry)
//	sso_session         the legacy signed session cookie, the OIDC and SAML
//	                    state cookies, and the shared chat unlock grant
//	run_token           governed runs' run tokens (elmrt_)
//	vector_token        elitea-vector platform tokens (elvp_)
//	publish_validation  agent and skill pre-publish validation tokens
//	signin_limiter      the single-sign-on and sealed sign-in attempt
//	                    limiter and the sealed page's client digest
//	internal_obo        the internal on-behalf-of token root, when
//	                    ELITEA_INTERNAL_OBO_SIGNING_KEY (its own dedicated
//	                    key; no file entry) is not set
//
// The DeepWiki and Inventory callback tokens (subapp_callback in the issue)
// have no signing key since issue 2961: each is a random v2 personal access
// token stored as a hash. The file refuses that name, and says why.
//
// DERIVATION. A purpose has a root key per kid. A consumer never uses a root
// directly: it asks for Key(label) and gets HMAC-SHA256(root, label), with
// the label it always used (run tokens "elitea/run-token/v1", and so on). So
// two consumers of one purpose never share a key, and with the fallback root
// every consumer gets the key it had before this package, byte for byte.
//
// THE FALLBACK. A purpose the keys file does not configure has one kid,
// "app", whose root is APPLICATION_SECRET_KEY, or the root its caller
// supplies for that purpose (WithFallbackRoot: a Form deployment's run
// tokens are rooted in its auth document's PAT key, as before). Nothing an
// existing install signed is refused after the upgrade.
//
// One purpose is moving off a shared key: sso_session signed with the raw
// APPLICATION_SECRET_KEY, which is also the pat key. During a rolling update
// a replica of the previous release verifies only that raw secret, so the
// release that introduced the derived key still SIGNED sso_session values
// with the raw secret. Now every replica verifies the derived key, so
// sso_session signs with HMAC(APPLICATION_SECRET_KEY,
// "elitea/keys/sso_session/v1") (kid "app") and the raw secret (kid
// "app-raw") only verifies, until SSOSessionRawSecretUntil
// (SSOSessionSignsDerived). An sso_session entry in the keys file separates
// the two at once.
//
// THE KEYS FILE. ELITEA_KEYS_FILE names a JSON document, mounted read-only
// from a Secret (the chart's main.keys.existingSecret):
//
//	{"purposes": {
//	  "run_token": {"active": "k2", "keys": {
//	    "k2":  {"key": "<base64url, at least 32 random bytes>"},
//	    "app": {"verify_until": "2027-01-15T00:00:00Z"}}}}}
//
// A configured purpose signs with its active kid and verifies with every kid
// whose verify_until has not passed: the overlap window of a rotation. Every
// kid but the active one must state verify_until, so an old key never stays
// valid by omission. The kid "app" without a key is the fallback root, so the
// move from APPLICATION_SECRET_KEY to a file key is a rotation like any other.
// The tokens that carry a kid (run, vector, publish validation) name it; a
// value without one is checked against the "app" kid only.
//
// No error or String form of this package carries key material.
package keys

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
)

const (
	// ApplicationSecretEnv is the deployment-wide secret every purpose
	// falls back to.
	ApplicationSecretEnv = "APPLICATION_SECRET_KEY"
	// FileEnv names the keys file.
	FileEnv = "ELITEA_KEYS_FILE"
	// FallbackKeyID is the kid of the fallback root.
	FallbackKeyID = "app"

	// MaxFileBytes bounds the keys file.
	MaxFileBytes = 16 << 10
	// MaxKeysPerPurpose bounds one purpose's kids.
	MaxKeysPerPurpose = 8
	// MinKeyBytes is the shortest file key accepted.
	MinKeyBytes = 32
	// MaxOverlap bounds how far ahead a retired kid's verify_until may be,
	// so a typo cannot keep an old key valid for decades.
	MaxOverlap = 400 * 24 * time.Hour
)

// Name is a purpose's name, as the keys file spells it.
type Name string

// The purposes.
const (
	PAT               Name = "pat"
	SSOSession        Name = "sso_session"
	RunToken          Name = "run_token"
	VectorToken       Name = "vector_token"
	PublishValidation Name = "publish_validation"
	SignInLimiter     Name = "signin_limiter"
	InternalOBO       Name = "internal_obo"
)

// retiredSubAppCallback is the issue's name for the callback tokens, which
// no longer have a key.
const retiredSubAppCallback = "subapp_callback"

// Names lists every purpose, in the order the docs list them.
func Names() []Name {
	return []Name{PAT, SSOSession, RunToken, VectorToken, PublishValidation, SignInLimiter, InternalOBO}
}

// fileConfigurable reports whether the keys file may configure name. The
// pat purpose only validates tokens that nothing signs any more, so a new
// key for it could only refuse them: retire them with
// ELITEA_PAT_LEGACY_FORMAT=reject instead.
func fileConfigurable(name Name) bool {
	for _, known := range Names() {
		if known == name {
			return name != PAT && name != InternalOBO
		}
	}
	return false
}

var keyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// SSOSessionRawSecretUntil ends the raw APPLICATION_SECRET_KEY as a
// verification key of the sso_session purpose, once SSOSessionSignsDerived.
var SSOSessionRawSecretUntil = time.Date(2027, time.March, 1, 0, 0, 0, 0, time.UTC)

// SSOSessionSignsDerived is true: sso_session signs with the derived key and
// the raw secret verifies until SSOSessionRawSecretUntil. The release that
// introduced the derived key kept it false, because a replica of the previous
// release, still serving during the rolling update, verifies only the raw
// secret; this release is the next one (issue 3523).
const SSOSessionSignsDerived = true

const (
	ssoSessionLabel = "elitea/keys/sso_session/v1"
	// ssoSessionRawKeyID is the verification-only kid of the raw secret.
	ssoSessionRawKeyID = "app-raw"
)

// RawKey is the label that answers a root itself. Only the consumers that
// used APPLICATION_SECRET_KEY directly before this package ask for it (the
// pat validator and the sso_session cookies), and only for their fallback
// kid, so that every cookie and token signed before the upgrade still
// verifies. On a file kid RawKey derives like any other label.
const RawKey = ""

// fileRawLabel is the label a file root is derived under when a consumer
// asks for RawKey: a file key is never handed out as itself.
const fileRawLabel = "elitea/keys/raw/v1"

// purposeLabels are the consumer labels of each purpose: the labels each
// consumer always derived its key under (RawKey for the two that used
// APPLICATION_SECRET_KEY itself). A label no purpose declares gets no key,
// and no label belongs to two purposes (a test holds it), so two purposes
// never derive one key even from the one fallback root.
var purposeLabels = map[Name][]string{
	PAT:               {RawKey},
	SSOSession:        {RawKey},
	RunToken:          {"elitea/run-token/v1"},
	VectorToken:       {"elitea-vector-platform-token-v1"},
	PublishValidation: {"elitea/publish-validation-token/v1", "elitea/skill-publish-validation-token/v1"},
	SignInLimiter:     {"elitea-sso-browser-attempt-key-v1", "elitea-sealed-signin-client-digest-v1"},
	InternalOBO:       {"elitea/internal-obo-token/v1/root"},
}

// Labels answers the consumer labels of name.
func Labels(name Name) []string { return append([]string(nil), purposeLabels[name]...) }

func (p *Purpose) allows(label string) bool {
	for _, known := range purposeLabels[p.name] {
		if known == label {
			return true
		}
	}
	return false
}

type rootKey struct {
	id          string
	verifyUntil time.Time
	material    []byte
	fallback    bool
}

func (k rootKey) derive(label string) []byte {
	if label == RawKey {
		if k.fallback {
			return append([]byte(nil), k.material...)
		}
		label = fileRawLabel
	}
	mac := hmac.New(sha256.New, k.material)
	mac.Write([]byte(label))
	return mac.Sum(nil)
}

// Purpose is the key set of one purpose.
type Purpose struct {
	name   Name
	active rootKey
	// verifying is the active key first, then the rest by kid.
	verifying []rootKey
	source    Source
	now       func() time.Time
}

// Source says where a purpose's keys come from.
type Source string

const (
	SourceNone     Source = ""
	SourceFile     Source = "file"
	SourceFallback Source = "fallback"
)

// Name is the purpose's name.
func (p *Purpose) Name() Name {
	if p == nil {
		return ""
	}
	return p.name
}

// Source is where the purpose's keys come from.
func (p *Purpose) Source() Source {
	if p == nil {
		return SourceNone
	}
	return p.source
}

// Configured reports whether the purpose has a key.
func (p *Purpose) Configured() bool { return p != nil && len(p.active.material) > 0 }

// ActiveKeyID is the kid new values are signed under, "" when the purpose
// has no key.
func (p *Purpose) ActiveKeyID() string {
	if !p.Configured() {
		return ""
	}
	return p.active.id
}

// Key derives the signing key of consumer label, nil when the purpose has
// no key or does not declare label (purposeLabels).
func (p *Purpose) Key(label string) []byte {
	if !p.Configured() || !p.allows(label) {
		return nil
	}
	return p.active.derive(label)
}

// KeyedSecret is a derived key and its kid.
type KeyedSecret struct {
	ID     string
	Secret []byte
}

// String keeps the key out of logs.
func (k KeyedSecret) String() string { return "keys.KeyedSecret{" + k.ID + ", redacted}" }

// GoString keeps the key out of logs.
func (k KeyedSecret) GoString() string { return k.String() }

// VerificationKeys derives every key of consumer label that still verifies
// now, the active one first.
func (p *Purpose) VerificationKeys(label string) []KeyedSecret {
	if !p.Configured() || !p.allows(label) {
		return nil
	}
	at := p.clock()()
	out := make([]KeyedSecret, 0, len(p.verifying))
	for _, key := range p.verifying {
		if !key.verifyUntil.IsZero() && !at.Before(key.verifyUntil) {
			continue
		}
		out = append(out, KeyedSecret{ID: key.id, Secret: key.derive(label)})
	}
	return out
}

// VerificationKey derives kid's key for consumer label, or false when the
// purpose has no such kid or its overlap window has closed.
func (p *Purpose) VerificationKey(kid, label string) ([]byte, bool) {
	if !p.Configured() || !p.allows(label) {
		return nil, false
	}
	at := p.clock()()
	for _, key := range p.verifying {
		if key.id != kid {
			continue
		}
		if !key.verifyUntil.IsZero() && !at.Before(key.verifyUntil) {
			return nil, false
		}
		return key.derive(label), true
	}
	return nil, false
}

func (p *Purpose) clock() func() time.Time {
	if p.now != nil {
		return p.now
	}
	return time.Now
}

// String keeps the keys out of logs.
func (p *Purpose) String() string {
	if p == nil {
		return "keys.Purpose{nil}"
	}
	return fmt.Sprintf("keys.Purpose{%s, active %q, %d keys, %s}", p.name, p.active.id, len(p.verifying), p.source)
}

// GoString keeps the keys out of logs.
func (p *Purpose) GoString() string { return p.String() }

// Registry holds every purpose's keys.
type Registry struct {
	purposes             map[Name]*Purpose
	applicationSecretSet bool
	fileSet              bool
}

// Purpose answers name's keys: never nil, Configured false when the purpose
// has no key.
func (r *Registry) Purpose(name Name) *Purpose {
	if r != nil {
		if purpose, ok := r.purposes[name]; ok {
			return purpose
		}
	}
	return &Purpose{name: name}
}

// ApplicationSecretSet reports whether APPLICATION_SECRET_KEY is set, the
// condition the composition used to read the variable for.
func (r *Registry) ApplicationSecretSet() bool { return r != nil && r.applicationSecretSet }

// FileSet reports whether ELITEA_KEYS_FILE is set.
func (r *Registry) FileSet() bool { return r != nil && r.fileSet }

// FilePurposes lists the purposes the keys file configures.
func (r *Registry) FilePurposes() []Name {
	if r == nil {
		return nil
	}
	var out []Name
	for _, name := range Names() {
		if purpose, ok := r.purposes[name]; ok && purpose.source == SourceFile {
			out = append(out, name)
		}
	}
	return out
}

// WithFallbackRoot answers a registry in which purpose name falls back to
// root instead of APPLICATION_SECRET_KEY. A purpose the keys file configures
// keeps the file's keys; its "app" kid becomes root. An empty root, and the
// sso_session purpose (whose fallback is two keys), change nothing.
func (r *Registry) WithFallbackRoot(name Name, root []byte) *Registry {
	if r == nil || len(root) == 0 || name == SSOSession {
		return r
	}
	copied := &Registry{purposes: make(map[Name]*Purpose, len(r.purposes)),
		applicationSecretSet: r.applicationSecretSet, fileSet: r.fileSet}
	for key, value := range r.purposes {
		copied.purposes[key] = value
	}
	current := r.Purpose(name)
	if current.source != SourceFile {
		copied.purposes[name] = fallbackPurpose(name, root, current.now)
		return copied
	}
	replaced := &Purpose{name: name, source: SourceFile, now: current.now}
	for _, key := range current.verifying {
		if key.fallback {
			key.material = append([]byte(nil), root...)
		}
		if key.id == current.active.id {
			replaced.active = key
		}
		replaced.verifying = append(replaced.verifying, key)
	}
	copied.purposes[name] = replaced
	return copied
}

// Options are the inputs of New, injected so a test needs no environment.
type Options struct {
	// ApplicationSecret is APPLICATION_SECRET_KEY's value.
	ApplicationSecret string
	// File is the keys file's content; nil when ELITEA_KEYS_FILE is unset.
	File []byte
	// Now is the clock of verify_until; time.Now when nil.
	Now func() time.Time
}

// New builds the registry. It refuses a keys file that is malformed, names
// an unknown purpose, reuses a key across kids or purposes, reuses
// APPLICATION_SECRET_KEY, or names the fallback kid without
// APPLICATION_SECRET_KEY to back it.
func New(options Options) (*Registry, error) {
	now := options.Now
	if now == nil {
		now = time.Now
	}
	registry := &Registry{
		purposes:             map[Name]*Purpose{},
		applicationSecretSet: options.ApplicationSecret != "",
		fileSet:              options.File != nil,
	}
	secret := []byte(options.ApplicationSecret)
	if options.File != nil {
		parsed, err := parseFile(options.File, secret, now)
		if err != nil {
			return nil, err
		}
		for name, purpose := range parsed {
			registry.purposes[name] = purpose
		}
	}
	if len(secret) == 0 {
		return registry, nil
	}
	for _, name := range Names() {
		if _, inFile := registry.purposes[name]; !inFile {
			registry.purposes[name] = fallbackPurpose(name, secret, now)
		}
	}
	return registry, nil
}

func fallbackPurpose(name Name, root []byte, now func() time.Time) *Purpose {
	fallback := fallbackKeys(name, root, time.Time{})
	return &Purpose{name: name, active: fallback[0], verifying: fallback, source: SourceFallback, now: now}
}

// fallbackKeys are the keys the "app" kid stands for: the root itself, and
// for sso_session a derived signing key plus the raw root as a
// verification-only key until SSOSessionRawSecretUntil (or until, when that
// is earlier and set).
func fallbackKeys(name Name, root []byte, until time.Time) []rootKey {
	if name != SSOSession {
		return []rootKey{{id: FallbackKeyID, material: append([]byte(nil), root...), fallback: true, verifyUntil: until}}
	}
	mac := hmac.New(sha256.New, root)
	mac.Write([]byte(ssoSessionLabel))
	derived := rootKey{id: FallbackKeyID, material: mac.Sum(nil), fallback: true, verifyUntil: until}
	raw := rootKey{id: ssoSessionRawKeyID, material: append([]byte(nil), root...), fallback: true, verifyUntil: until}
	if !SSOSessionSignsDerived {
		// The raw secret signs; the derived key verifies already, so the
		// release that signs with it is safe to roll out over this one.
		return []rootKey{raw, derived}
	}
	if raw.verifyUntil.IsZero() || SSOSessionRawSecretUntil.Before(raw.verifyUntil) {
		raw.verifyUntil = SSOSessionRawSecretUntil
	}
	return []rootKey{derived, raw}
}

type fileDocument struct {
	Purposes json.RawMessage `json:"purposes"`
}

type filePurpose struct {
	Active string          `json:"active"`
	Keys   json.RawMessage `json:"keys"`
}

type fileKey struct {
	Key         *string `json:"key"`
	VerifyUntil *string `json:"verify_until"`
}

type seenKey struct {
	where string
	raw   []byte
}

func parseFile(data, applicationSecret []byte, now func() time.Time) (map[Name]*Purpose, error) {
	if len(data) == 0 || len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%s: the keys file must be 1 to %d bytes of JSON", FileEnv, MaxFileBytes)
	}
	var document fileDocument
	if err := strictDecode(data, &document); err != nil {
		return nil, fmt.Errorf("%s: the keys file must be a JSON object with one field, purposes: %w", FileEnv, err)
	}
	entries, err := orderedObject(document.Purposes)
	if err != nil {
		return nil, fmt.Errorf("%s: purposes: %w", FileEnv, err)
	}
	var seen []seenKey
	defer func() {
		for _, key := range seen {
			clear(key.raw)
		}
	}()
	if len(applicationSecret) > 0 {
		seen = append(seen, seenKey{where: ApplicationSecretEnv, raw: append([]byte(nil), applicationSecret...)})
	}
	out := map[Name]*Purpose{}
	for _, entry := range entries {
		purpose, keysSeen, err := parsePurpose(entry, applicationSecret, seen, now)
		if err != nil {
			return nil, err
		}
		seen = append(seen, keysSeen...)
		out[purpose.name] = purpose
	}
	return out, nil
}

func parsePurpose(entry namedValue, applicationSecret []byte, seen []seenKey, now func() time.Time) (*Purpose, []seenKey, error) {
	name := Name(entry.name)
	switch {
	case entry.name == retiredSubAppCallback:
		return nil, nil, fmt.Errorf("%s: purpose %q has no key: DeepWiki and Inventory callback tokens are random "+
			"tokens stored as a hash (issue 2961); remove the entry", FileEnv, entry.name)
	case name == PAT:
		return nil, nil, fmt.Errorf("%s: purpose %q takes no file key: nothing signs legacy-format personal access "+
			"tokens any more, and a new key would only refuse them; retire them with ELITEA_PAT_LEGACY_FORMAT=reject",
			FileEnv, entry.name)
	case name == InternalOBO:
		return nil, nil, fmt.Errorf("%s: purpose %q takes no file key: set its own ELITEA_INTERNAL_OBO_SIGNING_KEY "+
			"(or ELITEA_INTERNAL_OBO_SIGNING_KEY_FILE) instead", FileEnv, entry.name)
	case !fileConfigurable(name):
		return nil, nil, fmt.Errorf("%s: unknown purpose %q", FileEnv, entry.name)
	}
	var parsed filePurpose
	if err := strictDecode(entry.value, &parsed); err != nil {
		return nil, nil, fmt.Errorf("%s: purpose %q must be an object of active and keys: %w", FileEnv, entry.name, err)
	}
	kids, err := orderedObject(parsed.Keys)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: purpose %q keys: %w", FileEnv, entry.name, err)
	}
	if len(kids) == 0 || len(kids) > MaxKeysPerPurpose {
		return nil, nil, fmt.Errorf("%s: purpose %q must hold 1 to %d keys", FileEnv, entry.name, MaxKeysPerPurpose)
	}
	sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
	purpose := &Purpose{name: name, source: SourceFile, now: now}
	var keysSeen []seenKey
	var others []rootKey
	activeFound := false
	for _, kid := range kids {
		key, err := parseKey(entry.name, kid, kid.name == parsed.Active, applicationSecret, now())
		if err != nil {
			return nil, nil, err
		}
		if !key.fallback {
			where := fmt.Sprintf("purpose %q key %q", entry.name, kid.name)
			for _, other := range append(seen, keysSeen...) {
				if subtle.ConstantTimeCompare(other.raw, key.material) == 1 {
					clear(key.material)
					return nil, nil, fmt.Errorf("%s: %s holds the same key as %s; every purpose and kid needs its own key",
						FileEnv, where, other.where)
				}
			}
			keysSeen = append(keysSeen, seenKey{where: where, raw: append([]byte(nil), key.material...)})
		}
		expanded := []rootKey{key}
		if key.fallback {
			expanded = fallbackKeys(name, key.material, key.verifyUntil)
			clear(key.material)
		}
		if kid.name == parsed.Active {
			purpose.active, activeFound = expanded[0], true
			expanded = expanded[1:]
		}
		others = append(others, expanded...)
	}
	if !activeFound {
		return nil, nil, fmt.Errorf("%s: purpose %q: active must name one of its keys", FileEnv, entry.name)
	}
	purpose.verifying = append([]rootKey{purpose.active}, others...)
	return purpose, keysSeen, nil
}

func parseKey(purpose string, kid namedValue, active bool, applicationSecret []byte, now time.Time) (rootKey, error) {
	if !keyIDPattern.MatchString(kid.name) {
		return rootKey{}, fmt.Errorf("%s: purpose %q: a key id must be 1 to 32 of a-z, 0-9, '_' and '-'", FileEnv, purpose)
	}
	var parsed fileKey
	if err := strictDecode(kid.value, &parsed); err != nil {
		return rootKey{}, fmt.Errorf("%s: purpose %q key %q must be an object of key and verify_until: %w",
			FileEnv, purpose, kid.name, err)
	}
	key := rootKey{id: kid.name}
	switch {
	case kid.name == FallbackKeyID && parsed.Key != nil:
		return rootKey{}, fmt.Errorf("%s: purpose %q: key id %q is the %s fallback and takes no key; "+
			"give the new key another id", FileEnv, purpose, FallbackKeyID, ApplicationSecretEnv)
	case kid.name == FallbackKeyID:
		if len(applicationSecret) == 0 {
			return rootKey{}, fmt.Errorf("%s: purpose %q: key id %q verifies with %s, which is not set",
				FileEnv, purpose, FallbackKeyID, ApplicationSecretEnv)
		}
		key.material, key.fallback = append([]byte(nil), applicationSecret...), true
	case parsed.Key == nil:
		return rootKey{}, fmt.Errorf("%s: purpose %q key %q has no key", FileEnv, purpose, kid.name)
	default:
		material, err := decodeFileKey(*parsed.Key)
		if err != nil {
			return rootKey{}, fmt.Errorf("%s: purpose %q key %q %w", FileEnv, purpose, kid.name, err)
		}
		key.material = material
	}
	until, err := verifyUntil(parsed.VerifyUntil, active, now)
	if err != nil {
		clear(key.material)
		return rootKey{}, fmt.Errorf("%s: purpose %q key %q: %w", FileEnv, purpose, kid.name, err)
	}
	key.verifyUntil = until
	return key, nil
}

func decodeFileKey(encoded string) ([]byte, error) {
	material, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(encoded), "="))
	if err != nil || len(material) < MinKeyBytes {
		return nil, fmt.Errorf("must be base64url of at least %d random bytes "+
			"(for example `openssl rand -base64 32 | tr '+/' '-_'`)", MinKeyBytes)
	}
	if secretstrength.Burned(encoded) {
		clear(material)
		return nil, errors.New("was published in the source repository and must be treated as known")
	}
	return material, nil
}

func verifyUntil(raw *string, active bool, now time.Time) (time.Time, error) {
	switch {
	case active && raw != nil:
		return time.Time{}, errors.New("the active key cannot have verify_until")
	case active:
		return time.Time{}, nil
	case raw == nil:
		return time.Time{}, errors.New("a key that is not active must state verify_until, the end of its overlap window (RFC 3339)")
	}
	until, err := time.Parse(time.RFC3339, *raw)
	if err != nil {
		return time.Time{}, errors.New("verify_until must be an RFC 3339 time")
	}
	if until.After(now.Add(MaxOverlap)) {
		return time.Time{}, fmt.Errorf("verify_until is more than %d days ahead", int(MaxOverlap/(24*time.Hour)))
	}
	return until.UTC(), nil
}

type namedValue struct {
	name  string
	value json.RawMessage
}

// orderedObject decodes a JSON object token by token, so a name listed
// twice is an error rather than a silent choice.
func orderedObject(raw json.RawMessage) ([]namedValue, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("missing")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("not an object")
	}
	var out []namedValue
	names := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil, errors.New("not an object")
		}
		if names[name] {
			return nil, fmt.Errorf("%q is listed twice", name)
		}
		names[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("%q is not valid JSON", name)
		}
		out = append(out, namedValue{name: name, value: value})
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("not an object")
	}
	return out, nil
}

func strictDecode(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("unexpected shape or unknown field")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the object")
	}
	return nil
}

// FromEnv builds the registry from the environment: APPLICATION_SECRET_KEY
// (strength-checked when set) and the file ELITEA_KEYS_FILE names, read
// under the vault key ring's mounted-secret rules (an absolute, clean path
// inside its mount; a regular file nobody else can write).
func FromEnv(lookup func(string) (string, bool)) (*Registry, error) {
	if lookup == nil {
		return nil, errors.New("keys: environment lookup is required")
	}
	secret, _ := lookup(ApplicationSecretEnv)
	if err := secretstrength.CheckIfSet(ApplicationSecretEnv, secret); err != nil {
		return nil, err
	}
	options := Options{ApplicationSecret: secret}
	if path, _ := lookup(FileEnv); strings.TrimSpace(path) != "" {
		data, err := vaultkey.ReadFile(strings.TrimSpace(path))
		if err != nil {
			// vaultkey words its errors for the vault key ring; this file is
			// the keys file, and the operator must read which variable and
			// which file to fix.
			message := strings.ReplaceAll(err.Error(), vaultkey.FileEnvVar, FileEnv)
			message = strings.ReplaceAll(message, "key ring directory", "keys file directory")
			message = strings.ReplaceAll(message, "key ring file", "keys file")
			return nil, errors.New(message)
		}
		defer clear(data)
		options.File = data
	}
	return New(options)
}

// Verify reports whether check accepts one of the keys of consumer label
// that still verify now. check must compare in constant time.
func (p *Purpose) Verify(label string, check func(key []byte) bool) bool {
	for _, key := range p.VerificationKeys(label) {
		if check(key.Secret) {
			return true
		}
	}
	return false
}

// Ephemeral is a purpose keyed by random bytes for this process only: what
// a consumer without any configured key used before this package (a
// development process). A restart refuses everything it signed.
func Ephemeral(name Name) *Purpose {
	root := make([]byte, 32)
	_, _ = rand.Read(root) // crypto/rand.Read never fails on supported platforms
	return fallbackPurpose(name, root, time.Now)
}

// ApplicationSecretConfigured reports whether APPLICATION_SECRET_KEY is set
// in getenv, for the composition checks that ask only that.
func ApplicationSecretConfigured(getenv func(string) string) bool {
	return getenv != nil && getenv(ApplicationSecretEnv) != ""
}

// CheckApplicationSecret refuses a weak APPLICATION_SECRET_KEY when it is set.
// The error names the variable, never its value.
func CheckApplicationSecret(getenv func(string) string) error {
	if getenv == nil {
		return nil
	}
	return secretstrength.CheckIfSet(ApplicationSecretEnv, getenv(ApplicationSecretEnv))
}

// KeyIDTagChars is the length of KeyIDTag.
const KeyIDTagChars = 8

// KeyIDTag is a fixed-length lowercase hexadecimal tag of kid, for the
// tokens whose format is lowercase hexadecimal (the pre-publish validation
// tokens): the first four bytes of SHA-256(kid). It names a kid, and is
// never a secret.
func KeyIDTag(kid string) string {
	sum := sha256.Sum256([]byte(kid))
	return hex.EncodeToString(sum[:KeyIDTagChars/2])
}

// ActiveKeyIDTag answers the KeyIDTag a token signed now carries: empty
// while the active kid is the fallback kid, so a token signed under the
// fallback keeps the form from before kids, which a replica of the previous
// release (still serving during a rolling update) verifies. A token in that
// form verifies here under the fallback kid (VerificationKeysByTag), so
// nothing is lost; a file kid always carries its tag.
func (p *Purpose) ActiveKeyIDTag() string {
	kid := p.ActiveKeyID()
	if kid == "" || kid == FallbackKeyID {
		return ""
	}
	return KeyIDTag(kid)
}

// VerificationKeysByTag answers the keys of consumer label whose kid has
// KeyIDTag tag and still verifies. An empty tag (a token from before kids)
// is the fallback kid. Tags can collide, so it answers every match; the MAC
// decides.
func (p *Purpose) VerificationKeysByTag(tag, label string) [][]byte {
	var out [][]byte
	for _, key := range p.VerificationKeys(label) {
		if (tag == "" && key.ID == FallbackKeyID) || (tag != "" && KeyIDTag(key.ID) == tag) {
			out = append(out, key.Secret)
		}
	}
	return out
}

// WithoutKeys answers an unconfigured purpose of the same name, for tests of
// consumers that must keep their key when handed one.
func (p *Purpose) WithoutKeys() *Purpose { return &Purpose{name: p.Name()} }

// InternalOBOFallbackRoot answers the root the internal on-behalf-of token
// key is derived from when ELITEA_INTERNAL_OBO_SIGNING_KEY and its file are
// not set: APPLICATION_SECRET_KEY, as before this package (the internal_obo
// purpose; ELITEA_INTERNAL_OBO_SIGNING_KEY is its own dedicated key, so the
// keys file does not configure it). Nil when the secret is not set.
func InternalOBOFallbackRoot(getenv func(string) string) []byte {
	if getenv == nil {
		return nil
	}
	if secret := getenv(ApplicationSecretEnv); secret != "" {
		return []byte(secret)
	}
	return nil
}
