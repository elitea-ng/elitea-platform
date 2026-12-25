package repos

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
)

// #3580: the model a person picks for a PUBLISHED agent in a chat (stored on
// the agent participant's entity_settings.llm_settings) must be the model the
// turn runs on. The resolver read the version's llm_settings alone, so the
// reply came from the agent's own model while the picker showed another.

type resolvedModel struct {
	ModelName      string               `json:"model_name"`
	ModelProjectID *objectids.ProjectID `json:"model_project_id"`
	MaxTokens      *int64               `json:"max_tokens"`
}

func resolvedVersionModel(t *testing.T, details json.RawMessage) resolvedModel {
	t.Helper()
	var version struct {
		LLMSettings resolvedModel `json:"llm_settings"`
	}
	if err := json.Unmarshal(details, &version); err != nil {
		t.Fatalf("the resolved version details are not a version document: %v", err)
	}
	return version.LLMSettings
}

func TestPostgresCurrentApplicationTurnRunsAPublishedAgentOnThePickedModel(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	if _, err := pool.Exec(t.Context(), `
UPDATE p_00000000000000000000000000000001.chat_participant_mapping
SET entity_settings = '{"version_id":"00000000-0000-0000-0000-000000000141","variables":[],"llm_settings":{"model_name":"GPT-6-Luna","model_project_id":null,"max_tokens":2048,"temperature":null}}'::jsonb
WHERE participant_id = '00000000-0000-0000-0000-000000000025';`); err != nil {
		t.Fatal(err)
	}
	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}

	target, err := repository.ResolveCurrentApplication(t.Context(), catalogueTurnRequest(catalogueTurnPublishedParticipant))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	for name, details := range map[string]json.RawMessage{"runtime": target.VersionDetails, "source": target.SourceVersionDetails} {
		model := resolvedVersionModel(t, details)
		if model.ModelName != "GPT-6-Luna" {
			t.Fatalf("%s model = %q, want the picked GPT-6-Luna (the agent's own is %q)", name, model.ModelName, "shared")
		}
		// The choice replaces the version's settings as a whole: it names
		// no model project, so the catalogue's is not kept and the freeze
		// looks the model up by name.
		if model.ModelProjectID != nil {
			t.Fatalf("%s model project = %s, want none", name, *model.ModelProjectID)
		}
		if model.MaxTokens == nil || *model.MaxTokens != 2048 {
			t.Fatalf("%s max_tokens = %v, want 2048", name, model.MaxTokens)
		}
	}
}

// A published PIPELINE of the catalogue takes the choice the same way.
func TestPostgresCurrentApplicationTurnRunsAPublishedPipelineOnThePickedModel(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	if _, err := pool.Exec(t.Context(), `
UPDATE p_00000000000000000000000000000002.application_versions SET agent_type = 'pipeline', instructions = 'state: {}' WHERE id = '00000000-0000-0000-0000-000000000141';
UPDATE p_00000000000000000000000000000001.chat_participant_mapping
SET entity_settings = '{"version_id":"00000000-0000-0000-0000-000000000141","variables":[],"llm_settings":{"model_name":"GPT-6-Luna"}}'::jsonb
WHERE participant_id = '00000000-0000-0000-0000-000000000025';`); err != nil {
		t.Fatal(err)
	}
	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}
	target, err := repository.ResolveCurrentApplication(t.Context(), catalogueTurnRequest(catalogueTurnPublishedParticipant))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if model := resolvedVersionModel(t, target.VersionDetails); model.ModelName != "GPT-6-Luna" {
		t.Fatalf("pipeline model = %q, want the picked GPT-6-Luna", model.ModelName)
	}
}

func TestPostgresCurrentApplicationTurnClearedChoiceKeepsThePublishedAgentsModel(t *testing.T) {
	for name, stored := range map[string]string{
		"empty":     `{}`,
		"all nulls": `{"model_name":null,"model_project_id":null,"temperature":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			pool := newMigratedPostgresIntegrationPool(t)
			seedCurrentAgentContinuationSchema(t, pool)
			seedCurrentAgentCatalogueSchemas(t, pool)
			if _, err := pool.Exec(t.Context(), `
UPDATE p_00000000000000000000000000000001.chat_participant_mapping
SET entity_settings = jsonb_build_object('version_id', '00000000-0000-0000-0000-000000000141'::text, 'variables', '[]'::jsonb, 'llm_settings', $1::jsonb)
WHERE participant_id = '00000000-0000-0000-0000-000000000025';`, stored); err != nil {
				t.Fatal(err)
			}
			repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
			if err != nil {
				t.Fatal(err)
			}
			target, err := repository.ResolveCurrentApplication(t.Context(), catalogueTurnRequest(catalogueTurnPublishedParticipant))
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			model := resolvedVersionModel(t, target.VersionDetails)
			if model.ModelName != "shared" || model.ModelProjectID == nil || *model.ModelProjectID != catalogueTurnCatalogueProject {
				t.Fatalf("model = %+v, want the agent's own shared model of project %s", model, catalogueTurnCatalogueProject)
			}
		})
	}
}

func TestPostgresCurrentApplicationTurnOwnProjectAgentKeepsItsModel(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	// A stored choice on an agent of the conversation's own project: the
	// participant-settings route never writes one that differs, and the
	// turn must not honour one written some other way.
	if _, err := pool.Exec(t.Context(), `
UPDATE p_00000000000000000000000000000001.chat_participant_mapping
SET entity_settings = '{"version_id":"00000000-0000-0000-0000-000000000041","variables":[],"llm_settings":{"model_name":"other"}}'::jsonb
WHERE participant_id = '00000000-0000-0000-0000-000000000021';
UPDATE p_00000000000000000000000000000001.application_versions SET status = 'published' WHERE id = '00000000-0000-0000-0000-000000000041';`); err != nil {
		t.Fatal(err)
	}
	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}
	target, err := repository.ResolveCurrentApplication(t.Context(), catalogueTurnRequest(objectids.ParticipantIDFromTestNumber(21)))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if model := resolvedVersionModel(t, target.VersionDetails); model.ModelName != "test" {
		t.Fatalf("model = %q, want the agent's own %q", model.ModelName, "test")
	}
}
