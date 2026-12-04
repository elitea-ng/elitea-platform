package signalkeys

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// State is a key's state.
type State string

const (
	StatePresent State = "present"
	StateMissing State = "missing"
	// StateInvalid: the file exists but cannot be read or parsed. It
	// behaves as missing.
	StateInvalid State = "invalid"
)

// GaugeValue is the documented encoding of a state on
// gateway_signal_key_state: present 1, missing 0, invalid -1 (the encoding
// of elitea-main's elitea_security_signal_key_state).
func (s State) GaugeValue() int {
	switch s {
	case StatePresent:
		return 1
	case StateInvalid:
		return -1
	default:
		return 0
	}
}

// Reasons of an entry: a bounded set, never a path or a key byte. Main's
// values.
const (
	ReasonNotConfigured = "not_configured"
	ReasonNotFound      = "not_found"
	ReasonUnreadable    = "unreadable"
	ReasonBadFormat     = "bad_format"
	// ReasonReloadFailed: the keys are present, but the last read of the file
	// failed and the last good keys are kept.
	ReasonReloadFailed = "reload_failed_kept_last_good"
)

// Entry is one key's state and the ids of the keys held, newest first.
type Entry struct {
	Kind   Kind
	State  State
	Reason string
	KeyIDs []string
	// detail is the parse error, for the log line only: a field and a key
	// id, never a key byte.
	detail string
}

func (e Entry) equal(o Entry) bool {
	return e.Kind == o.Kind && e.State == o.State && e.Reason == o.Reason && slices.Equal(e.KeyIDs, o.KeyIDs)
}

// ErrKeyMissing reports a key that is missing or invalid: the feature that
// needs it is off.
var ErrKeyMissing = errors.New("security signal key is not available")

type missingError struct{ kind Kind }

func (e *missingError) Error() string { return string(e.kind) + " key: " + ErrKeyMissing.Error() }
func (e *missingError) Unwrap() error { return ErrKeyMissing }

// Config builds a Set.
type Config struct {
	// Lookup reads the environment; nil means no variable is set.
	Lookup func(string) (string, bool)
	// Now is the reload clock; nil means time.Now.
	Now func() time.Time
	// Logger may be nil for slog.Default.
	Logger *slog.Logger
}

// Set is the gateway's two security signal keys. Every method is safe for
// concurrent use; the accessors never read a file.
type Set struct {
	digest  *source[SymmetricKey]
	signing *source[PrivateKey]
}

// Load reads the key files named by the environment. It never fails and
// never panics: a missing or invalid key turns its feature off and the
// gateway keeps serving model calls.
func Load(cfg Config) *Set {
	lookup := cfg.Lookup
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	env := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	report := func(next Entry) { logChange(logger, next) }
	return &Set{
		digest: newSource(KindGatewayContentDigest, env(ContentDigestKeyFileEnv), ParseSymmetric,
			func(k SymmetricKey) (string, time.Time) { return k.ID, k.Created }, now, report),
		signing: newSource(KindGatewaySigning, env(SigningKeyFileEnv), ParsePrivate,
			func(k PrivateKey) (string, time.Time) { return k.ID, k.Created }, now, report),
	}
}

// ContentDigestKeys returns the content digest keys as last read, or
// ErrKeyMissing: digest folding and the scan cache are then off.
func (s *Set) ContentDigestKeys() ([]SymmetricKey, error) { return s.digest.get() }

// Signer signs the signals the gateway publishes (E1.3).
func (s *Set) Signer() Signer { return &fileSigner{src: s.signing} }

// Refresh reads each key file that is due again.
func (s *Set) Refresh() {
	s.digest.refresh(false)
	s.signing.refresh(false)
}

// Run reads every key file again each ReloadInterval until ctx ends.
func (s *Set) Run(ctx context.Context) {
	ticker := time.NewTicker(ReloadInterval)
	defer ticker.Stop()
	s.run(ctx, ticker.C)
}

// run reads every key file on each tick, without the due check of Refresh:
// a tick delivered a little early would otherwise be skipped, and a key
// mounted or rotated would wait two intervals instead of one.
func (s *Set) run(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			s.digest.refresh(true)
			s.signing.refresh(true)
		}
	}
}

// States is each key's entry as last read, content digest key first. It
// never reads a file.
func (s *Set) States() []Entry {
	return []Entry{s.digest.snapshot(), s.signing.snapshot()}
}

// logChange writes one line per change of a key's state: the kind, the
// state, the reason and the key ids, never a path or a key byte.
func logChange(logger *slog.Logger, next Entry) {
	attrs := []any{"key", string(next.Kind), "state", string(next.State)}
	if next.Reason != "" {
		attrs = append(attrs, "reason", next.Reason)
	}
	if len(next.KeyIDs) > 0 {
		attrs = append(attrs, "key_ids", next.KeyIDs)
	}
	if next.detail != "" {
		attrs = append(attrs, "detail", next.detail)
	}
	switch {
	case next.State != StatePresent:
		logger.Warn("gateway security signal key is not available; the feature that needs it is off, model calls are served", attrs...)
	case next.Reason != "":
		logger.Warn("gateway security signal key file could not be read again; the last good keys are kept", attrs...)
	default:
		logger.Info("gateway security signal key loaded", attrs...)
	}
}

// source is one key file: read at construction, then again at most every
// ReloadInterval. A failed read after a good one keeps the good keys.
type source[T any] struct {
	kind     Kind
	path     string
	parse    func([]byte) ([]T, error)
	idOf     func(T) (string, time.Time)
	now      func() time.Time
	onChange func(Entry)

	mu      sync.Mutex
	keys    []T
	entry   Entry
	checked time.Time
	started bool
	reading bool
}

func newSource[T any](kind Kind, path string, parse func([]byte) ([]T, error), idOf func(T) (string, time.Time), now func() time.Time, onChange func(Entry)) *source[T] {
	s := &source[T]{kind: kind, path: path, parse: parse, idOf: idOf, now: now, onChange: onChange}
	s.refresh(true)
	return s
}

func (s *source[T]) get() ([]T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		return nil, &missingError{kind: s.kind}
	}
	return s.keys, nil
}

func (s *source[T]) snapshot() Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entry
	e.KeyIDs = slices.Clone(e.KeyIDs)
	return e
}

// ids lists the key ids, newest (the one that signs) first.
func (s *source[T]) ids(keys []T) []string {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(a, b T) int {
		_, ca := s.idOf(a)
		_, cb := s.idOf(b)
		return cb.Compare(ca)
	})
	out := make([]string, len(sorted))
	for n, k := range sorted {
		out[n], _ = s.idOf(k)
	}
	return out
}

// refresh reads the file when it is due (or always, when force), outside
// the lock, one read at a time.
func (s *source[T]) refresh(force bool) {
	s.mu.Lock()
	if s.reading || (!force && s.now().Sub(s.checked) < ReloadInterval) {
		s.mu.Unlock()
		return
	}
	s.reading = true
	s.checked = s.now()
	s.mu.Unlock()

	keys, state, reason, detail := s.read()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.reading = false
	next := Entry{Kind: s.kind, State: state, Reason: reason, detail: detail}
	switch {
	case state == StatePresent:
		s.keys = keys
		next.KeyIDs = s.ids(keys)
	case s.keys != nil:
		next = Entry{Kind: s.kind, State: StatePresent, Reason: ReasonReloadFailed, KeyIDs: s.ids(s.keys), detail: reason}
	}
	prev := s.entry
	s.entry = next
	if s.onChange != nil && (!s.started || !prev.equal(next)) {
		s.onChange(next)
	}
	s.started = true
}

func (s *source[T]) read() (keys []T, state State, reason, detail string) {
	if s.path == "" {
		return nil, StateMissing, ReasonNotConfigured, ""
	}
	f, err := os.Open(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, StateMissing, ReasonNotFound, ""
	}
	if err != nil {
		return nil, StateInvalid, ReasonUnreadable, ""
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, StateInvalid, ReasonUnreadable, ""
	}
	keys, err = s.parse(raw)
	if err != nil {
		return nil, StateInvalid, ReasonBadFormat, err.Error()
	}
	return keys, StatePresent, "", ""
}

// Signature is an Ed25519 signature with the id of the key that made it.
type Signature struct {
	KeyID string
	Bytes []byte
}

// Signer signs with the gateway signing key.
type Signer interface {
	// Sign signs message with the newest key. ErrKeyMissing: the key is
	// missing or invalid, and signing of published signals is off.
	Sign(message []byte) (Signature, error)
	// SignFramed signs the bytes frame returns for the id of the newest
	// key, with that key, in one read of the keys: a message whose signed
	// bytes name the key id (E1.3, #2344) cannot be signed over one key id
	// by another key during a rotation. ErrKeyMissing as Sign.
	SignFramed(frame func(keyID string) []byte) (Signature, error)
	// PublicKeys are the public keys of every key held, newest first.
	PublicKeys() ([]PublicKey, error)
}

type fileSigner struct{ src *source[PrivateKey] }

func (f *fileSigner) Sign(message []byte) (Signature, error) {
	keys, err := f.src.get()
	if err != nil {
		return Signature{}, err
	}
	k := keys[newest(keys, func(k PrivateKey) time.Time { return k.Created })]
	return Signature{KeyID: k.ID, Bytes: ed25519.Sign(k.Key, message)}, nil
}

func (f *fileSigner) SignFramed(frame func(keyID string) []byte) (Signature, error) {
	keys, err := f.src.get()
	if err != nil {
		return Signature{}, err
	}
	k := keys[newest(keys, func(k PrivateKey) time.Time { return k.Created })]
	return Signature{KeyID: k.ID, Bytes: ed25519.Sign(k.Key, frame(k.ID))}, nil
}

func (f *fileSigner) PublicKeys() ([]PublicKey, error) {
	keys, err := f.src.get()
	if err != nil {
		return nil, err
	}
	out := make([]PublicKey, len(keys))
	for n, k := range keys {
		pub, _ := k.Key.Public().(ed25519.PublicKey)
		out[n] = PublicKey{ID: k.ID, Key: pub, Created: k.Created}
	}
	slices.SortFunc(out, func(a, b PublicKey) int { return b.Created.Compare(a.Created) })
	return out, nil
}

// ErrUnknownKeyID reports a signature whose key id no public key has.
var ErrUnknownKeyID = errors.New("security signal signature key id is not held")

// ErrBadSignature reports a signature that does not verify.
var ErrBadSignature = errors.New("security signal signature does not verify")

// Verify checks sig over message against the public key its key id names.
func Verify(keys []PublicKey, message []byte, sig Signature) error {
	for _, k := range keys {
		if k.ID != sig.KeyID {
			continue
		}
		if len(k.Key) != ed25519.PublicKeySize || !ed25519.Verify(k.Key, message, sig.Bytes) {
			return ErrBadSignature
		}
		return nil
	}
	return ErrUnknownKeyID
}
