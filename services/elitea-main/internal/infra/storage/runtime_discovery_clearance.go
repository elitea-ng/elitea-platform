package storage

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
)

// The check of a call of a tool that the model found itself (ADR-0080, issue
// 5040), served on the private claim-bound listener like the other runtime
// routes.
//
// WHAT AUTHORIZES A CALL. The claim. The conversation, the turn and the person
// come from Main's record of the claimed run; the request names only the call.
// The toolkit is looked up among the attachments that Main holds.
//
// WHAT THE ANSWER MEANS. "run": no question is needed. "ask": the person decides
// on this call, and Main has written the question down. "refuse": the call does
// not run, and `message` says why. A worker that gets no answer, or one it
// cannot read, asks the person. The route never stops a run.
const (
	RuntimeDiscoveryClearanceSchemaVersion = "elitea.runtime.discovery-clearance.v1"

	maxRuntimeDiscoveryClearanceRequestBytes  = 8 * 1024
	maxRuntimeDiscoveryClearanceResponseBytes = 1024

	runtimeContextStageDiscoveryClearance = "discovery_clearance"

	maxDiscoveryCallIDBytes = 1024
	maxDiscoveryNameBytes   = 512
)

// The phases of a check.
const (
	// DiscoveryPhaseJudge asks whether the call needs a question.
	DiscoveryPhaseJudge = "judge"
	// DiscoveryPhaseDispatch checks a call that a person approved, just before it
	// runs: the permission, the suspensions and the blocked tools as they are
	// now.
	DiscoveryPhaseDispatch = "dispatch"
)

var discoveryArgumentDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// RuntimeDiscoveryClearanceRequest is the body of the check.
type RuntimeDiscoveryClearanceRequest struct {
	Phase       string `json:"phase"`
	CallID      string `json:"call_id"`
	ToolkitName string `json:"toolkit_name"`
	ToolkitType string `json:"toolkit_type"`
	ToolName    string `json:"tool_name"`
	// CallName is the name of the tool in the call, which the card of the call
	// shows. It differs from ToolName when two toolkits have a tool of one name.
	CallName       string `json:"call_name"`
	ArgumentDigest string `json:"argument_digest"`
	// AgentVersionID is the version of the started agent or pipeline that makes
	// the call, or empty for a toolkit of the chat.
	AgentVersionID string `json:"agent_version_id"`
	// PlatformTool: the tool belongs to the platform and not to a toolkit.
	PlatformTool bool `json:"platform_tool"`
	// AlwaysAsk: a rule of the run asks for this tool on every call.
	AlwaysAsk bool `json:"always_ask"`
}

func (r RuntimeDiscoveryClearanceRequest) valid() bool {
	return (r.Phase == DiscoveryPhaseJudge || r.Phase == DiscoveryPhaseDispatch) &&
		boundedDiscoveryText(r.CallID, maxDiscoveryCallIDBytes) && boundedDiscoveryText(r.ToolName, maxDiscoveryNameBytes) &&
		boundedDiscoveryText(r.CallName, maxDiscoveryNameBytes) &&
		len(r.ToolkitName) <= maxDiscoveryNameBytes && len(r.ToolkitType) <= maxDiscoveryNameBytes &&
		!strings.ContainsRune(r.ToolkitName+r.ToolkitType, 0) && len(r.AgentVersionID) <= 64 &&
		discoveryArgumentDigest.MatchString(r.ArgumentDigest)
}

func boundedDiscoveryText(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit && !strings.ContainsRune(value, 0)
}

// RuntimeDiscoveryClearanceResult is the answer. Its fields are the complete set
// that the worker accepts.
type RuntimeDiscoveryClearanceResult struct {
	SchemaVersion string `json:"schema_version"`
	Verdict       string `json:"verdict"`
	// Message is set with `refuse`: what the model reads in place of a result.
	Message string `json:"message"`
}

// DiscoveryClearanceCall is one check, with the run that the claim names.
type DiscoveryClearanceCall struct {
	ExecutionID string
	Generation  uint64
	RuntimeDiscoveryClearanceRequest
}

// DiscoveryClearanceJudge is the side with the database
// (repos.DiscoveryClearanceStore). An error is never a yes.
type DiscoveryClearanceJudge interface {
	JudgeDiscoveryCall(ctx context.Context, call DiscoveryClearanceCall) (discoveryclearance.Answer, error)
}

// RuntimeDiscoveryClearanceService serves the check.
type RuntimeDiscoveryClearanceService struct {
	authorizer AgentRuntimeContextAuthorizer
	judge      DiscoveryClearanceJudge
}

// NewRuntimeDiscoveryClearanceService builds the service.
func NewRuntimeDiscoveryClearanceService(
	authorizer AgentRuntimeContextAuthorizer, judge DiscoveryClearanceJudge,
) (*RuntimeDiscoveryClearanceService, error) {
	if authorizer == nil || judge == nil {
		return nil, errors.New("runtime discovery clearance dependencies are required")
	}
	return &RuntimeDiscoveryClearanceService{authorizer: authorizer, judge: judge}, nil
}

// Check answers one call of the claimed run.
func (service *RuntimeDiscoveryClearanceService) Check(
	ctx context.Context, claim ContentClaim, request RuntimeDiscoveryClearanceRequest,
) (RuntimeDiscoveryClearanceResult, error) {
	if service == nil || service.authorizer == nil || service.judge == nil {
		return RuntimeDiscoveryClearanceResult{}, runtimeContextUnavailable(runtimeContextStageDiscoveryClearance)
	}
	if !request.valid() {
		return RuntimeDiscoveryClearanceResult{}, ErrContentRejected
	}
	builders := RuntimeEntityBuilderService{authorizer: service.authorizer}
	if _, err := builders.authorizeBuilder(ctx, claim); err != nil {
		return RuntimeDiscoveryClearanceResult{}, err
	}
	answer, err := service.judge.JudgeDiscoveryCall(ctx, DiscoveryClearanceCall{
		ExecutionID: claim.ExecutionID, Generation: claim.Generation, RuntimeDiscoveryClearanceRequest: request,
	})
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return RuntimeDiscoveryClearanceResult{}, contextErr
		}
		if errors.Is(err, ErrContentRejected) || errors.Is(err, ErrContentUnauthorized) {
			return RuntimeDiscoveryClearanceResult{}, err
		}
		return RuntimeDiscoveryClearanceResult{}, runtimeContextUnavailable(runtimeContextStageDiscoveryClearance)
	}
	result := RuntimeDiscoveryClearanceResult{
		SchemaVersion: RuntimeDiscoveryClearanceSchemaVersion, Verdict: string(answer.Verdict),
	}
	if answer.Verdict == discoveryclearance.Refuse {
		result.Message = answer.Refusal.Message()
	}
	return result, nil
}
