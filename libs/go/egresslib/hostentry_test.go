package egresslib

import "testing"

func TestParseHostEntry(t *testing.T) {
	for _, raw := range []string{
		"example.com", "EXAMPLE.com.", "cdn.example.com:8443", "*.example.com", "*.example.com:443",
		"192.0.2.10", "[2001:db8::1]:443", "xn--bcher-kva.example",
	} {
		if _, err := ParseHostEntry(raw); err != nil {
			t.Errorf("ParseHostEntry(%q) = %v, want accepted", raw, err)
		}
	}
	for _, raw := range []string{
		"", " ", "10.0.0.0/8", "https://example.com", "example.com/path", "*", "*.", "a.*.example.com",
		"exa_mple.com", "bücher.example", "example.com:0", "example.com:70000", "two words.example",
	} {
		if _, err := ParseHostEntry(raw); err == nil {
			t.Errorf("ParseHostEntry(%q) accepted, want refused", raw)
		}
	}
}

func TestParseHostEntryKeepsTheKind(t *testing.T) {
	exact, err := ParseHostEntry("Images.Example.com")
	if err != nil || exact.Kind() != KindExact || exact.String() != "images.example.com" {
		t.Fatalf("exact = %v %v %v", exact.Kind(), exact.String(), err)
	}
	wildcard, err := ParseHostEntry("*.example.com")
	if err != nil || wildcard.Kind() != KindWildcard || wildcard.String() != "*.example.com" {
		t.Fatalf("wildcard = %v %v %v", wildcard.Kind(), wildcard.String(), err)
	}
}
