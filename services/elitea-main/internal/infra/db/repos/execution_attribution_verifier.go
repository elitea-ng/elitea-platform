package repos

// The /llm edge's check on an inbound X-Elitea-Execution-Id
// (internal/llmproxy ExecutionVerifier).
//
// The id is signed into the gateway request log, and the analytics reads
// decide two things from it: a call whose id names a schedule, webhook or
// index execution leaves every active-user figure, and a call is added to the
// spend of the execution it names. The runtime worker calls /llm with the
// execution actor's own access token, so the edge cannot tell the worker from
// that person's SDK client by the credential. It checks the execution instead.

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// attributionSlackSQL is how far outside an execution's lifetime a call may
// fall and still be attributed to it. It covers clock skew between the
// gateway and the database, and a worker's last call racing settlement. The
// edge check and the analytics reads use the same value, so a call the edge
// accepted is a call the reads count.
const attributionSlackSQL = `interval '5 minutes'`

// ExecutionAttributionVerifier implements llmproxy.ExecutionVerifier over
// elitea_runtime.execution_jobs.
type ExecutionAttributionVerifier struct {
	pool *pgxpool.Pool
	// localWork is the native client policy. Without it no local turn is
	// attributed: attributing is the optional outcome, so absence fails closed.
	localWork LocalWorkPolicy
}

// LocalWorkPolicy is the native client policy (*nativepolicy.Service).
type LocalWorkPolicy interface {
	Policy(ctx context.Context) (platformconfig.NativeClientPolicy, error)
}

// WithLocalWorkPolicy makes the verifier attribute an uncommitted desktop
// local turn only while the policy's local_work.allowed is true, so turning
// local work off also stops turns already started. A policy that cannot be
// read means the turn is not attributed; the /llm call itself is unaffected
// (the edge drops an unverified id).
func (v *ExecutionAttributionVerifier) WithLocalWorkPolicy(policy LocalWorkPolicy) *ExecutionAttributionVerifier {
	v.localWork = policy
	return v
}

func (v *ExecutionAttributionVerifier) localWorkAllowed(ctx context.Context) bool {
	if v.localWork == nil {
		return false
	}
	policy, err := v.localWork.Policy(ctx)
	return err == nil && policy.LocalWork.Allowed
}

func NewExecutionAttributionVerifier(pool *pgxpool.Pool) *ExecutionAttributionVerifier {
	return &ExecutionAttributionVerifier{pool: pool}
}

// VerifyExecution reports whether executionID names an execution that
//
//   - belongs to projectID (either of the two project columns, the guard the
//     analytics reads apply),
//   - runs as userID (actor_id is the user id the worker's token resolves to),
//   - is live: not settled, or settled less than attributionSlackSQL ago.
//
// Any generation qualifies: a retry runs under the same id and actor.
//
// A desktop local turn must also be called with the credential family that
// started it (tokenID: the native device session's anchor token, stable
// across access-token rotation, or the PAT; nativeClientID). A runtime
// execution is not: its worker calls with the actor's token, whichever it is.
//
// The third rule is a remote toolkit call's (#1238, shared 0174): the worker
// running a toolkit.call_tool.v1 execution for a desktop turn sends that turn
// as the execution of its metered web calls. The id is accepted only when
// Main recorded it as the attribution of such an execution that is live, of
// this project and actor, while local work is allowed. The worker's word is
// never enough: the recording is made by the remote toolkit route after it
// verified the turn.
func (v *ExecutionAttributionVerifier) VerifyExecution(ctx context.Context, projectID, userID, tokenID, nativeClientID, executionID string) (bool, error) {
	if v == nil || v.pool == nil {
		return false, nil
	}
	project, err := objectids.ParseProjectID(projectID)
	if err != nil || !project.Valid() || userID == "" || executionID == "" {
		return false, nil
	}
	localWork := v.localWorkAllowed(ctx)
	localAllowed := tokenID != "" && localWork
	var ok bool
	if err := v.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1
    FROM elitea_runtime.execution_jobs AS j
    WHERE j.execution_id = $1
      AND (j.resource_project_id = $2 OR j.projection_project_id = $2)
      AND j.actor_id = $3
      AND (j.settled_at IS NULL OR j.settled_at > now() - `+attributionSlackSQL+`)
) OR EXISTS (
    -- A desktop local turn (ADR-0029 decision 5c, shared 0155): the same
    -- rule. Live means not committed and not past its deadline, or
    -- committed less than the slack ago.
    SELECT 1
    FROM elitea_runtime.local_turn_executions AS l
    WHERE $4::boolean
      AND l.execution_id = $1
      AND l.project_id = $2
      AND l.actor_id = $3
      AND l.token_id = $5
      AND l.native_client_id = $6
      AND (
          (l.committed_at IS NULL AND l.expires_at > now())
          OR l.committed_at > now() - `+attributionSlackSQL+`
      )
) OR EXISTS (
    -- A remote toolkit call of that turn (shared 0174): the call execution
    -- is live and carries the turn as its recorded attribution.
    SELECT 1
    FROM elitea_runtime.execution_jobs AS c
    WHERE $7::boolean
      AND c.attribution_execution_id = $1
      AND c.capability_id = 'toolkit.call_tool.v1'
      AND (c.resource_project_id = $2 OR c.projection_project_id = $2)
      AND c.actor_id = $3
      AND (c.settled_at IS NULL OR c.settled_at > now() - `+attributionSlackSQL+`)
)`, executionID, project, userID, localAllowed, tokenID, nativeClientID, localWork).Scan(&ok); err != nil {
		return false, fmt.Errorf("verify execution attribution: %w", err)
	}
	return ok, nil
}

// VerifyCallbackExecution implements llmproxy.CallbackExecutionVerifier: a
// provider invocation's execution id `callback-<uuid>` is kept only when
// tokenUUID names the token that authenticated the request (tokenID), owned
// by userID, bound to projectID (every callback token is bound), and not
// expired more than attributionSlackSQL ago. A callback token is minted per
// invocation and revoked or expired after it, so liveness is the token's.
func (v *ExecutionAttributionVerifier) VerifyCallbackExecution(ctx context.Context, projectID, userID, tokenID, tokenUUID string) (bool, error) {
	if v == nil || v.pool == nil {
		return false, nil
	}
	project, err := objectids.ParseProjectID(projectID)
	if err != nil || !project.Valid() {
		return false, nil
	}
	user, err := strconv.ParseInt(userID, 10, 32)
	if err != nil || user < 1 {
		return false, nil
	}
	token, err := strconv.ParseInt(tokenID, 10, 32)
	if err != nil || token < 1 || tokenUUID == "" || len(tokenUUID) > 36 {
		return false, nil
	}
	var ok bool
	if err := v.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1
    FROM public.auth_core__token AS t
    JOIN elitea_identity.token_project_binding AS b ON b.token_id = t.id
    WHERE t.uuid = $1
      AND t.id = $2
      AND t.user_id = $3
      AND b.project_id = $4
      AND (t.expires IS NULL OR t.expires > (clock_timestamp() AT TIME ZONE 'UTC') - `+attributionSlackSQL+`)
)`, tokenUUID, token, user, project).Scan(&ok); err != nil {
		return false, fmt.Errorf("verify callback execution attribution: %w", err)
	}
	return ok, nil
}

// CallbackEngine implements llmproxy.CallbackEngineResolver: the engine a
// callback token was minted for, the provider of its recorded grant for
// projectID. The llmproxy edge asks only after VerifyCallbackExecution
// accepted the same token, and this query applies the SAME liveness rule
// (expired less than attributionSlackSQL ago, project binding, user), so an
// execution that verifies never loses its engine at the slack boundary.
// "" (no engine) when no grant matches.
func (v *ExecutionAttributionVerifier) CallbackEngine(ctx context.Context, projectID, userID, tokenID string) (string, error) {
	if v == nil || v.pool == nil {
		return "", nil
	}
	project, err := objectids.ParseProjectID(projectID)
	if err != nil || !project.Valid() {
		return "", nil
	}
	user, err := strconv.ParseInt(userID, 10, 32)
	if err != nil || user < 1 {
		return "", nil
	}
	token, err := strconv.ParseInt(tokenID, 10, 32)
	if err != nil || token < 1 {
		return "", nil
	}
	var provider string
	err = v.pool.QueryRow(ctx, callbackEngineSQL, token, user, project).Scan(&provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read callback engine: %w", err)
	}
	return provider, nil
}

// callbackEngineSQL shares VerifyCallbackExecution's token, binding and
// expiry conditions and adds the grant of that project.
const callbackEngineSQL = `
SELECT g.provider
FROM public.auth_core__token AS t
JOIN elitea_identity.token_project_binding AS b ON b.token_id = t.id
JOIN elitea_identity.callback_token_grant AS g ON g.token_id = t.id AND g.project_id = b.project_id
WHERE t.id = $1
  AND t.user_id = $2
  AND b.project_id = $3
  AND (t.expires IS NULL OR t.expires > (clock_timestamp() AT TIME ZONE 'UTC') - ` + attributionSlackSQL + `)
LIMIT 1`
