package repos

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CHATTING WITH A PUBLISHED AGENT FROM ANOTHER PROJECT.
//
// A conversation lives in ONE project and its participants may name an agent in
// another. `application_versions` is a per-project table, so the turn resolver —
// which runs inside the conversation's own tenant schema — used to demand that
// the participant's `entity_meta.project_id` be the conversation's project: an
// agent published into the catalogue could be ADDED to a conversation in another
// project and then answered every send with 422. The legacy product allowed that
// chat, using the published version, billed and authorised under the caller's
// project.
//
// The rule these cases pin is deliberately two-part, because either half alone
// is wrong:
//
//   - the participant's project must be the ONE public (catalogue) project. Any
//     other foreign project is the tenancy boundary and stays refused, and the
//     third case proves that a schema that exists and holds a perfectly good
//     PUBLISHED version is still refused when it is not the catalogue.
//   - the version must be `published`. A draft sitting in the catalogue project
//     is the moderator's working copy and was never offered to anyone, so the
//     second case refuses it.
//
// The fourth case is the reason the version is read from the CATALOGUE schema
// rather than trusted: every id inside a version's `tools` — the toolkit row,
// the credential reference in its settings, a nested agent's id pair — names a
// row in the project that version came from, while the freeze that runs next
// resolves them in the CALLER's project. The catalogue twin carries no tool
// mappings at all (internal/api/v2/eliteacore/catalog_mirror.go says why), so
// this refusal never fires for a real twin; it fires if that ever changes.

// catalogueTurnProject is the project the conversation lives in. It is the one
// the base fixture already seeds.
var catalogueTurnProject = postgresIntegrationTenantID

// catalogueTurnCatalogueProject is the PUBLIC project in these cases — the
// schema that holds the published catalogue. It is a parameter of the
// repository rather than an environment read, so it can be a project the
// fixture makes rather than the deployment default.
var catalogueTurnCatalogueProject = objectids.ProjectIDFromTestNumber(2)

// catalogueTurnStrangerProject is a third project that is NOT the catalogue and
// whose schema is fully built and holds a published version. It exists so the
// refusal below cannot be explained by a missing schema or a missing row.
var catalogueTurnStrangerProject = objectids.ProjectIDFromTestNumber(3)

// The agents, versions and toolkit these cases name. The conversation's own
// project holds a decoy of the catalogue agent under the same ids.
var (
	catalogueTurnAgent            = objectids.ApplicationIDFromTestNumber(131)
	catalogueTurnPublishedVersion = objectids.ApplicationVersionIDFromTestNumber(141)
	catalogueTurnDraftVersion     = objectids.ApplicationVersionIDFromTestNumber(142)
	catalogueTurnToolingVersion   = objectids.ApplicationVersionIDFromTestNumber(143)
	catalogueTurnStrangerAgent    = objectids.ApplicationIDFromTestNumber(231)
	catalogueTurnStrangerVersion  = objectids.ApplicationVersionIDFromTestNumber(241)
	catalogueTurnToolkit          = objectids.ToolkitIDFromTestNumber(151)
)

func TestPostgresCurrentApplicationTurnAdmitsAPublishedCatalogueAgent(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)

	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}

	target, err := repository.ResolveCurrentApplication(
		t.Context(),
		catalogueTurnRequest(catalogueTurnPublishedParticipant),
	)
	if err != nil {
		t.Fatalf(
			"a conversation in project %s could not address the PUBLISHED agent in the catalogue project: %v",
			catalogueTurnProject, err,
		)
	}
	if target.ApplicationID != catalogueTurnAgent || target.ApplicationVersionID != catalogueTurnPublishedVersion {
		t.Fatalf(
			"the resolved target is not the catalogue pair: application %s version %s",
			target.ApplicationID, target.ApplicationVersionID,
		)
	}

	// The version details must come from the CATALOGUE project's schema. The
	// conversation's own schema holds an application_versions row with the same
	// id 141 and different instructions, seeded exactly so a resolver that read
	// the wrong schema would pass this test with the wrong document.
	var version struct {
		ID           objectids.ApplicationVersionID `json:"id"`
		Status       string                         `json:"status"`
		Instructions string                         `json:"instructions"`
		LLMSettings  struct {
			ModelProjectID objectids.ProjectID `json:"model_project_id"`
		} `json:"llm_settings"`
	}
	if err := json.Unmarshal(target.VersionDetails, &version); err != nil {
		t.Fatalf("the resolved version details are not a version document: %v", err)
	}
	if version.ID != catalogueTurnPublishedVersion || version.Status != "published" {
		t.Fatalf("the resolved version is not the published catalogue row: %+v", version)
	}
	if version.Instructions != "catalogue instructions" {
		t.Fatalf(
			"the version details were read from the conversation's own schema, not the catalogue's: instructions = %q",
			version.Instructions,
		)
	}
	// A published agent's model is the CATALOGUE's. Publish refuses a version
	// whose model is not shared, and a shared model's `model_project_id` IS the
	// catalogue project, so both the clone and the twin carry that id
	// (internal/api/v2/eliteacore/handler.go copies `llm_settings` verbatim;
	// catalog_mirror.go does the same for the twin). The value has to survive
	// this read, because it is what makes the published agent answer with the
	// catalogue's model rather than whatever the caller's project happens to
	// have under the same name.
	if version.LLMSettings.ModelProjectID != catalogueTurnCatalogueProject {
		t.Fatalf(
			"the published agent's model project was not carried through: %s",
			version.LLMSettings.ModelProjectID,
		)
	}
}

func TestPostgresCurrentApplicationTurnRefusesADraftInTheCatalogueProject(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)

	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.ResolveCurrentApplication(
		t.Context(),
		catalogueTurnRequest(catalogueTurnDraftParticipant),
	)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf(
			"a DRAFT version in the catalogue project was admitted; only a published version crosses a project line: %v",
			err,
		)
	}
}

func TestPostgresCurrentApplicationTurnRefusesAnotherProjectsPrivateAgent(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)

	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.ResolveCurrentApplication(
		t.Context(),
		catalogueTurnRequest(catalogueTurnStrangerParticipant),
	)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf(
			"an agent in project %s — not the catalogue — was admitted into a project %s conversation; "+
				"that is the tenancy boundary: %v",
			catalogueTurnStrangerProject, catalogueTurnProject, err,
		)
	}
}

func TestPostgresCurrentApplicationTurnRefusesACatalogueVersionCarryingTools(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)

	repository, err := NewCurrentAgentStartRepository(pool, catalogueTurnCatalogueProject)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.ResolveCurrentApplication(
		t.Context(),
		catalogueTurnRequest(catalogueTurnToolingParticipant),
	)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf(
			"a catalogue version carrying a toolkit reference was admitted; its toolkit id names a row "+
				"in the catalogue schema and the freeze would resolve it in the caller's: %v",
			err,
		)
	}
}

// The four participants the fixture adds to the SAME conversation. Each one is
// an `application` participant; they differ only in the project and version
// their `entity_meta` / `entity_settings` name, which is exactly the axis the
// admission rule reads.
var (
	catalogueTurnPublishedParticipant = objectids.ParticipantIDFromTestNumber(25)
	catalogueTurnDraftParticipant     = objectids.ParticipantIDFromTestNumber(26)
	catalogueTurnStrangerParticipant  = objectids.ParticipantIDFromTestNumber(27)
	catalogueTurnToolingParticipant   = objectids.ParticipantIDFromTestNumber(28)
)

func catalogueTurnRequest(participantID objectids.ParticipantID) agentexecutionapp.CurrentApplicationStartRequest {
	return agentexecutionapp.CurrentApplicationStartRequest{
		ProjectID:           catalogueTurnProject,
		ActorUserID:         objectids.UserIDFromTestNumber(11),
		ConversationUUID:    "10000000-0000-4000-8000-000000000031",
		TargetParticipantID: participantID,
		QuestionID:          "50000000-0000-4000-8000-000000000041",
		UserInput:           "which of you answered?",
	}
}

// seedCurrentAgentCatalogueSchemas builds the two foreign projects and hangs
// four cross-project participants on the conversation the continuation seed
// already made.
//
// Both foreign projects are built the SAME way and hold a `published` version:
// the only difference between them is which id the repository is told is the
// catalogue. That is what makes the stranger's refusal a statement about the
// rule rather than about a missing fixture.
func seedCurrentAgentCatalogueSchemas(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	db := dbtest.On(pool)
	db.CreateProject(t, catalogueTurnCatalogueProject, "catalogue")
	db.CreateProject(t, catalogueTurnStrangerProject, "stranger")

	// A decoy in the CONVERSATION's own schema, carrying the same version id as
	// the catalogue's published row and different instructions. A resolver that
	// read the version out of the wrong schema would find this and look correct.
	db.SeedAgent(t, catalogueTurnProject, dbtest.AgentSeed{
		ID: catalogueTurnAgent, VersionID: catalogueTurnPublishedVersion, Name: "decoy", VersionName: "decoy",
		Type: "agent", Status: "published", AuthorID: objectids.UserIDFromTestNumber(11), Instructions: "the conversation project's own row",
		LLMSettings: json.RawMessage(`{"model_name":"decoy","model_project_id":"` + catalogueTurnProject.String() + `"}`),
	})
	schema := db.Schema(catalogueTurnProject)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO %[1]s.chat_participants (id, entity_name, entity_meta) VALUES
    ('00000000-0000-0000-0000-000000000025', 'application', jsonb_build_object('id', $1::text, 'project_id', $2::text)),
    ('00000000-0000-0000-0000-000000000026', 'application', jsonb_build_object('id', $1::text, 'project_id', $2::text)),
    ('00000000-0000-0000-0000-000000000027', 'application', jsonb_build_object('id', $3::text, 'project_id', $4::text)),
    ('00000000-0000-0000-0000-000000000028', 'application', jsonb_build_object('id', $1::text, 'project_id', $2::text))`,
			[]any{catalogueTurnAgent.String(), catalogueTurnCatalogueProject.String(), catalogueTurnStrangerAgent.String(), catalogueTurnStrangerProject.String()}},
		{`INSERT INTO %[1]s.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES
    ($1, '00000000-0000-0000-0000-000000000025', jsonb_build_object('version_id', $2::text, 'variables', '[]'::jsonb), now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000026', jsonb_build_object('version_id', $3::text, 'variables', '[]'::jsonb), now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000027', jsonb_build_object('version_id', $4::text, 'variables', '[]'::jsonb), now() AT TIME ZONE 'UTC'),
    ($1, '00000000-0000-0000-0000-000000000028', jsonb_build_object('version_id', $5::text, 'variables', '[]'::jsonb), now() AT TIME ZONE 'UTC')`,
			[]any{continuationConversationID, catalogueTurnPublishedVersion.String(), catalogueTurnDraftVersion.String(),
				catalogueTurnStrangerVersion.String(), catalogueTurnToolingVersion.String()}},
	} {
		if _, err := pool.Exec(t.Context(), fmt.Sprintf(statement.sql, schema), statement.args...); err != nil {
			t.Fatal(err)
		}
	}

	shared := func(project objectids.ProjectID) json.RawMessage {
		return json.RawMessage(`{"model_name":"shared","model_project_id":"` + project.String() + `"}`)
	}
	db.SeedAgent(t, catalogueTurnCatalogueProject, dbtest.AgentSeed{
		ID: catalogueTurnAgent, VersionID: catalogueTurnPublishedVersion, Name: "catalogue agent", VersionName: "rel-1",
		Type: "agent", Status: "published", AuthorID: objectids.UserIDFromTestNumber(11), Instructions: "catalogue instructions",
		LLMSettings: shared(catalogueTurnCatalogueProject),
	})
	catalogueSchema := db.Schema(catalogueTurnCatalogueProject)
	for _, version := range []struct {
		id           objectids.ApplicationVersionID
		name, status string
		instructions string
	}{
		{catalogueTurnDraftVersion, "latest", "draft", "the moderator's working copy"},
		{catalogueTurnToolingVersion, "rel-2", "published", "published, but wired to a toolkit"},
	} {
		if _, err := pool.Exec(t.Context(), fmt.Sprintf(`
INSERT INTO %s.application_versions (
    id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at
) VALUES ($1, $2, $3, $4, '00000000-0000-0000-0000-000000000011', $5, $6, '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')`, catalogueSchema),
			version.id, catalogueTurnAgent, version.name, version.status, shared(catalogueTurnCatalogueProject), version.instructions); err != nil {
			t.Fatal(err)
		}
	}
	toolkit := db.SeedToolkit(t, catalogueTurnCatalogueProject, dbtest.ToolkitSeed{
		ID: catalogueTurnToolkit, Name: "product", Type: "aha", Description: "Aha product access",
		Settings: json.RawMessage(`{"selected_tools":["list_products"]}`), AuthorID: objectids.UserIDFromTestNumber(11),
	})
	if _, err := pool.Exec(t.Context(), fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at) VALUES ($1, $2, $3, 'agent', '["list_products"]'::jsonb, now() AT TIME ZONE 'UTC')`, catalogueSchema),
		toolkit, catalogueTurnAgent, catalogueTurnToolingVersion); err != nil {
		t.Fatal(err)
	}
	db.SeedAgent(t, catalogueTurnStrangerProject, dbtest.AgentSeed{
		ID: catalogueTurnStrangerAgent, VersionID: catalogueTurnStrangerVersion, Name: "stranger agent", VersionName: "rel-1",
		Type: "agent", Status: "published", AuthorID: objectids.UserIDFromTestNumber(11), Instructions: "a stranger's published agent",
		LLMSettings: shared(catalogueTurnStrangerProject),
	})
}

// THE WRITE HALF. A resolve that admits a turn the INSERT then refuses answers
// the same 422 the resolve was fixed to stop answering, one statement later and
// in a different transaction — so the admission rule has to be the same on both
// sides, and these two cases hold it there.
//
// `InsertCurrentApplicationTurn` joins `application_versions` in the
// conversation's schema exactly as the resolve did, so the catalogue twin's row
// is invisible to it too. What replaces the join on that branch is a pair of
// comparisons against the participant's OWN stored ids, and the second case is
// what proves they are still made: a caller that named a different version than
// the participant's mapping does must still write nothing.

func TestPostgresCurrentApplicationTurnInsertAdmitsTheCatalogueParticipant(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)

	turn := agentexecutionapp.CurrentApplicationTurn{
		ProjectID: catalogueTurnProject, ActorUserID: objectids.UserIDFromTestNumber(11),
		TargetParticipantID: catalogueTurnPublishedParticipant,
		ApplicationID:       catalogueTurnAgent, ApplicationVersionID: catalogueTurnPublishedVersion,
		ConversationUUID:  "10000000-0000-4000-8000-000000000031",
		QuestionID:        "20000000-0000-4000-8000-000000000051",
		QuestionItemID:    "30000000-0000-4000-8000-000000000051",
		ResponseMessageID: "40000000-0000-4000-8000-000000000051",
		QuestionMeta:      json.RawMessage(`{}`), UserInput: "which of you answered?",
	}
	if err := insertCurrentApplicationTurn(
		t.Context(), queries, "execution-catalogue-1", turn, catalogueTurnCatalogueProject,
	); err != nil {
		t.Fatalf("the turn addressed at the published catalogue twin was not written: %v", err)
	}
}

func TestPostgresCurrentApplicationTurnInsertRefusesAMismatchedCatalogueVersion(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)

	// The participant's mapping names version 141. This names 142 — the draft —
	// which is the shape a caller could send if the two ids were taken on trust
	// once the version join could no longer make the comparison.
	turn := agentexecutionapp.CurrentApplicationTurn{
		ProjectID: catalogueTurnProject, ActorUserID: objectids.UserIDFromTestNumber(11),
		TargetParticipantID: catalogueTurnPublishedParticipant,
		ApplicationID:       catalogueTurnAgent, ApplicationVersionID: catalogueTurnDraftVersion,
		ConversationUUID:  "10000000-0000-4000-8000-000000000031",
		QuestionID:        "20000000-0000-4000-8000-000000000052",
		QuestionItemID:    "30000000-0000-4000-8000-000000000052",
		ResponseMessageID: "40000000-0000-4000-8000-000000000052",
		QuestionMeta:      json.RawMessage(`{}`), UserInput: "which of you answered?",
	}
	err := insertCurrentApplicationTurn(
		t.Context(), queries, "execution-catalogue-2", turn, catalogueTurnCatalogueProject,
	)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf(
			"a turn naming a version the participant's mapping does not was written: %v",
			err,
		)
	}
}

func TestPostgresCurrentApplicationTurnInsertStillRefusesAStrangersProject(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	seedCurrentAgentCatalogueSchemas(t, pool)
	tx := beginCurrentAgentAttachmentTx(t, pool)
	queries := sqlcgen.New(tx)

	turn := agentexecutionapp.CurrentApplicationTurn{
		ProjectID: catalogueTurnProject, ActorUserID: objectids.UserIDFromTestNumber(11),
		TargetParticipantID: catalogueTurnStrangerParticipant,
		ApplicationID:       catalogueTurnStrangerAgent, ApplicationVersionID: catalogueTurnStrangerVersion,
		ConversationUUID:  "10000000-0000-4000-8000-000000000031",
		QuestionID:        "20000000-0000-4000-8000-000000000053",
		QuestionItemID:    "30000000-0000-4000-8000-000000000053",
		ResponseMessageID: "40000000-0000-4000-8000-000000000053",
		QuestionMeta:      json.RawMessage(`{}`), UserInput: "which of you answered?",
	}
	err := insertCurrentApplicationTurn(
		t.Context(), queries, "execution-catalogue-3", turn, catalogueTurnCatalogueProject,
	)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf(
			"a turn addressed at an agent private to another project was written: %v",
			err,
		)
	}
}
