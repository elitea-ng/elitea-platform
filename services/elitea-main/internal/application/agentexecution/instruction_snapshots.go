package agentexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilltrust"
)

// CurrentProjectContextResolver reads project-owned content after the caller
// authorizes the turn. Implementations must not read content from client input.
type CurrentProjectContextResolver interface {
	ResolveCurrentAgentProjectContext(context.Context, objectids.ProjectID, int32) (CurrentAgentProjectContext, error)
}

type CurrentAgentProjectContext struct {
	ID                    int32
	Enabled               bool
	Content               string
	ActivationDescription string
}

func currentInstructionRevision(content string) string {
	// One digest for the frozen snapshot and for a project's trust record of a
	// skill's text (domain/skilltrust).
	return skilltrust.Revision(content)
}

func (service *CurrentApplicationToolSnapshotService) freezeCurrentInstructionSnapshots(ctx context.Context, request CurrentApplicationVersionFreezeRequest, version map[string]any) error {
	// Never accept a stored/client snapshot as an authority for this new turn.
	delete(version, "project_context")
	scope := fmt.Sprintf("project:%d", request.ProjectID)
	skills, ok := currentAttachedSkillObjects(version["skills"])
	if !ok {
		return unsupportedStart("skill snapshots are not objects")
	}
	for _, skill := range skills {
		if frozenPublishedSkill(skill) {
			// Frozen by an earlier pass of this freeze: its identity is already the publisher's, never a project id.
			continue
		}
		skillID, ok := positiveCurrentAgentJSONInteger(skill["skill_id"])
		content, contentOK := skill["instructions"].(string)
		if !ok || !contentOK {
			return unsupportedStart("skill snapshot identity or instructions are invalid")
		}
		versionID := "base"
		if value, ok := positiveCurrentAgentJSONInteger(skill["skill_version_id"]); ok {
			versionID = fmt.Sprint(value)
		}
		skill["id"] = fmt.Sprintf("skill:%d:version:%s", skillID, versionID)
		skill["revision"] = currentInstructionRevision(content)
		skill["scope"] = scope
	}
	if err := service.freezeAttachedSkillTrust(ctx, request.ProjectID, skills); err != nil {
		return err
	}
	detachPublishedSkills(skills)
	if version["agent_type"] == "pipeline" || request.Delegated {
		return nil
	}
	if meta, ok := version["meta"].(map[string]any); ok && meta["ignore_project_context"] == true {
		return nil
	}
	source, err := service.projectContext.ResolveCurrentAgentProjectContext(ctx, objectids.ProjectIDFromInt64(int64(int32(request.ProjectID.Int64()))), request.ActorUserID)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return unsupportedStartBecause("project context resolution", err)
	}
	if !source.Enabled || source.Content == "" {
		return nil
	}
	if source.ID <= 0 {
		return unsupportedStart("project context identity is invalid")
	}
	snapshot := &runtimev1.ProjectContextSnapshotV1{
		Id:       fmt.Sprintf("project-context:%d:%d", request.ProjectID, source.ID),
		Revision: currentInstructionRevision(source.Content), Scope: scope,
		Content: source.Content, ActivationDescription: strings.Join(strings.Fields(source.ActivationDescription), " "),
	}
	if !validCurrentProjectContextSnapshot(snapshot) {
		return unsupportedStart("project context snapshot is invalid")
	}
	version["project_context"] = map[string]any{
		"id": snapshot.Id, "revision": snapshot.Revision, "scope": snapshot.Scope,
		"content": snapshot.Content, "activation_description": snapshot.ActivationDescription,
	}
	return nil
}

// CurrentSkillVersionTrust is what decides the trust of one skill version's
// text (ADR-0051 amendment 1, A1.6): whether it was forked from another
// project, from which one, whether an administrator trusts that publisher, and
// the revisions this project trusts for the skill. The freeze judges the text
// it froze against these, never the version's text as it is now.
type CurrentSkillVersionTrust struct {
	Foreign            bool
	PublisherProjectID objectids.ProjectID
	PublisherTrusted   bool
	TrustedRevisions   []string
}

// CurrentSkillVersionTrustResolver reads the trust facts of skill versions by
// id in one project. It reads lineage and trust records only, never the text a
// caller may see, so it applies no folder rule and needs no caller in ctx (a
// nested child is frozen with none). A version id it does not answer is one
// it could not find.
type CurrentSkillVersionTrustResolver interface {
	ResolveSkillVersionTrust(ctx context.Context, projectID objectids.ProjectID, versionIDs []objectids.SkillVersionID) (map[int64]CurrentSkillVersionTrust, error)
}

// CataloguePublishedSkillFlag marks a skill entry that a run from the
// Marketplace took from the publisher's clone of the published version. Its
// value is the PUBLISHER's project id: the entry's ids are that project's, so
// its trust is judged there and never against the project the turn runs in.
const CataloguePublishedSkillFlag = "published_with_agent"

// publishedSkillIDPrefix starts the id of a skill a catalogue run took from the
// publisher's clone. It cannot equal the `skill:<id>:version:<id>` of a skill of
// the project the turn runs in.
const publishedSkillIDPrefix = "published:"

// frozenPublishedSkill says an entry was already made a published skill by this freeze.
func frozenPublishedSkill(skill map[string]any) bool {
	id, _ := skill["id"].(string)
	return strings.HasPrefix(id, publishedSkillIDPrefix) && skill["skill_id"] == nil
}

// detachPublishedSkills ends the identity of the skills a catalogue run took
// from the publisher's clone (#3757), after their trust was judged in the
// publisher's project. Their ids are that project's: read in the project the
// turn runs in, `skill:N:version:M` is whatever skill holds those numbers there
// (its package manifest and files, its trust, the pick the person made, the
// chip and the link of the run). So the entry keeps a distinct id, the origin in
// it, and no skill or version id at all: nothing downstream can resolve it by
// id, and the worker answers a file read for it "skill_identity_unavailable".
func detachPublishedSkills(skills []map[string]any) {
	for _, skill := range skills {
		publisher, ok := positiveCurrentAgentJSONInteger(skill[CataloguePublishedSkillFlag])
		delete(skill, CataloguePublishedSkillFlag)
		if !ok {
			continue
		}
		skillID, _ := positiveCurrentAgentJSONInteger(skill["skill_id"])
		versionID, _ := positiveCurrentAgentJSONInteger(skill["skill_version_id"])
		skill["id"] = fmt.Sprintf("%s%d:skill:%d:version:%d", publishedSkillIDPrefix, publisher, skillID, versionID)
		skill["skill_id"] = nil
		skill["skill_version_id"] = nil
	}
}

// freezeAttachedSkillTrust states the trust of every versioned skill the
// version attaches (#3966). The worker reads a skill snapshot that names a
// version and states no trust as untrusted (fail closed), so a version's own
// skill must say "trusted" or the model gets its text as quoted data and
// ignores it. A version made in the project is its own text; a forked one is
// trusted only when the text frozen here is a revision the project trusts, or
// its publisher is trusted; a version that could not be found is untrusted. An
// entry that names no version gets no trust and the worker's own rule decides
// it. Any trust the stored version carried is never an authority.
//
// A skill a catalogue run took from the publisher's clone (#3757) is judged by
// the same rule in the publisher's project: a skill the publisher itself had
// installed from elsewhere stays untrusted for every consumer. The flag is set
// by that read only; it ends here.
func (service *CurrentApplicationToolSnapshotService) freezeAttachedSkillTrust(
	ctx context.Context,
	projectID objectids.ProjectID,
	skills []map[string]any,
) error {
	// The project each skill's ids belong to: the turn's, or the publisher's.
	origin := make([]int64, len(skills))
	for index, skill := range skills {
		origin[index] = int64(projectID)
		if frozenPublishedSkill(skill) {
			continue
		}
		delete(skill, "trust")
		delete(skill, "publisher_project_id")
		if publisher, ok := positiveCurrentAgentJSONInteger(skill[CataloguePublishedSkillFlag]); ok {
			origin[index] = publisher
		}
	}
	if service.skillTrust == nil || len(skills) == 0 {
		return nil
	}
	byProject := map[int64][]int{}
	var order []int64
	for index, skill := range skills {
		if _, versioned := positiveCurrentAgentJSONInteger(skill["skill_version_id"]); !versioned || frozenPublishedSkill(skill) {
			continue
		}
		if _, seen := byProject[origin[index]]; !seen {
			order = append(order, origin[index])
		}
		byProject[origin[index]] = append(byProject[origin[index]], index)
	}
	for _, project := range order {
		indexes := byProject[project]
		versionIDs := make([]objectids.SkillVersionID, 0, len(indexes))
		for _, index := range indexes {
			id, _ := positiveCurrentAgentJSONInteger(skills[index]["skill_version_id"])
			versionIDs = append(versionIDs, objectids.SkillVersionIDFromInt64(id))
		}
		facts, err := service.skillTrust.ResolveSkillVersionTrust(ctx, objectids.ProjectIDFromInt64(project), versionIDs)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return unsupportedStartBecause("skill trust resolution", err)
		}
		for _, index := range indexes {
			skill := skills[index]
			id, _ := positiveCurrentAgentJSONInteger(skill["skill_version_id"])
			fact, found := facts[id]
			content, _ := skill["instructions"].(string)
			if found && (!fact.Foreign || fact.PublisherTrusted || skilltrust.Trusted(content, fact.TrustedRevisions)) {
				skill["trust"] = "trusted"
				continue
			}
			skill["trust"] = "untrusted"
			if fact.PublisherProjectID > 0 {
				skill["publisher_project_id"] = fact.PublisherProjectID.Int64()
			}
		}
	}
	return nil
}

func currentFrozenProjectContext(version map[string]any) (*runtimev1.ProjectContextSnapshotV1, error) {
	value := version["project_context"]
	if value == nil {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalProjectContextInvalid)
	}
	var snapshot runtimev1.ProjectContextSnapshotV1
	if json.Unmarshal(data, &snapshot) != nil || !validCurrentProjectContextSnapshot(&snapshot) {
		return nil, UnsupportedStartRefused(RefusalProjectContextInvalid)
	}
	return &snapshot, nil
}

func validCurrentProjectContextSnapshot(snapshot *runtimev1.ProjectContextSnapshotV1) bool {
	if snapshot == nil {
		return true
	}
	return len(snapshot.ProtoReflect().GetUnknown()) == 0 &&
		snapshot.Id != "" && len(snapshot.Id) <= 256 &&
		snapshot.Scope != "" && len(snapshot.Scope) <= 256 &&
		snapshot.Content != "" && snapshot.Revision == currentInstructionRevision(snapshot.Content)
}
