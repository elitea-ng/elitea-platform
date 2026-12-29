package projectbackup

import (
	"slices"
	"testing"
)

func manifestHolding(categories ...Category) Manifest {
	var m Manifest
	for _, c := range categories {
		m.Categories = append(m.Categories, CategoryRecord{Category: c, Included: true, Count: 3})
	}
	return m
}

// Removing notChosenOf makes a category that the file holds and the person did
// not choose vanish from the result: this test fails then, for each category.
func TestAChoiceNotMadeIsNamedInTheResultForEveryCategory(t *testing.T) {
	for _, category := range AllCategories {
		if category == CategoryDefinitions {
			continue
		}
		t.Run(string(category), func(t *testing.T) {
			out := notChosenOf(manifestHolding(CategoryDefinitions, category), []string{string(CategoryDefinitions)})
			if len(out) != 1 || out[0].Category != category || out[0].Count != 3 {
				t.Fatalf("not chosen: %+v", out)
			}
			if got := notChosenOf(manifestHolding(CategoryDefinitions, category), []string{string(CategoryDefinitions), string(category)}); len(got) != 0 {
				t.Errorf("a chosen category is listed as not chosen: %+v", got)
			}
			if got := notChosenOf(manifestHolding(CategoryDefinitions), nil); len(got) != 0 {
				t.Errorf("a category that the file lacks is listed: %+v", got)
			}
		})
	}
}

// A category that was chosen and wrote nothing still has its row, so the table
// never differs silently from the preview.
func TestAChosenCategoryAlwaysHasARowInTheResult(t *testing.T) {
	kinds := map[Category]string{CategorySecrets: "secret", CategoryAgentMemory: "memory", CategoryChats: "chat", CategoryMembers: "member", CategoryRunHistory: "run"}
	for category, kind := range kinds {
		rows := completeRows(nil, manifestHolding(category), []string{string(category)})
		if !slices.ContainsFunc(rows, func(o ObjectPlan) bool { return o.Type == kind }) {
			t.Errorf("%s: no row %q in %+v", category, kind, rows)
		}
		if rows := completeRows(nil, manifestHolding(category), nil); len(rows) != 0 {
			t.Errorf("%s: a row for a category that was not chosen: %+v", category, rows)
		}
	}
}
