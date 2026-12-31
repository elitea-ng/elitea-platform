package repos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/admissionqueue"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/jackc/pgx/v5/pgxpool"
)

func admissionLimitPolicy(limit int64) AgentExecutionDispatchPolicy {
	return AgentExecutionDispatchPolicy{
		CredentialProfile: profile.LegacyAdmission(false),
		StreamName:        "elitea:runtime:agent:commands",
		CapabilityVersion: "1",
		ResourceClass:     "agent",
		IsolationClass:    "project",
		Priority:          1,
		DeadlineTTL:       time.Hour,
		LimitsRevision:    "agent-limits-v1",
		MaxOutstanding:    limit,
	}
}

func submitNumbered(ctx context.Context, pool *pgxpool.Pool, policy AgentExecutionDispatchPolicy, n int) (executionapp.AdmissionOutcome, error) {
	step := 0
	newID := func() (string, error) {
		step++
		return fmt.Sprintf("%s-%04d", []string{"bundle", "content", "execution", "command", "outbox"}[step-1], n), nil
	}
	return submitPostgresAgentExecution(ctx, pool, policy, newID,
		fmt.Sprintf("10000000-0000-4000-8000-%012d", n),
		fmt.Sprintf("20000000-0000-4000-8000-%012d", n),
		fmt.Sprintf("30000000-0000-4000-8000-%012d", n))
}

// The limit is never exceeded: 64 starts race for 10 slots and exactly 10 are
// admitted, the other 54 refused with the typed capacity error.
func TestPostgresAgentAdmissionAtTheLimitAdmitsExactlyTheLimit(t *testing.T) {
	const limit, starts = 10, 64
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(limit)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted, refused := 0, 0
	var other []error
	for n := 0; n < starts; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcome, err := submitNumbered(ctx, pool, policy, n)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil && outcome.Created:
				admitted++
			case errors.Is(err, executionapp.ErrAdmissionCapacityExhausted):
				refused++
			default:
				other = append(other, err)
			}
		}()
	}
	wg.Wait()
	if len(other) != 0 {
		t.Fatalf("starts failed another way: %v", other)
	}
	if admitted != limit || refused != starts-limit {
		t.Fatalf("admitted %d and refused %d, want %d and %d", admitted, refused, limit, starts-limit)
	}
	var active int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE state IN ('PENDING','DISPATCHED','CLAIMED','RUNNING','SETTLING')`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != limit {
		t.Fatalf("%d active jobs, want %d", active, limit)
	}
}

// A repeated start with the same key, at a full capability, is not refused:
// not by the early check and not by the reservation.
func TestPostgresAgentAdmissionRetryAtAFullLimitIsNotRefused(t *testing.T) {
	const limit = 3
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(limit)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for n := 0; n < limit; n++ {
		if _, err := submitNumbered(ctx, pool, policy, n); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	// The scope the helper's request has: tenant-agent/<project>/<actor>.
	const scope = "tenant-agent/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007"
	fresh := "20000000-0000-4000-8000-000000009999"
	err = repository.CheckAdmissionCapacity(ctx, "agent.execute.application.v1", scope, fresh)
	var capacity *executionapp.AdmissionCapacityError
	if !errors.As(err, &capacity) || capacity.MaxOutstanding != limit {
		t.Fatalf("a new key at a full capability: %v", err)
	}
	if err := repository.CheckAdmissionCapacity(ctx, "agent.execute.application.v1", scope, "20000000-0000-4000-8000-000000000001"); err != nil {
		t.Fatalf("the key of an admitted run was refused by the early check: %v", err)
	}
	// The same start again, whole: replayed, not refused.
	outcome, err := submitNumbered(ctx, pool, policy, 1)
	if err != nil || outcome.Created {
		t.Fatalf("replay: created=%v err=%v", outcome.Created, err)
	}
}

// The guard reads at most 2 x limit + a few rows at the limit, not every row
// of the capability.
func TestPostgresAgentAdmissionGuardReadsBoundedRows(t *testing.T) {
	const limit = 32
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.execution_admission_policies (capability_id, max_outstanding, created_at)
VALUES ('agent.execute.application.v1', $1, now())`, limit); err != nil {
		t.Fatal(err)
	}
	// The guard would refuse the 33rd row: the rows are written with it off, and
	// it is switched on again before the guard is tried.
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.agent_admission_reservations DISABLE TRIGGER agent_admission_reservation_guard`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.agent_admission_reservations (capability_id, idempotency_scope, idempotency_key, execution_id, configured_max)
VALUES ('agent.execute.application.v1', 's', $1, $1, $2)`, fmt.Sprintf("k-%d", i), limit); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.agent_admission_reservations ENABLE TRIGGER agent_admission_reservation_guard`); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `EXPLAIN (ANALYZE, FORMAT TEXT)
SELECT (SELECT count(*) FROM (
            SELECT 1 FROM elitea_runtime.execution_jobs
            WHERE capability_id = 'agent.execute.application.v1'
              AND state IN ('PENDING', 'DISPATCHED', 'CLAIMED', 'RUNNING', 'SETTLING')
            LIMIT $1::bigint) a)
     + (SELECT count(*) FROM (
            SELECT 1 FROM elitea_runtime.agent_admission_reservations
            WHERE capability_id = 'agent.execute.application.v1' AND materialized_at IS NULL
            LIMIT $1::bigint) r)`, int64(limit))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan bytes.Buffer
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	// The scan of the 2000 reservations stops at the limit: no node of the plan
	// returned more rows than the limit.
	for _, line := range strings.Split(plan.String(), "\n") {
		var rowsRead int
		if i := strings.Index(line, "actual time="); i >= 0 {
			if j := strings.Index(line[i:], "rows="); j >= 0 {
				if _, err := fmt.Sscanf(line[i+j:], "rows=%d", &rowsRead); err != nil {
					t.Fatalf("plan line %q: %v", line, err)
				}
			}
		}
		if rowsRead > limit+1 {
			t.Fatalf("a plan node read %d rows with a limit of %d:\n%s", rowsRead, limit, plan.String())
		}
	}
	t.Logf("plan:\n%s", plan.String())

	// And the guard itself still refuses at the limit: 2000 open reservations
	// are far above 32.
	_, err = pool.Exec(ctx, `
INSERT INTO elitea_runtime.agent_admission_reservations (capability_id, idempotency_scope, idempotency_key, execution_id, configured_max)
VALUES ('agent.execute.application.v1', 's', 'one-more', 'one-more', $1)`, limit)
	if err == nil || !strings.Contains(err.Error(), "E9652") && !strings.Contains(err.Error(), "capacity exhausted") {
		t.Fatalf("the guard did not refuse at the limit: %v", err)
	}
}

// The age of the oldest waiting command rises while no publisher runs, and
// falls to zero once it is published.
func TestPostgresAdmissionQueueAgeRisesWithoutAPublisher(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(5)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := submitNumbered(ctx, pool, policy, 1); err != nil {
		t.Fatal(err)
	}
	metrics := admissionqueue.NewMetrics(pool)
	age := func() string {
		var out bytes.Buffer
		if err := metrics.WriteTextContext(ctx, &out); err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.HasPrefix(line, `admission_queue_age_seconds{capability="agent.execute.application.v1"}`) {
				return line
			}
		}
		t.Fatalf("no sample in:\n%s", out.String())
		return ""
	}
	// The row's created_at is the fixed admission clock of the helper (2026-08-02),
	// so the oldest waiting command is old; what matters is that it is counted.
	if line := age(); strings.HasSuffix(line, " 0") {
		t.Fatalf("a waiting command reads as age 0: %s", line)
	}
	repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := agentexecutionapp.NewDispatcher(repository, newPostgresAgentProducer(t, policy, &postgresIndexDispatchSigner{keyID: "k"}, &postgresIndexDispatchAppender{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := dispatcher.Dispatch(ctx, "outbox-0001"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(admissionqueue.CacheTTL + 200*time.Millisecond)
	if line := age(); !strings.HasSuffix(line, " 0") {
		t.Fatalf("a published command still counts: %s", line)
	}
}

// What a refused start costs the database at a full limit: the early read
// against the whole start's reservation attempt (a transaction that locks the
// policy row). The figures are logged; the assertion is that both refuse.
func TestPostgresAgentAdmissionRefusalCost(t *testing.T) {
	const limit, rounds = 5, 200
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(limit)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for n := 0; n < limit; n++ {
		if _, err := submitNumbered(ctx, pool, policy, n); err != nil {
			t.Fatal(err)
		}
	}
	repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	const scope = "tenant-agent/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007"
	begin := time.Now()
	for i := 0; i < rounds; i++ {
		err := repository.CheckAdmissionCapacity(ctx, "agent.execute.application.v1", scope, fmt.Sprintf("fresh-%d", i))
		if !errors.Is(err, executionapp.ErrAdmissionCapacityExhausted) {
			t.Fatalf("early check: %v", err)
		}
	}
	early := time.Since(begin) / rounds
	begin = time.Now()
	for i := 0; i < rounds; i++ {
		if _, err := submitNumbered(ctx, pool, policy, 1000+i); !errors.Is(err, executionapp.ErrAdmissionCapacityExhausted) {
			t.Fatalf("reservation: %v", err)
		}
	}
	reservation := time.Since(begin) / rounds
	t.Logf("a refused start costs the database %s through the early check and %s through the reservation (service, bundle build and store included), per start, sequential", early, reservation)
}
