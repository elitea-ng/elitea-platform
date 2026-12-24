package response_test

// Helpers of the response engine integration tests (ADR-0058 E5.14a
// #2416, E5.14b #2676): a real PostgreSQL built from the ledgered migration
// corpus (dbtest template, one database per test), a settable clock, a
// fixture rule over access.authz_denied that groups by the person, and the
// ingester with the evaluator, so a derived signal is fired the way
// production fires it. Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise. No test sleeps.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../infra/db/migrations/001_initial.sql"
	// fixtureRule groups access.authz_denied by the person; three distinct
	// signals fire it.
	fixtureRule      = "derived.test_response_probe"
	fixtureThreshold = 3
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
		fmt.Fprintf(os.Stderr, "build responses template: %v\n", err)
		os.Exit(1)
	}
	template = name
	os.Exit(m.Run())
}

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the response engine integration tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_responses_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), dbSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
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
	return pool
}

// clock is a settable clock shared by the ingester, the evaluator and the
// engine.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fixture is one test's platform: the pool, the clock, the ingester with
// its evaluator, and the engine.
type fixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	clock  *clock
	ing    *securitysignal.Ingester
	ev     *rules.Evaluator
	engine *response.Engine
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := newPool(t)
	c := &clock{now: time.Now().UTC().Truncate(time.Second)}
	reg := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		if err := reg.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range securitysignal.Builtin().Detectors() {
		if err := reg.RegisterDetector(d.Component, d.Name, d.Confidence); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.RegisterDetector("test", "classifier", securitysignal.ConfidenceHigh); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(securitysignal.Type{
		Name: fixtureRule, Title: "Fixture: one person denied on many routes",
		Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
		Severity:     []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityHigh}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	set := rules.NewSet()
	if err := set.Register(rules.Rule{
		ID: fixtureRule, Title: "Fixture: one person denied on many routes",
		GroupBy: rules.GroupByPrincipal,
		Types:   []string{securitysignal.TypeAuthzDenied},
		Groups: func(e securitysignal.Entry) []rules.Group {
			k, ok := rules.BySubject(e)
			if !ok {
				return nil
			}
			return []rules.Group{{Key: k}}
		},
		Member: rules.MemberSignal, Threshold: fixtureThreshold, Window: time.Hour,
		MinConfidence: securitysignal.ConfidenceLow,
	}); err != nil {
		t.Fatal(err)
	}
	ev, err := rules.New(rules.Config{Rules: set, Registry: reg, Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Registry: reg, Now: c.Now, Counters: ev})
	audit, err := securityaudit.NewPostgresAppender("elitea-main/test")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := response.New(response.Config{DB: pool, Ingester: ing, Audit: audit, Rules: ev, Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, pool: pool, clock: c, ing: ing, ev: ev, engine: engine}
}

// user makes one account and answers its id.
func (f *fixture) user(email string) int64 {
	f.t.Helper()
	var id int64
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, NULL) RETURNING id`, email).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// bind stores the rule's response bindings (as the rules API does).
func (f *fixture) bind(responses string) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.security_signal_rules (rule_id, enabled, responses) VALUES ($1, true, $2::jsonb)
ON CONFLICT (rule_id) DO UPDATE SET responses = EXCLUDED.responses`, fixtureRule, responses); err != nil {
		f.t.Fatal(err)
	}
}

// denied ingests one access.authz_denied of userID with origin, and
// answers its event id.
func (f *fixture) denied(userID int64, origin, route string) string {
	f.t.Helper()
	in := securitysignal.Input{
		EventID: uuid.NewString(), Time: f.clock.Now(), ProjectID: objectids.ProjectIDFromTestNumber(7),
		Actor: securitysignal.InputActor{Type: "user", UserID: userID, Role: "subject"},
		Type:  securitysignal.TypeAuthzDenied, Disposition: securitysignal.DispositionRejected,
		API: route, Origin: origin,
		// A detector, so a client-origin signal is counted too (a fact with
		// none counts only from the server).
		Detector: &securitysignal.SignalDetector{Component: "test", Name: "classifier", Type: "classifier"},
	}
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.ing.Ingest(ctx, tx, in)
		return err
	}); err != nil {
		f.t.Fatalf("ingest: %v", err)
	}
	return in.EventID
}

// fire ingests threshold signals of userID with the given origins; the
// last one fires the rule.
func (f *fixture) fire(userID int64, origins ...string) {
	f.t.Helper()
	for i, origin := range origins {
		f.denied(userID, origin, fmt.Sprintf("/api/v2/route_%d", i))
		f.clock.Add(time.Second)
	}
}

// derivedIDs are the event ids of the fixture rule's derived signals.
func (f *fixture) derivedIDs() []string {
	f.t.Helper()
	return f.strings(`SELECT event_id::text FROM elitea_runtime.security_signals WHERE signal_type = $1 ORDER BY id`, fixtureRule)
}

func (f *fixture) strings(sql string, args ...any) []string {
	f.t.Helper()
	rows, err := f.pool.Query(context.Background(), sql, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// pass runs one engine pass.
func (f *fixture) pass() response.Result {
	f.t.Helper()
	res, err := f.engine.RunOnce(context.Background())
	if err != nil {
		f.t.Fatalf("engine pass: %v", err)
	}
	return res
}

// responses reads the stored responses.
func (f *fixture) responses() []response.View {
	f.t.Helper()
	views, err := response.List(context.Background(), f.pool, false, f.clock.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return views
}

// governanceRows counts the governance entries that name userID.
func (f *fixture) governanceRows(userID int64) int {
	return f.count(`SELECT count(*) FROM gateway.governance_config
	                 WHERE type = 'rate_limit' AND data->'scope'->'user_ids' @> to_jsonb(ARRAY[$1::bigint])`, userID)
}

// restrictionSignals counts the resource.user_restricted signals by
// disposition.
func (f *fixture) restrictionSignals(disposition string) int {
	return f.count(`SELECT count(*) FROM elitea_runtime.security_signals
	                 WHERE signal_type = 'resource.user_restricted' AND convert_from(canonical, 'UTF8')::jsonb->'signal'->>'disposition' = $1`,
		disposition)
}

// restrictionAudits counts the user.restriction audit events by action.
func (f *fixture) restrictionAudits(action string) int {
	return f.count(`SELECT count(*) FROM elitea_runtime.security_audit_outbox
	                 WHERE event_type = $1 AND event->'data'->>'action' = $2`, string(securityaudit.TypeUserRestriction), action)
}
