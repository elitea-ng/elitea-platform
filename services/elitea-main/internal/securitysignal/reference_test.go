package securitysignal

// The notice reference (ADR-0058 E6.8, issue 2680): its format against the
// case file both modules read, its randomness, where ingest mints one, and
// that no ledger, chained or exported type has a field for it.

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
)

const referenceCaseFile = "testdata/notice-reference-cases.json"

type referenceCases struct {
	Length  int      `json:"length"`
	Valid   []string `json:"valid"`
	Invalid []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"invalid"`
}

func readReferenceCases(t *testing.T) referenceCases {
	t.Helper()
	raw, err := os.ReadFile(referenceCaseFile)
	if err != nil {
		t.Fatal(err)
	}
	var c referenceCases
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Length != 2*ReferenceBytes || len(c.Valid) == 0 || len(c.Invalid) == 0 {
		t.Fatalf("case file: %+v", c)
	}
	return c
}

func TestReferenceFormatMatchesTheSharedCases(t *testing.T) {
	c := readReferenceCases(t)
	for _, v := range c.Valid {
		if !ValidReference(v) {
			t.Errorf("valid case %q refused", v)
		}
		if _, err := referenceUUID(v); err != nil {
			t.Errorf("valid case %q: %v", v, err)
		}
	}
	for _, v := range c.Invalid {
		if ValidReference(v.Value) {
			t.Errorf("%s: %q accepted", v.Name, v.Value)
		}
		if _, err := referenceUUID(v.Value); err == nil {
			t.Errorf("%s: %q converted", v.Name, v.Value)
		}
	}
}

func TestNewReferenceIsSixteenRandomBytesAsLowerHex(t *testing.T) {
	c := readReferenceCases(t)
	seen := map[string]bool{}
	for range 64 {
		ref := NewReference()
		if len(ref) != c.Length || !ValidReference(ref) || strings.ToLower(ref) != ref {
			t.Fatalf("NewReference() = %q", ref)
		}
		b, err := hex.DecodeString(ref)
		if err != nil || len(b) != ReferenceBytes {
			t.Fatalf("%q is not %d bytes: %v", ref, ReferenceBytes, err)
		}
		if seen[ref] {
			t.Fatalf("NewReference repeated %q", ref)
		}
		seen[ref] = true
		u, _ := referenceUUID(ref)
		if formatReference(u) != ref {
			t.Fatalf("round trip of %q gave %q", ref, formatReference(u))
		}
	}
}

// A reference is random, never derived: ingest mints two different values
// for two signals with the same event id, and neither is the event id.
func TestReferencesMintedForTheSameEventIDDiffer(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	in := validInput()
	a, err := ing.prepare(t.Context(), &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ing.prepare(t.Context(), &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	eventHex := strings.ReplaceAll(in.EventID, "-", "")
	switch {
	case !ValidReference(a.in.NoticeReference) || !ValidReference(b.in.NoticeReference):
		t.Fatalf("minted %q and %q", a.in.NoticeReference, b.in.NoticeReference)
	case a.in.NoticeReference == b.in.NoticeReference:
		t.Fatalf("two references for event %s are equal: %q", in.EventID, a.in.NoticeReference)
	case a.in.NoticeReference == eventHex || b.in.NoticeReference == eventHex:
		t.Fatal("a minted reference is the event id")
	}
}

func TestIngestMintsAReferenceOnlyForARefusalAPersonSees(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	for _, c := range []struct {
		name  string
		input func() Input
		mint  bool
	}{
		{"a blocked injection", validInput, true},
		{"a blocked secret", func() Input {
			in := validInput()
			in.Type, in.Actor.Role = "content.secret", "subject"
			return in
		}, true},
		{"a throttled call", func() Input {
			in := validInput()
			in.Type, in.Disposition, in.Actor.Role = "resource.rate_limited", DispositionThrottled, "subject"
			return in
		}, true},
		{"a flagged secret lets the request through", func() Input {
			in := validInput()
			in.Type, in.Disposition, in.Actor.Role = "content.secret", DispositionFlagged, "subject"
			return in
		}, false},
		{"a platform signal", func() Input {
			in := validInput()
			in.Type, in.Disposition, in.Actor.Role, in.ProjectID = "platform.sink_changed", DispositionObserved, "subject", objectids.ProjectIDFromTestNumber(uint64(0))
			return in
		}, false},
		{"a pre-authentication signal", func() Input {
			in := validInput()
			in.preAuth = true
			return in
		}, false},
	} {
		p, err := ing.prepare(t.Context(), &recordingTx{}, c.input())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := p.in.NoticeReference != ""; got != c.mint {
			t.Errorf("%s: minted %q, want a reference %v", c.name, p.in.NoticeReference, c.mint)
		}
	}
	// A producer's reference is kept as it came.
	in := validInput()
	in.NoticeReference = NewReference()
	if p, err := ing.prepare(t.Context(), &recordingTx{}, in); err != nil || p.in.NoticeReference != in.NoticeReference {
		t.Fatalf("producer reference: %q, %v", p.in.NoticeReference, err)
	}
}

// Every notice type is a registered type that can refuse, every kind has a
// type, and only a refusal has a kind.
func TestNoticeTypesAreRegisteredRefusals(t *testing.T) {
	r, err := buildRegistry(builtinSets, builtinDetectors)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[NoticeKind]bool{}
	for name, kind := range noticeTypes {
		typ, ok := r.Lookup(name)
		if !ok {
			t.Errorf("notice type %s is not registered", name)
			continue
		}
		if !slices.Contains(NoticeKinds(), kind) {
			t.Errorf("%s: kind %q is not a notice kind", name, kind)
		}
		kinds[kind] = true
		refuses := false
		for _, d := range typ.Dispositions {
			k, ok := NoticeKindOf(name, d)
			refuses = refuses || ok
			if ok != slices.Contains(refusalDispositions, d) || ok && k != kind {
				t.Errorf("NoticeKindOf(%s, %s) = %q, %v", name, d, k, ok)
			}
		}
		if !refuses {
			t.Errorf("notice type %s has no refusing disposition", name)
		}
	}
	for _, k := range NoticeKinds() {
		if !kinds[k] {
			t.Errorf("notice kind %s has no signal type", k)
		}
	}
	for _, name := range []string{"platform.signal_dropped", "access.authn_failed", "derived.admin_membership_spread"} {
		if k, ok := NoticeKindOf(name, DispositionBlocked); ok {
			t.Errorf("%s has notice kind %s", name, k)
		}
	}
}

// The reference is stored only in security_signal_references: the ledger
// row, the entry, the chained signal and the canonical form have no field
// that could hold it.
func TestTheLedgerRowHasNoFieldForTheReference(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[Row](), reflect.TypeFor[Entry](), reflect.TypeFor[Signal](), reflect.TypeFor[Canonical](),
	} {
		walkFields(t, typ.Name(), typ, map[reflect.Type]bool{})
	}
}

func walkFields(t *testing.T, path string, typ reflect.Type, seen map[reflect.Type]bool) {
	t.Helper()
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || seen[typ] || typ.PkgPath() != reflect.TypeFor[Row]().PkgPath() {
		return
	}
	seen[typ] = true
	for f := range typ.Fields() {
		name := strings.ToLower(f.Name)
		tag := strings.ToLower(f.Tag.Get("json"))
		if strings.Contains(name, "notice") || strings.Contains(tag, "notice") {
			t.Errorf("%s.%s can hold the notice reference", path, f.Name)
		}
		walkFields(t, path+"."+f.Name, f.Type, seen)
	}
}

// The lookups take a row id; zero or a negative id finds nothing without a
// query.
func TestReferenceLookupsRefuseNoID(t *testing.T) {
	for _, id := range []int64{0, -1} {
		if ref, ok, err := ReferenceOfSignal(t.Context(), nil, id); ok || err != nil || ref != "" {
			t.Errorf("ReferenceOfSignal(%d) = %q, %v, %v", id, ref, ok, err)
		}
	}
	if ref, ok, err := ReferenceOfWindow(t.Context(), nil, objectids.ObjectID{}); ok || err != nil || ref != "" {
		t.Errorf("ReferenceOfWindow(zero) = %q, %v, %v", ref, ok, err)
	}
	if _, _, err := ResolveReference(t.Context(), nil, uuid.NewString()); err == nil {
		t.Error("ResolveReference took an event id's form")
	}
}
