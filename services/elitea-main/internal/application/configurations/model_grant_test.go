package configurations

// The grant READER, which is deliberately lenient, and the grant DECISION,
// which is not.
//
// The two rules the cases below hold apart:
//
//   - anything the reader cannot understand is "every project", because every
//     catalogue row written before the field existed carries neither key and
//     every one of them was offered to every project. A stricter read would
//     withdraw them all on upgrade;
//   - a `projects` scope whose list is unreadable grants the row to NOBODY.
//     The scope says the grant is a list, so an unreadable list is a list this
//     project is not on. Widening it there would make a corrupt field the way
//     to obtain a model.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
)

func TestReadModelGrantIsLenientAboutTheScope(t *testing.T) {
	t.Parallel()

	cases := map[string]map[string]any{
		"a nil document":                nil,
		"no scope at all":               {"name": "m"},
		"a scope this platform refuses": {"share_scope": "team"},
		"a scope that is not a string":  {"share_scope": 7},
		"the explicit all":              {"share_scope": "all"},
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grant := ReadModelGrant(data)
			if !grant.Allows(objectids.ProjectIDFromTestNumber(42)) {
				t.Fatalf("%v was read as %#v, want every project", data, grant)
			}
		})
	}
}

func TestReadModelGrantWithdrawsTheNoneScope(t *testing.T) {
	t.Parallel()

	grant := ReadModelGrant(map[string]any{"share_scope": "none", "shared_with": []any{42.0}})
	if grant.Scope != ModelShareScopeNone {
		t.Fatalf("scope = %q, want none", grant.Scope)
	}
	// The list is IGNORED for this scope, not merged with it. A row that had
	// been granted to projects and was then withdrawn keeps the list until the
	// next save rewrites it, and reading it here would un-withdraw the model.
	if grant.Allows(objectids.ProjectIDFromTestNumber(42)) {
		t.Error("a none-scoped model was offered to a project named in shared_with")
	}
}

func TestReadModelGrantReadsTheCanonicalSpellingOfAProjectID(t *testing.T) {
	t.Parallel()

	granted := objectids.ProjectIDFromTestNumber(42).String()
	cases := map[string]any{
		"the canonical text":                []any{granted},
		"an id among others":                []any{objectids.ProjectIDFromTestNumber(7).String(), granted, objectids.ProjectIDFromTestNumber(9).String()},
		"an id after entries that are none": []any{nil, 7.0, "42", granted},
	}
	for name, list := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			grant := ReadModelGrant(map[string]any{"share_scope": "projects", "shared_with": list})
			if !grant.Allows(objectids.ProjectIDFromTestNumber(42)) {
				t.Fatalf("%v was read as %#v, want project 42 granted", list, grant)
			}
		})
	}
}

func TestReadModelGrantRefusesAProjectItDoesNotName(t *testing.T) {
	t.Parallel()

	cases := map[string]any{
		"an empty list":             []any{},
		"a list that is not a list": objectids.ProjectIDFromTestNumber(42).String(),
		"an absent list":            nil,
		"another project":           []any{objectids.ProjectIDFromTestNumber(7).String()},
		"an id that is not a GUID":  []any{"forty-two"},
		"a number from before":      []any{42.0},
		"a Go int":                  []any{42},
		"a number as text":          []any{"42"},
		"the nil GUID":              []any{"00000000-0000-0000-0000-000000000000"},
		"a fractional id":           []any{42.5},
	}
	for name, list := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data := map[string]any{"share_scope": "projects"}
			if list != nil {
				data["shared_with"] = list
			}
			grant := ReadModelGrant(data)
			if grant.Allows(objectids.ProjectIDFromTestNumber(42)) {
				t.Fatalf("%v was read as %#v, want project 42 refused", list, grant)
			}
		})
	}
}

func TestIsSupportedModelShareScope(t *testing.T) {
	t.Parallel()

	for _, scope := range []ModelShareScope{ModelShareScopeAll, ModelShareScopeNone, ModelShareScopeProjects} {
		if !IsSupportedModelShareScope(scope) {
			t.Errorf("%q is not supported", scope)
		}
	}
	// The WRITE side is strict where the read side is lenient. An unknown value
	// is stored and then read back as "all", so admitting it would grant a model
	// to every project while the screen that wrote it said otherwise.
	for _, scope := range []ModelShareScope{"", "team", "ALL", "project"} {
		if IsSupportedModelShareScope(scope) {
			t.Errorf("%q was admitted as a scope this platform writes", scope)
		}
	}
}

// TestTheCatalogueMergeAppliesTheGrant is the builder's own half: the filter
// runs on the PUBLIC candidates and on nothing else.
func TestTheCatalogueMergeAppliesTheGrant(t *testing.T) {
	t.Parallel()

	own := []CurrentModelCatalogItem{{
		Name: "own", ProjectID: objectids.ProjectIDFromTestNumber(5),
		// An own row carrying a withdrawing grant. It must survive: the row is
		// this project's own and no grant was ever needed for it.
		Grant: ModelGrant{Scope: ModelShareScopeNone},
	}}
	shared := []CurrentModelCatalogItem{
		{Name: "to-all", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, Grant: ModelGrant{Scope: ModelShareScopeAll}},
		{Name: "to-none", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, Grant: ModelGrant{Scope: ModelShareScopeNone}},
		{Name: "to-five", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true,
			Grant: ModelGrant{Scope: ModelShareScopeProjects, Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(5)}}},
		{Name: "to-six", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true,
			Grant: ModelGrant{Scope: ModelShareScopeProjects, Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(6)}}},
	}

	response := BuildCurrentModelCatalog(CurrentModelCatalogRequest{
		Section:           CurrentModelSectionLLM,
		ProjectID:         objectids.ProjectIDFromTestNumber(5),
		PublicProjectID:   objectids.ProjectIDFromTestNumber(1),
		IncludeShared:     true,
		ProjectItems:      own,
		PublicSharedItems: shared,
	})

	got := map[string]bool{}
	for _, item := range response.Items {
		got[item.Name] = true
	}
	for _, want := range []string{"own", "to-all", "to-five"} {
		if !got[want] {
			t.Errorf("%q is missing from %v", want, got)
		}
	}
	for _, unwanted := range []string{"to-none", "to-six"} {
		if got[unwanted] {
			t.Errorf("%q reached a project that holds no grant for it", unwanted)
		}
	}
	if response.Total != len(response.Items) {
		t.Errorf("total = %d, items = %d — the count must describe the filtered set",
			response.Total, len(response.Items))
	}
}

// The canonical text is lower case; the same GUID in upper case is not read.
func TestReadModelGrantRefusesAnUpperCaseGUID(t *testing.T) {
	t.Parallel()

	project, err := objectids.ParseProjectID("abcdef00-0000-4000-8000-0000000000ab")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{project.String(): true, strings.ToUpper(project.String()): false} {
		grant := ReadModelGrant(map[string]any{"share_scope": "projects", "shared_with": []any{text}})
		if grant.Allows(project) != want {
			t.Errorf("%q: allows = %v, want %v", text, !want, want)
		}
	}
}
