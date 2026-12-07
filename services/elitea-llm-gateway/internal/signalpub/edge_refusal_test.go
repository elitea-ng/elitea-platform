package signalpub

// The wire fields of E2.4c (#2362) and E3.5b (#2374): a client key on an
// access.* signal only, in its canonical form; a URL host as the whole
// provenance of an egress.host_refused only; the fold key keeps two clients
// apart.

import (
	"testing"
	"time"
)

var edgeAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func TestClientKeyOfTheSocketPeer(t *testing.T) {
	for in, want := range map[string]ClientKey{
		"192.0.2.1:443":                "192.0.2.1",
		"[::ffff:192.0.2.1]:443":       "192.0.2.1",
		"[2001:db8:1:2:3:4:5:6]:443":   "2001:db8:1:2::/64",
		"[fe80::1%eth0]:443":           "fe80::/64",
		"192.0.2.1":                    "192.0.2.1",
		"":                             "",
		"x-forwarded-for: 203.0.113.9": "",
	} {
		got, ok := ClientKeyOf(in)
		if got != want || ok != (want != "") {
			t.Errorf("ClientKeyOf(%q) = %q, %v; want %q", in, got, ok, want)
		}
		if ok {
			if _, err := ParseClientKey(string(got)); err != nil {
				t.Errorf("ClientKeyOf(%q) gave %q, which ParseClientKey refuses", in, got)
			}
		}
	}
	for _, bad := range []string{"2001:db8::1", "2001:db8::/48", "10.0.0.0/24", "010.0.0.1", "a.example"} {
		if _, err := ParseClientKey(bad); err == nil {
			t.Errorf("ParseClientKey(%q) accepted", bad)
		}
	}
}

func TestURLHostGrammar(t *testing.T) {
	for _, ok := range []string{"api.example.com:443", "10.0.0.5:8000", "[2001:db8::1]:9000", "localhost:80"} {
		if _, err := ParseURLHost(ok); err != nil {
			t.Errorf("ParseURLHost(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "api.example.com", "API.example.com:443", "api.example.com:0", "api.example.com:70000",
		"user@api.example.com:443", "api.example.com:443/v1", "[fe80::1%eth0]:443", "a b:443"} {
		if _, err := ParseURLHost(bad); err == nil {
			t.Errorf("ParseURLHost(%q) accepted", bad)
		}
	}
}

func TestEdgeRefusalSignal(t *testing.T) {
	s, ok := EdgeRefusal(EdgePlaneHTTP, EdgeReasonSignatureInvalid, "/llm/v1/chat/completions", "192.0.2.7:1", edgeAt)
	if !ok {
		t.Fatal("refused")
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Type.Stream() != "volume" || !Foldable(s.Type) || s.ClientKey != "192.0.2.7" {
		t.Fatalf("signal %+v", s)
	}
	for _, c := range [][2]string{{"elsewhere", EdgeReasonSignatureInvalid}, {EdgePlaneGRPC, "free text"}} {
		if _, ok := EdgeRefusal(c[0], c[1], "", "192.0.2.7:1", edgeAt); ok {
			t.Errorf("EdgeRefusal(%q, %q) accepted", c[0], c[1])
		}
	}
}

func TestClientKeyAndURLHostAreTypeBound(t *testing.T) {
	id := EventID("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	content := NewSignal(id, TypePromptInjection, "blocked", edgeAt)
	content.ClientKey = "192.0.2.7"
	if content.Validate() == nil {
		t.Error("a client key on a content signal was accepted")
	}
	authn := NewSignal(id, TypeAuthnFailed, "rejected", edgeAt)
	authn.ClientKey = "2001:db8::1"
	if authn.Validate() == nil {
		t.Error("a client key that is not canonical was accepted")
	}
	egress := NewSignal(id, TypeEgressHostRefused, "blocked", edgeAt)
	egress.Provenance = &Provenance{URLHost: "api.example.com:443"}
	egress.Count = 100
	egress.LastSeen = edgeAt.Add(time.Second)
	if err := egress.Validate(); err != nil {
		t.Errorf("an egress refusal with its destination and a count: %v", err)
	}
	withKind := egress
	withKind.Provenance = &Provenance{Kind: "tool_result", URLHost: "api.example.com:443"}
	noHost := egress
	noHost.Provenance = &Provenance{}
	injection := NewSignal(id, TypePromptInjection, "blocked", edgeAt)
	injection.Provenance = &Provenance{Kind: "attachment", URLHost: "api.example.com:443"}
	for name, s := range map[string]Signal{"a kind on an egress refusal": withKind, "an egress refusal with no host": noHost, "a host on an injection": injection} {
		if s.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestTwoClientKeysFoldApart(t *testing.T) {
	var got []Signal
	a := NewAggregator(func() time.Time { return edgeAt }, 0, func(s []Signal) { got = append(got, s...) })
	for _, remote := range []string{"192.0.2.1:1", "192.0.2.1:2", "192.0.2.2:1"} {
		s, _ := EdgeRefusal(EdgePlaneGRPC, EdgeReasonPeerNotAllowed, "", remote, edgeAt)
		a.Fold(s)
	}
	a.FlushAll()
	counts := map[ClientKey]int64{}
	for _, s := range got {
		counts[s.ClientKey] = weight(s)
	}
	if len(counts) != 2 || counts["192.0.2.1"] != 2 || counts["192.0.2.2"] != 1 {
		t.Fatalf("folded %v, want 2 for 192.0.2.1 and 1 for 192.0.2.2", counts)
	}
}
