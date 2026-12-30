package configurations

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

var webModuleProject = objectids.ProjectIDFromTestNumber(7)

func webModuleSource(policy WebProviderPolicy, rows map[objectids.ProjectID]map[string]CurrentExpansionConfiguration) *webProviderSourceStub {
	return &webProviderSourceStub{
		policy: policy, rows: rows,
		shared: map[objectids.ProjectID]map[string]bool{webTestPublicProject: {TavilyConfigurationType: true, BraveSearchConfigurationType: true}},
	}
}

func TestWebSearchConnectedNeedsAnEnabledProviderWithItsKey(t *testing.T) {
	t.Parallel()
	own := map[objectids.ProjectID]map[string]CurrentExpansionConfiguration{
		webModuleProject: {TavilyConfigurationType: webRow(webModuleProject, TavilyConfigurationType, "sealed")},
	}
	shared := map[objectids.ProjectID]map[string]CurrentExpansionConfiguration{
		webTestPublicProject: {BraveSearchConfigurationType: webRow(webTestPublicProject, BraveSearchConfigurationType, "sealed")},
	}
	keyless := map[objectids.ProjectID]map[string]CurrentExpansionConfiguration{
		webModuleProject: {TavilyConfigurationType: {UUID: "u", ProjectID: webModuleProject, Type: TavilyConfigurationType, Data: map[string]any{}}},
	}
	cases := []struct {
		name   string
		policy WebProviderPolicy
		rows   map[objectids.ProjectID]map[string]CurrentExpansionConfiguration
		want   bool
	}{
		{"nothing enabled", WebProviderPolicy{}, own, false},
		{"enabled, no configuration", WebProviderPolicy{EnabledProviders: []string{"tavily"}}, nil, false},
		{"enabled, the project's own key", WebProviderPolicy{EnabledProviders: []string{"tavily"}, DefaultSearchProvider: "tavily"}, own, true},
		{"enabled, a shared key of the public project", WebProviderPolicy{EnabledProviders: []string{"brave"}}, shared, true},
		{"a key of a provider the platform did not enable", WebProviderPolicy{EnabledProviders: []string{"brave"}}, own, false},
		{"enabled, configuration without a key", WebProviderPolicy{EnabledProviders: []string{"tavily"}}, keyless, false},
		{"only the keyless instant answers", WebProviderPolicy{EnabledProviders: []string{"ddg_instant"}}, nil, true},
		{"the default names a provider that is off", WebProviderPolicy{EnabledProviders: []string{"tavily"}, DefaultSearchProvider: "brave"}, own, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := WebSearchConnected(context.Background(), webModuleSource(tc.policy, tc.rows), webModuleProject)
			if err != nil || got != tc.want {
				t.Fatalf("connected=%v err=%v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestWebSearchModuleSharedKeysOfOtherProjectsAreNotUsed(t *testing.T) {
	t.Parallel()
	rows := map[objectids.ProjectID]map[string]CurrentExpansionConfiguration{
		objectids.ProjectIDFromTestNumber(8): {TavilyConfigurationType: webRow(objectids.ProjectIDFromTestNumber(8), TavilyConfigurationType, "sealed")},
	}
	got, err := WebSearchConnected(context.Background(),
		webModuleSource(WebProviderPolicy{EnabledProviders: []string{"tavily"}}, rows), webModuleProject)
	if err != nil || got {
		t.Fatalf("a key of another project made search available: %v %v", got, err)
	}
}

func TestProjectWebSearchWithoutAProjectAsksThePublicProject(t *testing.T) {
	t.Parallel()
	rows := map[objectids.ProjectID]map[string]CurrentExpansionConfiguration{
		webTestPublicProject: {TavilyConfigurationType: webRow(webTestPublicProject, TavilyConfigurationType, "sealed")},
	}
	answer, err := NewProjectWebSearch(webModuleSource(WebProviderPolicy{EnabledProviders: []string{"tavily"}}, rows))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := answer.ProjectWebSearchConnected(context.Background(), objectids.ProjectID{}); !got {
		t.Error("the deployment's answer must read the public project's providers")
	}
	if _, err := NewProjectWebSearch(nil); err == nil {
		t.Error("a missing source must be refused")
	}
}

func TestModuleSearchProviderPrefersTheDefaultThenActiveThenInstantAnswers(t *testing.T) {
	t.Parallel()
	usable := func(ids ...string) func(string) bool {
		return func(id string) bool {
			for _, candidate := range ids {
				if candidate == id {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		name, platformDefault string
		usable                []string
		want                  string
	}{
		{"the default when it is usable", "brave", []string{"tavily", "brave"}, "brave"},
		{"the first active when the default is not", "brave", []string{"firecrawl", "tavily"}, "tavily"},
		{"no default set", "", []string{"brave"}, "brave"},
		{"instant answers last", "", []string{"ddg_instant", "brave"}, "brave"},
		{"instant answers alone", "", []string{"ddg_instant"}, "ddg_instant"},
		{"none", "tavily", nil, ""},
	}
	for _, tc := range cases {
		if got := ModuleSearchProvider(tc.platformDefault, usable(tc.usable...)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The module is made of the `web` toolkit, so it follows the toolkit-type
// policy: a project (or the platform) that does not allow the type has no
// module, for a named project and for the deployment's own question (the public
// project).
func TestWebSearchToolkitTypeFollowsThePolicy(t *testing.T) {
	t.Parallel()
	for _, allowed := range []bool{true, false} {
		source := webModuleSource(WebProviderPolicy{EnabledProviders: []string{"ddg_instant"}}, nil)
		source.allowed = map[string]bool{WebToolkitType: allowed}
		got, err := WebSearchToolkitTypeAllowed(context.Background(), source, webModuleProject)
		if err != nil || got != allowed {
			t.Fatalf("allowed=%v: got %v err=%v", allowed, got, err)
		}
		answer, err := NewProjectWebSearch(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, project := range []objectids.ProjectID{webModuleProject, {}} {
			if got, err := answer.ProjectWebToolkitAllowed(context.Background(), project); err != nil || got != allowed {
				t.Fatalf("allowed=%v project=%v: got %v err=%v", allowed, project, got, err)
			}
		}
	}
	if got, _ := WebSearchToolkitTypeAllowed(context.Background(), nil, webModuleProject); got {
		t.Fatal("no source must not read as allowed")
	}
}
