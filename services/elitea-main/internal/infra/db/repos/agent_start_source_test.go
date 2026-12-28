package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/jackc/pgx/v5"
)

type rootSourceVersionExecutor struct {
	*scriptedExecutor
	*currentApplicationNestingQuerierStub
	turn    sqlcgen.ResolveCurrentApplicationTurnRow
	version sqlcgen.ResolveCurrentApplicationVersionDetailsRow
}

func (e *rootSourceVersionExecutor) ResolveCurrentApplicationTurn(_ context.Context, _ sqlcgen.ResolveCurrentApplicationTurnParams) (sqlcgen.ResolveCurrentApplicationTurnRow, error) {
	return e.turn, nil
}
func (e *rootSourceVersionExecutor) ResolveCurrentApplicationVersionDetails(_ context.Context, _ sqlcgen.ResolveCurrentApplicationVersionDetailsParams) (sqlcgen.ResolveCurrentApplicationVersionDetailsRow, error) {
	return e.version, nil
}

type rootSourceProjectStore struct {
	*rootSourceVersionExecutor
	projects []objectids.ProjectID
}

func (s *rootSourceProjectStore) WithinProjectTx(ctx context.Context, project objectids.ProjectID, _ pgx.TxOptions, fn func(sqlExecutor) error) error {
	s.projects = append(s.projects, project)
	return fn(s.rootSourceVersionExecutor)
}
func rawRootVersionWithNestedSkill() json.RawMessage {
	return json.RawMessage(`{"id":41,"application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","status":"published","instructions":"Authored source","meta":{},"tools":[{"id":null,"type":"application","name":"child","settings":{"application_id":"00000000-0000-0000-0000-000000000101","application_version_id":"00000000-0000-0000-0000-000000000001"}}]}`)
}
func sourceVersionExecutor(t *testing.T) *rootSourceVersionExecutor {
	t.Helper()
	childName := "child"
	childReference := currentApplicationNestingTestReference(9, 101, 1)
	childReference.ToolName = &childName
	root := currentApplicationNestingTestNode(t, 41, 31, "agent", childReference)
	child := currentApplicationNestingTestNode(t, 1, 101, "agent")
	child.SkillsJson = `[{"skill_id":"00000000-0000-0000-0000-000000000007","name":"Deploy","icon_meta":{"icon":"deploy"}}]`
	return &rootSourceVersionExecutor{scriptedExecutor: &scriptedExecutor{}, currentApplicationNestingQuerierStub: &currentApplicationNestingQuerierStub{nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{objectids.ApplicationVersionIDFromTestNumber(41): root, objectids.ApplicationVersionIDFromTestNumber(1): child}}, turn: sqlcgen.ResolveCurrentApplicationTurnRow{ApplicationID: objectids.PG(objectids.ApplicationIDFromTestNumber(31)), ApplicationProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(7)), ApplicationVersionID: objectids.PG(objectids.ApplicationVersionIDFromTestNumber(41)), ApplicationVariablesJson: "[]", ApplicationVersionDetailsJson: string(rawRootVersionWithNestedSkill()), ChatHistoryJson: "[]", ChatHistoryRefsJson: "[]", InternalToolsJson: "[]"}, version: sqlcgen.ResolveCurrentApplicationVersionDetailsRow{ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), ApplicationVersionDetailsJson: string(rawRootVersionWithNestedSkill())}}
}
func TestOriginalRootSourceResolverRetainsRawBeforeNestedSkills(t *testing.T) {
	e := sourceVersionExecutor(t)
	// The start's composition check (FU-244) reads the root version and its
	// attachments in the same project transaction: a plain agent, no rows.
	scriptRootComposition(e, 1)
	// Then the read of the toolkits the version keeps ready (none).
	e.rowsResults = append(e.rowsResults, &scriptedRows{})
	store := &rootSourceProjectStore{rootSourceVersionExecutor: e}
	repo, err := newCurrentAgentStartRepository(store, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	target, err := repo.ResolveCurrentApplication(t.Context(), app.CurrentApplicationStartRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ConversationUUID: "8bc66e50-46c4-4e2c-94ec-daec6c596ac0", TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), QuestionID: "ee92ccbd-3312-4c72-b20b-fddf224e7c0e", UserInput: "question"})
	if err != nil || !bytes.Equal(target.SourceVersionDetails, rawRootVersionWithNestedSkill()) || bytes.Equal(target.SourceVersionDetails, target.VersionDetails) || !bytes.Contains(target.VersionDetails, []byte("nested_skill_registry")) {
		t.Fatalf("source=%s runtime=%s err=%v", target.SourceVersionDetails, target.VersionDetails, err)
	}
	if len(store.projects) != 1 || store.projects[0] != objectids.ProjectIDFromTestNumber(7) {
		t.Fatal("source escaped authorized project read")
	}
	target.SourceVersionDetails[0] = '!'
	if rawRootVersionWithNestedSkill()[0] != '{' {
		t.Fatal("source carrier aliases the original record")
	}
}
func TestOriginalRootCatalogueSourceRetainsExactAdmittedReadAndOldWrapper(t *testing.T) {
	e := sourceVersionExecutor(t)
	// The existing published catalogue admission forbids tool references.
	e.nodes[objectids.ApplicationVersionIDFromTestNumber(41)] = currentApplicationNestingTestNode(t, 41, 31, "agent")
	e.version.ApplicationVersionDetailsJson = `{"id":41,"application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","status":"published","instructions":"Authored catalogue source","meta":{},"tools":[]}`
	catalogueRaw := []byte(e.version.ApplicationVersionDetailsJson)
	// FU-244: the catalogue start runs the same composition check (two resolves).
	scriptRootComposition(e, 2)
	// #3757: each catalogue start also reads where the twin came from (here: nowhere).
	none := scriptedRow{values: []any{objectids.ProjectID{}, objectids.ApplicationVersionID{}, objectids.ApplicationID{}}}
	e.rowResults = []scriptedRow{e.rowResults[0], none, e.rowResults[1], none}
	store := &rootSourceProjectStore{rootSourceVersionExecutor: e}
	repo, err := newCurrentAgentStartRepository(store, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	runtime, source, err := repo.resolveCatalogueApplicationSourceAndRuntime(t.Context(), currentCatalogueApplicationReference{applicationID: objectids.ApplicationIDFromTestNumber(31), versionID: objectids.ApplicationVersionIDFromTestNumber(41)})
	if err != nil || !bytes.Equal(source, catalogueRaw) || bytes.Equal(source, runtime) {
		t.Fatal("catalogue source captured after runtime additions", err)
	}
	old, err := repo.resolveCatalogueApplicationVersion(t.Context(), currentCatalogueApplicationReference{applicationID: objectids.ApplicationIDFromTestNumber(31), versionID: objectids.ApplicationVersionIDFromTestNumber(41)})
	if err != nil || !bytes.Equal(old, runtime) || len(store.projects) != 2 || store.projects[0] != objectids.ProjectIDFromTestNumber(1) || store.projects[1] != objectids.ProjectIDFromTestNumber(1) {
		t.Fatal("runtime-only catalogue wrapper changed")
	}
}

// scriptRootComposition scripts the composition check of `starts` starts of
// root 31/41, a plain agent: the batched version read, the legacy-table probe
// and the (empty) attachment read.
func scriptRootComposition(e *rootSourceVersionExecutor, starts int) {
	for range starts {
		e.rowsResults = append(e.rowsResults,
			&scriptedRows{rows: []scriptedRow{{values: []any{objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), "Root", "agent", ""}}}},
			&scriptedRows{})
		e.rowResults = append(e.rowResults, scriptedRow{values: []any{nil}})
	}
}
