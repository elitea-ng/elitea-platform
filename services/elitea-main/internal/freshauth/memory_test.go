package freshauth_test

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth/freshauthtest"
)

func TestTheRulesOfThePrimitiveInMemory(t *testing.T) {
	freshauthtest.Run(t, func(*testing.T) freshauth.Store { return freshauthtest.NewMemory() })
}

func TestReturnURLAddsTheFlowToAnyPath(t *testing.T) {
	id := freshauthtest.Flow(t)
	if got, want := freshauth.ReturnURL("/a", id), "/a?fresh_flow="+id.String(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got, want := freshauth.ReturnURL("/a?x=1", id), "/a?x=1&fresh_flow="+id.String(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestValidReturnToAcceptsOnlyAPathOfThisOrigin(t *testing.T) {
	cases := []struct {
		name string
		path string
		ok   bool
	}{
		{"a path", "/admin/plan", true},
		{"a path with a query", "/admin/plan?id=1&x=%2Fy", true},
		{"the root", "/", true},
		{"empty", "", false},
		{"no leading slash", "admin/plan", false},
		{"a tab", "/a\tb", false},
		{"a tab first", "/\t/evil.example", false},
		{"a newline", "/a\nb", false},
		{"a carriage return", "/a\rb", false},
		{"a space", "/a b", false},
		{"a delete character", "/a\x7fb", false},
		{"a NUL", "/a\x00b", false},
		{"a backslash", "/a\\b", false},
		{"an encoded backslash", "/a%5cb", false},
		{"an encoded backslash, upper case", "/%5C/evil.example", false},
		{"a fragment", "/a#b", false},
		{"a double slash", "//evil.example", false},
		{"a slash and a backslash", "/\\evil.example", false},
		{"a scheme", "https://evil.example/", false},
		{"a scheme without slashes", "https:evil.example", false},
		{"javascript", "javascript:alert(1)", false},
		{"too long", "/" + strings.Repeat("a", 512), false},
		{"the longest", "/" + strings.Repeat("a", 511), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := freshauth.ValidReturnTo(c.path); got != c.ok {
				t.Fatalf("ValidReturnTo(%q) = %v, want %v", c.path, got, c.ok)
			}
		})
	}
}
