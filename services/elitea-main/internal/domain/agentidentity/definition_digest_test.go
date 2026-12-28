package agentidentity

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/google/uuid"
)

func proj(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
func app(n uint64) objectids.ApplicationID {
	return objectids.ApplicationIDFromTestNumber(n)
}
func ver(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

// The canonical root digest is the nested-child framing, spelled out here
// independently, and equals a captured root source's
// source_definition_sha256 for the same bytes.
func TestVersionDefinitionDigestIsTheFrozenDefinitionFraming(t *testing.T) {
	definition := []byte(`{"id":"00000000-0000-0000-0000-000000000041","instructions":"Authored source","tools":[]}`)
	got, err := VersionDefinitionDigest(proj(7), app(31), ver(41), definition)
	if err != nil {
		t.Fatal(err)
	}
	p, a, v := proj(7), app(31), ver(41)
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(definition)))
	hash := sha256.New()
	hash.Write([]byte("elitea.runtime.application-definition.v2\x00"))
	hash.Write(p[:])
	hash.Write(a[:])
	hash.Write(v[:])
	hash.Write(length[:])
	hash.Write(definition)
	if want := hash.Sum(nil); hex.EncodeToString(got[:]) != hex.EncodeToString(want) {
		t.Fatalf("digest %x, want %x", got, want)
	}
	source, err := scope.NewSourceWire(proj(7), objectids.UserIDFromTestNumber(5), app(31), ver(41), definition)
	if err != nil {
		t.Fatal(err)
	}
	if source.SourceDefinitionSHA256 != hex.EncodeToString(got[:]) {
		t.Fatalf("source_definition_sha256 %s, digest %x", source.SourceDefinitionSHA256, got)
	}
}

// What the server computes for a version is what the switch command writes for
// a row it computes again, byte for byte; and neither is the old number form.
func TestVersionDefinitionDigestEqualsTheSwitchDigestAndNotTheLegacyOne(t *testing.T) {
	definition := []byte(`{"instructions":"a"}`)
	p, a, v := proj(7), app(31), ver(41)
	got, err := VersionDefinitionDigest(p, a, v, definition)
	if err != nil {
		t.Fatal(err)
	}
	switched, err := VersionDefinitionDigestGUID(uuid.UUID(p), uuid.UUID(a), uuid.UUID(v), definition)
	if err != nil {
		t.Fatal(err)
	}
	if got != switched {
		t.Fatalf("server digest %x, switch digest %x", got, switched)
	}
	legacy, err := LegacyVersionDefinitionDigest(7, 31, 41, definition)
	if err != nil {
		t.Fatal(err)
	}
	if legacy == got {
		t.Fatal("the legacy digest equals the GUID digest")
	}
	if _, err := LegacyVersionDefinitionDigest(0, 31, 41, definition); err == nil {
		t.Fatal("legacy project 0 was digested")
	}
}

// Every input is bound: another project, version or byte is another digest.
func TestVersionDefinitionDigestBindsEveryInput(t *testing.T) {
	definition := []byte(`{"instructions":"a"}`)
	base, _ := VersionDefinitionDigest(proj(7), app(31), ver(41), definition)
	for name, other := range map[string]func() ([32]byte, error){
		"project": func() ([32]byte, error) { return VersionDefinitionDigest(proj(8), app(31), ver(41), definition) },
		"app":     func() ([32]byte, error) { return VersionDefinitionDigest(proj(7), app(32), ver(41), definition) },
		"version": func() ([32]byte, error) { return VersionDefinitionDigest(proj(7), app(31), ver(42), definition) },
		"definition": func() ([32]byte, error) {
			return VersionDefinitionDigest(proj(7), app(31), ver(41), []byte(`{"instructions":"b"}`))
		},
	} {
		got, err := other()
		if err != nil || got == base {
			t.Fatalf("%s: %x, %v", name, got, err)
		}
	}
	for _, bad := range [][]byte{nil, {}} {
		if _, err := VersionDefinitionDigest(proj(7), app(31), ver(41), bad); err == nil {
			t.Fatal("an empty definition was digested")
		}
	}
	if _, err := VersionDefinitionDigest(objectids.ProjectID{}, app(31), ver(41), definition); err == nil {
		t.Fatal("no project was digested")
	}
}
