package securitysignal

// Runtime control plane refusals (#2361) against a real PostgreSQL. Runs
// when ELITEA_TEST_DATABASE_URL is set; skips otherwise (newLedgerPool).

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// The execution id a refused workload names is a claim: even when it names
// a real run of another tenant's project, the signal stays in the platform
// partition, attribution unresolved, with nothing of that run attached
// (no agent, release or conversation). The clear client key is kept (an
// access.* type).
func TestARuntimeRefusalNeverAttachesTheRunItNames(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	const execution = "fedcba9876543210fedcba9876543210"
	seedRun(t, pool, execution, 7, 42, 8, uuid.NewString())

	r := runtimeRefusal()
	r.ExecutionID = execution
	in, ok := DeriveRuntimeRefusalSignal(r)
	if !ok {
		t.Fatal("not derived")
	}
	row, _ := ingestOne(t, pool, ing, in)
	c := canonicalOf(t, row)
	if c.Signal.Attribution != AttributionUnresolved || c.Target != nil || c.Correlation == nil ||
		c.Correlation.CorrelationID != execution || c.Correlation.ConversationID != "" {
		t.Fatalf("the named run was attached: %s", row.Canonical)
	}
	var (
		partition       string
		project         int64
		clientKey, conv *string
	)
	if err := pool.QueryRow(context.Background(),
		`SELECT partition, project_id, client_key, conversation_id::text FROM elitea_runtime.security_signals WHERE id = $1`, row.ID,
	).Scan(&partition, &project, &clientKey, &conv); err != nil {
		t.Fatal(err)
	}
	if partition != "0" || project != 0 || conv != nil || clientKey == nil || *clientKey != r.ClientKey() {
		t.Fatalf("partition %s project %d conversation %v client key %v", partition, project, conv, clientKey)
	}
	if n := countSignals(t, pool, `project_id = 7`); n != 0 {
		t.Fatalf("%d signals in the named run's project", n)
	}
}
