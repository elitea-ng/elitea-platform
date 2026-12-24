package rules_test

// Helpers of the rule evaluator integration tests: a real PostgreSQL built
// from the ledgered migration corpus (dbtest template, one database per
// test), a fixture registry and settable clock. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise. No test sleeps.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../infra/db/migrations/001_initial.sql"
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
		fmt.Fprintf(os.Stderr, "build rules template: %v\n", err)
		os.Exit(1)
	}
	template = name
	os.Exit(m.Run())
}

func newPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the rule evaluator integration tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_rules_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), dbSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = maxConns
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

// clock is a settable clock shared by the ingester and the evaluator.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock(at time.Time) *clock { return &clock{now: at} }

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

// The fixture derived types and detectors: registered only in the test
// registry, never in Builtin (each rule story registers its own types).
const (
	fixtureRunBurst   = "derived.test_run_burst"
	fixtureSource     = "derived.test_source"
	fixtureSpread     = "derived.test_membership_spread"
	detectorComponent = "test"
	detectorLow       = "pattern"
	detectorMedium    = "classifier"
	detectorHigh      = "validated"
)

func fixtureRegistry(t *testing.T) *securitysignal.Registry {
	t.Helper()
	r := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		if err := r.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range securitysignal.Builtin().Detectors() {
		if err := r.RegisterDetector(d.Component, d.Name, d.Confidence); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]securitysignal.Confidence{
		detectorLow: securitysignal.ConfidenceLow, detectorMedium: securitysignal.ConfidenceMedium, detectorHigh: securitysignal.ConfidenceHigh,
	} {
		if err := r.RegisterDetector(detectorComponent, name, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{fixtureRunBurst, fixtureSource, fixtureSpread} {
		if err := r.Register(securitysignal.Type{
			Name: name, Title: "Fixture derived type " + name,
			Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
			Severity:     []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityHigh}},
			NoCoalesce:   true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// runBurstRule counts distinct runs of one subject.
func runBurstRule(threshold int) rules.Rule {
	return rules.Rule{
		ID: fixtureRunBurst, Title: "Fixture: one subject in many runs",
		GroupBy: rules.GroupByUser,
		Types:   []string{"content.jailbreak", "content.prompt_injection"},
		Groups: func(e securitysignal.Entry) []rules.Group {
			k, ok := rules.BySubject(e)
			if !ok {
				return nil
			}
			return []rules.Group{{Key: k}}
		},
		Member: rules.MemberRun, Threshold: threshold, Window: time.Hour,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

// sourceRule counts distinct runs per provenance and per content digest.
func sourceRule(threshold int) rules.Rule {
	return rules.Rule{
		ID: fixtureSource, Title: "Fixture: one source in many runs",
		GroupBy: rules.GroupBySource,
		Types:   []string{"content.prompt_injection"},
		Groups: func(e securitysignal.Entry) []rules.Group {
			var out []rules.Group
			if k, ok := rules.ByProvenance(e); ok {
				out = append(out, rules.Group{Key: k})
			}
			if k, ok := rules.ByDigest(e); ok {
				out = append(out, rules.Group{Key: k})
			}
			return out
		},
		Member: rules.MemberRun, Threshold: threshold, Window: 24 * time.Hour,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

// replica is one Main replica: an ingester with its evaluator.
type replica struct {
	ing *securitysignal.Ingester
	ev  *rules.Evaluator
}

func newReplica(t *testing.T, set *rules.Set, c *clock, overrides rules.Overrides) replica {
	t.Helper()
	reg := fixtureRegistry(t)
	ev, err := rules.New(rules.Config{Rules: set, Registry: reg, Now: c.Now, Overrides: overrides})
	if err != nil {
		t.Fatal(err)
	}
	return replica{
		ing: securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Registry: reg, Now: c.Now, Counters: ev}),
		ev:  ev,
	}
}

func setOf(t *testing.T, rs ...rules.Rule) *rules.Set {
	t.Helper()
	s := rules.NewSet()
	for _, r := range rs {
		if err := s.Register(r); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// attack is a content signal of user 11 (the subject) in one run.
func attack(run string, detector string) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), ProjectID: objectids.ProjectIDFromTestNumber(7),
		Actor:       securitysignal.InputActor{Type: "user", UserID: 11, Role: "subject"},
		ExecutionID: run, Type: "content.jailbreak", Disposition: securitysignal.DispositionBlocked,
		Detector: &securitysignal.SignalDetector{Component: detectorComponent, Name: detector, Type: "classifier"},
	}
}

func ingest(t *testing.T, pool *pgxpool.Pool, r replica, in securitysignal.Input) securitysignal.Outcome {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, out, err := r.ing.IngestWithOutcome(ctx, tx, in)
	if err != nil {
		t.Fatalf("ingest %s: %v", in.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return out
}

// derived is one stored derived signal, decoded.
type derived struct {
	ProjectID int64
	Canonical securitysignal.Canonical
}

func derivedSignals(t *testing.T, pool *pgxpool.Pool, signalType string) []derived {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT project_id, canonical FROM elitea_runtime.security_signals WHERE signal_type = $1 ORDER BY id`, signalType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []derived
	for rows.Next() {
		var (
			d   derived
			raw []byte
		)
		if err := rows.Scan(&d.ProjectID, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &d.Canonical); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func counterRows(t *testing.T, pool *pgxpool.Pool, ruleID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signal_counters WHERE rule_id = $1`, ruleID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func surrogateOf(t *testing.T, pool *pgxpool.Pool, userID int64) string {
	t.Helper()
	var s string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		s, err = securitysignal.SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

// staticOverrides is an in-memory Overrides.
type staticOverrides map[string]rules.Override

func (s staticOverrides) RuleOverride(id string) (rules.Override, bool) {
	o, ok := s[id]
	return o, ok
}
