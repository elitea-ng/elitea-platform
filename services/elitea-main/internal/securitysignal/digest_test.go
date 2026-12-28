package securitysignal

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// fakeKeys is a KeySource for tests.
type fakeKeys struct {
	keys []DigestKey
	err  error
}

func (f fakeKeys) DigestKeys() ([]DigestKey, error) { return f.keys, f.err }

var (
	keyA = DigestKey{ID: "2026-11", Secret: []byte(strings.Repeat("a", 32)), Created: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	keyB = DigestKey{ID: "2026-12", Secret: []byte(strings.Repeat("b", 32)), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
)

func dedupFields(subject string) DedupFields {
	return DedupFields{
		Type: "access.authz_denied", ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), Subject: subject, Agent: "42",
		Detector:    &SignalDetector{Component: "main", Name: "authz", Type: "policy"},
		Disposition: DispositionRejected,
	}
}

func mustDedup(t *testing.T, ks KeySource, f DedupFields) string {
	t.Helper()
	v, err := DedupKey(ks, f)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDedupKeyOfTwoUsersDiffersAndNeedsTheKey(t *testing.T) {
	ks := fakeKeys{keys: []DigestKey{keyA}}
	alice, bob := mustDedup(t, ks, dedupFields(testSurrogate)), mustDedup(t, ks, dedupFields("0a7c9e2f-3b6d-4f8a-9c1e-5d2b7f4a6e80"))
	if alice == bob {
		t.Fatal("two users have the same dedup key")
	}
	if !strings.HasPrefix(alice, "2026-11:") || len(alice) != len("2026-11:")+64 {
		t.Fatalf("dedup key lacks the key id prefix: %s", alice)
	}
	if !keyedShaped(alice) {
		t.Fatal("dedup key is not in the keyed form")
	}
	// The same inputs under another secret with the same id: a different
	// value, so the key cannot be reproduced without the secret.
	other := DigestKey{ID: keyA.ID, Secret: []byte(strings.Repeat("z", 32)), Created: keyA.Created}
	if mustDedup(t, fakeKeys{keys: []DigestKey{other}}, dedupFields(testSurrogate)) == alice {
		t.Fatal("dedup key does not depend on the secret")
	}
	// Deterministic: the same inputs and key give the same value.
	if mustDedup(t, ks, dedupFields(testSurrogate)) != alice {
		t.Fatal("dedup key is not deterministic")
	}
	// The value is not a plain hash of the inputs: nothing of them shows.
	if strings.Contains(alice, testSurrogate) || strings.Contains(alice, "authz") {
		t.Fatal("dedup key shows an input")
	}
}

func TestDedupKeyCoversEveryFieldAndOnlyUsesTheClientKeyWithoutASubject(t *testing.T) {
	ks := fakeKeys{keys: []DigestKey{keyA}}
	base := mustDedup(t, ks, dedupFields(testSurrogate))
	changes := map[string]func(*DedupFields){
		"type":        func(f *DedupFields) { f.Type = "access.authn_failed" },
		"project":     func(f *DedupFields) { f.ProjectID = objectids.ProjectIDFromTestNumber(uint64(4)) },
		"subject":     func(f *DedupFields) { f.Subject = "" },
		"agent":       func(f *DedupFields) { f.Agent = "43" },
		"detector":    func(f *DedupFields) { f.Detector.Name = "authz2" },
		"disposition": func(f *DedupFields) { f.Disposition = DispositionBlocked },
		// Length prefixes: moving a byte across a field boundary changes
		// the value.
		"boundary": func(f *DedupFields) { f.Agent, f.Detector.Component = "4", "2main" },
	}
	for name, change := range changes {
		f := dedupFields(testSurrogate)
		change(&f)
		if mustDedup(t, ks, f) == base {
			t.Fatalf("%s is not covered by the dedup key", name)
		}
	}
	withClient := dedupFields(testSurrogate)
	withClient.ClientKey = "203.0.113.7"
	if mustDedup(t, ks, withClient) != base {
		t.Fatal("the client key is part of the dedup key of a signal with a subject")
	}
	a, b := dedupFields(""), dedupFields("")
	a.ClientKey, b.ClientKey = "203.0.113.7", "203.0.113.8"
	if mustDedup(t, ks, a) == mustDedup(t, ks, b) {
		t.Fatal("two client keys of a signal with no subject have the same dedup key")
	}
}

func TestDedupKeyAndContentDigestNeverCollide(t *testing.T) {
	ks := fakeKeys{keys: []DigestKey{keyA}}
	d, err := ContentDigest(ks, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := ClientKeyDigest(ks, "x")
	if err != nil {
		t.Fatal(err)
	}
	if d == c || d == mustDedup(t, ks, DedupFields{Type: "x"}) {
		t.Fatal("two purposes give the same value over the same bytes")
	}
	if ok, err := VerifyContentDigest(ks, []byte("x"), d); err != nil || !ok {
		t.Fatalf("content digest does not verify: %v", err)
	}
	if ok, _ := VerifyContentDigest(ks, []byte("y"), d); ok {
		t.Fatal("content digest verifies for other content")
	}
}

func TestKeyRotationSignsWithTheNewestAndVerifiesBoth(t *testing.T) {
	f := dedupFields(testSurrogate)
	withA := mustDedup(t, fakeKeys{keys: []DigestKey{keyA}}, f)
	// The overlap: both keys held, in either order; the newest signs.
	both := fakeKeys{keys: []DigestKey{keyB, keyA}}
	withB := mustDedup(t, both, f)
	if withA == withB {
		t.Fatal("key A and key B give the same dedup key")
	}
	if id, _ := DigestKeyID(withB); id != keyB.ID {
		t.Fatalf("the newest key does not sign: %s", withB)
	}
	if id, _ := DigestKeyID(withA); id != keyA.ID {
		t.Fatalf("prefix of key A: %s", withA)
	}
	for _, v := range []string{withA, withB} {
		if ok, err := VerifyDedupKey(both, f, v); err != nil || !ok {
			t.Fatalf("a verifier holding both keys refuses %s: %v", v, err)
		}
	}
	// A value made with A, relabelled as B, does not verify.
	forged := keyB.ID + withA[len(keyA.ID):]
	if ok, _ := VerifyDedupKey(both, f, forged); ok {
		t.Fatal("a value verifies under a key id that did not make it")
	}
	// After A is retired its values name a key that is no longer held.
	if _, err := VerifyDedupKey(fakeKeys{keys: []DigestKey{keyB}}, f, withA); !errors.Is(err, ErrUnknownDigestKey) {
		t.Fatalf("retired key: %v", err)
	}
	if ok, err := VerifyDedupKey(both, f, "not-keyed"); ok || err != nil {
		t.Fatalf("a value not in the keyed form: %v %v", ok, err)
	}
}

func TestKeySourceIsValidated(t *testing.T) {
	short := keyA
	short.Secret = []byte("short")
	long := keyA
	long.ID = strings.Repeat("k", 33)
	colon := keyA
	colon.ID = "a:b"
	sameTime := keyB
	sameTime.Created = keyA.Created
	sameID := keyB
	sameID.ID = keyA.ID
	cases := map[string]KeySource{
		"nil source":        nil,
		"source error":      fakeKeys{err: errors.New("unmounted")},
		"no key":            fakeKeys{},
		"three keys":        fakeKeys{keys: []DigestKey{keyA, keyB, {ID: "c", Secret: keyA.Secret, Created: time.Now()}}},
		"short secret":      fakeKeys{keys: []DigestKey{short}},
		"key id too long":   fakeKeys{keys: []DigestKey{long}},
		"key id with colon": fakeKeys{keys: []DigestKey{colon}},
		"same created time": fakeKeys{keys: []DigestKey{keyA, sameTime}},
		"duplicate key id":  fakeKeys{keys: []DigestKey{keyA, sameID}},
	}
	for name, ks := range cases {
		if _, err := DedupKey(ks, dedupFields(testSurrogate)); !errors.Is(err, ErrNoDigestKey) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := ContentDigest(ks, nil); !errors.Is(err, ErrNoDigestKey) {
			t.Fatalf("%s: content digest: %v", name, err)
		}
	}
	// The longest key id still fits the schema's 128 characters.
	maxID := keyA
	maxID.ID = strings.Repeat("k", 32)
	v := mustDedup(t, fakeKeys{keys: []DigestKey{maxID}}, dedupFields(testSurrogate))
	if len(v) > 128 {
		t.Fatalf("a keyed value is %d characters", len(v))
	}
}

func TestKeySourceErrorNeverShowsTheSecret(t *testing.T) {
	bad := DigestKey{ID: "x y", Secret: []byte("s3cr3t-value-that-is-not-shown!!"), Created: keyA.Created}
	_, err := DedupKey(fakeKeys{keys: []DigestKey{bad}}, DedupFields{})
	if err == nil || strings.Contains(err.Error(), string(bad.Secret)) {
		t.Fatalf("error: %v", err)
	}
}
