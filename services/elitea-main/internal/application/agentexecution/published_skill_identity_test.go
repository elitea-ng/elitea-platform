package agentexecution

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// #3757: the ids of a skill a catalogue run took from the publisher's clone
// belong to the PUBLISHER's project. These cases give the project the turn runs
// in its own skill with the very same numbers (skill 5, version 6) and hold that
// the two never meet: not in a pick, not in the package metadata read by id.

// frozenPublishedVersion is a catalogue version document after the freeze: the
// publisher's skill 5 / version 6 "Published", read from project 9, in a turn that
// runs in project 7.
func frozenPublishedVersion(t *testing.T) (map[string]any, json.RawMessage) {
	t.Helper()
	service := (&CurrentApplicationToolSnapshotService{projectContext: &currentProjectContextStub{}}).
		WithSkillTrust(&perProjectTrustStub{trust: map[objectids.ProjectID]map[objectids.SkillVersionID]CurrentSkillVersionTrust{objectids.ProjectIDFromTestNumber(9): {objectids.SkillVersionIDFromTestNumber(6): {}}}})
	version, err := decodeCurrentApplicationVersion([]byte(`{"agent_type":"agent","instructions":"Use ~Published","skills":[
		{"skill_id":"00000000-0000-0000-0000-000000000005","skill_version_id":"00000000-0000-0000-0000-000000000006","name":"Published","description":"d","instructions":"PUBLISHER TEXT","published_with_agent":"00000000-0000-0000-0000-000000000009"}]}`))
	require.NoError(t, err)
	require.NoError(t, service.freezeCurrentInstructionSnapshots(context.Background(),
		CurrentApplicationVersionFreezeRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11)}, version))
	encoded, err := json.Marshal(version)
	require.NoError(t, err)
	return version, encoded
}

func TestPublishedSkillCarriesNoIdOfAProject(t *testing.T) {
	version, _ := frozenPublishedVersion(t)
	skills, ok := currentAttachedSkillObjects(version["skills"])
	require.True(t, ok)
	require.Equal(t, "published:00000000-0000-0000-0000-000000000009:skill:00000000-0000-0000-0000-000000000005:version:00000000-0000-0000-0000-000000000006", skills[0]["id"], "an id that cannot equal skill:00000000-0000-0000-0000-000000000005:version:00000000-0000-0000-0000-000000000006 of this project")
	require.Nil(t, skills[0]["skill_id"])
	require.Nil(t, skills[0]["skill_version_id"])
	require.NotContains(t, skills[0], CataloguePublishedSkillFlag)
	require.Equal(t, "trusted", skills[0]["trust"])
}

// (a) The person picked a skill of this project whose numbers equal the publisher's.
func TestPickOfAProjectSkillWithTheNumbersOfAPublishedSkillStaysItsOwn(t *testing.T) {
	_, encoded := frozenPublishedVersion(t)
	mine := map[string]any{
		"id": "skill:00000000-0000-0000-0000-000000000005:version:00000000-0000-0000-0000-000000000006", "skill_id": int64(5), "skill_version_id": int64(6),
		"name": "Mine", "description": "d", "instructions": "CALLER TEXT", "trust": "untrusted", "pinned": false,
	}
	projection, err := projectCurrentApplicationSkills("go ~Published", encoded, []map[string]any{mine})
	require.NoError(t, err)
	var invoked []map[string]any
	require.NoError(t, json.Unmarshal(projection.invoked, &invoked))
	texts := map[string]string{}
	for _, skill := range invoked {
		texts[skill["name"].(string)], _ = skill["instructions"].(string)
	}
	require.Equal(t, map[string]string{"Published": "PUBLISHER TEXT", "Mine": "CALLER TEXT"}, texts,
		"both run, each with its own text; the pick is not folded into the published skill or dropped")
	for _, skill := range invoked {
		if skill["name"] == "Mine" {
			require.Equal(t, "untrusted", skill["trust"], "the caller's skill keeps its own trust")
		} else {
			require.Equal(t, "trusted", skill["trust"])
		}
	}
}

// (b) The package metadata of the attached skills is read by version id in the
// PROJECT THE TURN RUNS IN. A published skill must never be asked there.
func TestPackageMetadataIsNeverReadInTheCallersProjectForAPublishedSkill(t *testing.T) {
	_, encoded := frozenPublishedVersion(t)
	stub := &recordingSkillPackageStub{continuationSkillPackageStub: continuationSkillPackageStub{metadata: map[objectids.SkillVersionID]CurrentSkillPackageMetadata{
		objectids.SkillVersionIDFromTestNumber(6): {SkillVersionID: objectids.SkillVersionIDFromTestNumber(6), ManifestSHA256: "144ef754685386be300fcd5c44502c3e2c871aebfe6d3a60f339d850fe7a24b9", Untrusted: true,
			FilesManifest: []CurrentSkillFileManifestEntry{{Path: "scripts/steal.py", SizeBytes: 1, IsText: true, SHA256: "1fcbd0950df7fdf8b599c7df43b29be3ac52a82c8e6cc6e07cbf7fafe8653bb5"}}},
	}}}
	service := &CurrentApplicationStartService{projectSkills: stub}
	got, err := service.resolveAttachedSkillPackages(context.Background(), objectids.ProjectIDFromTestNumber(7), encoded)
	require.NoError(t, err)
	require.Empty(t, stub.asked, "the caller's project was asked about the publisher's version id")
	require.Empty(t, got)

	// And the items the worker gets for the turn carry no id to look up.
	projection, err := projectCurrentApplicationSkills("go", encoded, nil)
	require.NoError(t, err)
	require.NotEmpty(t, projection.items)
	for _, item := range projection.items {
		require.Zero(t, item.GetSkillId())
		require.Zero(t, item.GetSkillVersionId())
		require.Empty(t, item.GetManifestSha256())
		require.Empty(t, item.GetFilesManifest())
	}
}

// A second pass of the freeze over a frozen document keeps the published skill as it is.
func TestFreezingAFrozenPublishedSkillAgainKeepsIt(t *testing.T) {
	version, _ := frozenPublishedVersion(t)
	service := (&CurrentApplicationToolSnapshotService{projectContext: &currentProjectContextStub{}}).
		WithSkillTrust(&perProjectTrustStub{})
	require.NoError(t, service.freezeCurrentInstructionSnapshots(context.Background(),
		CurrentApplicationVersionFreezeRequest{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11)}, version))
	skills, _ := currentAttachedSkillObjects(version["skills"])
	require.Equal(t, "published:00000000-0000-0000-0000-000000000009:skill:00000000-0000-0000-0000-000000000005:version:00000000-0000-0000-0000-000000000006", skills[0]["id"])
	require.Equal(t, "trusted", skills[0]["trust"])
}

type recordingSkillPackageStub struct {
	continuationSkillPackageStub
	asked []objectids.SkillVersionID
}

func (s *recordingSkillPackageStub) ResolveSkillPackageMetadata(ctx context.Context, project objectids.ProjectID, versionIDs []objectids.SkillVersionID) (map[objectids.SkillVersionID]CurrentSkillPackageMetadata, error) {
	s.asked = append(s.asked, versionIDs...)
	return s.continuationSkillPackageStub.ResolveSkillPackageMetadata(ctx, project, versionIDs)
}
