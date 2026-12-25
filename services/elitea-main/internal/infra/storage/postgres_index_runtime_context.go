package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// AuthorizeRuntimeContext reuses the private content repository's verified
// workload identity and durable claim/session boundary. The resource project
// and actor are selected exclusively by the claimed execution. Agent chat
// execution is interactive in the current contract; scheduled index execution
// retains its existing project-system identity selection.
//
// It admits EVERY dispatchable capability on purpose: the client-token route it
// backs is reached by index ingest and agent execution alike. A route that is
// only meaningful to one of them must not use this method — see
// AuthorizeAgentRuntimeContext below.
func (r *PostgresContentRepository) AuthorizeRuntimeContext(
	ctx context.Context,
	claim ContentClaim,
) (RuntimeContextAuthorization, error) {
	return r.authorizeRuntimeContext(ctx, claim, "")
}

// AuthorizeAgentRuntimeContext is AuthorizeRuntimeContext narrowed to the two
// agent-execution capabilities, for routes that only an agent turn has any
// business reaching.
//
// The narrowing is the authorization, not a tidier error: the project and actor
// come from the claimed execution row, but the nested-version route lets the
// REQUEST name the application and version inside that project. An
// index.ingest.v1 claim carries a real resource_project_id, so without this
// filter an index workload could freeze and read any agent version in the
// project it was admitted for. Initiator cannot stand in for the capability
// either — index_ingest_jobs.initiator is CHECK-constrained to
// ('user', 'llm', 'schedule') (migrations/shared/0036_index_ingest_admission.sql),
// so an index job reports the same 'user' an interactive agent turn does.
func (r *PostgresContentRepository) AuthorizeAgentRuntimeContext(
	ctx context.Context,
	claim ContentClaim,
) (RuntimeContextAuthorization, error) {
	return r.authorizeRuntimeContext(ctx, claim, agentRuntimeContextCapabilityFilter)
}

// AuthorizeArtifactReadRuntimeContext is AuthorizeAgentRuntimeContext widened
// by exactly one shape: an interactive `toolkit.call_tool.v1` run (the
// toolkit "test tool" call), for the two artifact READ routes only.
//
// A tool run of an `artifact` toolkit's `read_file` / `list_files` used to be
// refused here (live 4.45.0: the worker answered `unsupported_toolkit`,
// because a direct call could lend no artifact authority). The run is the
// requesting user's own (toolkitCallToolInteractiveJob: a positive user id as
// actor, repeated as principal), so it reaches exactly the buckets that
// person reaches, through the same per-bucket access list. Writes and deletes
// stay agent-only: the direct path runs read-only tools alone, and these
// routes are where that is enforced for the platform side too.
//
// Only a tool run OF AN ARTIFACT TOOLKIT is admitted: the worker lends the
// artifact read routes to that family alone, so a run of any other toolkit
// (a github or jira tool test) has no business reading a bucket. The job row
// records no toolkit, so the toolkit is resolved server-side: the run's
// frozen settings entry (written by Main at admission from the project's
// elitea_tools row, never from the request) names its id, and that id must
// be a live `artifact` toolkit of the claimed project.
func (r *PostgresContentRepository) AuthorizeArtifactReadRuntimeContext(
	ctx context.Context,
	claim ContentClaim,
) (RuntimeContextAuthorization, error) {
	authorization, err := r.authorizeRuntimeContext(ctx, claim, artifactReadRuntimeContextCapabilityFilter)
	if err != nil {
		return RuntimeContextAuthorization{}, err
	}
	// The frozen toolkit of a tool run; an agent turn joins no such entry.
	var toolkitID objectids.ToolkitID
	var toolRun bool
	err = r.store.QueryRow(ctx, `
SELECT j.capability_id = 'toolkit.call_tool.v1',
       COALESCE((
           SELECT CASE
                      WHEN convert_from(e.content_bytes, 'UTF8')::jsonb ->> 'type' = 'artifact'
                      THEN (convert_from(e.content_bytes, 'UTF8')::jsonb ->> 'id')::uuid
                  END
           FROM elitea_runtime.input_bundle_entries AS e
           WHERE e.input_bundle_id = j.input_bundle_id
             AND e.semantic_role = 'toolkit.call_tool.settings'
       ), '00000000-0000-0000-0000-000000000000'::uuid)
FROM elitea_runtime.execution_jobs AS j
WHERE j.execution_id = $1 AND j.generation = $2`,
		claim.ExecutionID, claim.Generation,
	).Scan(&toolRun, &toolkitID)
	if errors.Is(err, pgx.ErrNoRows) {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	if err != nil {
		return RuntimeContextAuthorization{}, fmt.Errorf("authorize artifact read: resolve the tool run's toolkit: %w", err)
	}
	if !toolRun {
		return authorization, nil
	}
	if !toolkitID.Valid() {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	schema := tenantschema.QuoteOrInvalid(authorization.ResourceProjectID.String())
	var artifact bool
	err = r.store.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM `+schema+`.elitea_tools WHERE id = $1 AND type = 'artifact')`,
		toolkitID,
	).Scan(&artifact)
	if err != nil {
		return RuntimeContextAuthorization{}, fmt.Errorf("authorize artifact read: resolve the toolkit: %w", err)
	}
	if !artifact {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	return authorization, nil
}

// ResolveClaimLeaseExpiry reads the active lease expiry for a verified claim
// so minted eio1. internal OBO tokens are capped at the execution lease.
func (r *PostgresContentRepository) ResolveClaimLeaseExpiry(ctx context.Context, claim ContentClaim) (time.Time, error) {
	if r == nil || r.store == nil {
		return time.Time{}, ErrContentUnavailable
	}
	var leaseExp time.Time
	err := r.store.QueryRow(ctx, `
SELECT lease_expires_at
FROM elitea_runtime.execution_claims
WHERE claim_id = $1
  AND execution_id = $2
  AND generation = $3
  AND fence_token = $4
  AND released_at IS NULL
  AND lease_expires_at > clock_timestamp()`,
		claim.ClaimID, claim.ExecutionID, claim.Generation, claim.FenceToken,
	).Scan(&leaseExp)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, ErrContentUnauthorized
		}
		return time.Time{}, err
	}
	return leaseExp, nil
}

// PublicRuntimeClaimScope is what a live agent claim, named on a public API
// request by the worker holding it, is allowed: its project, its actor and its
// own conversation (chat_conversations.uuid).
type PublicRuntimeClaimScope struct {
	ProjectID      objectids.ProjectID
	ActorID        objectids.UserID
	ConversationID string
}

// ResolvePublicRuntimeClaim verifies a claim a turn's Office host names on a
// PUBLIC object API request (review round 2): a live, unreleased claim of a
// RUNNING agent execution, with its fence token. The public API has no mTLS
// peer, so the workload identity is not matched; the 32-byte fence, a secret
// only the worker holding the claim has, is the proof. The caller then
// matches the actor against the request's own principal. ErrContentUnauthorized
// when the claim is not one.
func (r *PostgresContentRepository) ResolvePublicRuntimeClaim(
	ctx context.Context,
	executionID string,
	generation uint64,
	claimID string,
	fenceToken []byte,
) (PublicRuntimeClaimScope, error) {
	if executionID == "" || claimID == "" || generation == 0 || len(fenceToken) != 32 {
		return PublicRuntimeClaimScope{}, ErrContentUnauthorized
	}
	var scope PublicRuntimeClaimScope
	var actor string
	err := r.store.QueryRow(ctx, `
SELECT j.resource_project_id, j.actor_id, COALESCE(a.client_stream_id, '')
FROM elitea_runtime.execution_claims AS c
JOIN elitea_runtime.execution_jobs AS j
  ON j.execution_id = c.execution_id AND j.generation = c.generation
JOIN elitea_runtime.agent_execution_jobs AS a
  ON a.execution_id = j.execution_id
 AND a.generation = j.generation
 AND a.capability_id = j.capability_id
WHERE c.claim_id = $1
  AND c.execution_id = $2
  AND c.generation = $3
  AND c.fence_token = $4
  AND c.released_at IS NULL
  AND c.lease_expires_at > clock_timestamp()
  AND j.desired_state = 'RUNNING'
  AND j.capability_id IN ('agent.execute.application.v1', 'agent.execute.adhoc.v1')`,
		claimID, executionID, generation, fenceToken,
	).Scan(&scope.ProjectID, &actor, &scope.ConversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PublicRuntimeClaimScope{}, ErrContentUnauthorized
	}
	if err != nil {
		return PublicRuntimeClaimScope{}, fmt.Errorf("resolve public runtime claim: %w", err)
	}
	scope.ActorID, err = objectids.ParseUserID(actor)
	if err != nil || !scope.ActorID.Valid() || !scope.ProjectID.Valid() {
		return PublicRuntimeClaimScope{}, ErrContentUnauthorized
	}
	return scope, nil
}

// artifactReadRuntimeContextCapabilityFilter is the agent filter plus the
// interactive tool-run shape; like it, it binds no parameter. The tool run's
// toolkit is checked after it (AuthorizeArtifactReadRuntimeContext).
const artifactReadRuntimeContextCapabilityFilter = `
  AND (
      j.capability_id IN (
          'agent.execute.application.v1',
          'agent.execute.adhoc.v1'
      )
      OR (` + toolkitCallToolInteractiveJob + `)
  )`

// agentRuntimeContextCapabilityFilter is appended to the shared authorization
// query's WHERE clause. It carries no bind parameter deliberately: the allowed
// set is a compile-time property of the route, never anything a request or a
// caller can widen.
const agentRuntimeContextCapabilityFilter = `
  AND j.capability_id IN (
      'agent.execute.application.v1',
      'agent.execute.adhoc.v1'
  )`

// toolkitCallToolInteractiveJob admits a toolkit.call_tool.v1 claim, which
// the query labels initiator 'user'.
//
// A tool run (test_tool, a remote toolkit call, an MCP toolkit tool, a
// provider's source-tool callback) has no per-capability detail row to join:
// it is admitted and dispatched inside one synchronous request
// (internal/db/queries/runtime_toolkit_call_tool.sql says why). Every
// admission goes through toolkitcalltool.Service, whose RunRequest requires a
// positive ActorUserID — the authenticated user who asked — and writes it as
// BOTH actor_id and principal_ref. No schedule or system path creates one.
//
// So the job row itself must carry that interactive shape: the
// GUID of a user as actor_id, repeated as principal_ref. A row in any other
// shape (a system or schedule actor, a principal that is not the actor) is
// not a user's run and is refused rather than labelled 'user'. A new
// non-interactive creator must add a detail row with its own initiator, as
// index_ingest_jobs does, and an arm here that reads it.
const toolkitCallToolInteractiveJob = `
          j.capability_id = 'toolkit.call_tool.v1'
          AND j.actor_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' AND j.actor_id <> '00000000-0000-0000-0000-000000000000'
          AND j.principal_ref = j.actor_id`

// AuthorizeRuntimeContextForWorkload is AuthorizeRuntimeContext for a caller
// that already holds the authenticated peer's workload identity — the runtime
// control gRPC service, whose WorkloadAuthorizer derives it from the mTLS peer
// before any request is read. The identity is matched against the claim row
// exactly as the certificate-derived one is; an empty identity authorizes
// nothing.
func (r *PostgresContentRepository) AuthorizeRuntimeContextForWorkload(
	ctx context.Context,
	claim ContentClaim,
	workloadIdentity string,
) (RuntimeContextAuthorization, error) {
	if workloadIdentity == "" {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	return r.authorizeRuntimeContextForWorkload(ctx, claim, workloadIdentity, "")
}

func (r *PostgresContentRepository) authorizeRuntimeContext(
	ctx context.Context,
	claim ContentClaim,
	capabilityFilter string,
) (RuntimeContextAuthorization, error) {
	workloadID, err := workloadIdentity(claim.PeerCertificate)
	if err != nil {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	return r.authorizeRuntimeContextForWorkload(ctx, claim, workloadID, capabilityFilter)
}

func (r *PostgresContentRepository) authorizeRuntimeContextForWorkload(
	ctx context.Context,
	claim ContentClaim,
	workloadID string,
	capabilityFilter string,
) (RuntimeContextAuthorization, error) {
	var (
		authorization RuntimeContextAuthorization
		capabilityID  string
	)
	err := r.store.QueryRow(ctx, `
SELECT j.resource_project_id,
       j.actor_id,
       CASE
           WHEN j.capability_id = 'index.ingest.v1' THEN i.initiator
           WHEN j.capability_id IN (
               'agent.execute.application.v1',
               'agent.execute.adhoc.v1'
           ) THEN 'user'
           -- A toolkit tool run (test_tool, a remote toolkit call, a provider's
           -- source-tool callback) is created only on a user's request, as
           -- that user: its worker builds the SDK client from this token
           -- before it runs the tool, so without this arm every such run
           -- failed AUTHORIZATION_FAILED ("Execution authorization failed.").
           -- 'user' only for the interactive job shape the WHERE clause
           -- requires (toolkitCallToolInteractiveJob).
           WHEN j.capability_id = 'toolkit.call_tool.v1' THEN 'user'
       END AS initiator,
       -- The claimed AGENT execution's own conversation
       -- (chat_conversations.uuid). COALESCE, not a required column: an index
       -- ingest claim legitimately joins no agent row, and this same query
       -- serves both capabilities. A route that authorizes on the conversation
       -- must therefore require it rather than assume it is populated -- see
       -- RuntimeContextAuthorization.ConversationID.
       COALESCE(a.client_stream_id, '') AS conversation_id,
       j.capability_id
FROM elitea_runtime.execution_claims AS c
JOIN elitea_runtime.execution_jobs AS j
  ON j.execution_id = c.execution_id AND j.generation = c.generation
LEFT JOIN elitea_runtime.index_ingest_jobs AS i
  ON i.execution_id = j.execution_id
 AND i.generation = j.generation
 AND i.capability_id = j.capability_id
LEFT JOIN elitea_runtime.agent_execution_jobs AS a
  ON a.execution_id = j.execution_id
 AND a.generation = j.generation
 AND a.capability_id = j.capability_id
JOIN elitea_runtime.workload_sessions AS ws
  ON ws.workload_session_id = c.workload_session_id
 AND ws.workload_identity = c.workload_identity
 AND ws.producer_id = c.producer_id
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
  AND (
      (j.capability_id = 'index.ingest.v1' AND i.execution_id IS NOT NULL)
      OR
      (
          j.capability_id IN (
              'agent.execute.application.v1',
              'agent.execute.adhoc.v1'
          )
          AND a.execution_id IS NOT NULL
      )
      OR
      (`+toolkitCallToolInteractiveJob+`)
  )`+capabilityFilter,
		claim.ClaimID,
		claim.ExecutionID,
		claim.Generation,
		workloadID,
		claim.FenceToken,
	).Scan(
		&authorization.ResourceProjectID,
		&authorization.ActorID,
		&authorization.Initiator,
		&authorization.ConversationID,
		&capabilityID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return RuntimeContextAuthorization{}, ErrContentUnauthorized
	}
	if err != nil {
		return RuntimeContextAuthorization{}, fmt.Errorf("authorize runtime context: %w", err)
	}
	if !authorization.ResourceProjectID.Valid() {
		return RuntimeContextAuthorization{}, errors.New("authorize runtime context: invalid project")
	}
	if authorization.ActorID == "" || authorization.Initiator == "" {
		return RuntimeContextAuthorization{}, errors.New("authorize runtime context: invalid execution identity")
	}
	if capabilityID == "agent.execute.adhoc.v1" {
		orch, err := r.isOrchestratorExecution(ctx, claim.ExecutionID)
		if err != nil {
			return RuntimeContextAuthorization{}, err
		}
		authorization.Orchestrator = orch
	}
	return authorization, nil
}

func (r *PostgresContentRepository) isOrchestratorExecution(ctx context.Context, executionID string) (bool, error) {
	var hasBudgets bool
	if err := r.store.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.execution_root_budgets') IS NOT NULL`).Scan(&hasBudgets); err != nil {
		if isUndefinedTableErr(err) {
			return false, nil
		}
		return false, fmt.Errorf("check execution_root_budgets schema: %w", err)
	}
	if !hasBudgets {
		return false, nil
	}
	var hasChainLinks bool
	if err := r.store.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.run_chain_links') IS NOT NULL`).Scan(&hasChainLinks); err != nil {
		if isUndefinedTableErr(err) {
			return false, nil
		}
		return false, fmt.Errorf("check run_chain_links schema: %w", err)
	}
	query := `SELECT EXISTS(SELECT 1 FROM elitea_runtime.execution_root_budgets WHERE root_execution_id = $1)`
	if hasChainLinks {
		query = `SELECT EXISTS(
			SELECT 1 FROM elitea_runtime.execution_root_budgets AS b
			WHERE b.root_execution_id = COALESCE(
				(SELECT l.root_execution_id FROM elitea_runtime.run_chain_links AS l WHERE l.execution_id = $1 LIMIT 1),
				$1
			)
		)`
	}
	var matched bool
	if err := r.store.QueryRow(ctx, query, executionID).Scan(&matched); err != nil {
		if isUndefinedTableErr(err) {
			return false, nil
		}
		return false, fmt.Errorf("check orchestrator execution budget: %w", err)
	}
	return matched, nil
}

func isUndefinedTableErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

var (
	_ RuntimeContextAuthorizer             = (*PostgresContentRepository)(nil)
	_ AgentRuntimeContextAuthorizer        = (*PostgresContentRepository)(nil)
	_ ArtifactReadRuntimeContextAuthorizer = (*PostgresContentRepository)(nil)
)
