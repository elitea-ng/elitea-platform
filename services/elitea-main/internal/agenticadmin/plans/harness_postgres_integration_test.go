package plans_test

// The harness of the plan store's tests: a PostgreSQL built from the migration
// corpus (ELITEA_TEST_DATABASE_URL; the tests skip without it), the real
// resolver and the real grant reader, the real step runner, and a test-only
// step kind. The kind is registered here and nowhere else: no write tool
// exists yet, so no step kind ships with this story.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/jackc/pgx/v5"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../infra/db/migrations/001_initial.sql"
	budgetRoute     = "/api/v2/console/gateway/budget-alerts"
	removeRoute     = "/api/v2/console/gateway/platform_models/{configID}"
	providerRoute   = "/api/v2/console/gateway/providers"
	stepKind        = "test_effect"
	targetName      = "Team Blue"
	testTool        = "plan_test_tool"
	clientID        = "test.plan.client"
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
	ctx, cancel := dbtest.BuildContext(context.Background())
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open admin pool: %v\n", err)
		cancel()
		os.Exit(1)
	}
	name, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build the plan template: %v\n", err)
		os.Exit(1)
	}
	template = name
	os.Exit(m.Run())
}

func newPool(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the plan store tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	name := fmt.Sprintf("elitea_plans_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), dbSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		dropPool, err := pgxpool.New(dropCtx, databaseURL)
		if err != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return open(t, databaseURL, name), name
}

func open(t *testing.T, databaseURL, name string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	config.MaxConns = 24
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

/* ── recorders ──────────────────────────────────────────────────────────── */

type auditLog struct {
	mu     sync.Mutex
	events []audit.Event
}

func (a *auditLog) Record(ctx context.Context, e audit.Event) { _ = a.RecordChecked(ctx, e) }

func (a *auditLog) RecordChecked(_ context.Context, e audit.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
	return nil
}

func (a *auditLog) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, _ := json.Marshal(a.events)
	return string(raw)
}

func (a *auditLog) withPlan(id string) []audit.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []audit.Event
	for _, e := range a.events {
		if e.PlanID == id {
			out = append(out, e)
		}
	}
	return out
}

type signalLog struct {
	mu       sync.Mutex
	refusals []accesssignal.Refusal
}

func (s *signalLog) emit(_ context.Context, r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, r)
}

func (s *signalLog) count(kind accesssignal.Kind) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.refusals {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

func (s *signalLog) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, _ := json.Marshal(s.refusals)
	return string(raw)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

/* ── the harness ────────────────────────────────────────────────────────── */

type harness struct {
	t       *testing.T
	pool    *pgxpool.Pool
	url     string
	dbName  string
	audit   *auditLog
	signals *signalLog
	logs    *syncBuffer

	settingsMu sync.Mutex
	settings   agenticadmin.State

	// elevated is whether the person holds an active elevation in any session.
	elevated atomic.Bool

	// hooks run inside the test step, by the label of its input.
	hookMu sync.Mutex
	hooks  map[string]func(ctx context.Context) error

	// slots seals the staged secrets; stored is what a step gave to its setting.
	slots  *slots.Vault
	storMu sync.Mutex
	stored map[string]string

	svc *plans.Service
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	pool, name := newPool(t)
	h := &harness{
		t: t, pool: pool, dbName: name, audit: &auditLog{}, signals: &signalLog{}, logs: &syncBuffer{},
		hooks: map[string]func(context.Context) error{}, slots: slotVault(t, 1), stored: map[string]string{},
		settings: agenticadmin.State{
			Enabled: true, WritesEnabled: true, AssistantEnabled: true,
			RateLimits:       agenticadmin.RateLimits{PlansPerHour: 30, AppliesPerHour: 10, ReadsPerHour: 600},
			PendingPerPerson: 20, PendingPerDeployment: 500,
		},
	}
	h.url = testpg.DSN(os.Getenv(databaseURLEnv))
	for _, ddl := range []string{
		`CREATE TABLE public.test_plan_effects (id bigserial PRIMARY KEY, label text NOT NULL)`,
		`CREATE TABLE public.test_plan_world (key text PRIMARY KEY, value text NOT NULL)`,
	} {
		h.exec(ddl)
	}
	h.svc = h.service(pool)
	return h
}

// service builds a server over a pool: a second one over a second pool is a
// second server.
func (h *harness) service(pool *pgxpool.Pool) *plans.Service {
	h.t.Helper()
	return h.serviceKeyed(pool, []byte("a-fingerprint-key-that-every-server-shares"))
}

// serviceKeyed is a server whose plan fingerprints are keyed by key.
func (h *harness) serviceKeyed(pool *pgxpool.Pool, key []byte) *plans.Service {
	h.t.Helper()
	runner := steprunner.New(steprunner.Config{
		Resolver: legacyrbac.NewPostgresResolver(pool), Audit: h.audit,
		Elevation:    func(context.Context, objectids.UserID, time.Time) (bool, error) { return h.elevated.Load(), nil },
		ReadsPerHour: func(context.Context) int { return 600 },
		Signal:       h.signals.emit,
	})
	kinds, err := plans.NewKinds(h.kind(), h.slotKind(true), h.slotKind(false))
	if err != nil {
		h.t.Fatal(err)
	}
	svc, err := plans.NewService(plans.Config{
		Pool: pool, Resolver: legacyrbac.NewPostgresResolver(pool), Grants: plans.PostgresGrants{Pool: pool, ConsoleAssistantOn: func(ctx context.Context) bool {
			state := h.state(ctx)
			return state.Enabled && state.AssistantEnabled && !state.ForcedOff
		}},
		Runner: runner, Kinds: kinds, Settings: h.state, Signal: h.signals.emit,
		Log:        slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		ConsoleURL: func(id string) string { return "https://console.test/console/plans/" + id },
		LeaseTTL:   2 * time.Second, FingerprintKey: key, Slots: h.slots,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return svc
}

func (h *harness) secondServer() *plans.Service {
	h.t.Helper()
	return h.service(open(h.t, h.url, h.dbName))
}

func (h *harness) state(context.Context) agenticadmin.State {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	return h.settings
}

func (h *harness) set(change func(*agenticadmin.State)) {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()
	change(&h.settings)
}

func (h *harness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), sql, args...); err != nil {
		h.t.Fatalf("%s: %v", sql, err)
	}
}

func (h *harness) scalar(sql string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		h.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (h *harness) text(sql string, args ...any) string {
	h.t.Helper()
	var s *string
	if err := h.pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		h.t.Fatalf("%s: %v", sql, err)
	}
	if s == nil {
		return ""
	}
	return *s
}

// hook sets what a step of the label does when it runs.
func (h *harness) hook(label string, fn func(ctx context.Context) error) {
	h.hookMu.Lock()
	defer h.hookMu.Unlock()
	h.hooks[label] = fn
}

func (h *harness) hookOf(label string) func(context.Context) error {
	h.hookMu.Lock()
	defer h.hookMu.Unlock()
	return h.hooks[label]
}

type stepInput struct {
	Label string `json:"label"`
	// Watch is the key of the world the step rests on.
	Watch string `json:"watch,omitempty"`
	// After is a hook point: "effect" runs the hook after the effect committed.
	Secret string `json:"secret,omitempty"`
}

// kind is the test-only step kind: it writes one row into test_plan_effects, so
// that a count of rows is a count of runs.
func (h *harness) kind() plans.Kind {
	return plans.Kind{
		Name: stepKind,
		State: func(ctx context.Context, params json.RawMessage) (string, error) {
			var in stepInput
			if err := json.Unmarshal(params, &in); err != nil {
				return "", err
			}
			if fn := h.hookOf(in.Label + ":state"); fn != nil {
				if err := fn(ctx); err != nil {
					return "", err
				}
			}
			var value *string
			err := h.pool.QueryRow(ctx, `SELECT value FROM public.test_plan_world WHERE key = $1`, in.Watch).Scan(&value)
			if err != nil && err != pgx.ErrNoRows {
				return "", err
			}
			if value == nil {
				return "absent", nil
			}
			return *value, nil
		},
		Run: func(ctx context.Context, _ steprunner.Facts, params json.RawMessage) (plans.StepResult, error) {
			var in stepInput
			if err := json.Unmarshal(params, &in); err != nil {
				return plans.StepResult{}, err
			}
			if fn := h.hookOf(in.Label + ":before"); fn != nil {
				if err := fn(ctx); err != nil {
					return plans.StepResult{}, err
				}
			}
			if _, err := h.pool.Exec(context.WithoutCancel(ctx), `INSERT INTO public.test_plan_effects (label) VALUES ($1)`, in.Label); err != nil {
				return plans.StepResult{}, err
			}
			if fn := h.hookOf(in.Label + ":after"); fn != nil {
				if err := fn(ctx); err != nil {
					return plans.StepResult{}, err
				}
			}
			return plans.StepResult{ID: "made-" + in.Label}, nil
		},
	}
}

func (h *harness) effects(label string) int {
	return h.scalar(`SELECT count(*) FROM public.test_plan_effects WHERE label = $1`, label)
}

/* ── people ─────────────────────────────────────────────────────────────── */

type person struct {
	steprunner.Person
	session string
}

// newPerson seeds an account holding the roles, and an mcp session that holds
// the read and write scopes of the budget area.
func (h *harness) newPerson(roles ...string) person {
	h.t.Helper()
	var id objectids.UserID
	email := fmt.Sprintf("plan-%d@autotest.local", dbSeq.Add(1))
	if err := h.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Plan test') RETURNING id`, email).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	for _, role := range roles {
		h.exec(`INSERT INTO public.auth_core__user_role (user_id, role_id)
		        SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, id, role)
	}
	return h.sessionFor(id, email, clientID)
}

func (h *harness) sessionFor(id objectids.UserID, email, client string) person {
	h.t.Helper()
	row, ok := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	if !ok {
		h.t.Fatal("the budget alert permission has no row")
	}
	scopes := []string{adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite)}
	var anchor objectids.TokenID
	if err := h.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__token (uuid, expires, user_id, name) VALUES (NULL, NULL, $1, 'native:test') RETURNING id`, id).Scan(&anchor); err != nil {
		h.t.Fatal(err)
	}
	var session string
	if err := h.pool.QueryRow(context.Background(), `
		INSERT INTO elitea_auth.native_sessions
		    (user_id, token_id, client_id, device_name, platform, idle_timeout_seconds, expires_at, resource, scopes)
		VALUES ($1, $2, $3, 'Agent', 'macos', 28800, now() + interval '1 day', 'https://platform.test/mcp/console', $4) RETURNING id::text`,
		id, anchor, client, scopes).Scan(&session); err != nil {
		h.t.Fatal(err)
	}
	return person{session: session, Person: steprunner.Person{
		UserID: id, Email: email, Kind: auth.CredentialKindMCP, TokenID: anchor.String(), ClientID: client, Scopes: scopes,
	}}
}

func (h *harness) entry(method, pattern string) adminaccess.Action {
	h.t.Helper()
	entry, ok := adminaccess.ActionTable().Lookup(method, pattern, "")
	if !ok {
		h.t.Fatalf("no action %s %s", method, pattern)
	}
	return entry
}

/* ── plans ──────────────────────────────────────────────────────────────── */

type stepSpec struct {
	label, watch string
	dangerous    bool
	critical     bool
}

func (h *harness) spec(s stepSpec) plans.StepSpec {
	h.t.Helper()
	entry := h.entry(http.MethodPut, budgetRoute)
	if s.dangerous {
		entry = h.entry(http.MethodDelete, removeRoute)
	}
	if s.critical {
		entry = h.entry(http.MethodPost, providerRoute)
	}
	params, _ := json.Marshal(stepInput{Label: s.label, Watch: s.watch})
	return plans.StepSpec{Kind: stepKind, Entries: []adminaccess.Action{entry}, Params: params, Summary: "Test step " + s.label}
}

// make stores a plan of the steps for the person.
func (h *harness) make(p person, labels ...string) plans.Plan {
	h.t.Helper()
	return h.makeOn(h.svc, p, labels...)
}

func (h *harness) makeOn(svc *plans.Service, p person, labels ...string) plans.Plan {
	h.t.Helper()
	steps := make([]stepSpec, len(labels))
	for i, label := range labels {
		steps[i] = stepSpec{label: label}
	}
	plan, _, err := svc.Create(context.Background(), h.newPlan(p, steps...))
	if err != nil {
		h.t.Fatalf("create the plan: %v", err)
	}
	return plan
}

func (h *harness) newPlan(p person, steps ...stepSpec) plans.NewPlan {
	h.t.Helper()
	specs := make([]plans.StepSpec, len(steps))
	input := ""
	for i, s := range steps {
		specs[i] = h.spec(s)
		input += s.label + "|" + s.watch + ";"
	}
	raw, _ := json.Marshal(map[string]string{"steps": input})
	return plans.NewPlan{Person: p.Person, Tool: testTool, Input: raw, Summary: "A test plan", Steps: specs, Target: plans.Target{Name: targetName}}
}

func (h *harness) apply(p person, id string) (plans.Plan, error) {
	return h.applyOn(h.svc, p, id)
}

func (h *harness) applyOn(svc *plans.Service, p person, id string) (plans.Plan, error) {
	return svc.Apply(context.Background(), plans.ApplyInput{Person: p.Person, PlanID: id})
}

func (h *harness) state0(id string) string {
	return h.text(`SELECT state FROM elitea_auth.admin_plans WHERE id = $1`, id)
}

// endLease makes the lease of a plan run out, as when its server died.
func (h *harness) endLease(id string) {
	h.t.Helper()
	h.exec(`UPDATE elitea_auth.admin_plans SET lease_until = now() - interval '1 second' WHERE id = $1`, id)
}

// crash runs fn and reports whether it panicked: a server that died at that
// point. No cleanup that writes to the database runs after a panic.
func crash(fn func()) (died bool) {
	defer func() {
		if recover() != nil {
			died = true
		}
	}()
	fn()
	return false
}
