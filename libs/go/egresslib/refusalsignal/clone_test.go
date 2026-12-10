package refusalsignal

import (
	"slices"
	"strings"
	"testing"
)

func TestCloneRefusalLabelsHoldTheHostOnly(t *testing.T) {
	cases := []struct {
		name string
		in   CloneRefusal
		want []string
	}{
		{"host off the list", CloneRefusal{Engine: "DeepWiki", Host: "Git.Example.com", ExecutionID: "exec-1"},
			[]string{"reason:host-not-allowed", "engine:DeepWiki", "host:git.example.com", "execution:exec-1"}},
		{"ipv6 literal", CloneRefusal{Engine: "DeepWiki", Host: "[2001:db8::1]"},
			[]string{"reason:host-not-allowed", "engine:DeepWiki", "host:2001:db8::1"}},
		{"unreadable host", CloneRefusal{Engine: "DeepWiki"}, []string{"reason:bad-target", "engine:DeepWiki"}},
		{"host that is text", CloneRefusal{Engine: "DeepWiki", Host: "ghp_secret please/path"},
			[]string{"reason:host-not-allowed", "engine:DeepWiki"}},
		{"bad execution id", CloneRefusal{Engine: "DeepWiki", Host: "a.example", ExecutionID: "id with spaces"},
			[]string{"reason:host-not-allowed", "engine:DeepWiki", "host:a.example"}},
		{"host over the bound", CloneRefusal{Engine: "DeepWiki", Host: strings.Repeat("a", MaxHostBytes+1)},
			[]string{"reason:host-not-allowed", "engine:DeepWiki"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CloneRefusalLabels(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("labels = %q, want %q", got, tc.want)
			}
			for _, l := range got {
				if len(l) > 128 {
					t.Fatalf("label %q is over the report service's bound", l)
				}
			}
		})
	}
	if got := CloneRefusalLabels(CloneRefusal{Engine: "DeepWiki", Host: strings.Repeat("a", MaxHostBytes)}); len(got[len(got)-1]) != 128 {
		t.Fatalf("a host at the bound was left out: %q", got)
	}
	if _, ok := TypeOf(ReasonHostNotAllowed); !ok {
		t.Fatal("host-not-allowed is not a signalled reason")
	}
	if _, ok := TypeOf(ReasonBadTarget); !ok {
		t.Fatal("bad-target is not a signalled reason")
	}
}
