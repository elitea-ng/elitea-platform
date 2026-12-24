package securitysignal_test

// The report service against a real PostgreSQL (ADR-0058 E2.4a, #2360),
// through the production adapter (internal/securitysignal/reportsink) and
// Main's ingest: a reported signal reaches the ledger once, a refused batch
// writes nothing, and a missing key or an unreadable override set answers
// Unavailable. Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/reportsink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	report "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../../infra/db/migrations/001_initial.sql"
	reporter        = "elitea-subapp-callback"
	reportedProject = 61 // the number of the reported project, as GUID text below
	reportedUser    = 6101
)

var (
	template string
	dbSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		os.Exit(m.Run())
	}
	bootstrap, err := os.ReadFile(bootstrapSchema)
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
	name, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{Files: platformmigrations.Files, Seed: string(bootstrap)})
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build template: %v\n", err)
		os.Exit(1)
	}
	template = name
	os.Exit(m.Run())
}

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the report service integration tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_signal_report_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), dbSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = 8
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
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	for _, q := range []string{
		`INSERT INTO centry.project (id, name, owner_id) VALUES ('` + objectids.ProjectIDFromTestNumber(reportedProject).String() + `', 'reported', 1) ON CONFLICT DO NOTHING`,
		`INSERT INTO auth_core__user (id, email) VALUES (` + strconv.Itoa(reportedUser) + `, NULL) ON CONFLICT DO NOTHING`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return pool
}

// steppingClock moves past the longest window on every read, so each
// signal opens its own window and writes a ledger row.
func steppingClock() func() time.Time {
	var mu sync.Mutex
	at := time.Now()
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		at = at.Add(securitysignal.MaxWindow + time.Second)
		return at
	}
}

func newService(t *testing.T, pool *pgxpool.Pool, cfg securitysignal.IngesterConfig) *report.Server {
	t.Helper()
	if cfg.Now == nil {
		cfg.Now = steppingClock()
	}
	sink, err := reportsink.New(securitysignal.NewIngester(cfg), pool)
	if err != nil {
		t.Fatal(err)
	}
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + reporter})
	if err != nil {
		t.Fatal(err)
	}
	server, err := report.NewServer(report.Config{Ingester: sink, Clients: clients})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func asReporter() context.Context {
	certificate := &x509.Certificate{DNSNames: []string{reporter}}
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{certificate}}},
	}})
}

func authnFailed() *securityv1.ReportedSignalV1 {
	return &securityv1.ReportedSignalV1{
		EventId: uuid.NewString(), Type: "access.authn_failed", Disposition: "rejected",
		OccurredAtUnixMs: time.Now().Add(-time.Second).UnixMilli(), ProjectId: objectids.ProjectIDFromTestNumber(reportedProject).String(), ActorUserId: reportedUser,
		Labels: []string{"reason:peer_not_allowed"}, ClientKey: "203.0.113.9",
	}
}

func rows(t *testing.T, pool *pgxpool.Pool, eventIDs ...string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signals WHERE event_id = ANY($1::uuid[])`, eventIDs).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAReportedSignalReachesTheLedgerOnce(t *testing.T) {
	pool := newPool(t)
	server := newService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	signal := authnFailed()
	for range 2 {
		response, err := server.Report(asReporter(), &securityv1.ReportRequestV1{Signals: []*securityv1.ReportedSignalV1{signal}})
		if err != nil || response.GetAccepted() != 1 {
			t.Fatalf("report: %v %v", response, err)
		}
	}
	if got := rows(t, pool, signal.EventId); got != 1 {
		t.Fatalf("the same event id reported twice gave %d rows", got)
	}

	// From two goroutines at once: one row.
	signal = authnFailed()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, err := server.Report(asReporter(), &securityv1.ReportRequestV1{Signals: []*securityv1.ReportedSignalV1{signal}})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent report: %v", err)
		}
	}
	if got := rows(t, pool, signal.EventId); got != 1 {
		t.Fatalf("the same event id from two goroutines gave %d rows", got)
	}

	// What the row holds: the person as a surrogate (never the user id), the
	// clear client key (an access.* type), the reporter's project.
	var canonical []byte
	var clientKey *string
	if err := pool.QueryRow(context.Background(),
		`SELECT canonical, client_key FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, signal.EventId).
		Scan(&canonical, &clientKey); err != nil {
		t.Fatal(err)
	}
	var c securitysignal.Canonical
	if err := json.Unmarshal(canonical, &c); err != nil {
		t.Fatal(err)
	}
	if c.ProjectGUID != objectids.ProjectIDFromTestNumber(reportedProject).String() || c.Actor.ID == "" || c.Actor.ID == strconv.Itoa(reportedUser) {
		t.Fatalf("stored project %s actor %+v", c.ProjectGUID, c.Actor)
	}
	if clientKey == nil || *clientKey != "203.0.113.9" {
		t.Fatalf("stored client key %v", clientKey)
	}
}

// One refused signal refuses the batch: nothing of it is written.
func TestARefusedBatchWritesNothing(t *testing.T) {
	pool := newPool(t)
	server := newService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	good, unknown := authnFailed(), authnFailed()
	unknown.ProjectId = objectids.ProjectIDFromTestNumber(999_999).String()
	_, err := server.Report(asReporter(), &securityv1.ReportRequestV1{Signals: []*securityv1.ReportedSignalV1{good, unknown}})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("an unknown project: %v, want InvalidArgument", err)
	}
	if got := rows(t, pool, good.EventId, unknown.EventId); got != 0 {
		t.Fatalf("a refused batch wrote %d rows", got)
	}
	var total int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signals`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("the ledger holds %d rows after a refused batch", total)
	}
	// The same good signal alone is then stored.
	if _, err := server.Report(asReporter(), &securityv1.ReportRequestV1{Signals: []*securityv1.ReportedSignalV1{good}}); err != nil {
		t.Fatal(err)
	}
	if got := rows(t, pool, good.EventId); got != 1 {
		t.Fatalf("the good signal alone gave %d rows", got)
	}
}

type unreadableOverrides struct{}

func (unreadableOverrides) SeverityOverride(context.Context, pgx.Tx, objectids.ProjectID, string, securitysignal.Disposition, string) (securitysignal.Severity, bool, error) {
	return "", false, securitysignal.ErrSeverityOverridesUnavailable
}

// A missing deployment key, and overrides that were never read, answer
// Unavailable (the reporter retries) and write nothing.
func TestUnavailableWritesNothing(t *testing.T) {
	pool := newPool(t)
	for name, cfg := range map[string]securitysignal.IngesterConfig{
		"no key":               {},
		"unreadable overrides": {Keys: signaltest.Keys(), Overrides: unreadableOverrides{}},
	} {
		server := newService(t, pool, cfg)
		signal := authnFailed()
		_, err := server.Report(asReporter(), &securityv1.ReportRequestV1{Signals: []*securityv1.ReportedSignalV1{signal, authnFailed()}})
		if status.Code(err) != codes.Unavailable {
			t.Fatalf("%s: %v, want Unavailable", name, err)
		}
		if got := rows(t, pool, signal.EventId); got != 0 {
			t.Fatalf("%s: wrote %d rows", name, got)
		}
	}
}

// A type other than access.* never stores a clear client key: the service
// refuses one before ingest.
func TestNonAccessTypeStoresNoClientKey(t *testing.T) {
	pool := newPool(t)
	server := newService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	host := &securityv1.ReportedSignalV1{
		EventId: uuid.NewString(), Type: "egress.host_refused", Disposition: "blocked",
		OccurredAtUnixMs: time.Now().UnixMilli(), Labels: []string{"reason:not_allowlisted"},
	}
	if _, err := server.Report(asReporter(), &securityv1.ReportRequestV1{Signals: []*securityv1.ReportedSignalV1{host}}); err != nil {
		t.Fatal(err)
	}
	var clientKey *string
	var project int64
	if err := pool.QueryRow(context.Background(),
		`SELECT client_key, project_id FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, host.EventId).
		Scan(&clientKey, &project); err != nil {
		t.Fatal(err)
	}
	if clientKey != nil || project != 0 {
		t.Fatalf("stored client key %v project %d", clientKey, project)
	}
}
