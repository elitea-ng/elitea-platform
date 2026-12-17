package platformconfig

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Write validation (ADR-0058 E3.13, issue 2658): an unknown mode, a bad host
// entry, more than 64 entries and a value that is not a list are refused,
// each with a sentence that names the key.
func TestValidateMarkdownImageValues(t *testing.T) {
	sixtyFour := make([]any, MaxMarkdownImageHosts)
	for i := range sixtyFour {
		sixtyFour[i] = fmt.Sprintf("h%d.example.com", i)
	}
	sixtyFive := append(append([]any{}, sixtyFour...), "one-more.example.com")
	for _, test := range []struct {
		name   string
		values map[string]any
		refuse string // "" accepts; else a part of the sentence
	}{
		{"open", map[string]any{"mode": "open"}, ""},
		{"allowlist with hosts", map[string]any{"mode": "allowlist", "hosts": []any{"images.example.com", "*.cdn.example.com", "192.0.2.7", "media.example.com:8443"}}, ""},
		{"empty list", map[string]any{"hosts": []any{}}, ""},
		{"64 hosts", map[string]any{"hosts": sixtyFour}, ""},
		{"nothing", map[string]any{}, ""},
		{"unknown mode", map[string]any{"mode": "closed"}, `"mode" must be open or allowlist`},
		{"mode not a string", map[string]any{"mode": true}, `"mode" must be open or allowlist`},
		{"empty mode", map[string]any{"mode": ""}, `"mode" must be open or allowlist`},
		{"65 hosts", map[string]any{"hosts": sixtyFive}, "the limit is 64"},
		{"not a list", map[string]any{"hosts": "images.example.com"}, `"hosts" must be a list of hosts`},
		{"an object", map[string]any{"hosts": map[string]any{"a": "b"}}, `"hosts" must be a list of hosts`},
		{"not a string", map[string]any{"hosts": []any{"ok.example.com", 7}}, `"hosts"[1] must be a string`},
		{"blank entry", map[string]any{"hosts": []any{""}}, `"hosts"[0]`},
		{"a scheme", map[string]any{"hosts": []any{"https://images.example.com"}}, `"hosts"[0]`},
		{"a path", map[string]any{"hosts": []any{"images.example.com/x"}}, `"hosts"[0]`},
		{"a CIDR block", map[string]any{"hosts": []any{"10.0.0.0/8"}}, "not a CIDR block"},
		{"a bare wildcard", map[string]any{"hosts": []any{"*"}}, `"hosts"[0]`},
		{"an inner wildcard", map[string]any{"hosts": []any{"a.*.example.com"}}, `"hosts"[0]`},
		{"a non-ASCII name", map[string]any{"hosts": []any{"bücher.example"}}, "xn--"},
		{"an underscore", map[string]any{"hosts": []any{"im_ages.example.com"}}, `"hosts"[0]`},
		{"too long", map[string]any{"hosts": []any{strings.Repeat("a", MaxMarkdownImageHostBytes+1)}}, "too long"},
	} {
		got := ValidateMarkdownImageValues(test.values)
		switch {
		case test.refuse == "" && got != "":
			t.Errorf("%s: refused with %q, want accepted", test.name, got)
		case test.refuse != "" && !strings.Contains(got, test.refuse):
			t.Errorf("%s: answered %q, want a refusal containing %q", test.name, got, test.refuse)
		}
	}
}

func TestMarkdownImageSettingsFromValues(t *testing.T) {
	for _, test := range []struct {
		name   string
		values Values
		want   MarkdownImageSettings
	}{
		// Issue 3938: a deployment that never saved the section is allowlist,
		// like a fresh install, not open.
		{"never saved", Values{}, MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{}}},
		{"hosts with no mode", Values{"hosts": []any{"a.example.com"}}, MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{"a.example.com"}}},
		{"open", Values{"mode": "open", "hosts": []any{"a.example.com"}}, MarkdownImageSettings{Mode: MarkdownImagesOpen, Hosts: []string{"a.example.com"}}},
		{"fresh install", Values{"mode": "allowlist", "hosts": []any{}}, MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{}}},
		// A hand-written row that misspells the mode narrows.
		{"misspelt mode", Values{"mode": "Open!"}, MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{}}},
		{"mode of another type", Values{"mode": 1}, MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{}}},
		// Entries are normalised, bad ones and duplicates dropped.
		{"normalised", Values{"mode": "allowlist", "hosts": []any{"Images.Example.com.", "images.example.com", "10.0.0.0/8", "*.cdn.example.com", 4}},
			MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{"images.example.com", "*.cdn.example.com"}}},
	} {
		if got := MarkdownImageSettingsFromValues(test.values); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v, want %+v", test.name, got, test.want)
		}
	}
}

func TestEffectiveMarkdownImageHosts(t *testing.T) {
	artifacts := []string{"bucket.s3.eu-west-1.amazonaws.com", "images.example.com"}
	allow := MarkdownImageSettings{Mode: MarkdownImagesAllowlist, Hosts: []string{"images.example.com", "*.cdn.example.com"}}
	if got, want := EffectiveMarkdownImageHosts(allow, artifacts), []string{"images.example.com", "*.cdn.example.com", "bucket.s3.eu-west-1.amazonaws.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("allowlist: %q, want %q", got, want)
	}
	if got := EffectiveMarkdownImageHosts(MarkdownImageSettings{Mode: MarkdownImagesAllowlist}, nil); got == nil || len(got) != 0 {
		t.Errorf("an empty allowlist answers %#v, want an empty, non-nil list", got)
	}
	if got := EffectiveMarkdownImageHosts(MarkdownImageSettings{Mode: MarkdownImagesOpen, Hosts: []string{"a.example.com"}}, artifacts); len(got) != 0 {
		t.Errorf("open answers %q, want no host: the list does not apply", got)
	}
}

func TestMarkdownImagesWidened(t *testing.T) {
	fresh := Values{"mode": "allowlist", "hosts": []any{"a.example.com"}}
	for _, test := range []struct {
		name  string
		prior Values
		saved map[string]any
		want  bool
	}{
		{"switch off", fresh, map[string]any{"mode": "open"}, true},
		{"add a host", fresh, map[string]any{"hosts": []any{"a.example.com", "b.example.com"}}, true},
		{"add a wildcard", fresh, map[string]any{"hosts": []any{"*.example.com"}}, true},
		{"replace a host", fresh, map[string]any{"hosts": []any{"b.example.com"}}, true},
		{"remove a host", fresh, map[string]any{"hosts": []any{}}, false},
		{"same list", fresh, map[string]any{"mode": "allowlist", "hosts": []any{"A.example.com"}}, false},
		// Issue 3938: never saved is allowlist with no host, so the first
		// save of a host or of open widens it.
		{"never saved, keep allowlist with no host", Values{}, map[string]any{"mode": "allowlist", "hosts": []any{}}, false},
		{"never saved, add a host", Values{}, map[string]any{"mode": "allowlist", "hosts": []any{"a.example.com"}}, true},
		{"edit an open list", Values{"mode": "open"}, map[string]any{"hosts": []any{"b.example.com"}}, false},
		{"never saved, switch off", Values{}, map[string]any{"mode": "open"}, true},
		{"open stays open", Values{"mode": "open"}, map[string]any{"mode": "open"}, false},
		// Coverage, not text.
		{"wildcard to a host under it", Values{"mode": "allowlist", "hosts": []any{"*.example.com"}},
			map[string]any{"hosts": []any{"images.example.com"}}, false},
		{"wildcard to a narrower wildcard", Values{"mode": "allowlist", "hosts": []any{"*.example.com"}},
			map[string]any{"hosts": []any{"*.cdn.example.com"}}, false},
		{"wildcard to its own domain", Values{"mode": "allowlist", "hosts": []any{"*.example.com"}},
			map[string]any{"hosts": []any{"example.com"}}, true},
		{"add a port restriction", fresh, map[string]any{"hosts": []any{"a.example.com:8443"}}, false},
		{"drop a port restriction", Values{"mode": "allowlist", "hosts": []any{"a.example.com:8443"}},
			map[string]any{"hosts": []any{"a.example.com"}}, true},
		{"a trailing-dot wildcard is the same entry", Values{"mode": "allowlist", "hosts": []any{"*.example.com"}},
			map[string]any{"hosts": []any{"*.example.com."}}, false},
	} {
		if got := MarkdownImagesWidened(test.prior, test.saved); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}
