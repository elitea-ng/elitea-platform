package configurations

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"
)

// Issue #4114: a model's protocol follows the provider its row links, never
// its name.

type credentialReaderCall struct {
	projectID  objectids.ProjectID
	sharedOnly bool
}

// credentialCandidateRepositoryStub is a candidate repository that also reads
// credential types.
type credentialCandidateRepositoryStub struct {
	currentModelCandidateRepositoryStub
	types     map[credentialReaderCall]map[string]string
	err       error
	readCalls []credentialReaderCall
}

func (s *credentialCandidateRepositoryStub) CredentialTypes(
	_ context.Context, projectID objectids.ProjectID, sharedOnly bool,
) (map[string]string, error) {
	call := credentialReaderCall{projectID, sharedOnly}
	s.readCalls = append(s.readCalls, call)
	return s.types[call], s.err
}

func linkedItem(name string, projectID objectids.ProjectID, shared bool, link ModelCredentialLink) CurrentModelCatalogItem {
	return CurrentModelCatalogItem{Name: name, ProjectID: projectID, Shared: shared, Credential: link}
}

func catalogueCompatible(t *testing.T, response CurrentModelCatalogResponse) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	for _, item := range response.Items {
		if item.OpenAICompatible == nil {
			t.Fatalf("item %q has no openai_compatible", item.Name)
		}
		got[item.Name] = *item.OpenAICompatible
	}
	return got
}

func TestAnthropicNamedModelOnAnOpenAICompatibleProviderIsOpenAICompatible(t *testing.T) {
	const haiku = "global.anthropic.claude-haiku-5-5"
	repository := &credentialCandidateRepositoryStub{
		currentModelCandidateRepositoryStub: currentModelCandidateRepositoryStub{list: func(
			_ context.Context, projectID objectids.ProjectID, _ CurrentModelSection, sharedOnly bool,
		) ([]CurrentModelCatalogItem, error) {
			if sharedOnly {
				return []CurrentModelCatalogItem{
					// The demo's model: a platform row on a vLLM credential.
					linkedItem(haiku, projectID, true, ModelCredentialLink{Title: "demo-proxy"}),
					// A real Anthropic credential keeps the native path open.
					linkedItem("claude-native", projectID, true, ModelCredentialLink{Title: "anthropic-key"}),
					// The expanded link carries the type itself.
					linkedItem("claude-ollama", projectID, true, ModelCredentialLink{Type: "ollama", Title: "whatever"}),
					// A private link resolves against the caller's credentials.
					linkedItem("claude-private", projectID, true, ModelCredentialLink{Title: "mine", Private: true}),
				}, nil
			}
			return []CurrentModelCatalogItem{
				// Own row, own OpenAI credential pointed at a proxy.
				linkedItem("claude-own", projectID, false, ModelCredentialLink{Title: "own-proxy"}),
				// Own row, linking a credential the platform published.
				linkedItem("claude-published", projectID, false, ModelCredentialLink{Title: "platform-vllm"}),
				// Own row on Bedrock: a Claude there is served natively.
				linkedItem("anthropic.claude-bedrock", projectID, false, ModelCredentialLink{Title: "bedrock"}),
				// A link nothing resolves keeps the row's own flag.
				linkedItem("claude-unresolved", projectID, false, ModelCredentialLink{Title: "gone"}),
			}, nil
		}},
		types: map[credentialReaderCall]map[string]string{
			{objectids.ProjectIDFromTestNumber(7), false}: {"own-proxy": "open_ai", "bedrock": "amazon_bedrock", "mine": "vllm"},
			{objectids.ProjectIDFromTestNumber(1), true}:  {"platform-vllm": "vllm"},
			{objectids.ProjectIDFromTestNumber(1), false}: {"demo-proxy": "vllm", "anthropic-key": "anthropic", "platform-vllm": "vllm"},
		},
	}
	service, err := NewCurrentModelCatalogService(repository, &currentModelDefaultsLoaderStub{})
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.Get(context.Background(), CurrentModelCatalogQuery{
		Section: CurrentModelSectionLLM, ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1), IncludeShared: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		haiku:                      true,
		"claude-native":            false,
		"claude-ollama":            true,
		"claude-private":           true,
		"claude-own":               true,
		"claude-published":         true,
		"anthropic.claude-bedrock": false,
		"claude-unresolved":        false,
	}
	if got := catalogueCompatible(t, response); !reflect.DeepEqual(got, want) {
		t.Fatalf("openai_compatible = %v, want %v", got, want)
	}
	// Each scope is read once.
	if len(repository.readCalls) != 3 {
		t.Fatalf("credential reads = %v, want one per scope", repository.readCalls)
	}
}

func TestProviderDecidesOverAStaleRowFlagButNeverClearsIt(t *testing.T) {
	falseFlag, trueFlag := false, true
	item := CurrentModelCatalogItem{Name: "m", OpenAICompatible: &falseFlag, Credential: ModelCredentialLink{Type: "vllm"}}
	if got := normalizeCurrentModelItem(CurrentModelSectionLLM, item); !*got.OpenAICompatible {
		t.Fatal("a vllm-served model kept openai_compatible=false")
	}
	if *item.OpenAICompatible {
		t.Fatal("normalising wrote through the caller's flag")
	}
	item = CurrentModelCatalogItem{Name: "m", OpenAICompatible: &trueFlag, Credential: ModelCredentialLink{Type: "anthropic"}}
	if got := normalizeCurrentModelItem(CurrentModelSectionLLM, item); !*got.OpenAICompatible {
		t.Fatal("the row's own openai_compatible=true was dropped")
	}
	for _, credentialType := range []string{"anthropic", "amazon_bedrock", "vertex_ai", "azure_open_ai", "ai_dial", ""} {
		if OpenAIProtocolCredentialType(credentialType) {
			t.Fatalf("%q serves Claude natively and must not force the OpenAI dialect", credentialType)
		}
	}
}

func TestCatalogueKeepsTheRowFlagWhenTheProviderCredentialsCannotBeRead(t *testing.T) {
	boom := errors.New("credential read failed")
	repository := &credentialCandidateRepositoryStub{
		currentModelCandidateRepositoryStub: currentModelCandidateRepositoryStub{list: func(
			_ context.Context, projectID objectids.ProjectID, _ CurrentModelSection, _ bool,
		) ([]CurrentModelCatalogItem, error) {
			return []CurrentModelCatalogItem{linkedItem("claude", projectID, false, ModelCredentialLink{Title: "proxy"})}, nil
		}},
		err: boom,
	}
	service, err := NewCurrentModelCatalogService(repository, &currentModelDefaultsLoaderStub{})
	if err != nil {
		t.Fatal(err)
	}
	// A failed read must not empty the picker or refuse run starts: the
	// model is served with its row flag, as before #4114.
	response, err := service.Get(context.Background(), CurrentModelCatalogQuery{
		Section: CurrentModelSectionLLM, ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1),
	})
	if err != nil {
		t.Fatalf("err = %v, want the catalogue served", err)
	}
	if got := catalogueCompatible(t, response); !reflect.DeepEqual(got, map[string]bool{"claude": false}) {
		t.Fatalf("openai_compatible = %v", got)
	}
	// A cancelled request still ends as cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	repository.err = context.Canceled
	cancel()
	if _, err := service.Get(ctx, CurrentModelCatalogQuery{
		Section: CurrentModelSectionLLM, ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1),
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestOnlyTheLLMSectionReadsProviderCredentials(t *testing.T) {
	repository := &credentialCandidateRepositoryStub{
		currentModelCandidateRepositoryStub: currentModelCandidateRepositoryStub{list: func(
			_ context.Context, projectID objectids.ProjectID, _ CurrentModelSection, _ bool,
		) ([]CurrentModelCatalogItem, error) {
			return []CurrentModelCatalogItem{linkedItem("embed", projectID, false, ModelCredentialLink{Title: "proxy"})}, nil
		}},
	}
	service, err := NewCurrentModelCatalogService(repository, &currentModelDefaultsLoaderStub{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Get(context.Background(), CurrentModelCatalogQuery{
		Section: CurrentModelSectionEmbedding, ProjectID: objectids.ProjectIDFromTestNumber(7), PublicProjectID: objectids.ProjectIDFromTestNumber(1),
	}); err != nil {
		t.Fatal(err)
	}
	if len(repository.readCalls) != 0 {
		t.Fatalf("an embedding catalogue read credentials: %v", repository.readCalls)
	}
}
