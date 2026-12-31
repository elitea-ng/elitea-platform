// Package conformance is the one test suite that every root of the project keys
// passes: the vault key ring, Transit and the three clouds. A provider test
// builds the provider over its fake, hands it to Run, and gets the same cases
// as every other provider. A case that one provider cannot meet is a defect of
// that provider, not a reason for a switch here.
package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// Faults is what a fake of the root lets the suite do. A provider without a
// network (the ring) passes nil, and the cases that need it are not run.
type Faults interface {
	// Down makes the root unreachable (timeouts and 5xx), or reachable again.
	Down(bool)
	// Refuse makes the root refuse every request (the identity has lost its right
	// or the key is disabled), or accept them again.
	Refuse(bool)
	// Calls is the number of requests that reached the root so far.
	Calls() int
	// Rotate gives the root a new key version: new wraps use it, wrapped keys
	// of the old version must still open. A fake that has none returns false.
	Rotate() bool
}

// Subject is a provider under test.
type Subject struct {
	Root   objcrypt.RootWrapper
	Faults Faults
	// MaxAttempts is the most requests one failing call may send.
	MaxAttempts int
}

// Capabilities says which cases a provider can be put through. A case that a
// provider can not take is not registered, so it shows in no run as a skip: a
// provider without a switch for faults (the ring, a real server) is not asked
// to fail on request, and one whose key versions the fake can not move (AWS KMS
// rotates inside one key id) is not asked to rotate.
type Capabilities struct {
	// Remote: the root makes requests, so a cancelled context must stop them.
	Remote bool
	// Faults: Subject.Faults is set and Down and Refuse work.
	Faults bool
	// Rotation: Faults.Rotate gives the root a new key version.
	Rotation bool
}

// Run runs every case, for a fake that has all capabilities.
func Run(t *testing.T, newSubject func(t *testing.T) Subject) {
	t.Helper()
	RunWith(t, Capabilities{Remote: true, Faults: true, Rotation: true}, newSubject)
}

// RunWith runs the cases the capabilities allow, each on a fresh Subject.
func RunWith(t *testing.T, caps Capabilities, newSubject func(t *testing.T) Subject) {
	t.Helper()
	cases := []struct {
		name string
		run  func(t *testing.T, s Subject)
		need bool
	}{
		{"round trip", roundTrip, true},
		{"wrapping is random", wrappingIsRandom, true},
		{"bound to the project", boundToProject, true},
		{"bound to the version", boundToVersion, true},
		{"tampered wrapped key", tampered, true},
		{"invalid input", invalidInput, true},
		{"errors carry no key material", noKeyMaterialInErrors, true},
		{"cancelled context", cancelled, caps.Remote},
		{"concurrent use", concurrent, true},
		{"root not reachable", unreachable, caps.Faults},
		{"root refuses", refuses, caps.Faults},
		{"root key rotation keeps old keys open", rotates, caps.Faults && caps.Rotation},
	}
	for _, c := range cases {
		if c.need {
			t.Run(c.name, func(t *testing.T) { c.run(t, newSubject(t)) })
		}
	}
}

func newRef(version uint32) objcrypt.KeyRef {
	project, err := objectids.ParseProjectID(uuid.NewString())
	if err != nil {
		panic(err)
	}
	return objcrypt.KeyRef{Project: project, Version: version}
}

func newKey() []byte {
	key := make([]byte, objcrypt.KeySize)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return key
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func roundTrip(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatalf("wrap: %v", err)
	}
	if wrapped.RootKeyID == "" || len(wrapped.Ciphertext) == 0 || s.Root.KeyID() == "" {
		t.Fatalf("wrap gave no root key id or no ciphertext: %q", wrapped.RootKeyID)
	}
	if bytes.Contains(wrapped.Ciphertext, key) {
		t.Fatal("the wrapped key holds the key in the clear")
	}
	opened, err := s.Root.Unwrap(ctxT(t), ref, wrapped)
	if err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	if !bytes.Equal(opened, key) {
		t.Fatal("unwrap did not return the key that was wrapped")
	}
}

func wrappingIsRandom(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	a, err1 := s.Root.Wrap(ctxT(t), ref, key)
	b, err2 := s.Root.Wrap(ctxT(t), ref, key)
	if err1 != nil || err2 != nil {
		t.Fatalf("wrap: %v, %v", err1, err2)
	}
	if bytes.Equal(a.Ciphertext, b.Ciphertext) {
		t.Fatal("two wraps of one key are equal: the nonce is not random")
	}
}

func refusedNotUnreachable(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: opened", what)
	}
	if errors.Is(err, objectroots.ErrUnreachable) {
		t.Fatalf("%s: reported as not reachable: %v", what, err)
	}
}

func boundToProject(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	other := objcrypt.KeyRef{Project: newRef(1).Project, Version: 1}
	opened, err := s.Root.Unwrap(ctxT(t), other, wrapped)
	refusedNotUnreachable(t, "a wrapped key under another project", err)
	if opened != nil {
		t.Fatal("a key was returned with the error")
	}
}

func boundToVersion(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	ref.Version = 2
	_, err = s.Root.Unwrap(ctxT(t), ref, wrapped)
	refusedNotUnreachable(t, "a wrapped key under another version", err)
}

func tampered(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(b []byte) []byte{
		func(b []byte) []byte { b[len(b)-2] ^= 1; return b },
		func(b []byte) []byte { return b[:len(b)-4] },
		func(b []byte) []byte { return append(b, 'A', 'A') },
	} {
		clone := objcrypt.WrappedKey{RootKeyID: wrapped.RootKeyID, Ciphertext: change(bytes.Clone(wrapped.Ciphertext))}
		opened, err := s.Root.Unwrap(ctxT(t), ref, clone)
		if err == nil && bytes.Equal(opened, key) {
			t.Fatal("a changed wrapped key opened as the original")
		}
		if err == nil {
			t.Fatal("a changed wrapped key opened")
		}
	}
}

func invalidInput(t *testing.T, s Subject) {
	if _, err := s.Root.Wrap(ctxT(t), objcrypt.KeyRef{}, newKey()); !errors.Is(err, objcrypt.ErrInvalidKey) {
		t.Fatalf("wrap without a reference = %v", err)
	}
	if _, err := s.Root.Wrap(ctxT(t), newRef(1), newKey()[:16]); !errors.Is(err, objcrypt.ErrInvalidKey) {
		t.Fatalf("wrap of a short key = %v", err)
	}
	if _, err := s.Root.Unwrap(ctxT(t), objcrypt.KeyRef{}, objcrypt.WrappedKey{Ciphertext: []byte("x")}); err == nil {
		t.Fatal("unwrap without a reference opened")
	}
	if _, err := s.Root.Unwrap(ctxT(t), newRef(1), objcrypt.WrappedKey{}); err == nil {
		t.Fatal("unwrap of nothing opened")
	}
}

func noKeyMaterialInErrors(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	bad := objcrypt.WrappedKey{RootKeyID: wrapped.RootKeyID, Ciphertext: append(bytes.Clone(wrapped.Ciphertext), 'Z')}
	_, err1 := s.Root.Unwrap(ctxT(t), newRef(1), wrapped)
	_, err2 := s.Root.Unwrap(ctxT(t), ref, bad)
	for _, err := range []error{err1, err2} {
		if err == nil {
			continue
		}
		text := err.Error()
		for _, secret := range []string{
			string(key), hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key),
			base64.RawURLEncoding.EncodeToString(key), string(wrapped.Ciphertext),
			base64.StdEncoding.EncodeToString(wrapped.Ciphertext),
		} {
			if strings.Contains(text, secret) {
				t.Fatalf("an error holds key material: %q", text)
			}
		}
	}
}

func cancelled(t *testing.T, s Subject) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := s.Root.Wrap(ctx, newRef(1), newKey()); err == nil {
		t.Fatal("wrap with a cancelled context succeeded")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("a cancelled call kept going")
	}
}

func concurrent(t *testing.T, s Subject) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ref, key := newRef(1), newKey()
			wrapped, err := s.Root.Wrap(context.Background(), ref, key)
			if err != nil {
				t.Errorf("wrap: %v", err)
				return
			}
			opened, err := s.Root.Unwrap(context.Background(), ref, wrapped)
			if err != nil || !bytes.Equal(opened, key) {
				t.Errorf("unwrap: %v", err)
			}
		}()
	}
	wg.Wait()
}

func unreachable(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	s.Faults.Down(true)
	before := s.Faults.Calls()
	_, err = s.Root.Unwrap(ctxT(t), ref, wrapped)
	if !errors.Is(err, objectroots.ErrUnreachable) || errors.Is(err, objectroots.ErrRefused) {
		t.Fatalf("a root that is down = %v, want not reachable", err)
	}
	if calls := s.Faults.Calls() - before; calls < 2 || calls > s.MaxAttempts {
		t.Fatalf("a failing call sent %d requests, want 2 to %d (bounded retry)", calls, s.MaxAttempts)
	}
	if _, err = s.Root.Wrap(ctxT(t), ref, key); !errors.Is(err, objectroots.ErrUnreachable) {
		t.Fatalf("wrap on a root that is down = %v", err)
	}
	s.Faults.Down(false)
	opened, err := s.Root.Unwrap(ctxT(t), ref, wrapped)
	if err != nil || !bytes.Equal(opened, key) {
		t.Fatalf("after the root came back: %v", err)
	}
}

func refuses(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	wrapped, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	s.Faults.Refuse(true)
	before := s.Faults.Calls()
	_, err = s.Root.Unwrap(ctxT(t), ref, wrapped)
	if !errors.Is(err, objectroots.ErrRefused) || errors.Is(err, objectroots.ErrUnreachable) {
		t.Fatalf("a root that refuses = %v, want refused", err)
	}
	if calls := s.Faults.Calls() - before; calls != 1 {
		t.Fatalf("a refusal was sent %d times, want 1 (no retry)", calls)
	}
	if _, err = s.Root.Wrap(ctxT(t), ref, key); !errors.Is(err, objectroots.ErrRefused) {
		t.Fatalf("wrap on a root that refuses = %v", err)
	}
}

func rotates(t *testing.T, s Subject) {
	ref, key := newRef(1), newKey()
	old, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Faults.Rotate() {
		t.Fatal("the subject claims rotation and the fake did not rotate")
	}
	fresh, err := s.Root.Wrap(ctxT(t), ref, key)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.RootKeyID == old.RootKeyID {
		t.Fatalf("a new root key version is not named: %q", fresh.RootKeyID)
	}
	for _, w := range []objcrypt.WrappedKey{old, fresh} {
		opened, err := s.Root.Unwrap(ctxT(t), ref, w)
		if err != nil || !bytes.Equal(opened, key) {
			t.Fatalf("unwrap after a root rotation: %v", err)
		}
	}
}

// Switches is the part of Faults that every fake shares: the two switches and
// the counter. A fake embeds it, calls Enter at the start of each request and
// answers as the switches say. Rotate answers false; a fake with key versions
// replaces it.
type Switches struct {
	mu            sync.Mutex
	down, refused bool
	calls         int
}

var _ Faults = (*Switches)(nil)

// Enter counts a request and reports how the fake must answer it.
func (s *Switches) Enter() (down, refuse bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.down, s.refused
}

// Down implements Faults.
func (s *Switches) Down(v bool) { s.mu.Lock(); s.down = v; s.mu.Unlock() }

// Refuse implements Faults.
func (s *Switches) Refuse(v bool) { s.mu.Lock(); s.refused = v; s.mu.Unlock() }

// Calls implements Faults.
func (s *Switches) Calls() int { s.mu.Lock(); defer s.mu.Unlock(); return s.calls }

// Rotate implements Faults: no key versions.
func (s *Switches) Rotate() bool { return false }

// NoSleep is a Policy.Sleep that does not wait, so the tests of retries are fast.
func NoSleep(context.Context, time.Duration) error { return nil }
