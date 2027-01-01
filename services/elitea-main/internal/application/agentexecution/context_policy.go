package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextsettings"
	"google.golang.org/protobuf/proto"
)

// CurrentContextPolicySource reads product settings and immutable admitted inputs.
// It does not read or write worker checkpoints.
type CurrentContextPolicySource interface {
	ContextStrategy(context.Context, objectids.ProjectID, objectids.UserID, string) (contextsettings.Strategy, error)
	ContinuationContextPolicy(context.Context, objectids.ProjectID, objectids.UserID, string, string, string) (FrozenContextPolicy, error)
}

// CurrentContextPolicyWithUserSummarySource optionally returns the actor's
// current Settings -> Memory default_summarization model alongside the resolved
// strategy so retired conversation summary models fall back to the user's
// preference first without an extra repository round trip.
type CurrentContextPolicyWithUserSummarySource interface {
	ContextStrategyWithUserSummary(context.Context, objectids.ProjectID, objectids.UserID, string) (contextsettings.Strategy, map[string]any, error)
}

// CurrentSummaryDefaultSource optionally reads the actor's current
// Settings -> Memory default_summarization model for continuation revalidation.
type CurrentSummaryDefaultSource interface {
	DefaultSummaryLLMSettings(context.Context, objectids.UserID) (map[string]any, error)
}

// CurrentSummaryModelRevalidator re-checks a frozen summary snapshot against
// the current catalog during continuation/compaction.
type CurrentSummaryModelRevalidator interface {
	RevalidateSummaryModel(context.Context, objectids.ProjectID, *runtimev1.SummaryModelSnapshotV1, map[string]any) (*runtimev1.SummaryModelSnapshotV1, error)
}

type FrozenContextPolicy struct {
	TaskLLM      json.RawMessage
	Settings     json.RawMessage
	SummaryModel *runtimev1.SummaryModelSnapshotV1
	// RunClock is the date the paused run started with (issue 4932); nil for a
	// run admitted before runs had one.
	RunClock json.RawMessage
	// Orchestrator is the paused run's Orchestrator configuration when it
	// carries the discovery floor or names toolkits that are under it, else
	// nil: the continued run keeps the floor the paused one had (ADR-0080).
	Orchestrator *runtimev1.OrchestratorConfigV1
}

// FrozenOrchestrator is what FrozenContextPolicy.Orchestrator holds for a
// stored input.
func FrozenOrchestrator(input *runtimev1.AgentExecutionInputV1) *runtimev1.OrchestratorConfigV1 {
	config := input.GetOrchestratorConfig()
	if (!config.GetEnabled() || !config.GetDiscoveryFloor()) && len(config.GetFlooredToolkitIds()) == 0 {
		return nil
	}
	return proto.Clone(config).(*runtimev1.OrchestratorConfigV1)
}

// WithContextPolicy wires settings delivery before the service accepts requests.
// Unwired consumers retain the historical empty-input contract.
func (service *CurrentApplicationStartService) WithContextPolicy(source CurrentContextPolicySource) *CurrentApplicationStartService {
	service.contextPolicy = source
	return service
}

func (service *CurrentApplicationStartService) freezeVersionWithContext(
	ctx context.Context, request CurrentApplicationVersionFreezeRequest, conversationID string,
	applicationID objectids.ApplicationID,
) (json.RawMessage, json.RawMessage, error) {
	settings := json.RawMessage(`{}`)
	if service.contextPolicy != nil {
		var (
			strategy           contextsettings.Strategy
			userDefaultSummary map[string]any
			err                error
		)
		if withSummary, ok := service.contextPolicy.(CurrentContextPolicyWithUserSummarySource); ok {
			strategy, userDefaultSummary, err = withSummary.ContextStrategyWithUserSummary(
				ctx, request.ProjectID, request.ActorUserID, conversationID,
			)
		} else {
			strategy, err = service.contextPolicy.ContextStrategy(ctx, request.ProjectID, request.ActorUserID, conversationID)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("resolve execution context policy: %w", err)
		}
		runtimeSettings, summary, fieldErr := strategy.Runtime()
		if fieldErr != nil {
			return nil, nil, unsupportedStartBecause("context policy validation", UnsupportedStartRefused(RefusalInvalidContextPolicy))
		}
		runtimeSettings.SessionCompaction = versionSessionCompaction(request.VersionDetails)
		settings, err = json.Marshal(runtimeSettings)
		if err != nil {
			return nil, nil, UnsupportedStartRefused(RefusalInvalidContextPolicy)
		}
		request.SummaryLLMSettings = summary
		request.DefaultSummaryLLMSettings = userDefaultSummary
	}
	frozen, err := service.freezeAdmitted(ctx, request, applicationID)
	return frozen, settings, err
}

func (service *CurrentApplicationStartService) loadContinuationContext(
	ctx context.Context, request CurrentContinuationRequest, target CurrentContinuationTarget,
) (*FrozenContextPolicy, error) {
	if service.contextPolicy == nil {
		return nil, nil
	}
	policy, err := service.contextPolicy.ContinuationContextPolicy(
		ctx, request.ProjectID, request.ActorUserID, request.ConversationUUID,
		request.ResponseMessageID, target.ExecutionGeneration,
	)
	if err != nil {
		return nil, fmt.Errorf("restore admitted context policy: %w", err)
	}
	if !validJSONObject(policy.Settings) {
		return nil, ErrUnsupportedCurrentAgentStart
	}
	return &policy, nil
}

func restoreContinuationContext(policy *FrozenContextPolicy, input *runtimev1.AgentExecutionInputV1) error {
	if policy == nil {
		return nil
	}
	input.ContextSettings = bytes.Clone(policy.Settings)
	input.SummaryModel = nil
	if policy.SummaryModel != nil {
		input.SummaryModel = proto.Clone(policy.SummaryModel).(*runtimev1.SummaryModelSnapshotV1)
	}
	if policy.Orchestrator != nil {
		input.OrchestratorConfig = proto.Clone(policy.Orchestrator).(*runtimev1.OrchestratorConfigV1)
	}
	return restoreRunClock(input, policy.RunClock)
}

func (service *CurrentApplicationStartService) revalidateContinuationSummaryModel(
	ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, input *runtimev1.AgentExecutionInputV1,
) error {
	if input == nil || input.SummaryModel == nil || service == nil || service.freezer == nil {
		return nil
	}
	revalidator, ok := service.freezer.(CurrentSummaryModelRevalidator)
	if !ok {
		return nil
	}
	var userDefault map[string]any
	if source, hasDefaults := service.contextPolicy.(CurrentSummaryDefaultSource); hasDefaults {
		var err error
		userDefault, err = source.DefaultSummaryLLMSettings(ctx, actorID)
		if err != nil {
			return fmt.Errorf("read user default summary model: %w", err)
		}
	}
	revalidated, err := revalidator.RevalidateSummaryModel(ctx, projectID, input.SummaryModel, userDefault)
	if err != nil {
		return err
	}
	input.SummaryModel = revalidated
	return nil
}

// Recover only model selection and generation settings. Resolve current authority again.
func continuationAdhocSettings(policy *FrozenContextPolicy) (json.RawMessage, error) {
	if policy == nil {
		return json.RawMessage(`{}`), nil
	}
	var runtime struct {
		Kwargs map[string]json.RawMessage `json:"kwargs"`
	}
	if json.Unmarshal(policy.TaskLLM, &runtime) != nil || len(runtime.Kwargs["model"]) == 0 {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	settings := map[string]json.RawMessage{"model_name": runtime.Kwargs["model"]}
	for _, key := range []string{"model_project_id", "max_tokens", "reasoning_effort", "temperature"} {
		if value, ok := runtime.Kwargs[key]; ok {
			settings[key] = value
		}
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	if _, err = currentAdhocLLMSettings(encoded); err != nil {
		return nil, err
	}
	return encoded, nil
}

func validateContinuationModelSelection(selected, frozen json.RawMessage, modelFallback bool) error {
	if modelFallback {
		return nil
	}
	var original map[string]json.RawMessage
	var snapshot struct {
		Settings map[string]json.RawMessage `json:"llm_settings"`
	}
	if json.Unmarshal(selected, &original) != nil || json.Unmarshal(frozen, &snapshot) != nil {
		return UnsupportedStartRefused(RefusalContinuationMismatch)
	}
	for _, key := range []string{"model_name", "model_project_id"} {
		if value, ok := original[key]; ok && !bytes.Equal(bytes.TrimSpace(value), bytes.TrimSpace(snapshot.Settings[key])) {
			return UnsupportedStartRefused(RefusalContinuationMismatch)
		}
	}
	return nil
}

// versionSessionCompaction is the version's `context_settings.session_compaction`
// as the worker admits it (elitea-agent-runtime CompactionPolicy::admit): `true`,
// `false`, or an object of `reserve_tokens` and `keep_recent_tokens` (1 to
// 2^32-1) and `fresh_window` (bool), each optional. nil when the version says
// nothing. A malformed value is forwarded as `true` (the defaults), as the
// desktop reads it: an authored typo never fails a turn.
func versionSessionCompaction(version json.RawMessage) json.RawMessage {
	var details struct {
		ContextSettings struct {
			SessionCompaction json.RawMessage `json:"session_compaction"`
		} `json:"context_settings"`
	}
	if json.Unmarshal(version, &details) != nil {
		return nil
	}
	value := bytes.TrimSpace(details.ContextSettings.SessionCompaction)
	switch {
	case len(value) == 0 || isJSONNull(value):
		return nil
	case bytes.Equal(value, []byte("true")) || bytes.Equal(value, []byte("false")):
		return json.RawMessage(value)
	}
	var fields map[string]json.RawMessage
	if decodeCurrentJSON(value, &fields) != nil || fields == nil {
		return json.RawMessage("true")
	}
	policy := map[string]any{}
	for key, raw := range fields {
		if isJSONNull(raw) && (key == "reserve_tokens" || key == "keep_recent_tokens" || key == "fresh_window") {
			// A null field is that field's default, as the worker's
			// CompactionPolicy::admit reads it: left out.
			continue
		}
		switch key {
		case "reserve_tokens", "keep_recent_tokens":
			// A bare integer only: a quoted or fractional number is malformed.
			parsed, err := strconv.ParseUint(string(bytes.TrimSpace(raw)), 10, 32)
			if err != nil || parsed == 0 {
				return json.RawMessage("true")
			}
			policy[key] = parsed
		case "fresh_window":
			var fresh bool
			if json.Unmarshal(raw, &fresh) != nil {
				return json.RawMessage("true")
			}
			policy[key] = fresh
		default:
			return json.RawMessage("true")
		}
	}
	encoded, err := json.Marshal(policy)
	if err != nil {
		return json.RawMessage("true")
	}
	return encoded
}

// isJSONNull reports whether raw is the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
