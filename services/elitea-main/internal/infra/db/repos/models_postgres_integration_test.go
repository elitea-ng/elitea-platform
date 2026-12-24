package repos

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentModelsRepositoryPostgresParity(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentConfigurationsProjectTwo(t, pool)
	seedCurrentModelConfigurations(t, pool)

	repository, err := NewCurrentModelsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	projectItems, err := repository.List(ctx, objectids.ProjectIDFromTestNumber(2), configurationapp.CurrentModelSectionLLM, false)
	if err != nil {
		t.Fatalf("list project LLM candidates: %v", err)
	}
	if len(projectItems) != 3 || projectItems[0].Name != "alpha" || projectItems[0].MaxOutputTokens == nil ||
		*projectItems[0].MaxOutputTokens != 16000 || projectItems[1].Name != "beta" ||
		projectItems[2].Name != "alpha" || projectItems[2].MaxOutputTokens == nil || *projectItems[2].MaxOutputTokens != 32000 {
		t.Fatalf("project candidates=%#v", projectItems)
	}
	if projectItems[2].HighTier == nil || !*projectItems[2].HighTier {
		t.Fatalf("mid-tier fallback was not mapped: %#v", projectItems[2])
	}

	publicItems, err := repository.List(ctx, objectids.ProjectIDFromTestNumber(1), configurationapp.CurrentModelSectionLLM, true)
	if err != nil {
		t.Fatalf("list public shared LLM candidates: %v", err)
	}
	if len(publicItems) != 1 || publicItems[0].Name != "public-shared" || publicItems[0].ProjectID != objectids.ProjectIDFromTestNumber(1) || !publicItems[0].Shared {
		t.Fatalf("public shared candidates=%#v", publicItems)
	}

	response := configurationapp.BuildCurrentModelCatalog(configurationapp.CurrentModelCatalogRequest{
		Section:           configurationapp.CurrentModelSectionLLM,
		ProjectID:         objectids.ProjectIDFromTestNumber(2),
		PublicProjectID:   objectids.ProjectIDFromTestNumber(1),
		IncludeShared:     true,
		ProjectItems:      projectItems,
		PublicSharedItems: publicItems,
	})
	if response.Total != 3 || response.DefaultModelName == nil || *response.DefaultModelName != "alpha" ||
		response.DefaultModelProjectID == nil || *response.DefaultModelProjectID != objectids.ProjectIDFromTestNumber(2) {
		t.Fatalf("combined catalog=%#v", response)
	}
	for _, item := range response.Items {
		if item.Name == "public-private" || item.Name == "disabled" || item.Name == "not-an-llm" {
			t.Fatalf("status, section, or public-shared filter leaked row: %#v", response.Items)
		}
	}

	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000002.configuration (
    id, uuid, project_id, label, elitea_title, type, section, data, meta,
    shared, status_ok, source
, created_at) VALUES (
    6, '00000000-0000-0000-0000-000000000206', '00000000-0000-0000-0000-000000000002', 'Malformed',
    'project_two_llm_malformed', 'llm_model', 'llm',
    '{"name":"malformed","max_output_tokens":"private-secret"}'::jsonb,
    '{}'::jsonb, false, true, 'test'
, now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatalf("seed malformed LLM configuration: %v", err)
	}
	// The malformed row is SKIPPED, and the catalogue keeps every good row.
	//
	// THE DEFECT this pins: List aborted on the first row it could not map.
	// One wrongly typed `data` field therefore made
	// GET /api/v2/configurations/models/{projectID} answer 500 for the whole
	// project. The compatibility write path stores `data` with no
	// registry-schema check. The model picker was empty for every member until someone
	// repaired the row.
	afterMalformed, err := repository.List(ctx, objectids.ProjectIDFromTestNumber(2), configurationapp.CurrentModelSectionLLM, false)
	if err != nil {
		t.Fatalf("one malformed row removed the whole catalogue: %v", err)
	}
	if len(afterMalformed) != len(projectItems) {
		t.Fatalf("candidates after the malformed row=%#v, want the same %d as before",
			afterMalformed, len(projectItems))
	}
	for _, item := range afterMalformed {
		if item.Name == "malformed" {
			t.Fatalf("the malformed row reached the catalogue: %#v", afterMalformed)
		}
	}
}

func seedCurrentModelConfigurations(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000002.configuration (
    id, uuid, project_id, label, elitea_title, type, section, data, meta,
    shared, status_ok, source
, created_at) VALUES
    (1, '00000000-0000-0000-0000-000000000201', '00000000-0000-0000-0000-000000000002', 'Alpha Max',
     'project_two_llm_alpha_max', 'llm_model', 'llm',
     '{"name":"alpha","context_window":200000,"max_output_tokens":32000,"supports_reasoning":true,"mid_tier":true}'::jsonb,
     '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC'),
    (2, '00000000-0000-0000-0000-000000000202', '00000000-0000-0000-0000-000000000002', 'Beta',
     'project_two_llm_beta', 'llm_model', 'llm',
     '{"name":"beta","max_output_tokens":8000}'::jsonb,
     '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC'),
    (3, '00000000-0000-0000-0000-000000000203', '00000000-0000-0000-0000-000000000002', 'Alpha Newer But Smaller',
     'project_two_llm_alpha_smaller', 'llm_model', 'llm',
     '{"name":"alpha","max_output_tokens":16000,"high_tier":false,"mid_tier":true}'::jsonb,
     '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC'),
    (4, '00000000-0000-0000-0000-000000000204', '00000000-0000-0000-0000-000000000002', 'Not an LLM',
     'project_two_embedding', 'embedding_model', 'embedding',
     '{"name":"not-an-llm"}'::jsonb,
     '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC'),
    (5, '00000000-0000-0000-0000-000000000205', '00000000-0000-0000-0000-000000000002', 'Disabled',
     'project_two_llm_disabled', 'llm_model', 'llm',
     '{"name":"disabled","max_output_tokens":64000}'::jsonb,
     '{}'::jsonb, false, false, 'test', now() AT TIME ZONE 'UTC');

INSERT INTO p_00000000000000000000000000000001.configuration (
    id, uuid, project_id, label, elitea_title, type, section, data, meta,
    shared, status_ok, source
, created_at) VALUES
    (3, '00000000-0000-0000-0000-000000000103', '00000000-0000-0000-0000-000000000001', 'Public Shared',
     'public_llm_shared', 'llm_model', 'llm',
     '{"name":"public-shared","max_output_tokens":16000}'::jsonb,
     '{}'::jsonb, true, true, 'test', now() AT TIME ZONE 'UTC'),
    (4, '00000000-0000-0000-0000-000000000104', '00000000-0000-0000-0000-000000000001', 'Public Private',
     'public_llm_private', 'llm_model', 'llm',
     '{"name":"public-private","max_output_tokens":16000}'::jsonb,
     '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatalf("seed current model configurations: %v", err)
	}
}

// Issue #4114 against a real schema: the catalogue marks a Claude-named model
// whose linked credential is a vLLM one OpenAI-compatible, and keeps a model
// on a real Anthropic credential native.
func TestCurrentModelCatalogProviderProtocolPostgres(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentConfigurationsProjectTwo(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.configuration (
    id, uuid, project_id, label, elitea_title, type, section, data, meta,
    shared, status_ok, source, created_at) VALUES
    (11, '00000000-0000-0000-0000-000000000111', '00000000-0000-0000-0000-000000000001', 'Demo proxy', 'demo-proxy', 'vllm', 'ai_credentials',
     '{"api_base":"http://proxy.internal/v1"}'::jsonb, '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC'),
    (12, '00000000-0000-0000-0000-000000000112', '00000000-0000-0000-0000-000000000001', 'Anthropic', 'anthropic-key', 'anthropic', 'ai_credentials',
     '{}'::jsonb, '{}'::jsonb, true, true, 'test', now() AT TIME ZONE 'UTC'),
    (13, '00000000-0000-0000-0000-000000000113', '00000000-0000-0000-0000-000000000001', 'Claude Haiku 5.5', 'haiku', 'llm_model', 'llm',
     '{"name":"global.anthropic.claude-haiku-5-5","ai_credentials":{"elitea_title":"demo-proxy","private":false}}'::jsonb,
     '{}'::jsonb, true, true, 'test', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000002.configuration (
    id, uuid, project_id, label, elitea_title, type, section, data, meta,
    shared, status_ok, source, created_at) VALUES
    (21, '00000000-0000-0000-0000-000000000221', '00000000-0000-0000-0000-000000000002', 'Claude', 'claude', 'llm_model', 'llm',
     '{"name":"claude-native","ai_credentials":{"elitea_title":"anthropic-key","private":false}}'::jsonb,
     '{}'::jsonb, false, true, 'test', now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatalf("seed provider credentials and models: %v", err)
	}
	repository, err := NewCurrentModelsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	service, err := configurationapp.NewCurrentModelCatalogService(repository, emptyModelDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	response, err := service.Get(ctx, configurationapp.CurrentModelCatalogQuery{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: objectids.ProjectIDFromTestNumber(2), PublicProjectID: objectids.ProjectIDFromTestNumber(1), IncludeShared: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, item := range response.Items {
		got[item.Name] = item.OpenAICompatible != nil && *item.OpenAICompatible
	}
	if !got["global.anthropic.claude-haiku-5-5"] || got["claude-native"] || len(got) != 2 {
		t.Fatalf("openai_compatible by model = %v", got)
	}
}

type emptyModelDefaults struct{}

func (emptyModelDefaults) Load(
	context.Context,
	objectids.ProjectID,
	objectids.ProjectID,
	configurationapp.CurrentModelSection,
) (configurationapp.CurrentModelCatalogDefaults, error) {
	return configurationapp.CurrentModelCatalogDefaults{}, nil
}
