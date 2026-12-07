package telemetry_test

// The CSP report route against a real PostgreSQL (ADR-0058 E9.9a): a flood
// from one client key through the route, the request-path buffer (the
// pre-authentication aggregation of E0.6b) and ingest (the ledger row caps
// and the coalescing window), on one fake clock; and planted markers in the
// page address, the referrer, the sample and the original policy, searched
// for in every stored column. Runs when ELITEA_TEST_DATABASE_URL is set;
// skips otherwise. No test sleeps.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/cspreport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	cspDatabaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	cspBootstrapSchema = "../../../infra/db/migrations/001_initial.sql"
)

var (
	cspTemplateOnce sync.Once
	cspTemplate     string
	cspTemplateErr  error
	cspDBSeq        atomic.Uint64
)

func cspPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(cspDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the CSP route integration tests", cspDatabaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	cspTemplateOnce.Do(func() {
		bootstrap, err := os.ReadFile(cspBootstrapSchema)
		if err != nil {
			cspTemplateErr = err
			return
		}
		buildCtx, buildCancel := dbtest.BuildContext(context.Background())
		defer buildCancel()
		cspTemplate, cspTemplateErr = dbtest.EnsureTemplate(buildCtx, adminPool, dbtest.Spec{Files: platformmigrations.Files, Seed: string(bootstrap)})
	})
	if cspTemplateErr != nil {
		t.Fatalf("build the template: %v", cspTemplateErr)
	}
	name := fmt.Sprintf("elitea_csp_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), cspDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, cspTemplate, name); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 2*time.Minute)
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

// cspClock is the one clock of the route, the buffer and ingest.
type cspClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *cspClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *cspClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

// cspRig is the route over a real buffer and ingester.
type cspRig struct {
	pool   *pgxpool.Pool
	clock  *cspClock
	buffer *securitysignal.Buffer
	route  *telemetry.CSPHandler
}

func newCSPRig(t *testing.T, caps securitysignal.RowCaps, clientKey string) *cspRig {
	t.Helper()
	pool := cspPool(t)
	clock := &cspClock{now: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Now: clock.Now, RowCaps: caps})
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{
		Ingester: ing, DB: pool, Now: clock.Now,
		// No tick: the test drains with Shutdown.
		Ticker: func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} },
	})
	if err != nil {
		t.Fatal(err)
	}
	route := telemetry.NewCSP(telemetry.CSPConfig{
		Signals: buffer, Now: clock.Now,
		ClientKey: func(*http.Request) (string, bool) { return clientKey, true },
	})
	return &cspRig{pool: pool, clock: clock, buffer: buffer, route: route}
}

func (r *cspRig) drain(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := r.buffer.Shutdown(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
}

func (r *cspRig) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = $1`, cspreport.Type).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Acceptance: a flood of 10 000 reports from one client key writes at most
// the configured row cap.
func TestAFloodOfReportsFromOneClientKeyStaysInsideTheRowCap(t *testing.T) {
	const n, capN = 10000, 3
	rig := newCSPRig(t, securitysignal.RowCaps{PerKey: capN, PerPrefix: 1000}, "203.0.113.7")
	start := rig.clock.Now()
	for i := range n {
		// 10 000 reports in one minute, each naming another blocked host:
		// equal or not, one client key stays inside its caps.
		rig.clock.Set(start.Add(time.Duration(i) * 6 * time.Millisecond))
		body := legacyBody("script-src", fmt.Sprintf("https://cdn%d.example.com/a.js", i%4), "enforce")
		postCSP(t, rig.route, "application/csp-report", strings.NewReader(body))
	}
	rig.drain(t)
	rows := rig.rows(t)
	if rows == 0 || rows > capN {
		t.Fatalf("%d ledger rows for one client key, want 1..%d", rows, capN)
	}
	s := rig.route.Stats()
	capped := s.Refused[telemetry.CSPRefuseRouteCap] + s.Refused[telemetry.CSPRefuseKeyCap]
	if s.Accepted+capped != n {
		t.Fatalf("accepted %d and capped %d of %d reports", s.Accepted, capped, n)
	}
}

// Acceptance: no page address, referrer or script sample appears in any
// stored field or label.
func TestNoPageAddressReferrerOrSampleIsStored(t *testing.T) {
	rig := newCSPRig(t, securitysignal.RowCaps{}, "198.51.100.9")
	postCSP(t, rig.route, "application/csp-report",
		strings.NewReader(legacyBody("script-src", "https://cdn.example.com/a.js?u="+pageMarker, "enforce")))
	rig.clock.Set(rig.clock.Now().Add(2 * time.Minute))
	postCSP(t, rig.route, "application/reports+json",
		strings.NewReader(reportingBody("img-src", "https://img.example.com/p.png?u="+pageMarker, "report")))
	rig.drain(t)
	if got := rig.rows(t); got != 2 {
		t.Fatalf("%d ledger rows, want 2", got)
	}
	rows, err := rig.pool.Query(context.Background(),
		`SELECT row_to_json(s)::text || convert_from(s.canonical, 'UTF8') FROM elitea_runtime.security_signals s WHERE signal_type = $1`, cspreport.Type)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range stored {
		for _, m := range []string{pageMarker, referrerMarker, sampleMarker, policyMarker, "u="} {
			if strings.Contains(row, m) {
				t.Fatalf("a stored signal holds %q: %s", m, row)
			}
		}
	}
	var labels []string
	if err := rig.pool.QueryRow(context.Background(), `
SELECT coalesce(array_agg(l ORDER BY l), '{}')
  FROM elitea_runtime.security_signals s,
       jsonb_array_elements_text(convert_from(s.canonical, 'UTF8')::jsonb->'signal'->'labels') l
 WHERE s.signal_type = $1`, cspreport.Type).Scan(&labels); err != nil {
		t.Fatal(err)
	}
	want := []string{"blocked_host:cdn.example.com", "blocked_host:img.example.com", "directive:img-src", "directive:script-src"}
	if strings.Join(labels, ",") != strings.Join(want, ",") {
		t.Fatalf("labels %v, want %v", labels, want)
	}
}
