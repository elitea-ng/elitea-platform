package llmproxy

// models_shadowed_test.go — which rows the resolver never uses, and which row
// wins their name (issue #4905). The rule is queryScope's alone; Shadowed only
// reads what the refresh decided.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// The corpus elitea-main's catalogue test reads says which row shadows which.
// Rows get the id "<scope>:<index>" here, the index being their place in the
// corpus, so the answer is compared with the corpus and not with a copy of it.
func TestTheShadowedRowsAreTheOnesTheCorpusSays(t *testing.T) {
	raw, err := os.ReadFile("../../../elitea-main/internal/application/configurations/testdata/gateway_model_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	type modelRow struct {
		Title, Name, Section, Type string
		Disabled                   bool
		ShareScope                 string `json:"share_scope"`
	}
	var corpus struct {
		Own, Public []modelRow
		Shadowed    []struct{ Row, By string }
	}
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Shadowed) == 0 {
		t.Fatalf("read the shared corpus: %v", err)
	}
	var asked []string
	stored := func(scope string, rows []modelRow, shared bool) []fakeModelRow {
		var out []fakeModelRow
		for index, row := range rows {
			id := fmt.Sprintf("%s:%d", scope, index)
			asked = append(asked, id)
			if row.Disabled {
				continue // modelsSQL reads enabled rows only
			}
			fields := map[string]string{"name": row.Name}
			if row.ShareScope != "" {
				fields["share_scope"] = row.ShareScope
			}
			data, _ := json.Marshal(fields)
			out = append(out, fakeModelRow{title: row.Title, data: data, shared: shared, section: row.Section, typ: row.Type, id: id})
		}
		return out
	}
	resolver := NewModelResolver(ModelResolverConfig{PublicProjectID: modelPublic, DB: &fakeModelDB{
		bySchema: map[string][]fakeModelRow{"7": stored("own", corpus.Own, false), "1": stored("public", corpus.Public, true)},
	}})

	got, known := resolver.Shadowed(context.Background(), modelCaller, asked)
	if !known {
		t.Fatal("the rows were not read")
	}
	want := map[string]string{}
	for _, s := range corpus.Shadowed {
		want[s.Row] = s.By
	}
	if len(got) != len(want) {
		t.Fatalf("shadowed = %v, the corpus says %v", got, want)
	}
	for row, by := range want {
		if got[row] != by {
			t.Errorf("row %s is shadowed by %q, the corpus says %q", row, got[row], by)
		}
	}
}

// Two rows of one scope: the older wins, the newer is named as hidden by it. A
// third row with the same name is hidden by the first, not by the second.
func TestTheNewerRowsOfOneNameAreShadowedByTheOldest(t *testing.T) {
	db := &fakeModelDB{rows: []fakeModelRow{
		{title: "gpt-x", id: "row-old"},
		{title: "gpt-x", id: "row-new"},
		{title: "gpt-x", id: "row-newer"},
		{title: "other", id: "row-other"},
	}}
	r := NewModelResolver(ModelResolverConfig{DB: db})
	got, known := r.Shadowed(context.Background(), modelCaller, []string{"row-old", "row-new", "row-newer", "row-other", "row-unknown"})
	if !known {
		t.Fatal("not known")
	}
	if len(got) != 2 || got["row-new"] != "row-old" || got["row-newer"] != "row-old" {
		t.Fatalf("shadowed = %v, want row-new and row-newer hidden by row-old", got)
	}
}

// A row only counts when the caller named it: a hidden row the caller did not
// ask about is not in the answer.
func TestOnlyTheNamedRowsAreAnswered(t *testing.T) {
	db := &fakeModelDB{rows: []fakeModelRow{{title: "gpt-x", id: "row-old"}, {title: "gpt-x", id: "row-new"}}}
	r := NewModelResolver(ModelResolverConfig{DB: db})
	got, known := r.Shadowed(context.Background(), modelCaller, []string{"row-old"})
	if !known || len(got) != 0 {
		t.Fatalf("shadowed = %v known=%v, want nothing for a row that wins", got, known)
	}
}

// The answer follows a flush like the list does: it is the same refresh.
func TestTheShadowedAnswerFollowsTheModelList(t *testing.T) {
	db := &fakeModelDB{rows: []fakeModelRow{{title: "a", id: "r1"}, {title: "b", id: "r2"}}}
	r := NewModelResolver(ModelResolverConfig{DB: db})
	ctx := context.Background()
	if got, _ := r.Shadowed(ctx, modelCaller, []string{"r1", "r2"}); len(got) != 0 {
		t.Fatalf("shadowed = %v before the edit", got)
	}
	db.rows = []fakeModelRow{{title: "a", id: "r1"}, {title: "a", id: "r2"}}
	if got, _ := r.Shadowed(ctx, modelCaller, []string{"r1", "r2"}); len(got) != 0 {
		t.Fatalf("shadowed = %v: the cache must hold until it is flushed", got)
	}
	r.Flush()
	if got, _ := r.Shadowed(ctx, modelCaller, []string{"r1", "r2"}); got["r2"] != "r1" {
		t.Fatalf("shadowed = %v after the flush, want r2 hidden by r1", got)
	}
}

// A project whose rows cannot be read, with nothing cached, is not known.
func TestUnreadableRowsAreNotKnown(t *testing.T) {
	r := NewModelResolver(ModelResolverConfig{})
	if got, known := r.Shadowed(context.Background(), modelCaller, []string{"r1"}); known || got != nil {
		t.Fatalf("shadowed = %v known=%v with no database", got, known)
	}
	if got, known := NewModelResolver(ModelResolverConfig{DB: &fakeModelDB{rows: []fakeModelRow{{title: "a", id: "r1"}}}}).
		Shadowed(context.Background(), "", []string{"r1"}); known || got != nil {
		t.Fatalf("shadowed = %v known=%v with no project", got, known)
	}
}
