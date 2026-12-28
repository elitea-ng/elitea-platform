package eliteacore

// version_definition_errors.go fills `definition_errors` on the version
// validator (issue 4245).
//
// A pipeline the Worker refuses at the start of a run used to answer
// `valid: true` here, because `valid` only said the version exists. The rules
// are not written a second time: this reads the stored definition and asks
// internal/domain/pipelinelimits, the package a run's start asks, so the
// validator, the start and the editor cannot disagree about a rule main knows.
//
// What it cannot know stays with the Worker, whose refusal names the same
// place when the run starts: a toolkit argument the tool does not have, a Code
// node whose code does not parse, and a direct tool node whose toolkit is not
// attached (the toolkit names exist only once a run freezes its tools).

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

// versionDefinitionErrors answers the problem the Worker's definition checks
// find in a pipeline version, as at most one entry (the first they meet), or
// none. An agent, a missing version and a failed read answer none: absence of
// a verdict is not a failure.
func (h *Handler) versionDefinitionErrors(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) []map[string]any {
	none := []map[string]any{}
	if h.pool == nil {
		return none
	}
	var agentType, instructions string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(agent_type, ''), COALESCE(instructions, '') FROM %s.application_versions WHERE id = $1`, schema),
		versionID).Scan(&agentType, &instructions); err != nil {
		slog.WarnContext(ctx, "version_validator: read the version's definition failed", "version_id", versionID, "err", err)
		return none
	}
	if agentType != "pipeline" {
		return none
	}
	return definitionErrorEntries(pipelinelimits.CheckDefinition(instructions))
}

// definitionErrorEntries is the wire form of one refusal: the code and the
// sentence always, and for a definition issue also the node, the field and the
// reason apart.
func definitionErrorEntries(err error) []map[string]any {
	refusal := pipelinelimits.Refusal(err)
	if refusal == nil {
		return []map[string]any{}
	}
	entry := map[string]any{"code": refusal.Code, "message": refusal.Message}
	if issue := pipelinelimits.IssueOf(err); issue != nil {
		if issue.Node != "" {
			entry["node"] = issue.Node
		}
		if issue.Field != "" {
			entry["field"] = issue.Field
		}
		entry["reason"] = issue.Reason
	}
	return []map[string]any{entry}
}
