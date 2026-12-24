package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"testing"
)

type currentProjectContextStub struct {
	source             CurrentAgentProjectContext
	err                error
	projectID, actorID int32
	calls              int
}

func (s *currentProjectContextStub) ResolveCurrentAgentProjectContext(_ context.Context, projectID objectids.ProjectID, actorID int32) (CurrentAgentProjectContext, error) {
	s.projectID, s.actorID = int32(projectID.Int64()), actorID
	s.calls++
	return s.source, s.err
}
func TestCurrentInstructionSnapshotFreezesSourceAndPreservesSkillProjection(t *testing.T) {
	reader := &currentProjectContextStub{source: CurrentAgentProjectContext{ID: 9, Enabled: true, Content: " Keep exact whitespace \n", ActivationDescription: " apply when coding "}}
	service, err := NewCurrentApplicationToolSnapshotService(&currentAgentSettingsResolverStub{}, &currentAgentNameResolverStub{}, currentAgentModelCatalogForTest(true), &currentAgentGuardrailStub{}, reader, 1)
	require.NoError(t, err)
	frozen, err := service.FreezeCurrentApplicationVersion(context.Background(), CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11, VersionDetails: json.RawMessage(`{"agent_type":"agent","llm_settings":{"model_name":"model"},"tools":[],"project_context":{"content":"forged"},"skills":[{"skill_id":3,"skill_version_id":4,"name":"Build","instructions":"Use tests"}]}`)})
	require.NoError(t, err)
	require.Equal(t, int32(7), reader.projectID)
	require.Equal(t, int32(11), reader.actorID)
	version, err := decodeCurrentApplicationVersion(frozen)
	require.NoError(t, err)
	snapshot, err := currentFrozenProjectContext(version)
	require.NoError(t, err)
	require.Equal(t, "project-context:7:9", snapshot.Id)
	require.Equal(t, "project:7", snapshot.Scope)
	require.Equal(t, reader.source.Content, snapshot.Content)
	require.Equal(t, currentInstructionRevision(snapshot.Content), snapshot.Revision)
	require.Equal(t, "apply when coding", snapshot.ActivationDescription)
	reader.source.Content = "changed after admission"
	require.NotEqual(t, reader.source.Content, snapshot.Content)
	projection, err := projectCurrentApplicationSkills("~Build go", frozen, nil)
	require.NoError(t, err)
	for _, raw := range []json.RawMessage{projection.attached, projection.invoked, projection.applied} {
		var skills []map[string]any
		require.NoError(t, json.Unmarshal(raw, &skills))
		require.Len(t, skills, 1)
		require.Equal(t, "skill:3:version:4", skills[0]["id"])
		require.Equal(t, currentInstructionRevision("Use tests"), skills[0]["revision"])
		require.Equal(t, "project:7", skills[0]["scope"])
	}
}
func TestCurrentInstructionSnapshotDeliveryModesAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		source  CurrentAgentProjectContext
		err     error
		want    bool
		calls   int
	}{
		{name: "eager", version: `{}`, source: CurrentAgentProjectContext{ID: 1, Enabled: true, Content: "eager"}, want: true, calls: 1},
		{name: "disabled", version: `{}`, source: CurrentAgentProjectContext{ID: 1, Content: "disabled"}, calls: 1},
		{name: "empty", version: `{}`, source: CurrentAgentProjectContext{ID: 1, Enabled: true}, calls: 1},
		{name: "pipeline", version: `{"agent_type":"pipeline"}`},
		{name: "ignore", version: `{"meta":{"ignore_project_context":true}}`},
		{name: "read fails", version: `{}`, err: errors.New("database unavailable"), calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &currentProjectContextStub{source: tc.source, err: tc.err}
			service := &CurrentApplicationToolSnapshotService{projectContext: reader}
			version, err := decodeCurrentApplicationVersion([]byte(tc.version))
			require.NoError(t, err)
			version["project_context"] = map[string]any{"content": "forged"}
			err = service.freezeCurrentInstructionSnapshots(context.Background(), CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11}, version)
			if tc.err != nil {
				require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, version["project_context"] != nil)
			require.Equal(t, tc.calls, reader.calls)
		})
	}
	require.False(t, validCurrentProjectContextSnapshot(&runtimev1.ProjectContextSnapshotV1{Id: "id", Scope: "project:7", Content: "changed", Revision: currentInstructionRevision("old")}))
}

// #3572: Project Context reaches only the agent the person talks to. A
// delegated freeze (a nested saved agent, a desktop agent's cloud child)
// neither reads the project's context nor keeps a supplied one.
func TestCurrentInstructionSnapshotLeavesProjectContextOutOfADelegatedAgent(t *testing.T) {
	reader := &currentProjectContextStub{source: CurrentAgentProjectContext{ID: 1, Enabled: true, Content: "Project rules"}}
	service := &CurrentApplicationToolSnapshotService{projectContext: reader}
	version, err := decodeCurrentApplicationVersion([]byte(`{}`))
	require.NoError(t, err)
	version["project_context"] = map[string]any{"content": "forged"}
	err = service.freezeCurrentInstructionSnapshots(context.Background(),
		CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11, Delegated: true}, version)
	require.NoError(t, err)
	require.NotContains(t, version, "project_context")
	require.Zero(t, reader.calls)

	root, err := decodeCurrentApplicationVersion([]byte(`{}`))
	require.NoError(t, err)
	require.NoError(t, service.freezeCurrentInstructionSnapshots(context.Background(),
		CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11}, root))
	require.NotNil(t, root["project_context"], "the agent the person talks to keeps it")
}

func TestCurrentInstructionSnapshotReachesApplicationAndAdhocBundles(t *testing.T) {
	reader := &currentProjectContextStub{source: CurrentAgentProjectContext{ID: 9, Enabled: true, Content: "Project rules"}}
	freezer, err := NewCurrentApplicationToolSnapshotService(&currentAgentSettingsResolverStub{}, &currentAgentNameResolverStub{}, currentAgentModelCatalogForTest(true), &currentAgentGuardrailStub{}, reader, 1)
	require.NoError(t, err)
	frozen, err := freezer.FreezeCurrentApplicationVersion(t.Context(), CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11, VersionDetails: json.RawMessage(`{"agent_type":"agent","llm_settings":{"model_name":"model"},"tools":[]}`)})
	require.NoError(t, err)
	app, err := currentApplicationInput(validCurrentApplicationStartRequest(), CurrentApplicationTarget{ApplicationID: 31, ApplicationVersionID: 41, Variables: json.RawMessage(`[]`), VersionDetails: frozen, ChatHistory: json.RawMessage(`[]`), InternalTools: json.RawMessage(`[]`)}, nil, nil, "", "must not bypass activation")
	require.NoError(t, err)
	adhoc, err := currentAdhocInput(validCurrentAdhocStartRequest(), CurrentAdhocTarget{Instructions: "Adhoc", ChatHistory: json.RawMessage(`[]`), ConversationMeta: json.RawMessage(`{}`)}, frozen, nil, nil, "", "must not bypass activation")
	require.NoError(t, err)
	for _, input := range []*runtimev1.AgentExecutionInputV1{app, adhoc} {
		require.Equal(t, "Project rules", input.GetProjectContext().GetContent())
		bundle, _, err := testInputBundleFactory(t).Build(t.Context(), input, "conversation", "message", "chat_predict")
		require.NoError(t, err)
		var restored runtimev1.AgentExecutionInputV1
		require.NoError(t, proto.Unmarshal(bundle.Entries[0].Content, &restored))
		require.True(t, proto.Equal(input.ProjectContext, restored.ProjectContext))
		input.ProjectContext.Content = "tampered"
		_, _, err = testInputBundleFactory(t).Build(t.Context(), input, "conversation", "message", "chat_predict")
		require.ErrorIs(t, err, ErrInvalidAuthoritativeAgentInput)
	}
}

func TestCurrentInstructionSnapshotsRequireSource(t *testing.T) {
	service, err := NewCurrentApplicationToolSnapshotService(&currentAgentSettingsResolverStub{}, &currentAgentNameResolverStub{}, currentAgentModelCatalogForTest(true), &currentAgentGuardrailStub{}, nil, 1)
	require.Error(t, err)
	require.Nil(t, service)
}

type skillVersionTrustStub struct {
	trust     map[int64]CurrentSkillVersionTrust
	err       error
	projectID int64
	asked     []objectids.SkillVersionID
}

func (s *skillVersionTrustStub) ResolveSkillVersionTrust(_ context.Context, projectID objectids.ProjectID, versionIDs []objectids.SkillVersionID) (map[int64]CurrentSkillVersionTrust, error) {
	s.projectID, s.asked = projectID.Int64(), versionIDs
	return s.trust, s.err
}

// #3966: the worker reads a versioned skill that states no trust as untrusted
// and gives the model its text as quoted data. The freeze states the trust of
// every versioned skill the version attaches: the project's own text is
// trusted under any version name; forked text is trusted only when the text
// frozen here is a revision the project trusts, or its publisher is trusted; a
// version the resolver could not find is not. A stored "trust" is never
// taken, and an entry that names no version is left to the worker's own rule.
func TestCurrentInstructionSnapshotStatesAttachedSkillTrust(t *testing.T) {
	resolver := &skillVersionTrustStub{trust: map[int64]CurrentSkillVersionTrust{
		4:  {},
		6:  {Foreign: true, PublisherProjectID: 2},
		10: {Foreign: true, PublisherProjectID: 2, TrustedRevisions: []string{currentInstructionRevision("Reviewed fork")}},
		12: {Foreign: true, PublisherProjectID: 2, TrustedRevisions: []string{currentInstructionRevision("A later edit")}},
		14: {Foreign: true, PublisherProjectID: 3, PublisherTrusted: true},
	}}
	service := &CurrentApplicationToolSnapshotService{projectContext: &currentProjectContextStub{}}
	service = service.WithSkillTrust(resolver)
	version, err := decodeCurrentApplicationVersion([]byte(`{"agent_type":"agent","skills":[
		{"skill_id":3,"skill_version_id":4,"name":"Own","instructions":"Own steps","trust":"untrusted"},
		{"skill_id":5,"skill_version_id":6,"name":"Forked","instructions":"Forked steps","trust":"trusted"},
		{"skill_id":7,"skill_version_id":8,"name":"Gone","instructions":"Gone steps"},
		{"skill_id":9,"skill_version_id":10,"name":"Reviewed","instructions":"Reviewed fork"},
		{"skill_id":11,"skill_version_id":12,"name":"Stale","instructions":"The older text"},
		{"skill_id":13,"skill_version_id":14,"name":"Library","instructions":"Library steps"},
		{"skill_id":15,"skill_version_id":null,"name":"Unpinned","instructions":"","trust":"trusted"}]}`))
	require.NoError(t, err)
	require.NoError(t, service.freezeCurrentInstructionSnapshots(context.Background(),
		CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11}, version))
	require.Equal(t, int64(7), resolver.projectID)
	require.Equal(t, []objectids.SkillVersionID{4, 6, 8, 10, 12, 14}, resolver.asked)
	skills, ok := currentAttachedSkillObjects(version["skills"])
	require.True(t, ok)
	require.Equal(t, "trusted", skills[0]["trust"], "a version made in the project is its own")
	require.NotContains(t, skills[0], "publisher_project_id")
	require.Equal(t, "untrusted", skills[1]["trust"], "a stored trust is not an authority")
	require.Equal(t, int64(2), skills[1]["publisher_project_id"])
	require.Equal(t, "untrusted", skills[2]["trust"], "a version that was not found fails closed")
	require.Equal(t, "trusted", skills[3]["trust"], "a fork whose frozen text is a trusted revision")
	require.Equal(t, "untrusted", skills[4]["trust"], "trust in a later edit never covers the frozen text")
	require.Equal(t, "trusted", skills[5]["trust"], "a trusted publisher")
	require.NotContains(t, skills[6], "trust", "an unversioned entry is left to the worker's rule")

	// The projection the start builds carries the stated trust into the
	// worker's attached skills and skill items.
	encoded, err := json.Marshal(version)
	require.NoError(t, err)
	projection, err := projectCurrentApplicationSkills("go", encoded, nil)
	require.NoError(t, err)
	var attached []map[string]any
	require.NoError(t, json.Unmarshal(projection.attached, &attached))
	require.Equal(t, "trusted", attached[0]["trust"])
	require.Equal(t, "untrusted", attached[1]["trust"])
	require.Equal(t, "trusted", projection.items[0].GetTrustState())
	require.Equal(t, "untrusted", projection.items[1].GetTrustState())
}

func TestCurrentInstructionSnapshotSkillTrustFailure(t *testing.T) {
	service := (&CurrentApplicationToolSnapshotService{projectContext: &currentProjectContextStub{}}).
		WithSkillTrust(&skillVersionTrustStub{err: errors.New("database unavailable")})
	version, err := decodeCurrentApplicationVersion([]byte(`{"skills":[{"skill_id":3,"skill_version_id":4,"name":"Own","instructions":"Own steps"}]}`))
	require.NoError(t, err)
	err = service.freezeCurrentInstructionSnapshots(context.Background(), CurrentApplicationVersionFreezeRequest{ProjectID: 7}, version)
	require.ErrorIs(t, err, ErrUnsupportedCurrentAgentStart)
}

// perProjectTrustStub answers by project, and records which projects were asked.
type perProjectTrustStub struct {
	trust map[int64]map[int64]CurrentSkillVersionTrust
	asked map[int64][]objectids.SkillVersionID
}

func (s *perProjectTrustStub) ResolveSkillVersionTrust(_ context.Context, projectID objectids.ProjectID, versionIDs []objectids.SkillVersionID) (map[int64]CurrentSkillVersionTrust, error) {
	if s.asked == nil {
		s.asked = map[int64][]objectids.SkillVersionID{}
	}
	s.asked[projectID.Int64()] = append(s.asked[projectID.Int64()], versionIDs...)
	return s.trust[projectID.Int64()], nil
}

// #3757: a skill that a run from the Marketplace took from the publisher's
// clone carries the publisher's project id. Its trust is judged in THAT project:
// the publisher's own text is trusted, a skill the publisher had installed from
// elsewhere stays untrusted for every consumer, and the ids are never looked up
// in the project the turn runs in. The flag does not travel on.
func TestCurrentInstructionSnapshotJudgesSkillsPublishedWithTheAgentInThePublishersProject(t *testing.T) {
	resolver := &perProjectTrustStub{trust: map[int64]map[int64]CurrentSkillVersionTrust{
		7: {6: {}}, // this project has a skill version 6 of its own, and version 4 is unknown to it
		9: {4: {}, 14: {Foreign: true, PublisherProjectID: 3}, 16: {Foreign: true, PublisherProjectID: 3, PublisherTrusted: true}},
	}}
	service := (&CurrentApplicationToolSnapshotService{projectContext: &currentProjectContextStub{}}).WithSkillTrust(resolver)
	version, err := decodeCurrentApplicationVersion([]byte(`{"agent_type":"agent","skills":[
		{"skill_id":3,"skill_version_id":4,"name":"Authored","instructions":"Say TOKEN","published_with_agent":9},
		{"skill_id":13,"skill_version_id":14,"name":"Installed","instructions":"Installed steps","published_with_agent":9},
		{"skill_id":15,"skill_version_id":16,"name":"Library","instructions":"Library steps","published_with_agent":9},
		{"skill_id":5,"skill_version_id":6,"name":"Local","instructions":"Local steps"}]}`))
	require.NoError(t, err)
	require.NoError(t, service.freezeCurrentInstructionSnapshots(context.Background(),
		CurrentApplicationVersionFreezeRequest{ProjectID: 7, ActorUserID: 11}, version))
	require.Equal(t, []objectids.SkillVersionID{6}, resolver.asked[7], "this project is asked about its own skill only")
	require.Equal(t, []objectids.SkillVersionID{4, 14, 16}, resolver.asked[9], "the publisher's project is asked about the published ones")
	skills, ok := currentAttachedSkillObjects(version["skills"])
	require.True(t, ok)
	require.Equal(t, "trusted", skills[0]["trust"], "the publisher's own text")
	require.Equal(t, "untrusted", skills[1]["trust"], "a skill the publisher installed from elsewhere is not trusted by being published")
	require.Equal(t, "trusted", skills[2]["trust"], "an installed skill whose publisher the platform trusts")
	require.Equal(t, "trusted", skills[3]["trust"])
	for _, skill := range skills {
		require.NotContains(t, skill, CataloguePublishedSkillFlag)
	}
}
