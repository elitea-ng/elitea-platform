package signalpub

// The keyed content digest (ADR-0058 E1.6b, issue 2647).

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
)

type fakeDigestKeys struct {
	keys []signalkeys.SymmetricKey
	err  error
}

func (f fakeDigestKeys) ContentDigestKeys() ([]signalkeys.SymmetricKey, error) { return f.keys, f.err }

func digestKeys(ids ...string) fakeDigestKeys {
	var out fakeDigestKeys
	for n, id := range ids {
		out.keys = append(out.keys, signalkeys.SymmetricKey{ID: id, Secret: []byte(strings.Repeat(id, 32)[:32]),
			Created: time.Date(2026, 12, 1+n, 0, 0, 0, 0, time.UTC)})
	}
	return out
}

func TestContentDigestWithAKey(t *testing.T) {
	keys := digestKeys("k1")
	a, ok1 := ContentDigest(keys, "the same poisoned document")
	b, ok2 := ContentDigest(keys, "the same poisoned document")
	c, ok3 := ContentDigest(keys, "the same poisoned document.")
	if !ok1 || !ok2 || !ok3 {
		t.Fatal("no digest with a key")
	}
	if a != b {
		t.Fatalf("one text, two digests: %s %s", a, b)
	}
	if a == c {
		t.Fatal("texts that differ by one byte have the same digest")
	}
	if _, err := ParseDigest(string(a)); err != nil || !strings.HasPrefix(string(a), "k1:") {
		t.Fatalf("digest %q is not in the keyed form", a)
	}
	if strings.Contains(string(a), "poisoned") {
		t.Fatal("the digest holds the text")
	}
	// Not a plain hash: without the key the value cannot be reproduced.
	plain := sha256.Sum256([]byte("the same poisoned document"))
	if strings.HasSuffix(string(a), hex.EncodeToString(plain[:])) {
		t.Fatal("the digest is a plain hash of the text")
	}
	other, _ := ContentDigest(digestKeys("k2"), "the same poisoned document")
	if other[3:] == a[3:] {
		t.Fatal("two keys give one digest")
	}
}

// The construction is elitea-main's keyed value: length-prefixed label,
// purpose and text under HMAC-SHA256.
func TestContentDigestIsMainsConstruction(t *testing.T) {
	keys := digestKeys("k1")
	got, _ := ContentDigest(keys, "abc")
	mac := hmac.New(sha256.New, keys.keys[0].Secret)
	for _, f := range []string{"elitea.security_signal.digest.v1", "content", "abc"} {
		writeField(mac, f)
	}
	if want := "k1:" + hex.EncodeToString(mac.Sum(nil)); string(got) != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

// The newest key digests during a rotation.
func TestContentDigestUsesTheNewestKey(t *testing.T) {
	got, ok := ContentDigest(digestKeys("old", "new"), "x")
	if !ok || !strings.HasPrefix(string(got), "new:") {
		t.Fatalf("got %s", got)
	}
}

// With the key missing there is no digest, and a signal without one is
// still valid (it is published).
func TestNoDigestWithoutTheKey(t *testing.T) {
	for name, keys := range map[string]ContentDigestKeys{
		"nil":     nil,
		"missing": fakeDigestKeys{err: signalkeys.ErrKeyMissing},
		"empty":   fakeDigestKeys{},
		"bad id":  digestKeys("bad id"),
		"error":   fakeDigestKeys{err: errors.New("read failed")},
	} {
		if d, ok := ContentDigest(keys, "text"); ok || d != "" {
			t.Errorf("%s: digest %q", name, d)
		}
	}
	s := testSignal(t, 1, "content.prompt_injection")
	s.ActorRole = ActorAffected
	s.Provenance = &Provenance{Kind: "attachment", DocumentID: "812"}
	if err := s.Validate(); err != nil {
		t.Fatalf("a signal without a digest: %v", err)
	}
}
