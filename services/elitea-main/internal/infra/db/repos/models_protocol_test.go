package repos

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

// Issue #4114: the catalogue read carries each LLM row's credential link, and
// the repository answers which type each credential title has.

func TestCurrentModelsRepositoryReadsTheCredentialLink(t *testing.T) {
	label := "Claude Haiku 5.5"
	queries := &currentModelQueriesStub{rows: []sqlcgen.ListCurrentModelConfigurationsRow{
		currentModelRow(1, 7, configurationapp.CurrentModelSectionLLM, label, false,
			`{"name":"global.anthropic.claude-haiku-5-5","ai_credentials":{"elitea_title":"demo-proxy","private":false}}`),
		currentModelRow(2, 7, configurationapp.CurrentModelSectionLLM, label, false,
			`{"name":"expanded","ai_credentials":{"configuration_type":"vllm","configuration_uuid":"u","elitea_title":"t"}}`),
		currentModelRow(3, 7, configurationapp.CurrentModelSectionLLM, label, false,
			`{"name":"legacy","ai_credentials":{"alita_title":"old","private":true}}`),
		currentModelRow(4, 7, configurationapp.CurrentModelSectionLLM, label, false,
			`{"name":"malformed","ai_credentials":"not-an-object"}`),
		currentModelRow(5, 7, configurationapp.CurrentModelSectionLLM, label, false, `{"name":"unlinked"}`),
	}}
	repository := newCurrentModelsRepositoryForTest(t, &currentModelProjectStore{}, queries)
	items, err := repository.List(context.Background(), g7Project(7), configurationapp.CurrentModelSectionLLM, false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]configurationapp.ModelCredentialLink{}
	for _, item := range items {
		got[item.Name] = item.Credential
	}
	want := map[string]configurationapp.ModelCredentialLink{
		"global.anthropic.claude-haiku-5-5": {Title: "demo-proxy"},
		"expanded":                          {Type: "vllm", Title: "t"},
		"legacy":                            {Title: "old", Private: true},
		"malformed":                         {},
		"unlinked":                          {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("links = %#v, want %#v", got, want)
	}
}

func TestCurrentModelsRepositoryCredentialTypesFirstTitleWins(t *testing.T) {
	queries := &currentModelQueriesStub{credentials: []currentModelCredentialType{
		{Title: "proxy", Type: "open_ai"},
		{Title: "proxy", Type: "anthropic"},
		{Title: "", Type: "vllm"},
		{Title: "claude", Type: "anthropic"},
	}}
	projects := &currentModelProjectStore{}
	repository := newCurrentModelsRepositoryForTest(t, projects, queries)
	types, err := repository.CredentialTypes(context.Background(), objectids.ProjectIDFromTestNumber(1), true)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"proxy": "open_ai", "claude": "anthropic"}; !reflect.DeepEqual(types, want) {
		t.Fatalf("types = %v, want %v", types, want)
	}
	if !reflect.DeepEqual(projects.projectIDs, []objectids.ProjectID{pn(1)}) || !reflect.DeepEqual(queries.credCalls, []bool{true}) {
		t.Fatalf("project tx = %v, shared-only reads = %v", projects.projectIDs, queries.credCalls)
	}
	if _, err := repository.CredentialTypes(context.Background(), objectids.ProjectIDFromTestNumber(0), false); err == nil {
		t.Fatal("a non-positive project id was accepted")
	}
}

// The repository is the reader the catalogue service looks for.
var _ configurationapp.CurrentModelCredentialTypeReader = (*CurrentModelsRepository)(nil)
