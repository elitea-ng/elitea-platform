package agentexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilltrust"
)

// CurrentProjectContextResolver reads project-owned content after the caller
// authorizes the turn. Implementations must not read content from client input.
type CurrentProjectContextResolver interface {
	ResolveCurrentAgentProjectContext(context.Context, int32, int32) (CurrentAgentProjectContext, error)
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
	if version["agent_type"] == "pipeline" || request.Delegated {
		return nil
	}
	if meta, ok := version["meta"].(map[string]any); ok && meta["ignore_project_context"] == true {
		return nil
	}
	source, err := service.projectContext.ResolveCurrentAgentProjectContext(ctx, request.ProjectID, request.ActorUserID)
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
	PublisherProjectID int64
	PublisherTrusted   bool
	TrustedRevisions   []string
}

// CurrentSkillVersionTrustResolver reads the trust facts of skill versions by
// id in one project. It reads lineage and trust records only, never the text a
// caller may see, so it applies no folder rule and needs no caller in ctx (a
// nested child is frozen with none). A version id it does not answer is one
// it could not find.
type CurrentSkillVersionTrustResolver interface {
	ResolveSkillVersionTrust(ctx context.Context, projectID int64, versionIDs []int64) (map[int64]CurrentSkillVersionTrust, error)
}

// CataloguePublishedSkillFlag marks a skill entry that a run from the
// Marketplace took from the publisher's clone of the published version.
const CataloguePublishedSkillFlag = "published_with_agent"

// freezeAttachedSkillTrust states the trust of every versioned skill the
// version attaches (#3966). The worker reads a skill snapshot that names a
// version and states no trust as untrusted (fail closed), so a version's own
// skill must say "trusted" or the model gets its text as quoted data and
// ignores it. A version made in the project is its own text; a forked one is
// trusted only when the text frozen here is a revision the project trusts, or
// its publisher is trusted; a version that could not be found is untrusted. An
// entry that names no version gets no trust and the worker's own rule decides
// it. Any trust the stored version carried is never an authority.
func (service *CurrentApplicationToolSnapshotService) freezeAttachedSkillTrust(
	ctx context.Context,
	projectID int32,
	skills []map[string]any,
) error {
	// A skill the catalogue read added from the publisher's clone (#3757) is
	// part of the published agent: trusted like the agent's own instructions.
	// Its ids belong to the publisher's project, so they are never resolved in
	// this one. The flag is set by that read only (the version document's
	// skills come from a fixed projection), and it ends here.
	published := make(map[int]bool, len(skills))
	for index, skill := range skills {
		delete(skill, "trust")
		delete(skill, "publisher_project_id")
		if skill[CataloguePublishedSkillFlag] == true {
			published[index] = true
		}
		delete(skill, CataloguePublishedSkillFlag)
	}
	if service.skillTrust == nil || len(skills) == 0 {
		for index := range published {
			skills[index]["trust"] = "trusted"
		}
		return nil
	}
	versionIDs := make([]int64, 0, len(skills))
	for index, skill := range skills {
		if published[index] {
			continue
		}
		if id, ok := positiveCurrentAgentJSONInteger(skill["skill_version_id"]); ok {
			versionIDs = append(versionIDs, id)
		}
	}
	if len(versionIDs) == 0 {
		for index := range published {
			skills[index]["trust"] = "trusted"
		}
		return nil
	}
	facts, err := service.skillTrust.ResolveSkillVersionTrust(ctx, int64(projectID), versionIDs)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return unsupportedStartBecause("skill trust resolution", err)
	}
	for index, skill := range skills {
		if published[index] {
			skill["trust"] = "trusted"
			continue
		}
		id, versioned := positiveCurrentAgentJSONInteger(skill["skill_version_id"])
		if !versioned {
			continue
		}
		fact, found := facts[id]
		content, _ := skill["instructions"].(string)
		if found && (!fact.Foreign || fact.PublisherTrusted || skilltrust.Trusted(content, fact.TrustedRevisions)) {
			skill["trust"] = "trusted"
			continue
		}
		skill["trust"] = "untrusted"
		if fact.PublisherProjectID > 0 {
			skill["publisher_project_id"] = fact.PublisherProjectID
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
		return nil, ErrUnsupportedCurrentAgentStart
	}
	var snapshot runtimev1.ProjectContextSnapshotV1
	if json.Unmarshal(data, &snapshot) != nil || !validCurrentProjectContextSnapshot(&snapshot) {
		return nil, ErrUnsupportedCurrentAgentStart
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
