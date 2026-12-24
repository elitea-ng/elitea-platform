package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

var (
	errDBActionWakeGoverned  = errors.New("fanout wake DB action rule or credential authorization refused")
	errDBActionWakeAdmission = errors.New("fanout wake DB action pipeline admission refused")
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
// execution input, strips any pre-existing `db_action_snapshot`, freezes its
// referenced DB action rules (including live actor RBAC and sealed `sql`
// configuration references via dbaction.FreezeSnapshot), validates each node's
// mode & dialect-aware SQL against the frozen rule, and writes
// `version_details["db_action_snapshot"]`. Pipelines without DB nodes perform
// zero DB rule queries and strip any stale snapshot.
func (service *CurrentApplicationStartService) attachFrozenDBActionSnapshot(
	ctx context.Context,
	projectID objectids.ProjectID, actorID int64, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID,
	input *runtimev1.AgentExecutionInputV1,
) error {
	return freezeDBActionSnapshotOnInput(
		ctx,
		service.dbActionRules,
		projectID,
		actorID,
		applicationID,
		versionID,
		input,
	)
}

func freezeDBActionSnapshotOnInput(
	ctx context.Context,
	loader dbaction.RuleLoader,
	projectID objectids.ProjectID, actorID int64, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID,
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
	_, hadPreExisting := versionFields["db_action_snapshot"]
	delete(versionFields, "db_action_snapshot")

	writeBackStripped := func() error {
		if !hadPreExisting {
			return nil
		}
		encodedVersion, err := json.Marshal(versionFields)
		if err != nil {
			return UnsupportedStartRefused(RefusalDBActionInvalid)
		}
		appFields["version_details"] = encodedVersion
		encodedApp, err := json.Marshal(appFields)
		if err != nil {
			return UnsupportedStartRefused(RefusalDBActionInvalid)
		}
		input.Application = encodedApp
		return nil
	}

	var kind string
	if json.Unmarshal(versionFields["agent_type"], &kind) != nil || kind != "pipeline" {
		return writeBackStripped()
	}
	var instructions string
	if json.Unmarshal(versionFields["instructions"], &instructions) != nil {
		return UnsupportedStartRefused(RefusalDBActionInvalid)
	}
	ops, err := pipelinelimits.DBNodeOperations(instructions)
	if err != nil {
		if pipelinelimits.Refusal(err) != nil {
			return unsupportedStartBecause("pipeline refused by start admission", err)
		}
		return UnsupportedStartRefused(RefusalDBActionInvalid)
	}
	if len(ops) == 0 {
		return writeBackStripped()
	}
	if loader == nil {
		return UnsupportedStartRefused(RefusalDBActionInvalid)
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
		loader,
	)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return unsupportedStartRefusedBecause(RefusalDBActionInvalid, err)
	}
	if snapshot == nil {
		return UnsupportedStartRefused(RefusalDBActionInvalid)
	}
	byName := make(map[string]dbaction.FrozenRule, len(snapshot.Rules))
	for _, rule := range snapshot.Rules {
		byName[rule.Name] = rule
	}
	for _, op := range ops {
		rule, found := byName[op.Operation]
		if !found {
			return UnsupportedStartRefused(RefusalDBActionInvalid)
		}
		if err := pipelinelimits.ValidateDBNodeAgainstRule(op, rule.Dialect, rule.Mode); err != nil {
			return unsupportedStartBecause("pipeline refused by start admission", err)
		}
	}
	encodedSnapshot, err := json.Marshal(snapshot)
	if err != nil {
		return UnsupportedStartRefused(RefusalDBActionInvalid)
	}
	versionFields["db_action_snapshot"] = encodedSnapshot
	encodedVersion, err := json.Marshal(versionFields)
	if err != nil {
		return UnsupportedStartRefused(RefusalDBActionInvalid)
	}
	appFields["version_details"] = encodedVersion
	encodedApp, err := json.Marshal(appFields)
	if err != nil {
		return UnsupportedStartRefused(RefusalDBActionInvalid)
	}
	input.Application = encodedApp
	return nil
}

// refreshFanoutWakeDBActionSnapshot strips any pre-pause db_action_snapshot
// from a fan-out wake input and re-freezes/re-authorizes DB rules against live
// project state and actor RBAC before submitting the wake continuation (SEC-01).
func refreshFanoutWakeDBActionSnapshot(
	ctx context.Context,
	loader dbaction.RuleLoader,
	target FanoutWakeTarget,
	input *runtimev1.AgentExecutionInputV1,
) error {
	if input == nil || len(input.Application) == 0 {
		return nil
	}
	var appFields map[string]json.RawMessage
	if json.Unmarshal(input.Application, &appFields) != nil || appFields == nil {
		return nil
	}
	appID, appOK := parsePositiveJSONInt64(appFields["id"])
	versionID, verOK := parsePositiveJSONInt64(appFields["version_id"])
	if !appOK || !verOK {
		// Non-DB or malformed non-pipeline inputs still strip any stale snapshot.
		appID = 0
		versionID = 0
	}
	err := freezeDBActionSnapshotOnInput(
		ctx,
		loader,
		target.Turn.ProjectID,
		target.Turn.ActorUserID,
		objectids.ApplicationIDFromInt64(appID),
		objectids.ApplicationVersionIDFromInt64(versionID),
		input,
	)
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if pipelinelimits.Refusal(err) != nil {
		return errDBActionWakeAdmission
	}
	return errDBActionWakeGoverned
}

func parsePositiveJSONInt64(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return n, true
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		parsed, err := strconv.ParseInt(s, 10, 64)
		if err == nil && parsed > 0 {
			return parsed, true
		}
	}
	return 0, false
}
