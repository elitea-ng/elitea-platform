package indexing

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestIndexDataToolSelectedTreatsAnEmptyListAsUnrestricted(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		settings map[string]any
		want     bool
	}{
		"absent":                  {settings: map[string]any{}, want: true},
		"null":                    {settings: map[string]any{"selected_tools": nil}, want: true},
		"empty":                   {settings: map[string]any{"selected_tools": []any{}}, want: true},
		"empty strings slice":     {settings: map[string]any{"selected_tools": []string{}}, want: true},
		"index_data selected":     {settings: map[string]any{"selected_tools": []any{"search_index", "index_data"}}, want: true},
		"index_data as []string":  {settings: map[string]any{"selected_tools": []string{"index_data"}}, want: true},
		"other tools only":        {settings: map[string]any{"selected_tools": []any{"search_index", "remove_index"}}, want: false},
		"other tools as []string": {settings: map[string]any{"selected_tools": []string{"get_issues"}}, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := IndexDataToolSelected(test.settings); got != test.want {
				t.Fatalf("IndexDataToolSelected(%v) = %v, want %v", test.settings, got, test.want)
			}
		})
	}
}

// Issue 3474: a start of a toolkit whose saved selection leaves out
// index_data is refused before the settings are resolved and before anything
// is admitted, on the interactive and the scheduled path alike.
func TestCurrentAuthoritativeInputResolverRefusesAToolkitWithoutIndexData(t *testing.T) {
	t.Parallel()
	restricted := CurrentToolkitSnapshot{
		ID:       objectids.ToolkitIDFromTestNumber(19),
		Type:     "github",
		Name:     "repo",
		Settings: map[string]any{"selected_tools": []any{"search_index", "get_issues"}},
	}
	settings := &currentToolkitSettingsValidatorStub{}
	embeddings := &currentEmbeddingBindingSelectorStub{}
	resolver := newCurrentAuthoritativeResolverWithSettingsAndEmbeddingsForTest(
		t,
		&currentToolkitReaderStub{found: true, toolkit: restricted},
		&currentModelCatalogStub{},
		settings,
		embeddings,
	)

	if _, err := resolver.Resolve(context.Background(), validCurrentStartRequest(nil, `{}`)); !errors.Is(err, ErrIndexDataToolNotSelected) {
		t.Fatalf("interactive start: error=%v, want ErrIndexDataToolNotSelected", err)
	}
	if _, err := resolver.ResolveScheduled(context.Background(), validCurrentStartRequest(nil, `{}`), restricted); !errors.Is(err, ErrIndexDataToolNotSelected) {
		t.Fatalf("scheduled start: error=%v, want ErrIndexDataToolNotSelected", err)
	}
	if len(settings.calls) != 0 || len(embeddings.calls) != 0 {
		t.Fatalf("the refusal went on to resolve: settings=%d embeddings=%d", len(settings.calls), len(embeddings.calls))
	}

	// The same toolkit with index_data selected, or with no selection at all,
	// is not refused by this gate.
	for name, selected := range map[string]any{
		"index_data selected": []any{"index_data", "search_index"},
		"no selection":        []any{},
	} {
		allowed := restricted
		allowed.Settings = map[string]any{"selected_tools": selected}
		resolver := newCurrentAuthoritativeResolverWithSettingsAndEmbeddingsForTest(
			t,
			&currentToolkitReaderStub{found: true, toolkit: allowed},
			&currentModelCatalogStub{},
			&currentToolkitSettingsValidatorStub{},
			&currentEmbeddingBindingSelectorStub{},
		)
		if _, err := resolver.Resolve(context.Background(), validCurrentStartRequest(nil, `{}`)); errors.Is(err, ErrIndexDataToolNotSelected) {
			t.Fatalf("%s: refused as not selected", name)
		}
	}
}

// The refusal reaches the caller before admission: StartIndexData never
// submits, so the registry row is never reset to an in-progress run.
func TestStartIndexDataDoesNotAdmitWhenIndexDataIsNotSelected(t *testing.T) {
	t.Parallel()
	admissions := &startAdmissionStub{}
	resolver := newCurrentAuthoritativeResolverWithSettingsAndEmbeddingsForTest(
		t,
		&currentToolkitReaderStub{found: true, toolkit: CurrentToolkitSnapshot{
			ID: objectids.ToolkitIDFromTestNumber(19), Type: "github", Name: "repo",
			Settings: map[string]any{"selected_tools": []any{"search_index"}},
		}},
		&currentModelCatalogStub{},
		&currentToolkitSettingsValidatorStub{},
		&currentEmbeddingBindingSelectorStub{},
	)
	service, err := NewStartService(resolver, admissions, func() (string, error) { return "id", nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartIndexData(context.Background(), validCurrentStartRequest(nil, `{}`)); !errors.Is(err, ErrIndexDataToolNotSelected) {
		t.Fatalf("error=%v, want ErrIndexDataToolNotSelected", err)
	}
	if admissions.calls != 0 {
		t.Fatalf("admitted %d times, want 0", admissions.calls)
	}
}
