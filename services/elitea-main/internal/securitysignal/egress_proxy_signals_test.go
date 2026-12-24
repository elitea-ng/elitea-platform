package securitysignal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
)

func egressProxySignal() EgressProxySignal {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	return EgressProxySignal{
		EventID: uuid.NewString(), Type: "egress.host_refused", Reason: "host-not-allowed", Host: "evil.example", Port: 443,
		ExecutionID: "exec-1", ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), Count: 1, FirstSeen: at, LastSeen: at,
	}
}

func TestDeriveEgressProxySignal(t *testing.T) {
	in, ok := DeriveEgressProxySignal(egressProxySignal())
	if !ok || in.Type != "egress.host_refused" || in.Disposition != DispositionBlocked || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) ||
		in.ExecutionID != "exec-1" || in.ClientKey != "" || in.Provenance == nil ||
		in.Provenance.Kind != ProvenanceKindEgress || in.Provenance.URLHost != "evil.example:443" ||
		len(in.Labels) != 1 || in.Labels[0] != "reason:host-not-allowed" || in.aggregated != nil || in.Origin != OriginServer {
		t.Fatalf("%+v", in)
	}

	s := egressProxySignal()
	s.Type, s.Reason, s.ExecutionID, s.ProjectID, s.ClientKey, s.Port = "egress.token_invalid", "token-expired", "", objectids.ProjectIDFromTestNumber(uint64(0)), "203.0.113.9", 0
	s.Count, s.LastSeen = 1000, s.FirstSeen.Add(30*time.Second)
	in, ok = DeriveEgressProxySignal(s)
	if !ok || in.Disposition != DispositionRejected || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || in.ClientKey != "203.0.113.9" ||
		in.Provenance.URLHost != "evil.example" || in.aggregated == nil || in.aggregated.count != 1000 ||
		!in.aggregated.first.Equal(s.FirstSeen) || !in.Time.Equal(s.LastSeen) || weight(in) != 1000 {
		t.Fatalf("%+v", in)
	}

	s = egressProxySignal()
	s.Host = "[2001:db8::1]"
	if in, _ := DeriveEgressProxySignal(s); in.Provenance.URLHost != "[2001:db8::1]:443" {
		t.Fatalf("%+v", in.Provenance)
	}
	// The proxy's form: a bare literal, with and without a port.
	s.Host = "2001:db8::1"
	if in, _ := DeriveEgressProxySignal(s); in.Provenance.URLHost != "[2001:db8::1]:443" {
		t.Fatalf("%+v", in.Provenance)
	}
	s.Port = 0
	if in, _ := DeriveEgressProxySignal(s); in.Provenance.URLHost != "[2001:db8::1]" {
		t.Fatalf("%+v", in.Provenance)
	}
	s.Host = ""
	if in, _ := DeriveEgressProxySignal(s); in.Provenance != nil {
		t.Fatalf("a signal without a host has provenance %+v", in.Provenance)
	}
	s.Type = "content.secret"
	if _, ok := DeriveEgressProxySignal(s); ok {
		t.Fatal("a non-egress type was derived")
	}
}

// The egress provenance kind carries the refused destination only, on an
// egress.* type only.
func TestTheEgressProvenanceKindIsForEgressDestinationsOnly(t *testing.T) {
	egress := func() Input {
		in, _ := DeriveEgressProxySignal(egressProxySignal())
		return in
	}
	for name, in := range map[string]Input{
		"on a content type": func() Input {
			in := validInput()
			in.Provenance = &InputProvenance{Kind: ProvenanceKindEgress, URLHost: "evil.example:443"}
			return in
		}(),
		"without a host": func() Input {
			in := egress()
			in.Provenance.URLHost = ""
			return in
		}(),
		"with a toolkit": func() Input {
			in := egress()
			in.Provenance.Toolkit = "github"
			return in
		}(),
		"with content": func() Input {
			in := egress()
			in.Provenance.Content = []byte("x")
			return in
		}(),
	} {
		ing := NewIngester(IngesterConfig{Keys: testKeys()})
		tx := &recordingTx{}
		if _, err := ing.Ingest(context.Background(), tx, in); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: %v, want an invalid entry", name, err)
		}
		if st := tx.statements(); len(st) != 0 {
			t.Errorf("%s: a refused signal ran statements: %q", name, st)
		}
	}
}
