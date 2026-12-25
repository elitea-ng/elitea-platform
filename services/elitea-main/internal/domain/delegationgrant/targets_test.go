package delegationgrant

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The allowed targets of a toolkit are part of the grant (ADR-0044 amendment
// 2): the list changes the digest, a list that grows makes the grant stale, a
// callee holds only the approved targets at run time, and an empty list is the
// absence.

func githubSet(targets ...string) GrantSet {
	return GrantSet{Toolkits: []ToolkitGrant{{
		Key: "toolkit:7", Tools: Tools{Mode: ToolsAllExcept}, Targets: targets,
	}}}
}

func TestAnEmptyListIsTheAbsenceAndKeepsTheOldDigest(t *testing.T) {
	t.Parallel()
	without := GrantSet{Toolkits: []ToolkitGrant{{Key: "toolkit:7", Tools: Tools{Mode: ToolsAllExcept}}}}
	for name, set := range map[string]GrantSet{
		"nil":   githubSet(),
		"empty": githubSet([]string{}...),
	} {
		if set.Digest() != without.Digest() {
			t.Errorf("%s: digest %s, want %s", name, set.Digest(), without.Digest())
		}
	}
}

func TestTheListChangesTheDigestAndIsWrittenSorted(t *testing.T) {
	t.Parallel()
	one := githubSet("acme/widgets")
	two := githubSet("acme/widgets", "acme/tool")
	if one.Digest() == githubSet().Digest() || one.Digest() == two.Digest() {
		t.Fatal("the list did not change the digest")
	}
	if githubSet("b/x", "a/y", "a/y").Digest() != githubSet("a/y", "b/x").Digest() {
		t.Fatal("the order or a repeat changed the digest")
	}
	parsed, err := ParseGrantSet(two.Canonical())
	if err != nil || parsed.Digest() != two.Digest() {
		t.Fatalf("round trip: %v", err)
	}
	if want := []string{"acme/tool", "acme/widgets"}; !reflect.DeepEqual(parsed.Toolkits[0].Targets, want) {
		t.Fatalf("targets = %v, want %v", parsed.Toolkits[0].Targets, want)
	}
}

func TestAListThatGrowsOrIsClearedMakesTheGrantStale(t *testing.T) {
	t.Parallel()
	approved := githubSet("acme/widgets")
	for name, current := range map[string]GrantSet{
		"a repository added": githubSet("acme/widgets", "other/tool"),
		"the list cleared":   githubSet(),
		"another repository": githubSet("other/tool"),
	} {
		if approved.Digest() == current.Digest() {
			t.Errorf("%s: the digest did not change", name)
		}
		if approved.Contains(current) {
			t.Errorf("%s: the grant covers a wider list", name)
		}
	}
	cleared := approved.Missing(githubSet())
	if want := []Item{{Kind: ItemTarget, Name: "*", Toolkit: "toolkit:7"}}; !reflect.DeepEqual(cleared, want) {
		t.Fatalf("cleared list missing = %v, want %v", cleared, want)
	}
	added := approved.Missing(githubSet("acme/widgets", "other/tool"))
	if want := []Item{{Kind: ItemTarget, Name: "other/tool", Toolkit: "toolkit:7"}}; !reflect.DeepEqual(added, want) {
		t.Fatalf("added missing = %v, want %v", added, want)
	}
	// A smaller list, a pattern that covers the entry, and a grant with no
	// list are all covered.
	for name, pair := range map[string][2]GrantSet{
		"a smaller list":    {githubSet("acme/a", "acme/b"), githubSet("acme/a")},
		"a pattern covers":  {githubSet("acme/*"), githubSet("acme/widgets")},
		"an unlisted grant": {githubSet(), githubSet("acme/widgets")},
		"the same list":     {githubSet("acme/a"), githubSet("acme/a")},
	} {
		if missing := pair[0].Missing(pair[1]); len(missing) != 0 {
			t.Errorf("%s: missing = %v", name, missing)
		}
	}
}

func TestTheItemsListTheTargetsAndARestrictKeepsOnlyApprovedOnes(t *testing.T) {
	t.Parallel()
	set := githubSet("acme/a", "acme/b")
	var targets []Item
	for _, item := range set.Items() {
		if item.Kind == ItemTarget {
			targets = append(targets, item)
		}
	}
	if len(targets) != 2 {
		t.Fatalf("target items = %v", targets)
	}
	keep := []Item{{Kind: ItemToolkit, Name: "toolkit:7"}, targets[0]}
	got := set.Restrict(keep)
	if want := []string{"acme/a"}; len(got.Toolkits) != 1 || !reflect.DeepEqual(got.Toolkits[0].Targets, want) {
		t.Fatalf("restricted = %+v, want one toolkit with %v", got.Toolkits, want)
	}
	// All targets left out drops the toolkit: never widened to any target.
	if left := set.Restrict([]Item{{Kind: ItemToolkit, Name: "toolkit:7"}}); len(left.Toolkits) != 0 {
		t.Fatalf("a toolkit with no approved target stayed: %+v", left.Toolkits)
	}
	// A toolkit with no list keeps none.
	if kept := githubSet().Restrict([]Item{{Kind: ItemToolkit, Name: "toolkit:7"}}); len(kept.Toolkits) != 1 || len(kept.Toolkits[0].Targets) != 0 {
		t.Fatalf("a toolkit with no list changed: %+v", kept.Toolkits)
	}
}

func TestTheNextRunUsesOnlyTheApprovedTargets(t *testing.T) {
	t.Parallel()
	caller := GrantSet{}
	labels := EdgeLabels{"toolkit:7": "GitHub"}
	cases := map[string]struct {
		grant, requested GrantSet
		wantTargets      []string
		wantKept         bool
		wantItems        []Item
	}{
		"the callee holds the approved list": {
			grant: githubSet("acme/widgets"), requested: githubSet("acme/widgets"),
			wantTargets: []string{"acme/widgets"}, wantKept: true,
		},
		"the callee's list grew past the approval": {
			grant: githubSet("acme/widgets"), requested: githubSet("acme/widgets", "other/tool"),
			wantTargets: []string{"acme/widgets"}, wantKept: true,
			wantItems: []Item{{Kind: ItemTarget, Name: "other/tool", Toolkit: "GitHub"}},
		},
		"the callee's list was cleared": {
			grant: githubSet("acme/widgets"), requested: githubSet(),
			wantTargets: []string{"acme/widgets"}, wantKept: true,
			wantItems: []Item{{Kind: ItemTarget, Name: "*", Toolkit: "GitHub"}},
		},
		"a pattern against a repository": {
			grant: githubSet("acme/*"), requested: githubSet("acme/widgets"),
			wantTargets: []string{"acme/widgets"}, wantKept: true,
		},
		"no target in common": {
			grant: githubSet("acme/widgets"), requested: githubSet("other/tool"),
			wantKept: false,
			wantItems: []Item{
				{Kind: ItemTarget, Name: "*", Toolkit: "GitHub"},
				{Kind: ItemTarget, Name: "other/tool", Toolkit: "GitHub"},
			},
		},
		"a grant with no list does not narrow": {
			grant: githubSet(), requested: githubSet("acme/widgets"),
			wantTargets: []string{"acme/widgets"}, wantKept: true,
		},
	}
	for name, c := range cases {
		c := c
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, items := NarrowWithGrant(caller, c.grant, c.requested, labels)
			if c.wantKept != (len(got.Toolkits) == 1) {
				t.Fatalf("kept = %+v", got.Toolkits)
			}
			if c.wantKept && !reflect.DeepEqual(got.Toolkits[0].Targets, c.wantTargets) {
				t.Fatalf("targets = %v, want %v", got.Toolkits[0].Targets, c.wantTargets)
			}
			if !reflect.DeepEqual(items, c.wantItems) {
				t.Fatalf("narrowed = %+v, want %+v", items, c.wantItems)
			}
		})
	}
}

func TestACallerThatHoldsTheToolkitSetsTheListOfAnEdgeWithNoGrant(t *testing.T) {
	t.Parallel()
	caller := githubSet("acme/widgets")
	got := NarrowToCaller(caller, githubSet("acme/widgets", "other/tool"))
	if want := []string{"acme/widgets"}; !reflect.DeepEqual(got.Toolkits[0].Targets, want) {
		t.Fatalf("targets = %v, want %v", got.Toolkits[0].Targets, want)
	}
	if none := NarrowToCaller(caller, githubSet("other/tool")); len(none.Toolkits) != 0 {
		t.Fatalf("a toolkit with no common target stayed: %+v", none.Toolkits)
	}
	missing := MissingWithoutGrant(caller, githubSet(), nil)
	if want := []Item{{Kind: ItemTarget, Name: "*", Toolkit: "toolkit:7"}}; !reflect.DeepEqual(missing, want) {
		t.Fatalf("missing = %v, want %v", missing, want)
	}
	if missing := MissingWithoutGrant(githubSet(), githubSet("acme/widgets"), nil); len(missing) != 0 {
		t.Fatalf("a caller with no list is wider: %v", missing)
	}
}

func TestTheListIsReadFromTheToolkitSettings(t *testing.T) {
	t.Parallel()
	set := FromTools([]Tool{
		{ID: objectids.ToolkitIDFromTestNumber(7), Type: "github", Settings: map[string]any{"allowed_targets": []any{"acme/widgets", " ACME/* "}}},
		{ID: objectids.ToolkitIDFromTestNumber(8), Type: "qtest", Settings: map[string]any{"allowed_targets": []any{float64(3), "11"}}},
		// A list that cannot be read leaves the toolkit out: an empty list would
		// read as "any target".
		{ID: objectids.ToolkitIDFromTestNumber(9), Type: "github", Settings: map[string]any{"allowed_targets": "acme/widgets"}},
		// A type with no targets is not read.
		{ID: objectids.ToolkitIDFromTestNumber(10), Type: "jira", Settings: map[string]any{"allowed_targets": []any{"x"}}},
	}, nil)
	byKey := map[string][]string{}
	for _, toolkit := range set.Toolkits {
		byKey[toolkit.Key] = toolkit.Targets
	}
	want := map[string][]string{
		"toolkit:00000000-0000-0000-0000-000000000007": {"ACME/*", "acme/widgets"},
		"toolkit:00000000-0000-0000-0000-000000000008": {"11", "3"},
		"toolkit:00000000-0000-0000-0000-000000000010": nil,
	}
	if !reflect.DeepEqual(byKey, want) {
		t.Fatalf("targets = %v, want %v", byKey, want)
	}
}

func TestAListPastTheBoundsIsNotAGrantSet(t *testing.T) {
	t.Parallel()
	many := make([]string, MaxTargets+1)
	for i := range many {
		many[i] = "a/" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if err := githubSet(many...).Validate(); err == nil {
		t.Fatal("a list past the bound was accepted")
	}
	if err := githubSet("").Validate(); err == nil {
		t.Fatal("an empty entry was accepted")
	}
}
