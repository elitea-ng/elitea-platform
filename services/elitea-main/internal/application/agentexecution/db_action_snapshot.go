package agentexecution

import (
	"context"
	"encoding/json"
	"errors"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

// WithDBActionRules attaches the start-time DB action rule freezer (5e-2/5e-3)
// in the same after-construction setter idiom used by WithMemories and
// WithProjectContext. A service without it fails closed whenever a pipeline
// contains a `type: db` node.
func (service *CurrentApplicationStartService) WithDBActionRules(
	loader dbaction.RuleLoader,
) *CurrentApplicationStartService {
	service.dbActionRules = loader
	return service
}

// attachFrozenDBActionSnapshot extracts every `type: db` node from a pipeline
// execution input, freezes its referenced DB action rules (including live actor
// RBAC and sealed `sql` configuration references via dbaction.FreezeSnapshot),
// validates each node's mode & dialect-aware SQL against the frozen rule, and
// writes `version_details["db_action_snapshot"]`. Pipelines without DB nodes
// perform zero queries and leave `input` unchanged.
func (service *CurrentApplicationStartService) attachFrozenDBActionSnapshot(
	ctx context.Context,
	projectID, actorID, applicationID, versionID int64,
	input *runtimev1.AgentExecutionInputV1,
) error {
	if input == nil || len(input.Application) == 0 {
		return nil
	}
	var appFields map[string]json.RawMessage
	if json.Unmarshal(input.Application, &appFields) != nil || appFields == nil {
		return nil
	}
	rawVersionDetails, ok := appFields["version_details"]
	if !ok || len(rawVersionDetails) == 0 {
		return nil
	}
	var versionFields map[string]json.RawMessage
	if json.Unmarshal(rawVersionDetails, &versionFields) != nil || versionFields == nil {
		return nil
	}
	var kind string
	if json.Unmarshal(versionFields["agent_type"], &kind) != nil || kind != "pipeline" {
		return nil
	}
	var instructions string
	if json.Unmarshal(versionFields["instructions"], &instructions) != nil {
		return ErrUnsupportedCurrentAgentStart
	}
	ops, err := pipelinelimits.DBNodeOperations(instructions)
	if err != nil {
		if pipelinelimits.Refusal(err) != nil {
			return unsupportedStartBecause("pipeline refused by start admission", err)
		}
		return ErrUnsupportedCurrentAgentStart
	}
	if len(ops) == 0 {
		return nil
	}
	if service.dbActionRules == nil {
		return ErrUnsupportedCurrentAgentStart
	}
	ruleNames := make([]string, 0, len(ops))
	for _, op := range ops {
		ruleNames = append(ruleNames, op.Operation)
	}
	snapshot, err := dbaction.FreezeSnapshot(
		ctx,
		projectID,
		actorID,
		applicationID,
		versionID,
		ruleNames,
		service.dbActionRules,
	)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return ErrUnsupportedCurrentAgentStart
	}
	if snapshot == nil {
		return ErrUnsupportedCurrentAgentStart
	}
	byName := make(map[string]dbaction.FrozenRule, len(snapshot.Rules))
	for _, rule := range snapshot.Rules {
		byName[rule.Name] = rule
	}
	for _, op := range ops {
		rule, found := byName[op.Operation]
		if !found {
			return ErrUnsupportedCurrentAgentStart
		}
		if err := pipelinelimits.ValidateDBNodeAgainstRule(op, rule.Dialect, rule.Mode); err != nil {
			return unsupportedStartBecause("pipeline refused by start admission", err)
		}
	}
	encodedSnapshot, err := json.Marshal(snapshot)
	if err != nil {
		return ErrUnsupportedCurrentAgentStart
	}
	versionFields["db_action_snapshot"] = encodedSnapshot
	encodedVersion, err := json.Marshal(versionFields)
	if err != nil {
		return ErrUnsupportedCurrentAgentStart
	}
	appFields["version_details"] = encodedVersion
	encodedApp, err := json.Marshal(appFields)
	if err != nil {
		return ErrUnsupportedCurrentAgentStart
	}
	input.Application = encodedApp
	return nil
}
