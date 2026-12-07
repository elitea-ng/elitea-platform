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

func TestParseHostEntryNormalisesAWildcardsTrailingDot(t *testing.T) {
	for raw, want := range map[string]string{
		"*.example.com.":      "*.example.com",
		"*.Example.com.:8443": "*.example.com:8443",
	} {
		entry, err := ParseHostEntry(raw)
		if err != nil || entry.String() != want {
			t.Errorf("ParseHostEntry(%q) = %q %v, want %q", raw, entry.String(), err, want)
		}
	}
	for _, raw := range []string{"*..", "*...:443"} {
		if _, err := ParseHostEntry(raw); err == nil {
			t.Errorf("ParseHostEntry(%q) accepted, want refused", raw)
		}
	}
}

func TestEntryCovers(t *testing.T) {
	parse := func(raw string) Entry {
		t.Helper()
		entry, err := ParseHostEntry(raw)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		return entry
	}
	for _, test := range []struct {
		entry, other string
		want         bool
	}{
		{"a.example.com", "a.example.com", true},
		{"a.example.com", "A.example.com.", true},
		{"a.example.com", "b.example.com", false},
		{"a.example.com", "a.example.com:8443", true},
		{"a.example.com:8443", "a.example.com", false},
		{"a.example.com:8443", "a.example.com:9443", false},
		{"a.example.com", "*.a.example.com", false},
		{"*.example.com", "images.example.com", true},
		{"*.example.com", "x.images.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "badexample.com", false},
		{"*.example.com", "*.cdn.example.com", true},
		{"*.example.com", "*.example.com", true},
		{"*.cdn.example.com", "*.example.com", false},
		{"*.example.com:443", "images.example.com", false},
		{"*.example.com", "images.example.com:443", true},
		{"*.0.2.10", "192.0.2.10", false},
	} {
		if got := parse(test.entry).Covers(parse(test.other)); got != test.want {
			t.Errorf("%q covers %q = %v, want %v", test.entry, test.other, got, test.want)
		}
	}
}
