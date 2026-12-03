package keys

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"
)

// State is a key's state in KeyPosture.
type State string

const (
	StatePresent State = "present"
	StateMissing State = "missing"
	// StateInvalid: the file exists but does not parse (a short secret, a
	// bad PEM, an unreadable file). It behaves as missing.
	StateInvalid State = "invalid"
)

// Reasons of a posture entry: a bounded set, never a path or a key byte.
const (
	ReasonNotConfigured = "not_configured"
	ReasonNotFound      = "not_found"
	ReasonUnreadable    = "unreadable"
	ReasonBadFormat     = "bad_format"
	// ReasonReloadFailed: the keys are present, but the last read of the
	// file failed and the last good keys are kept.
	ReasonReloadFailed = "reload_failed_kept_last_good"
)

// Entry is one key's posture: its kind, the sink for a sink key, its state,
// why, and the ids of the keys held (never their bytes).
type Entry struct {
	Kind   Kind
	Sink   string
	State  State
	Reason string
	KeyIDs []string
	// detail is the parse error, for the log line only: it names a field
	// and a key id, never a key byte.
	detail string
}

func (e Entry) equal(o Entry) bool {
	return e.Kind == o.Kind && e.Sink == o.Sink && e.State == o.State && e.Reason == o.Reason && slices.Equal(e.KeyIDs, o.KeyIDs)
}

// ErrKeyMissing reports a key that is missing or invalid: the feature that
// needs it is off. It names the kind, never a path or a key byte.
var ErrKeyMissing = errors.New("security signal key is not available")

type missingError struct {
	kind Kind
	sink string
}

func (e *missingError) Error() string {
	if e.sink != "" {
		return string(e.kind) + " key of sink " + e.sink + ": " + ErrKeyMissing.Error()
	}
	return string(e.kind) + " key: " + ErrKeyMissing.Error()
}

func (e *missingError) Unwrap() error { return ErrKeyMissing }

// fileSource is one key file: read at construction, then again at most
// every ReloadInterval on access. A failed read after a good one keeps the
// good keys.
type fileSource[T any] struct {
	kind     Kind
	sink     string
	path     string
	parse    func([]byte) ([]T, error)
	ids      func([]T) []string
	now      func() time.Time
	onChange func(prev, next Entry)

	mu      sync.Mutex
	keys    []T
	entry   Entry
	checked time.Time
	started bool
}

func newFileSource[T any](kind Kind, sink, path string, parse func([]byte) ([]T, error), ids func([]T) []string, now func() time.Time, onChange func(prev, next Entry)) *fileSource[T] {
	s := &fileSource[T]{kind: kind, sink: sink, path: path, parse: parse, ids: ids, now: now, onChange: onChange}
	s.mu.Lock()
	s.reloadLocked()
	s.mu.Unlock()
	return s
}

// get returns the current keys, or ErrKeyMissing.
func (s *fileSource[T]) get() ([]T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Sub(s.checked) >= ReloadInterval {
		s.reloadLocked()
	}
	if s.keys == nil {
		return nil, &missingError{kind: s.kind, sink: s.sink}
	}
	return s.keys, nil
}

// posture returns the entry, reading the file again when it is due.
func (s *fileSource[T]) posture() Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Sub(s.checked) >= ReloadInterval {
		s.reloadLocked()
	}
	return s.entry
}

// snapshot is the entry as last read, without a read.
func (s *fileSource[T]) snapshot() Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entry
}

func (s *fileSource[T]) reloadLocked() {
	s.checked = s.now()
	keys, state, reason, detail := s.read()
	next := Entry{Kind: s.kind, Sink: s.sink, State: state, Reason: reason, detail: detail}
	switch {
	case state == StatePresent:
		s.keys = keys
		next.KeyIDs = s.ids(keys)
	case s.keys != nil:
		// The last good keys stay: a Secret volume that is briefly
		// unavailable, or a bad edit, does not turn the feature off.
		next = Entry{Kind: s.kind, Sink: s.sink, State: StatePresent, Reason: ReasonReloadFailed, KeyIDs: s.ids(s.keys), detail: reason}
	}
	prev := s.entry
	s.entry = next
	if s.onChange != nil && (!s.started || !prev.equal(next)) {
		s.onChange(prev, next)
	}
	s.started = true
}

func (s *fileSource[T]) read() (keys []T, state State, reason, detail string) {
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
		// The parse errors of this package name a field and a key id only.
		return nil, StateInvalid, ReasonBadFormat, err.Error()
	}
	return keys, StatePresent, "", ""
}
