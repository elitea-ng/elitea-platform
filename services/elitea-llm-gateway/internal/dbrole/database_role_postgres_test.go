// Package dbrole holds no production code. Its test runs the gateway's own
// database stores connected as the gateway's narrow role (issue 2966, shared
// migration 0377 elitea_runtime.grant_gateway_role), and checks the grant
// list against the SQL the gateway's sources hold.
package dbrole

// database_role_postgres_test.go proves three things against a REAL
// PostgreSQL with the SHIPPED schema (services/elitea-main's legacy-era
// schema and every shared migration):
//
//  1. The grant list covers the gateway's SQL. Every schema-qualified table a
//     non-test Go file of this module names in SQL gets the right each
//     statement needs (SELECT for FROM/JOIN, INSERT, UPDATE, DELETE). A new
//     query on a new table, or a new write on a read-only one, fails here, so
//     the missing grant fails CI and not production.
//  2. The gateway's stores work as that role: the budget snapshot, a healthy
//     and an outage delta with the usage ledger row, the outage recovery
//     sweep, the request log and its prune, the governance load, the agent
//     lookup, the metered ledger probe, the signal failure flush and a
//     tenant's configuration read.
//  3. The role reaches nothing else: auth_core__user, the project vault
//     (centry.secrets_key, centry.secrets_data: no privilege at all, the
//     coordinator decision on #2966) and every other centry table.
//
// It runs only when ELITEA_TEST_DATABASE_URL names a role that may CREATE
// ROLE and CREATE DATABASE. With ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST set
// (CI), a missing database fails it.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

const (
	databaseURLEnv     = "ELITEA_TEST_DATABASE_URL"
	requirePostgresEnv = "ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST"
	// The module root and elitea-main's schema sources, from this package.
	moduleRoot       = "../.."
	initialSchema    = "../../../elitea-main/internal/infra/db/migrations/001_initial.sql"
	sharedMigrations = "../../../elitea-main/migrations/shared"
	rolePassword     = "gateway-role-test-only"
	insufficientPriv = "42501"
)

// tableReference matches a schema-qualified table after the keyword that
// decides the right it needs. The gateway always qualifies its tables; the
// tenant configuration table is named through %q and checked separately.
var tableReference = regexp.MustCompile(`(?i)\b(FROM|JOIN|INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s+((?:gateway|elitea_runtime|centry|public)\.[a-z_][a-z0-9_]*)`)

// sqlLiteral matches a Go raw string literal, where the gateway keeps its SQL.
var sqlLiteral = regexp.MustCompile("`[^`]*`")

// requiredRights reads every non-test Go source of the module and returns,
// for each table its SQL names, the rights the statements need.
func requiredRights(t *testing.T) map[string][]string {
	t.Helper()
	need := map[string][]string{}
	add := func(table, right string) {
		if !slices.Contains(need[table], right) {
			need[table] = append(need[table], right)
		}
	}
	scanned := 0
	err := filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || name == "vendor" || (strings.HasPrefix(name, ".") && path != moduleRoot) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		for _, literal := range sqlLiteral.FindAllString(string(source), -1) {
			for _, m := range tableReference.FindAllStringSubmatch(literal, -1) {
				keyword := strings.ToUpper(strings.Join(strings.Fields(m[1]), " "))
				switch keyword {
				case "FROM", "JOIN":
					add(m[2], "SELECT")
				case "INSERT INTO":
					add(m[2], "INSERT")
				case "UPDATE":
					// An UPDATE ... WHERE reads the row too.
					add(m[2], "UPDATE")
					add(m[2], "SELECT")
				case "DELETE FROM":
					add(m[2], "DELETE")
					add(m[2], "SELECT")
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A walk that finds nothing proves nothing.
	if scanned < 100 || len(need) < 10 {
		t.Fatalf("scanned %d Go files and found %d tables; the scan did not reach the gateway's SQL", scanned, len(need))
	}
	return need
}

// The tables the scan must find: if one disappears from the scan, the
// regexp has gone blind, not the gateway lean.
var mustScan = []string{
	"gateway.project_budget", "gateway.llm_budget_accumulators", "gateway.llm_usage_events",
	"gateway.llm_request_logs", "gateway.governance_config", "elitea_runtime.agent_execution_jobs",
}

// neverGranted are tables the gateway's sources may still name and that the
// gateway role is NEVER granted. The project vault: the gateway takes every
// provider secret from elitea-main (#2974, PR #3516 deletes the vault read),
// and the coordinator decision on #2966 forbids the grant whatever the
// sources say. A gateway still reading them fails its keyed calls as this
// role, which is why the docs require #2974 before the role is set.
var neverGranted = []string{"centry.secrets_key", "centry.secrets_data"}

// grantedRights is requiredRights without neverGranted.
func grantedRights(t *testing.T) map[string][]string {
	t.Helper()
	need := requiredRights(t)
	for _, table := range neverGranted {
		delete(need, table)
	}
	return need
}

func TestTheScanFindsTheGatewaySQL(t *testing.T) {
	need := requiredRights(t)
	for _, table := range mustScan {
		if _, ok := need[table]; !ok {
			t.Errorf("the scan did not find %s; the table regexp no longer matches the gateway's SQL", table)
		}
	}
	for table := range need {
		if slices.Contains(neverGranted, table) {
			continue
		}
		if strings.HasPrefix(table, "centry.") || strings.HasPrefix(table, "public.") {
			t.Errorf("the gateway's SQL names %s: the gateway role is granted nothing in centry or public (issue 2966)", table)
		}
	}
}

type gatewayDatabase struct {
	admin, owner, gateway *pgxpool.Pool
	gatewayRole           string
}

func skipOrFail(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv(requirePostgresEnv) != "" {
		t.Fatalf(requirePostgresEnv+" is set, so this Postgres test may not skip: "+format, args...)
	}
	t.Skipf(format, args...)
}

func newGatewayDatabase(t *testing.T) gatewayDatabase {
	t.Helper()
	base := os.Getenv(databaseURLEnv)
	if base == "" {
		skipOrFail(t, "set %s to run the gateway database role test", databaseURLEnv)
	}
	initial, err := os.ReadFile(initialSchema)
	if err != nil {
		skipOrFail(t, "cannot read %s: %v", initialSchema, err)
	}
	names, err := fs.Glob(os.DirFS(sharedMigrations), "*.sql")
	if err != nil || len(names) == 0 {
		skipOrFail(t, "cannot list %s: %v", sharedMigrations, err)
	}
	slices.Sort(names)

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(admin.Close)

	suffix := fmt.Sprintf("%d_%d", os.Getpid(), time.Now().UnixNano())
	database := "elitea_gwrole_" + suffix
	ownerRole, gatewayRole := "elitea_gwowner_"+suffix, "elitea_gw_"+suffix
	id := func(name string) string { return pgx.Identifier{name}.Sanitize() }
	for _, statement := range []string{
		"CREATE ROLE " + id(ownerRole) + " LOGIN PASSWORD '" + rolePassword + "'",
		"CREATE ROLE " + id(gatewayRole) + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD '" + rolePassword + "'",
		"CREATE DATABASE " + id(database) + " OWNER " + id(ownerRole),
		"REVOKE ALL ON DATABASE " + id(database) + " FROM PUBLIC",
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+id(database)+" WITH (FORCE)")
		_, _ = admin.Exec(dropCtx, "DROP ROLE IF EXISTS "+id(gatewayRole))
		_, _ = admin.Exec(dropCtx, "DROP ROLE IF EXISTS "+id(ownerRole))
	})

	open := func(role string) *pgxpool.Pool {
		config, err := pgxpool.ParseConfig(base)
		if err != nil {
			t.Fatalf("parse %s: %v", databaseURLEnv, err)
		}
		config.ConnConfig.Database = database
		config.ConnConfig.User = role
		config.ConnConfig.Password = rolePassword
		config.MaxConns = 4
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open the %s pool: %v", role, err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	owner := open(ownerRole)
	// The schema as elitea-migrate builds it, applied by the owner so the
	// owner owns every object: the legacy-era schema, then every shared
	// migration in order, each as one implicit transaction.
	if _, err := owner.Exec(ctx, string(initial)); err != nil {
		t.Fatalf("apply the legacy-era schema: %v", err)
	}
	for _, name := range names {
		sql, err := os.ReadFile(filepath.Join(sharedMigrations, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	// A stale grant the role must lose.
	if _, err := owner.Exec(ctx, "GRANT SELECT ON centry.secrets_key, centry.secrets_data TO "+id(gatewayRole)); err != nil {
		t.Fatalf("seed a stale vault grant: %v", err)
	}
	if _, err := owner.Exec(ctx, `SELECT elitea_runtime.grant_gateway_role($1)`, gatewayRole); err != nil {
		t.Fatalf("grant the gateway role: %v", err)
	}
	return gatewayDatabase{admin: admin, owner: owner, gateway: open(gatewayRole), gatewayRole: gatewayRole}
}

func refused(t *testing.T, ctx context.Context, pool *pgxpool.Pool, statement string) {
	t.Helper()
	_, err := pool.Exec(ctx, statement)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != insufficientPriv {
		t.Errorf("as the gateway role, %q: err = %v; want SQLSTATE %s (insufficient privilege)", statement, err, insufficientPriv)
	}
}

func TestTheGatewayRoleHasTheGrantsItsSQLNeeds(t *testing.T) {
	d := newGatewayDatabase(t)
	ctx := t.Context()
	for table, rights := range grantedRights(t) {
		for _, right := range rights {
			var has bool
			if err := d.owner.QueryRow(ctx, `SELECT has_table_privilege($1, $2, $3)`, d.gatewayRole, table, right).Scan(&has); err != nil {
				t.Errorf("check %s on %s: %v", right, table, err)
				continue
			}
			if !has {
				t.Errorf("the gateway's SQL needs %s on %s, and the gateway role does not have it: add it to elitea_runtime.grant_gateway_role in a new shared migration", right, table)
			}
		}
	}
	var tenant bool
	if err := d.owner.QueryRow(ctx, `SELECT has_table_privilege($1, 'p_1.configuration', 'SELECT')`, d.gatewayRole).Scan(&tenant); err != nil || !tenant {
		t.Errorf("the gateway role cannot read p_1.configuration (err %v): the account and model resolvers read it", err)
	}
}

func TestTheGatewayRoleReachesNothingElse(t *testing.T) {
	d := newGatewayDatabase(t)
	ctx := t.Context()
	var vault bool
	if err := d.owner.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.role_table_grants
                WHERE grantee = $1 AND table_schema = 'centry' AND table_name IN ('secrets_key', 'secrets_data'))`,
		d.gatewayRole).Scan(&vault); err != nil {
		t.Fatal(err)
	}
	if vault {
		t.Error("the gateway role holds a privilege on the project vault (centry.secrets_key / centry.secrets_data)")
	}
	for _, statement := range []string{
		`SELECT 1 FROM auth_core__user LIMIT 1`,
		`SELECT 1 FROM centry.secrets_key LIMIT 1`,
		`SELECT 1 FROM centry.secrets_data LIMIT 1`,
		`SELECT 1 FROM centry.project LIMIT 1`,
		`SELECT 1 FROM centry.audit_events LIMIT 1`,
		`SELECT 1 FROM gateway.llm_credentials LIMIT 1`,
		`SELECT 1 FROM p_1.applications LIMIT 1`,
		`DELETE FROM gateway.project_budget`,
		`UPDATE gateway.governance_config SET enabled = enabled`,
		`DELETE FROM gateway.llm_usage_events`,
		`UPDATE p_1.configuration SET status_ok = status_ok`,
		`CREATE TABLE gateway.role_test (id int)`,
		`TRUNCATE gateway.llm_request_logs`,
	} {
		refused(t, ctx, d.gateway, statement)
	}
}

// noNATS is the recovered-NATS side of the outage sweep: it adds every delta
// once, as a healthy stream does.
type noNATS struct{ totals map[string]int64 }

func (n *noNATS) ReadBudget(_ context.Context, subject string) (int64, error) {
	return n.totals[subject], nil
}

func (n *noNATS) IncrBudgetIdempotent(_ context.Context, subject, _ string, delta int64) (int64, bool, error) {
	n.totals[subject] += delta
	return n.totals[subject], true, nil
}

func (n *noNATS) BudgetSubject(scope, scopeID string, period int64) string {
	return scope + "." + scopeID + "." + strconv.FormatInt(period, 10)
}

func TestTheGatewayStoresWorkAsTheGatewayRole(t *testing.T) {
	d := newGatewayDatabase(t)
	ctx := t.Context()
	const projectID = 4242
	if _, err := d.owner.Exec(ctx, `INSERT INTO gateway.project_budget (project_id, hard_limit_usd, is_unlimited, soft_alert_pct) VALUES ($1, 100, false, 80)`, projectID); err != nil {
		t.Fatalf("seed the budget as the owner: %v", err)
	}
	period := time.Now().Add(-time.Hour).Unix()

	t.Run("budget snapshot, deltas, ledger and recovery", func(t *testing.T) {
		store := failmode.NewStore(failmode.NewPoolDB(d.gateway))
		if _, err := store.ReadSnapshot(ctx, projectID, failmode.ScopeProject, strconv.Itoa(projectID), period); err != nil {
			t.Fatalf("ReadSnapshot: %v", err)
		}
		if _, err := store.PerProjectFailMode(ctx, projectID); err != nil {
			t.Fatalf("PerProjectFailMode: %v", err)
		}
		delta := func(event string) failmode.OutageDelta {
			return failmode.OutageDelta{
				ProjectID: projectID, Scope: failmode.ScopeProject, ScopeID: strconv.Itoa(projectID),
				EventID: event, PeriodStart: period, PeriodEnd: period + 86_400, DeltaNanoUSD: 1_000_000,
				Usage: &failmode.UsageDimensions{Provider: "openai", Model: "gpt-role-test", PromptTokens: 1, CompletionTokens: 1},
			}
		}
		if err := store.PersistHealthyDelta(ctx, delta(uuid.NewString())); err != nil {
			t.Fatalf("PersistHealthyDelta: %v", err)
		}
		if err := store.PersistOutageDelta(ctx, delta(uuid.NewString())); err != nil {
			t.Fatalf("PersistOutageDelta: %v", err)
		}
		reconciler := failmode.NewReconciler(failmode.NewPoolDB(d.gateway), &noNATS{totals: map[string]int64{}}, failmode.NewDegradedCounters(), nil)
		reconciler.SweepOnce(ctx)
		var open int
		if err := d.owner.QueryRow(ctx, `SELECT count(*) FROM gateway.llm_budget_accumulators WHERE project_id = $1 AND outage_mode AND NOT reconciled`, projectID).Scan(&open); err != nil || open != 0 {
			t.Errorf("outage rows left after the sweep as the gateway role: %d (err %v)", open, err)
		}
		billed, err := (&llmproxy.PoolMeteredLedger{Pool: d.gateway}).MeteredEventBilled(ctx, uuid.NewString())
		if err != nil || billed {
			t.Errorf("MeteredEventBilled: %v, %v", billed, err)
		}
	})

	t.Run("request log write, retention read and prune", func(t *testing.T) {
		logs := requestlog.NewStore(d.gateway)
		if err := logs.WriteBatch(ctx, []requestlog.Record{{
			EventID: uuid.New(), OccurredAt: time.Now().Add(-48 * time.Hour), ProjectID: strconv.Itoa(projectID),
			Route: "/llm/v1/chat/completions", Method: "POST", Status: 200, Provider: "openai", Model: "gpt-role-test",
		}}); err != nil {
			t.Fatalf("WriteBatch: %v", err)
		}
		if _, _, err := logs.RetentionPolicy(ctx); err != nil {
			t.Fatalf("RetentionPolicy: %v", err)
		}
		pruned, err := logs.Prune(ctx, time.Now().Add(-24*time.Hour))
		if err != nil || pruned < 1 {
			t.Fatalf("Prune: %d, %v", pruned, err)
		}
	})

	t.Run("governance, agent lookup and signal failures", func(t *testing.T) {
		if err := policy.NewStore(policy.Config{DB: policy.NewPoolQuerier(d.gateway)}).Load(ctx); err != nil {
			t.Fatalf("policy Load: %v", err)
		}
		if _, _, err := policy.NewPostgresAgentLookup(d.gateway).LookupAgent(ctx, uuid.NewString()); err != nil {
			t.Fatalf("LookupAgent: %v", err)
		}
		failures := signalpub.PoolFailureStore{Pool: d.gateway}
		counts := map[string]int64{"budget.unbilled_stream": 2}
		at := time.Now()
		if err := failures.UpsertPublishFailures(ctx, "role-test", counts, map[string]int64{}, at); err != nil {
			t.Fatalf("UpsertPublishFailures: %v", err)
		}
		if err := failures.UpsertPublishFailures(ctx, "role-test", counts, counts, at.Add(time.Second)); err != nil {
			t.Fatalf("UpsertPublishFailures (update): %v", err)
		}
	})

	t.Run("tenant configuration", func(t *testing.T) {
		var n int
		if err := d.gateway.QueryRow(ctx, `SELECT count(*) FROM "p_1".configuration WHERE section = 'ai_credentials'`).Scan(&n); err != nil {
			t.Fatalf("read p_1.configuration as the gateway role: %v", err)
		}
	})
}
