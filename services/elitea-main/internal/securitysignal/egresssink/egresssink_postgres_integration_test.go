package egresssink_test

// The egress proxy's ReportSignals against a real PostgreSQL (ADR-0058
// E3.6, #2376), through the production adapter and Main's ingest: a signal
// with a run lands in its project's partition with the host and the count,
// a run-less one in the platform partition with its client key digest, and
// a redelivered batch stores nothing twice. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"os"
	"slices"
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

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/egressaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/egresssink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/egressaudit"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../infra/db/migrations/001_initial.sql"
	proxyIdentity   = "elitea-egress-proxy"
	egressProject   = 62
	// egressProjectGUID is the GUID of that project, as the proxy and the ledger write it.
	egressProjectGUID = "00000000-0000-0000-0000-000000000062"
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
		t.Skipf("set %s to run the egress signal integration tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_egress_signals_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), dbSeq.Add(1))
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
	q := `INSERT INTO centry.project (id, name, owner_id) VALUES (` + strconv.Itoa(egressProject) + `, 'egress', 1) ON CONFLICT DO NOTHING`
	if _, err := pool.Exec(ctx, q); err != nil {
		t.Fatalf("%s: %v", q, err)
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

type noSummaries struct{}

func (noSummaries) Report(context.Context, app.Report) error { return nil }

func newService(t *testing.T, pool *pgxpool.Pool, cfg securitysignal.IngesterConfig) *egressaudit.Server {
	t.Helper()
	if cfg.Now == nil {
		cfg.Now = steppingClock()
	}
	sink, err := egresssink.New(securitysignal.NewIngester(cfg), pool)
	if err != nil {
		t.Fatal(err)
	}
	server, err := egressaudit.NewServer(noSummaries{}, []string{"dns:" + proxyIdentity})
	if err != nil {
		t.Fatal(err)
	}
	return server.WithSignals(sink)
}

func asProxy() context.Context {
	certificate := &x509.Certificate{DNSNames: []string{proxyIdentity}}
	return peer.NewContext(context.Background(), &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{certificate}}},
	}})
}

func stored(t *testing.T, pool *pgxpool.Pool, eventID string) (securitysignal.Canonical, int) {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT canonical FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, eventID)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	var c securitysignal.Canonical
	if len(all) > 0 {
		if err := json.Unmarshal(all[0], &c); err != nil {
			t.Fatal(err)
		}
	}
	return c, len(all)
}

func TestEgressSignalsReachTheLedgerOnce(t *testing.T) {
	pool := newPool(t)
	server := newService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	first := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	refused := &runtimev1.EgressSignalV1{
		EventId: uuid.NewString(), Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED,
		Reason: "host-not-allowed", Host: "evil.example", Port: 443, ExecutionId: "exec-egress-1", ProjectId: egressProjectGUID,
		Count: 1000, FirstSeenUnixMs: first.UnixMilli(), LastSeenUnixMs: first.Add(30 * time.Second).UnixMilli(),
	}
	tokenless := &runtimev1.EgressSignalV1{
		EventId: uuid.NewString(), Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID,
		Reason: "token-expired", Host: "example.com", ClientKey: "203.0.113.9",
		Count: 1, FirstSeenUnixMs: first.UnixMilli(), LastSeenUnixMs: first.UnixMilli(),
	}
	request := &runtimev1.ReportSignalsRequestV1{ReplicaId: "elitea-egress-proxy-a", Signals: []*runtimev1.EgressSignalV1{refused, tokenless}}
	// Delivered twice (a retry after a lost answer): one row each.
	for range 2 {
		response, err := server.ReportSignals(asProxy(), request)
		if err != nil || response.GetAccepted() != 2 || response.GetRefused() != 0 {
			t.Fatalf("report: %v %v", response, err)
		}
	}

	c, n := stored(t, pool, refused.EventId)
	if n != 1 {
		t.Fatalf("the host refusal gave %d rows", n)
	}
	if c.ProjectGUID != egressProjectGUID || c.Partition != egressProjectGUID || c.Signal.Type != "egress.host_refused" ||
		c.Signal.Disposition != securitysignal.DispositionBlocked || c.Signal.Count != 1000 ||
		c.Signal.Provenance == nil || c.Signal.Provenance.Kind != securitysignal.ProvenanceKindEgress ||
		c.Signal.Provenance.URLHost != "evil.example:443" || !slices.Contains(c.Signal.Labels, "reason:host-not-allowed") ||
		c.Correlation == nil || c.Correlation.CorrelationID != "exec-egress-1" || c.ClientKeyDigest != "" {
		t.Fatalf("host refusal row: %+v signal %+v", c, c.Signal)
	}

	c, n = stored(t, pool, tokenless.EventId)
	if n != 1 {
		t.Fatalf("the token refusal gave %d rows", n)
	}
	if c.ProjectGUID != securitysignal.PlatformPartition || c.Partition != securitysignal.PlatformPartition || c.Signal.Type != "egress.token_invalid" ||
		c.Signal.Severity != securitysignal.SeverityHigh || c.Signal.Disposition != securitysignal.DispositionRejected ||
		c.ClientKeyDigest == "" || c.Correlation != nil && c.Correlation.CorrelationID != "" {
		t.Fatalf("token refusal row: %+v signal %+v", c, c.Signal)
	}
}

// Without the deployment key nothing is offered and the proxy is told to
// retry.
func TestEgressSignalsWithoutTheKeyAreUnavailable(t *testing.T) {
	pool := newPool(t)
	server := newService(t, pool, securitysignal.IngesterConfig{})
	request := &runtimev1.ReportSignalsRequestV1{ReplicaId: "elitea-egress-proxy-a", Signals: []*runtimev1.EgressSignalV1{{
		EventId: uuid.NewString(), Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID,
		Reason: "token-missing", ClientKey: "203.0.113.9", Count: 1,
		FirstSeenUnixMs: time.Now().UnixMilli(), LastSeenUnixMs: time.Now().UnixMilli(),
	}}}
	if _, err := server.ReportSignals(asProxy(), request); status.Code(err) != codes.Unavailable {
		t.Fatalf("no key: %v, want Unavailable", err)
	}
}
