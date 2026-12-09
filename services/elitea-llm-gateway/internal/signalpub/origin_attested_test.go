package signalpub

import (
	"testing"
	"time"
)

// client_attested (ADR-0058 E9.11b) is the origin of an injection the
// person met on a request a registered desktop signed, and of nothing else.
func TestClientAttestedIsAnInjectionsOriginOnly(t *testing.T) {
	for typ, want := range map[Type]bool{TypePromptInjection: true, TypeJailbreak: false, "content.secret": false} {
		s := NewSignal("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b", typ, "flagged", time.Unix(1, 0))
		s.Origin = OriginClientAttested
		if typ == TypePromptInjection {
			s.ActorRole = ActorAffected
		}
		if err := s.Validate(); (err == nil) != want {
			t.Errorf("%s with origin client_attested: %v", typ, err)
		}
	}
}
