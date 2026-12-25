package executionchildscope

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func proj(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }
func app(n uint64) objectids.ApplicationID {
	return objectids.ApplicationIDFromTestNumber(n)
}
func ver(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func TestOriginalSourceReferenceBindsExactMainBytesFrameAndActor(t *testing.T) {
	raw := []byte(`{"agent_type":"pipeline","instructions":"nodes:\n  fetch:\n    type: http\n","large":184467440737095516170000000000000001,"value":1.0,"meta":{"debug":false}}`)
	wire, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), app(31), ver(41), raw)
	if err != nil {
		t.Fatal(err)
	}
	ref := wire.Reference()
	if ref.Validate() != nil || ref.SourceDefinitionSHA256 != FrozenDefinitionDigest(proj(7), app(31), ver(41), raw) {
		t.Fatal("source did not reuse Main exact bytes/frame")
	}
	source, err := DecodeSourceWire(wire.CanonicalBytes(), raw, ref, proj(7), objectids.UserIDFromTestNumber(11))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(source.PreRedemptionVersion, raw) || source.Reference != ref || source.Instructions != "nodes:\n  fetch:\n    type: http\n" {
		t.Fatal("source bytes changed")
	}
	for _, spec := range []struct {
		name    string
		project objectids.ProjectID
		actor   objectids.UserID
		raw     []byte
		ref     SourceReference
	}{{"foreign actor", proj(7), objectids.UserIDFromTestNumber(12), raw, ref}, {"foreign project", proj(8), objectids.UserIDFromTestNumber(11), raw, ref}, {"numeric token", proj(7), objectids.UserIDFromTestNumber(11), bytes.Replace(raw, []byte(`"value":1.0`), []byte(`"value":1`), 1), ref}, {"key order", proj(7), objectids.UserIDFromTestNumber(11), []byte(`{"instructions":"nodes:\n  fetch:\n    type: http\n","agent_type":"pipeline","large":184467440737095516170000000000000001,"value":1.0,"meta":{"debug":false}}`), ref}, {"wrong source id", proj(7), objectids.UserIDFromTestNumber(11), raw, func() SourceReference { r := ref; r.SourceID = Digest([]byte("other")); return r }()}} {
		t.Run(spec.name, func(t *testing.T) {
			if _, err := DecodeSourceWire(wire.CanonicalBytes(), spec.raw, spec.ref, spec.project, spec.actor); err == nil {
				t.Fatal("altered source accepted")
			}
		})
	}
	source.PreRedemptionVersion[0] = '!'
	source.CanonicalWire[0] = '!'
	if raw[0] != '{' || wire.CanonicalBytes()[0] != '{' {
		t.Fatal("caller mutation changed stored source")
	}
}
func TestOriginalSourceReferenceSavedAndEphemeralSelectorsStayDistinct(t *testing.T) {
	raw := []byte(`{"agent_type":"agent","instructions":"Unsaved declaration","tools":[]}`)
	saved, _ := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), app(31), ver(41), raw)
	ephemeral, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationID{}, objectids.ApplicationVersionID{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if ephemeral.Kind != "ephemeral_definition" || ephemeral.Reference().Validate() != nil || ephemeral.SourceDefinitionSHA256 == saved.SourceDefinitionSHA256 || ephemeral.SourceID == saved.SourceID {
		t.Fatal("ephemeral and saved selectors collided")
	}
	for _, ids := range []struct {
		app objectids.ApplicationID
		ver objectids.ApplicationVersionID
	}{{objectids.ApplicationID{}, ver(41)}, {app(31), objectids.ApplicationVersionID{}}} {
		if _, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), ids.app, ids.ver, raw); err == nil {
			t.Fatal("partial saved selector accepted")
		}
	}
	// Reference is deliberately distinct from the Rust compiler definition digest.
	if ephemeral.SourceDefinitionSHA256 == Digest([]byte("compiler-bound-definition")) {
		t.Fatal("unrelated compiler digest unexpectedly matched")
	}
}
func TestOriginalSourceWireStrictCanonicalBoundedAndNoEditableIdentity(t *testing.T) {
	raw := []byte(`{"instructions":"source","source_definition":{"source_id":"editable"},"meta":{"frozen_definition_sha256":"editable"}}`)
	wire, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), app(31), ver(41), raw)
	if err != nil {
		t.Fatal(err)
	}
	if wire.SourceDefinitionSHA256 == "editable" || wire.SourceID == "editable" {
		t.Fatal("editable metadata selected source")
	}
	for _, candidate := range [][]byte{append(wire.CanonicalBytes(), []byte(` {}`)...), append([]byte(" "), wire.CanonicalBytes()...), bytes.Replace(wire.CanonicalBytes(), []byte(`"revision":1`), []byte(`"revision":1,"unexpected":true`), 1), bytes.Replace(wire.CanonicalBytes(), []byte(`"revision":1`), []byte(`"revision":1,"revision":1`), 1)} {
		if _, err := DecodeSourceWire(candidate, raw, wire.Reference(), proj(7), objectids.UserIDFromTestNumber(11)); err == nil {
			t.Fatal("noncanonical source wire accepted")
		}
	}
	oversized, _ := json.Marshal(map[string]string{"instructions": string(bytes.Repeat([]byte{'x'}, MaxDefinitionBytes))})
	if _, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), app(31), ver(41), oversized); err == nil {
		t.Fatal("oversize source accepted")
	}
}

// An ephemeral definition has no application and no version: the wire omits
// both, and never writes the nil GUID. A saved one writes canonical GUID text.
func TestSourceWireWritesGUIDsAndOmitsAnAbsentObject(t *testing.T) {
	raw := []byte(`{"agent_type":"agent","instructions":"x","tools":[]}`)
	saved, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), app(31), ver(41), raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(saved.CanonicalBytes(), []byte(`"resource_project_id":"00000000-0000-0000-0000-000000000007","actor_id":"00000000-0000-0000-0000-000000000011","application_id":"00000000-0000-0000-0000-000000000031","version_id":"00000000-0000-0000-0000-000000000041"`)) {
		t.Fatalf("saved wire %s", saved.CanonicalBytes())
	}
	ephemeral, err := NewSourceWire(proj(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationID{}, objectids.ApplicationVersionID{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ephemeral.CanonicalBytes(), []byte("application_id")) || bytes.Contains(ephemeral.CanonicalBytes(), []byte("version_id")) || bytes.Contains(ephemeral.CanonicalBytes(), []byte("0000-000000000000")) {
		t.Fatalf("ephemeral wire names an object: %s", ephemeral.CanonicalBytes())
	}
	if _, err := DecodeSourceWire(ephemeral.CanonicalBytes(), raw, ephemeral.Reference(), proj(7), objectids.UserIDFromTestNumber(11)); err != nil {
		t.Fatalf("ephemeral wire does not round trip: %v", err)
	}
	// A number as an id is refused, as is the nil GUID.
	for _, bad := range []string{`"application_id":31`, `"application_id":"00000000-0000-0000-0000-000000000000"`} {
		altered := bytes.Replace(saved.CanonicalBytes(), []byte(`"application_id":"00000000-0000-0000-0000-000000000031"`), []byte(bad), 1)
		if _, err := DecodeSourceWire(altered, raw, saved.Reference(), proj(7), objectids.UserIDFromTestNumber(11)); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	if _, err := NewSourceWire(objectids.ProjectID{}, objectids.UserIDFromTestNumber(11), app(31), ver(41), raw); err == nil {
		t.Fatal("a source wire without a project accepted")
	}
}

// The digest frame: domain v2, the three GUIDs as 16 raw bytes, the length as
// 64-bit big endian, the bytes. The switch command writes the same bytes for
// the rows it computes again, and the Rust side never recomputes it, so this
// test is the one pin of the layout.
func TestFrozenDefinitionDigestFrame(t *testing.T) {
	// The author of the version and of its toolkit is the GUID of a user.
	definition := []byte(`{"agent_type":"agent","author_id":"00000000-0000-0000-0000-000000000011","instructions":"Return fixture","tools":[{"author_id":"00000000-0000-0000-0000-000000000011","id":"00000000-0000-0000-0000-000000000052","name":"fixture-toolkit","settings":{},"toolkit_name":"fixture-toolkit","type":"github"}]}`)
	p, a, v := proj(17), app(31), ver(41)
	hash := sha256.New()
	hash.Write([]byte("elitea.runtime.application-definition.v2\x00"))
	hash.Write(p[:])
	hash.Write(a[:])
	hash.Write(v[:])
	hash.Write(binary.BigEndian.AppendUint64(nil, uint64(len(definition))))
	hash.Write(definition)
	want := hex.EncodeToString(hash.Sum(nil))
	if got := FrozenDefinitionDigest(p, a, v, definition); got != want {
		t.Fatalf("digest %s, want %s", got, want)
	}
	// The public vector (libs/proto/elitea/runtime/v1 and the worker fixture
	// saved-agent-fingerprint-v1.json) holds the same value.
	if want != "78f8b12710e9d94cbdbe5283eb6dc23992b1e077314c4791b3a7475864af9f8d" {
		t.Fatalf("the vector digest is %s", want)
	}
}
