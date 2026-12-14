package repos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

// appRoleIntegrationPool opens a pool on pool's database that acts as an
// application role: a NOLOGIN role given exactly the app role's grants
// (shared 0374, elitea_runtime.grant_app_role), entered with SET ROLE on
// every connection. elitea-main's runtime control pool connects as the app
// role, so a query that needs more than those grants fails here as it would
// in a two-role install. The role is dropped when the test ends.
func appRoleIntegrationPool(t *testing.T, ctx context.Context, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	role := fmt.Sprintf("elitea_app_claimed_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{role}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE ROLE "+quoted+" NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE"); err != nil {
		t.Fatalf("create the app role: %v", err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = pool.Exec(dropCtx, "DROP OWNED BY "+quoted)
		_, _ = pool.Exec(dropCtx, "DROP ROLE IF EXISTS "+quoted)
	})
	if _, err := pool.Exec(ctx, "SELECT elitea_runtime.grant_app_role($1)", role); err != nil {
		t.Fatalf("grant the app role: %v", err)
	}
	config := pool.Config().Copy()
	config.MaxConns = 2
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+quoted)
		return err
	}
	appPool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the app role pool: %v", err)
	}
	t.Cleanup(appPool.Close)
	var current string
	if err := appPool.QueryRow(ctx, "SELECT current_user").Scan(&current); err != nil || current != role {
		t.Fatalf("app role pool runs as %q (%v), want %q", current, err, role)
	}
	return appPool
}

// TestPostgresClaimedCommandEnvelopeFollowsTheLiveClaim proves the read
// behind the egress proxy token renewal (#3507): it returns the exact signed
// envelope the claim was admitted under, only for that claim's own fence,
// and nothing once the run is stopped or settled. It runs under the app
// role's grants, as the runtime control pool does. Real PostgreSQL; skipped
// without the integration database.
func TestPostgresClaimedCommandEnvelopeFollowsTheLiveClaim(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	frame := postgresValidationFrame(t, "claimed-command-envelope")
	seed := seedPostgresValidationExecution(t, pool, frame, runtimedomain.DesiredRunning)
	resetPostgresExecutionToNoAuthority(t, pool, frame, seed, true, runtimedomain.DesiredRunning,
		time.Now().UTC().Add(time.Hour))
	owner, err := NewClaimsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	service, err := executionapp.NewClaimService(owner, func() time.Time { return time.Now().UTC() },
		executionapp.MaxClaimLeaseTTLMillis.Duration())
	if err != nil {
		t.Fatal(err)
	}
	decision, err := service.Claim(ctx, executionapp.ClaimRequest{
		CommandID:            frame.Fence.CommandID,
		OutboxID:             seed.outboxID,
		ExecutionID:          frame.Fence.ExecutionID,
		Generation:           frame.Fence.Generation,
		CapabilityID:         executiondomain.ConfigurationValidationCapability,
		SignedEnvelopeDigest: seed.envelopeDigest,
		WorkloadIdentity:     "spiffe://elitea.test/workload/claimed-command",
		WorkloadSessionID:    "claimed-command-session",
		ProducerID:           "claimed-command-producer",
	})
	if err != nil || decision.Disposition != executionapp.ClaimAccepted {
		t.Fatalf("claim = %+v, %v", decision, err)
	}
	fence := decision.Lease.Fence

	claims, err := NewClaimsRepository(appRoleIntegrationPool(t, ctx, pool))
	if err != nil {
		t.Fatal(err)
	}
	read := func() ([]byte, error) {
		return claims.ReadClaimedCommandEnvelope(ctx, fence.ExecutionID, fence.Generation, fence.CommandID)
	}

	// The exact fence: the very envelope the claim's digest names.
	envelope, err := read()
	if err != nil {
		t.Fatalf("the live claim's command: %v", err)
	}
	if runtimedomain.SHA256(envelope) != seed.envelopeDigest {
		t.Fatal("the envelope read back is not the one the claim was admitted under")
	}

	// Any other fence reads nothing.
	for name, other := range map[string]struct {
		executionID string
		generation  uint64
		commandID   string
	}{
		"another execution":  {fence.ExecutionID + "0", fence.Generation, fence.CommandID},
		"another generation": {fence.ExecutionID, fence.Generation + 1, fence.CommandID},
		"another command":    {fence.ExecutionID, fence.Generation, fence.CommandID + "-other"},
		"no command":         {fence.ExecutionID, fence.Generation, ""},
	} {
		got, err := claims.ReadClaimedCommandEnvelope(ctx, other.executionID, other.generation, other.commandID)
		if !errors.Is(err, ErrClaimedCommandNotFound) || got != nil {
			t.Fatalf("%s: read %d bytes, err %v; want ErrClaimedCommandNotFound", name, len(got), err)
		}
	}

	// A stopped run reads nothing; the same run running again reads it.
	setJob := func(assignments string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.execution_jobs SET `+assignments+`
WHERE execution_id = $1 AND generation = $2`, fence.ExecutionID, int64(fence.Generation)); err != nil {
			t.Fatalf("set %s: %v", assignments, err)
		}
	}
	for _, stopped := range []string{
		"desired_state = 'CANCELLED'",
		"desired_state = 'DRAINING'",
	} {
		setJob(stopped)
		if _, err := read(); !errors.Is(err, ErrClaimedCommandNotFound) {
			t.Fatalf("%s: err %v, want ErrClaimedCommandNotFound", stopped, err)
		}
		setJob("desired_state = 'RUNNING'")
		if _, err := read(); err != nil {
			t.Fatalf("running again after %s: %v", stopped, err)
		}
	}

	// A settling or settled run reads nothing.
	setJob("state = 'SETTLING'")
	if _, err := read(); !errors.Is(err, ErrClaimedCommandNotFound) {
		t.Fatalf("settling: err %v, want ErrClaimedCommandNotFound", err)
	}
	setJob("state = 'SUCCEEDED', settled_at = clock_timestamp()")
	if _, err := read(); !errors.Is(err, ErrClaimedCommandNotFound) {
		t.Fatalf("settled: err %v, want ErrClaimedCommandNotFound", err)
	}
}
