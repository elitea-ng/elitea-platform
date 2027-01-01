package repos

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

func governedOrchestratorInput() *runtimev1.OrchestratorConfigV1 {
	return &runtimev1.OrchestratorConfigV1{Enabled: true, SearchOnlyMode: true, TotalCapabilities: 1, MaxDelegationDepth: 3,
		CapabilityList: agentexecutionapp.RenderCapabilityList(nil)}
}

func legacyOrchestratorInput() *runtimev1.OrchestratorConfigV1 {
	return &runtimev1.OrchestratorConfigV1{Enabled: true, CapabilityIndexJson: []byte("[]"), MaxDelegationDepth: 3}
}

// flooredOrchestratorInput has the discovery floor and no list: the floor alone
// keeps the run from a worker that would start work without its questions.
func flooredOrchestratorInput() *runtimev1.OrchestratorConfigV1 {
	config := legacyOrchestratorInput()
	config.DiscoveryFloor = proto.Bool(true)
	return config
}

// ADR-0080: an older worker refuses the Orchestrator input of the modes after
// legacy, so it never gets one: not by an ordinary claim and not by a recovery
// claim, which with node recovery on is the first claim of a run.
func TestAGovernedInputIsReadOnlyForAWorkerWithoutTheOptIn(t *testing.T) {
	digest := runtimedomain.SHA256([]byte("published-signed-envelope"))
	for _, tc := range []struct {
		name              string
		config            *runtimev1.OrchestratorConfigV1
		optedIn, recovery bool
		asked, held       bool
	}{
		{name: "old worker, governed turn", config: governedOrchestratorInput(), asked: true, held: true},
		{name: "old worker with node recovery, governed turn", config: governedOrchestratorInput(), recovery: true, asked: true, held: true},
		{name: "old worker, floor without a list", config: flooredOrchestratorInput(), asked: true, held: true},
		{name: "old worker with node recovery, floor without a list", config: flooredOrchestratorInput(), recovery: true, asked: true, held: true},
		{name: "new worker, floor without a list", config: flooredOrchestratorInput(), optedIn: true},
		{name: "old worker, legacy turn", config: legacyOrchestratorInput(), asked: true},
		{name: "old worker, no Orchestrator", asked: true},
		{name: "new worker, governed turn", config: governedOrchestratorInput(), optedIn: true},
		{name: "new worker with node recovery, governed turn", config: governedOrchestratorInput(), optedIn: true, recovery: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{OrchestratorConfig: tc.config})
			if err != nil {
				t.Fatal(err)
			}
			rows := []scriptedRow{claimExecutionRow("RUNNING", "DISPATCHED", true, digest[:], digest[:], true), {err: pgx.ErrNoRows}}
			if tc.asked {
				rows = append(rows, scriptedRow{values: []any{encoded}})
			}
			store := &scriptedStore{scriptedExecutor: &scriptedExecutor{rowResults: append(rows, scriptedRow{err: pgx.ErrNoRows})}}
			generated := false
			repository, err := newClaimsRepository(store,
				func() (string, error) { generated = true; return "claim", nil },
				func() (runtimedomain.FenceToken, error) { generated = true; return runtimedomain.FenceToken{}, nil })
			if err != nil {
				t.Fatal(err)
			}
			request := testClaimRequest(digest)
			request.CapabilityID = executiondomain.AgentAdhocCapability
			request.FanoutInterruptDecisions, request.IdleCompaction = true, true
			request.NodeRecovery, request.OrchestratorGoverned = tc.recovery, tc.optedIn
			decision, claimErr := repository.ClaimValidation(context.Background(), request, executionapp.MaxClaimLeaseTTLMillis)
			asked := false
			for _, call := range store.rowCalls {
				asked = asked || strings.Contains(call.sql, "input_bundle_entries")
			}
			if asked != tc.asked {
				t.Fatalf("the input was read = %v", asked)
			}
			held := claimErr == nil && decision.Disposition == executionapp.ClaimRetryLaterNoACK && !generated
			if held != tc.held {
				t.Fatalf("held back = %v: %v %+v generated=%t", held, claimErr, decision, generated)
			}
		})
	}
}

// A claim that only settles what a former worker left is not held back, so an
// installation that goes back to older workers still ends its interrupted runs.
func TestOnlyAClaimThatCanCarryTheInputIsHeldBack(t *testing.T) {
	for _, tc := range []struct {
		state      executiondomain.JobState
		invocation string
		recovery   bool
		want       bool
	}{
		{executiondomain.JobPending, "NOT_STARTED", false, true},
		{executiondomain.JobDispatched, "NOT_STARTED", false, true},
		{executiondomain.JobClaimed, "NOT_STARTED", false, true},
		{executiondomain.JobRunning, "PREPARING", false, true},
		{executiondomain.JobRunning, "MAY_HAVE_STARTED", true, true},
		{executiondomain.JobRunning, "MAY_HAVE_STARTED", false, false},
		{executiondomain.JobSettling, "MAY_HAVE_STARTED", true, false},
		{executiondomain.JobSucceeded, "MAY_HAVE_STARTED", true, false},
		{executiondomain.JobFailed, "MAY_HAVE_STARTED", false, false},
	} {
		if got := claimMayCarryInput(tc.state, tc.invocation, tc.recovery); got != tc.want {
			t.Errorf("%s/%s recovery=%v = %v, want %v", tc.state, tc.invocation, tc.recovery, got, tc.want)
		}
	}
}

// The stored run of a real admission: an older worker leaves it as it was, and
// the next worker with the opt-in gets it.
func TestPostgresGovernedTurnWaitsForAWorkerThatReadsIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  *runtimev1.OrchestratorConfigV1
		oldGets executionapp.ClaimDisposition
	}{
		{"governed", governedOrchestratorInput(), executionapp.ClaimRetryLaterNoACK},
		{"floor without a list", flooredOrchestratorInput(), executionapp.ClaimRetryLaterNoACK},
		{"legacy", legacyOrchestratorInput(), executionapp.ClaimAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := newMigratedPostgresIntegrationPool(t)
			policy := testAgentDispatchPolicy()
			repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
			if err != nil {
				t.Fatal(err)
			}
			admitted := admitPostgresAgentExecution(t, pool,
				"10000000-0000-4000-8000-000000000033", "20000000-0000-4000-8000-000000000033", "30000000-0000-4000-8000-000000000033",
				func(request *agentexecutionapp.SubmitRequest) { request.Input.OrchestratorConfig = tc.config })
			dispatcher, err := agentexecutionapp.NewDispatcher(repository, newPostgresAgentProducer(t, policy,
				&postgresIndexDispatchSigner{keyID: "agent-key-governed-input"}, &postgresIndexDispatchAppender{}))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := dispatcher.Dispatch(ctx, "outbox-agent"); err != nil {
				t.Fatal(err)
			}
			request := executionapp.ClaimRequest{OutboxID: "outbox-agent", ExecutionID: admitted.ExecutionID,
				WorkloadIdentity: "spiffe://elitea.test/workload/old-worker", WorkloadSessionID: "old-session", ProducerID: "old-producer",
				CapabilityID:   executiondomain.AgentApplicationCapability,
				IdleCompaction: true, ConditionResume: true, FanoutDelegatedCredentials: true}
			var digest []byte
			if err := pool.QueryRow(ctx, `SELECT job.command_id, job.generation, outbox.prepared_signed_envelope_digest
FROM elitea_runtime.execution_jobs AS job
JOIN elitea_runtime.command_outbox AS outbox ON outbox.execution_id = job.execution_id AND outbox.generation = job.generation
WHERE job.execution_id = $1`, admitted.ExecutionID).Scan(&request.CommandID, &request.Generation, &digest); err != nil {
				t.Fatal(err)
			}
			copy(request.SignedEnvelopeDigest[:], digest)
			claims, err := NewClaimsRepository(pool)
			if err != nil {
				t.Fatal(err)
			}
			ordinary, recovery := request, request
			ordinary.FanoutInterruptDecisions = true
			recovery.NodeRecovery = true
			for name, old := range map[string]executionapp.ClaimRequest{"ordinary": ordinary, "node recovery": recovery} {
				decision, err := claims.ClaimValidation(ctx, old, executionapp.MaxClaimLeaseTTLMillis)
				if tc.oldGets == executionapp.ClaimAccepted {
					if err != nil || decision.Disposition != executionapp.ClaimAccepted {
						t.Fatalf("%s claim of an older worker: %+v %v", name, decision, err)
					}
					return
				}
				if err != nil || decision.Disposition != executionapp.ClaimRetryLaterNoACK {
					t.Fatalf("%s claim of an older worker: %+v %v", name, decision, err)
				}
				assertPostgresCount(t, ctx, pool, 0, `SELECT count(*) FROM elitea_runtime.execution_claims`)
				assertPostgresCount(t, ctx, pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE state = 'DISPATCHED'`)
			}
			// The first claim of a new worker with node recovery on.
			recovery.OrchestratorGoverned = true
			recovery.WorkloadIdentity, recovery.WorkloadSessionID, recovery.ProducerID =
				"spiffe://elitea.test/workload/new-worker", "new-session", "new-producer"
			decision, err := claims.ClaimValidation(ctx, recovery, executionapp.MaxClaimLeaseTTLMillis)
			if err != nil || decision.Disposition != executionapp.ClaimAccepted {
				t.Fatalf("claim of a new worker: %+v %v", decision, err)
			}
		})
	}
}
