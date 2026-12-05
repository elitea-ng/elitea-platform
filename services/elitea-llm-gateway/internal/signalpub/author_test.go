package signalpub

// The wire rules of author typing (ADR-0058 E1.18b, #2652): a provenance is
// carried by an injection, or by a server jailbreak that claims
// self_supplied; a record is a decimal row id or a canonical uuid.

import (
	"testing"
	"time"
)

func authorSignal(t Type, origin Origin, p *Provenance) Signal {
	s := NewSignal("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", t, "flagged", time.Unix(1, 0))
	s.Origin = origin
	s.Provenance = p
	return s
}

func TestSelfSuppliedProvenanceRides(t *testing.T) {
	self := &Provenance{Kind: "attachment", SourceRecordID: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c", SelfSupplied: true}
	plain := &Provenance{Kind: "attachment", SourceRecordID: "812"}
	for name, c := range map[string]struct {
		s  Signal
		ok bool
	}{
		"server jailbreak with the claim":       {authorSignal(TypeJailbreak, OriginServer, self), true},
		"server jailbreak without the claim":    {authorSignal(TypeJailbreak, OriginServer, plain), false},
		"client jailbreak with the claim":       {authorSignal(TypeJailbreak, OriginClient, self), false},
		"injection with the claim":              {authorSignal(TypePromptInjection, OriginServer, self), false},
		"injection with a decimal record":       {authorSignal(TypePromptInjection, OriginServer, plain), true},
		"another type with the claim":           {authorSignal("content.secret", OriginServer, self), false},
		"injection with an upper-case uuid":     {authorSignal(TypePromptInjection, OriginServer, &Provenance{Kind: "attachment", SourceRecordID: "0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B"}), false},
		"injection with a braced uuid":          {authorSignal(TypePromptInjection, OriginServer, &Provenance{Kind: "attachment", SourceRecordID: "{0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b}"}), false},
		"injection with a leading-zero decimal": {authorSignal(TypePromptInjection, OriginServer, &Provenance{Kind: "attachment", SourceRecordID: "0812"}), false},
	} {
		if err := c.s.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: Validate = %v, want ok %v", name, err, c.ok)
		}
	}
}

func TestParseRecordIDTakesADecimalOrACanonicalUUID(t *testing.T) {
	for _, s := range []string{"1", "2147483647", "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"} {
		if _, err := ParseRecordID(s); err != nil {
			t.Errorf("%q refused: %v", s, err)
		}
	}
	for _, s := range []string{"", "0", "2147483648", "-1", "0193a1b2c3d47e5f8a9b0c1d2e3f4a5b", "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5", "x0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"} {
		if _, err := ParseRecordID(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
