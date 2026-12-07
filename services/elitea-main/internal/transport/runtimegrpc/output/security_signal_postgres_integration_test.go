package output

// The worker's security signal frame (ADR-0058 E3.1, #2369) against a real
// PostgreSQL built from the migration corpus: the output server, the
// production store (securitysignal.WorkerSignals) and the ledger. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	signalDatabaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	signalBootstrapSchema = "../../../infra/db/migrations/001_initial.sql"
	signalWorkload        = "spiffe://elitea.test/workload/worker-1"
)

var (
	signalTemplate string
	signalDBSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(signalDatabaseURLEnv))
	if databaseURL == "" {
		os.Exit(m.Run())
	}
	bootstrap, err := os.ReadFile(signalBootstrapSchema)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read bootstrap schema: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := dbtest.BuildContext(context.Background())
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open admin pool: %v\n", err)
		cancel()
		os.Exit(1)
	}
	templateName, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{Files: platformmigrations.Files, Seed: string(bootstrap)})
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build the signal frame template: %v\n", err)
		os.Exit(1)
	}
	signalTemplate = templateName
	os.Exit(m.Run())
}

func newSignalPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(signalDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the signal frame integration tests", signalDatabaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	name := fmt.Sprintf("elitea_signal_frame_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), signalDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, signalTemplate, name); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		dropPool, err := pgxpool.New(dropCtx, databaseURL)
		if err != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

type signalTestKeys []securitysignal.DigestKey

func (k signalTestKeys) DigestKeys() ([]securitysignal.DigestKey, error) { return k, nil }

// seedSignalClaim seeds one execution (project 7, generation 1) and its
// claim attempt 2, epoch 3, of the test workload. lease is "live",
// "released" or "expired".
func seedSignalClaim(t *testing.T, pool *pgxpool.Pool, executionID, lease string) {
	t.Helper()
	ctx := context.Background()
	bundle := "bundle-" + executionID
	claimed, expires, released := "clock_timestamp()", "clock_timestamp() + interval '10 minutes'", "NULL"
	switch lease {
	case "released":
		released = "clock_timestamp()"
	case "expired":
		claimed, expires = "clock_timestamp() - interval '2 hours'", "clock_timestamp() - interval '1 hour'"
	}
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO centry.project (id, name, owner_id) VALUES (7, 'signal-frames', 1) ON CONFLICT DO NOTHING`, nil},
		{`INSERT INTO elitea_runtime.input_bundles
    (input_bundle_id, immutable_version, resource_project_id, media_type, manifest_digest, manifest_size, manifest_bytes, created_by)
VALUES ($1, 'admission:'||$1, 7, 'application/x-protobuf', decode(repeat('61', 32), 'hex'), 1, decode('00', 'hex'), 'actor-1')`, []any{bundle}},
		{`INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref,
    capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state
) VALUES ($1, 1, 'cmd-'||$1, '1', 7, 7, 'actor-1', 'actor-1', 'agent.execute.application.v1', 'v1', $2,
    decode(repeat('61', 32), 'hex'), 'scope-'||$1, 'key-'||$1, 'RUNNING', 'RUNNING')`, []any{executionID, bundle}},
		{`INSERT INTO elitea_runtime.execution_claims (
    claim_id, execution_id, generation, workload_session_id, workload_identity, producer_id,
    claim_attempt, lease_epoch, fence_token, claimed_at, lease_expires_at, released_at
) VALUES ('claim-'||$1, $1, 1, 'session-1', $2, 'producer-1', 2, 3, $3, ` + claimed + `, ` + expires + `, ` + released + `)`,
			[]any{executionID, signalWorkload, bytes.Repeat([]byte{7}, 32)}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed the claim: %v", err)
		}
	}
}

// signalFrameFor is a valid frame of executionID (testSignalFrame's lease).
func signalFrameFor(t *testing.T, executionID string, seq uint64, payload *runtimev1.SecuritySignalV1) *runtimev1.ExecutionOutputFrameV1 {
	t.Helper()
	frame := testSignalFrame(t, seq, payload)
	frame.Identity.ExecutionId = executionID
	frame.StreamId = SecuritySignalStreamID(executionID, 1)
	return frame
}

func newSignalExecution() string { return strings.ReplaceAll(uuid.NewString(), "-", "") }

// publishSignals runs frames through a server with the production store.
func publishSignals(t *testing.T, pool *pgxpool.Pool, frames ...*runtimev1.ExecutionOutputFrameV1) []*runtimev1.ExecutionOutputAckV1 {
	t.Helper()
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: signalTestKeys{{ID: "k1", Secret: []byte(strings.Repeat("s", 32)), Created: time.Unix(1, 0)}},
	})
	server, _, _ := testSignalServer(t, securitysignal.NewWorkerSignals(pool, ingester))
	stream := &outputStreamStub{context: context.Background(), frames: frames}
	if err := server.Publish(stream); err != nil {
		t.Fatal(err)
	}
	return stream.acks[1:]
}

type storedSignal struct {
	eventID, signalType, attribution string
	projectID                        int64
}

func storedSignals(t *testing.T, pool *pgxpool.Pool) []storedSignal {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event_id::text, signal_type, convert_from(canonical, 'UTF8')::jsonb->'signal'->>'attribution', project_id
  FROM elitea_runtime.security_signals
 WHERE signal_type <> 'chain.epoch_link'
 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedSignal, error) {
		var s storedSignal
		var attribution *string
		err := row.Scan(&s.eventID, &s.signalType, &attribution, &s.projectID)
		if attribution != nil {
			s.attribution = *attribution
		}
		return s, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A frame after the lease ended (released or expired) is stored with
// attribution stale_lease; a live lease's is not.
func TestASignalAfterTheLeaseEndedIsStoredAsStaleLease(t *testing.T) {
	for _, tc := range []struct{ lease, want string }{
		{"released", securitysignal.AttributionStaleLease},
		{"expired", securitysignal.AttributionStaleLease},
		{"live", securitysignal.AttributionResolved},
	} {
		t.Run(tc.lease, func(t *testing.T) {
			pool := newSignalPool(t)
			execution := newSignalExecution()
			seedSignalClaim(t, pool, execution, tc.lease)
			acks := publishSignals(t, pool, signalFrameFor(t, execution, 1, testSignalPayload()))
			if len(acks) != 1 || acks[0].GetRejection() != nil || acks[0].GetCommittedContiguousSequence() != 1 {
				t.Fatalf("acks = %v", acks)
			}
			got := storedSignals(t, pool)
			if len(got) != 1 || got[0].signalType != "egress.host_refused" || got[0].attribution != tc.want || got[0].projectID != 7 {
				t.Fatalf("stored = %+v", got)
			}
		})
	}
}

// A lease that was never issued for the execution (another attempt, epoch
// or fence token), an execution the workload never claimed, and a claim of
// another workload identity are refused and write nothing.
func TestASignalOfALeaseNeverIssuedWritesNothing(t *testing.T) {
	for name, mutate := range map[string]func(f *runtimev1.ExecutionOutputFrameV1){
		"another attempt":     func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.ClaimAttempt = 9 },
		"another epoch":       func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.LeaseEpoch = 4 },
		"another fence token": func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.FenceToken = bytes.Repeat([]byte{8}, 32) },
		"another session":     func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.WorkloadSessionId = "session-2" },
		"another producer":    func(f *runtimev1.ExecutionOutputFrameV1) { f.Fence.ProducerId = "producer-2" },
		"never claimed": func(f *runtimev1.ExecutionOutputFrameV1) {
			other := newSignalExecution()
			f.Identity.ExecutionId, f.StreamId = other, SecuritySignalStreamID(other, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newSignalPool(t)
			execution := newSignalExecution()
			seedSignalClaim(t, pool, execution, "live")
			frame := signalFrameFor(t, execution, 1, testSignalPayload())
			mutate(frame)
			acks := publishSignals(t, pool, frame)
			if len(acks) != 1 || acks[0].GetRejection().GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION {
				t.Fatalf("acks = %v", acks)
			}
			if got := storedSignals(t, pool); len(got) != 0 {
				t.Fatalf("a refused frame wrote %+v", got)
			}
		})
	}
}

// A frame whose verified peer is not the claim's workload identity is
// refused and writes nothing.
func TestASignalFromAnotherWorkloadIdentityIsRefused(t *testing.T) {
	pool := newSignalPool(t)
	execution := newSignalExecution()
	seedSignalClaim(t, pool, execution, "live")
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.execution_claims SET workload_identity = 'spiffe://elitea.test/workload/worker-2' WHERE execution_id = $1`, execution); err != nil {
		t.Fatal(err)
	}
	acks := publishSignals(t, pool, signalFrameFor(t, execution, 1, testSignalPayload()))
	if len(acks) != 1 || acks[0].GetRejection().GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_PROTOCOL_VIOLATION {
		t.Fatalf("acks = %v", acks)
	}
	if got := storedSignals(t, pool); len(got) != 0 {
		t.Fatalf("a refused frame wrote %+v", got)
	}
}

// A valid frame is stored once; a redelivery with the same event id (a new
// frame sequence, as after a reconnect) adds no row and is acknowledged.
// dropped_before raises one platform.signal_dropped, also once.
func TestASignalIsStoredOnceAndARedeliveryAddsNoRow(t *testing.T) {
	pool := newSignalPool(t)
	execution := newSignalExecution()
	seedSignalClaim(t, pool, execution, "live")
	payload := testSignalPayload()
	payload.DroppedBefore = 3
	acks := publishSignals(t, pool, signalFrameFor(t, execution, 1, payload), signalFrameFor(t, execution, 2, payload))
	if len(acks) != 2 || acks[0].GetRejection() != nil || acks[1].GetRejection() != nil {
		t.Fatalf("acks = %v", acks)
	}
	got := storedSignals(t, pool)
	types := map[string]int{}
	for _, s := range got {
		types[s.signalType]++
	}
	if len(got) != 2 || types["egress.host_refused"] != 1 || types[securitysignal.TypeSignalDropped] != 1 {
		t.Fatalf("stored = %+v", got)
	}
	want := securitysignal.WorkerSignalEventID(execution, 1, payload.GetEventId())
	if got[0].eventID != want && got[1].eventID != want {
		t.Fatalf("the signal is not stored under its derived event id %s: %+v", want, got)
	}
	// The same worker event id in another execution is another event.
	if securitysignal.WorkerSignalEventID(newSignalExecution(), 1, payload.GetEventId()) == want {
		t.Fatal("two executions share a derived event id")
	}
}
