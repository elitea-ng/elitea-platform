package agentidentity

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"

	"github.com/google/uuid"
)

func TestVersionDefinitionDigestGUIDIsTheFramingSpelledOut(t *testing.T) {
	project, app, version := uuid.MustParse("11111111-1111-4111-8111-111111111111"), uuid.MustParse("22222222-2222-4222-8222-222222222222"), uuid.MustParse("33333333-3333-4333-8333-333333333333")
	definition := []byte(`{"instructions":"a"}`)
	got, err := VersionDefinitionDigestGUID(project, app, version, definition)
	if err != nil {
		t.Fatal(err)
	}
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(definition)))
	raw := append([]byte("elitea.runtime.application-definition.v2\x00"), project[:]...)
	raw = append(raw, app[:]...)
	raw = append(raw, version[:]...)
	raw = append(raw, length[:]...)
	raw = append(raw, definition...)
	if want := sha256.Sum256(raw); got != want {
		t.Fatalf("digest %x, want %x", got, want)
	}
}

func TestVersionDefinitionDigestGUIDBindsEveryInputAndIsNotTheOldForm(t *testing.T) {
	a, b, c, d := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	definition := []byte(`{"instructions":"a"}`)
	base, err := VersionDefinitionDigestGUID(a, b, c, definition)
	if err != nil {
		t.Fatal(err)
	}
	others := map[string][32]byte{}
	others["project"], _ = VersionDefinitionDigestGUID(d, b, c, definition)
	others["app"], _ = VersionDefinitionDigestGUID(a, d, c, definition)
	others["version"], _ = VersionDefinitionDigestGUID(a, b, d, definition)
	others["definition"], _ = VersionDefinitionDigestGUID(a, b, c, []byte(`{"instructions":"b"}`))
	others["old form"], _ = LegacyVersionDefinitionDigest(1, 1, 1, definition)
	for name, other := range others {
		if other == base {
			t.Fatalf("%s does not change the digest", name)
		}
	}
	if _, err := VersionDefinitionDigestGUID(uuid.Nil, b, c, definition); err == nil {
		t.Fatal("the nil project is accepted")
	}
	if _, err := VersionDefinitionDigestGUID(a, b, c, nil); err == nil {
		t.Fatal("an empty definition is accepted")
	}
}
