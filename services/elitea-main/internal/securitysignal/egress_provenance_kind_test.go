package securitysignal

// The egress provenance kind (ADR-0058 E3.5b #2374): an egress.* signal
// names its refused destination in provenance.url_host and nothing else.
// The kind is refused on every other type and with any content field.

import (
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func egressInput() Input {
	in := validInput()
	in.Type = "egress.host_refused"
	in.Actor = InputActor{Type: "unknown"}
	in.Provenance = &InputProvenance{Kind: ProvenanceKindEgress, URLHost: "llm.example.com:443"}
	return in
}

func TestEgressProvenanceKindIsAcceptedOnAnEgressSignal(t *testing.T) {
	if err := checkInputShape(egressInput()); err != nil {
		t.Fatalf("an egress refusal with its destination was refused: %v", err)
	}
}

func TestEgressProvenanceKindIsRefusedOnANonEgressType(t *testing.T) {
	for _, typ := range []string{"content.prompt_injection", "access.authn_failed", "resource.rate_limited"} {
		in := egressInput()
		in.Type = typ
		if err := checkInputShape(in); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("kind egress on %s: err %v, want ErrInvalidEntry", typ, err)
		}
	}
}

func TestEgressProvenanceKindIsRefusedWithContentFields(t *testing.T) {
	yes := true
	for name, mutate := range map[string]func(*InputProvenance){
		"no url_host":      func(p *InputProvenance) { p.URLHost = "" },
		"toolkit":          func(p *InputProvenance) { p.Toolkit = "search" },
		"mcp_server":       func(p *InputProvenance) { p.MCPServer = "srv" },
		"document_id":      func(p *InputProvenance) { p.DocumentID = "812" },
		"source_record_id": func(p *InputProvenance) { p.SourceRecordID = "812" },
		"author":           func(p *InputProvenance) { p.AuthorUserID = objectids.UserIDFromTestNumber(7) },
		"self_supplied":    func(p *InputProvenance) { p.SelfSupplied = &yes },
		"digest": func(p *InputProvenance) {
			p.Digest = "cd1:" + "5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f"
		},
		"content": func(p *InputProvenance) { p.Content = []byte("text") },
		"claimed": func(p *InputProvenance) { p.Claimed = &yes },
	} {
		in := egressInput()
		mutate(in.Provenance)
		if err := checkInputShape(in); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("kind egress with %s: err %v, want ErrInvalidEntry", name, err)
		}
	}
}
