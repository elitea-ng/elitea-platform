package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// externalWaitDeadline bounds one admission: the poll before the park reads
// at most a pull request, a ruleset, five pages of check runs and a status.
const externalWaitDeadline = 30 * time.Second

// ExternalWaitAdmitter is conditionwait.Service.Admit.
type ExternalWaitAdmitter interface {
	Admit(ctx context.Context, request conditionwait.AdmitRequest) (conditionwait.AdmitResult, error)
}

// ExternalWaitRunAuthorizer binds a live claim to the run that asks for a
// wait.
type ExternalWaitRunAuthorizer interface {
	AuthorizeExternalWait(ctx context.Context, claim ContentClaim) (conditionwait.RunContext, error)
}

// RuntimeExternalWaitService serves AdmitExternalWait (ADR-0045 Amendment 1,
// A1.1): the claim names the run; Main decides everything else.
type RuntimeExternalWaitService struct {
	authorizer ExternalWaitRunAuthorizer
	admitter   ExternalWaitAdmitter
	slots      chan struct{}
}

// NewRuntimeExternalWaitService builds the service. Eight admissions run at
// once; another answers Unavailable and the tool tries again later.
func NewRuntimeExternalWaitService(authorizer ExternalWaitRunAuthorizer, admitter ExternalWaitAdmitter) (*RuntimeExternalWaitService, error) {
	if authorizer == nil || admitter == nil {
		return nil, errors.New("runtime external wait dependencies are required")
	}
	return &RuntimeExternalWaitService{authorizer: authorizer, admitter: admitter, slots: make(chan struct{}, 8)}, nil
}

// WithExternalWaits enables AdmitExternalWait. Nil leaves it Unimplemented,
// which the worker answers as "waiting for CI is not available here".
func (s *ContentServer) WithExternalWaits(waits *RuntimeExternalWaitService) *ContentServer {
	if s == nil {
		return nil
	}
	s.externalWaits = waits
	return s
}

// AdmitExternalWait admits, finishes or refuses one wait of the claimed run.
func (s *ContentServer) AdmitExternalWait(ctx context.Context, request *runtimev1.AdmitExternalWaitRequestV1) (*runtimev1.AdmitExternalWaitResponseV1, error) {
	service := s.externalWaits
	if service == nil {
		return nil, contentStatus(codes.Unimplemented)
	}
	select {
	case service.slots <- struct{}{}:
	default:
		return nil, contentStatus(codes.Unavailable)
	}
	defer func() { <-service.slots }()
	ctx, cancel := context.WithTimeout(ctx, externalWaitDeadline)
	defer cancel()
	claim, err := parseExecutionClaim(ctx, request.GetScope())
	if err != nil {
		return nil, s.unauthenticated(ctx, "AdmitExternalWait", request.GetScope().GetExecutionId())
	}
	if len(request.GetSpecJson()) > externalwait.MaxSpecBytes || request.GetToolkitId() == 0 ||
		request.GetToolkitId() > 1<<31 || request.GetConditionType() == "" || len(request.GetToolCallId()) > 512 {
		return nil, contentStatus(codes.InvalidArgument)
	}
	run, err := service.authorizer.AuthorizeExternalWait(ctx, claim)
	if err != nil {
		if errors.Is(err, ErrContentUnauthorized) {
			return nil, contentStatus(codes.PermissionDenied)
		}
		return nil, contentStatus(codes.Unavailable)
	}
	result, err := service.admitter.Admit(ctx, conditionwait.AdmitRequest{
		Run: run, ToolkitID: objectids.ToolkitIDFromInt64(int64(request.GetToolkitId())), ToolCallID: request.GetToolCallId(),
		ConditionType: request.GetConditionType(), Spec: request.GetSpecJson(),
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, contentStatus(codes.DeadlineExceeded)
		}
		s.logger.WarnContext(ctx, "external wait admission unavailable", "stage", "admit")
		return nil, contentStatus(codes.Unavailable)
	}
	response := &runtimev1.AdmitExternalWaitResponseV1{WaitId: result.WaitID, ResultJson: result.Result,
		Reason: result.Reason}
	switch result.Outcome {
	case conditionwait.OutcomeFinished:
		response.Outcome = runtimev1.ExternalWaitAdmissionOutcomeV1_EXTERNAL_WAIT_ADMISSION_OUTCOME_V1_FINISHED
	case conditionwait.OutcomeRefused:
		response.Outcome = runtimev1.ExternalWaitAdmissionOutcomeV1_EXTERNAL_WAIT_ADMISSION_OUTCOME_V1_REFUSED
	case conditionwait.OutcomeAdmitted:
		response.Outcome = runtimev1.ExternalWaitAdmissionOutcomeV1_EXTERNAL_WAIT_ADMISSION_OUTCOME_V1_ADMITTED
	default:
		return nil, contentStatus(codes.Internal)
	}
	return response, nil
}

// AuthorizeExternalWait binds a live claim of a RUNNING agent execution to
// its run: project, owner, agent, conversation and response, chain and
// governed profile.
func (r *PostgresContentRepository) AuthorizeExternalWait(ctx context.Context, claim ContentClaim) (conditionwait.RunContext, error) {
	workloadID, err := workloadIdentity(claim.PeerCertificate)
	if err != nil {
		return conditionwait.RunContext{}, ErrContentUnauthorized
	}
	run := conditionwait.RunContext{ExecutionID: claim.ExecutionID, Generation: int64(claim.Generation)}
	var actor string
	var application *int64
	var chainDeadline *time.Time
	err = r.store.QueryRow(ctx, `
SELECT j.resource_project_id, j.actor_id, COALESCE(a.client_stream_id, ''), COALESCE(a.client_message_id, ''),
       a.application_id, COALESCE(link.root_execution_id, ''), chain.deadline,
       COALESCE((SELECT p.profile = 'governed' FROM elitea_runtime.execution_admission_profiles p
                 WHERE p.execution_id = j.execution_id), FALSE)
FROM elitea_runtime.execution_claims AS c
JOIN elitea_runtime.execution_jobs AS j
  ON j.execution_id = c.execution_id AND j.generation = c.generation
JOIN elitea_runtime.workload_sessions AS ws
  ON ws.workload_session_id = c.workload_session_id
 AND ws.workload_identity = c.workload_identity
 AND ws.producer_id = c.producer_id
JOIN elitea_runtime.agent_execution_jobs AS a
  ON a.execution_id = j.execution_id AND a.generation = j.generation
LEFT JOIN elitea_runtime.run_chain_links AS link ON link.execution_id = j.execution_id
LEFT JOIN elitea_runtime.run_chains AS chain
  ON chain.root_execution_id = link.root_execution_id AND chain.end_state IS NULL
WHERE c.claim_id = $1
  AND c.execution_id = $2
  AND c.generation = $3
  AND c.workload_identity = $4
  AND c.fence_token = $5
  AND c.released_at IS NULL
  AND c.lease_expires_at > clock_timestamp()
  AND ws.issued_at <= clock_timestamp()
  AND ws.expires_at > clock_timestamp()
  AND ws.revoked_at IS NULL
  AND j.desired_state = 'RUNNING'
  AND c.recovery_mode <> 'NODE_RECOVERY'
  AND j.capability_id IN ('agent.execute.application.v1', 'agent.execute.adhoc.v1')`,
		claim.ClaimID, claim.ExecutionID, claim.Generation, workloadID, claim.FenceToken,
	).Scan(&run.ProjectID, &actor, &run.ConversationUUID, &run.ResponseMessageID, &application, &run.ChainRoot,
		&chainDeadline, &run.Governed)
	if errors.Is(err, pgx.ErrNoRows) {
		return conditionwait.RunContext{}, ErrContentUnauthorized
	}
	if err != nil {
		return conditionwait.RunContext{}, fmt.Errorf("authorize external wait: %w", err)
	}
	if _, err := fmt.Sscanf(actor, "%d", &run.ActorUserID); err != nil || run.ActorUserID <= 0 {
		return conditionwait.RunContext{}, ErrContentUnauthorized
	}
	if application != nil {
		run.ApplicationID = objectids.ApplicationIDFromInt64(*application)
	}
	if chainDeadline != nil {
		run.ChainDeadline = *chainDeadline
	} else {
		run.ChainRoot = ""
	}
	return run, nil
}
