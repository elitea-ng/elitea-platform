package securitysignal_test

// The joins that still resolve after erasure are exactly the listed ones
// (ADR-0058 decision 7, E0.7d2, issue 2632).
//
// A signal's event_id is written on a gateway.guardrail_verdicts row and a
// gateway.llm_request_logs row (E1.1), and its execution id names a run
// (run_step_heads) and an egress summary. After the person's account is
// deleted, the mapping row is gone, but each of those joins still reaches a
// user id. The test asserts that every join that resolves to the person is
// a store the erasure and standing exceptions page lists, with the default
// the page gives; and that, once the clock is past each listed retention,
// the store's own delete leaves no join that resolves. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/egressaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const erasurePage = "../../../../apps/elitea-docs/src/content/docs/admin/enterprise-controls/erasure-and-standing-exceptions.mdx"

// signalJoin is one way from a signal row ($1, its id) back to a user id.
type signalJoin struct {
	store string // the key the page's row names
	sql   string
}

var signalJoins = []signalJoin{
	{"gateway.llm_request_logs", `
SELECT l.user_id::bigint FROM elitea_runtime.security_signals s
  JOIN gateway.llm_request_logs l ON l.event_id::text = s.event_id::text
 WHERE s.id = $1`},
	{"gateway.guardrail_verdicts", `
SELECT v.user_id::bigint FROM elitea_runtime.security_signals s
  JOIN gateway.guardrail_verdicts v ON v.event_id::text = s.event_id::text
 WHERE s.id = $1`},
	{"elitea_runtime.run_step_heads", `
SELECT h.actor_user_id FROM elitea_runtime.security_signals s
  JOIN elitea_runtime.run_step_heads h ON h.run_id = s.execution_id
 WHERE s.id = $1`},
	{"elitea_runtime.egress_run_summaries", `
SELECT h.actor_user_id FROM elitea_runtime.security_signals s
  JOIN elitea_runtime.egress_run_summaries e ON e.execution_id = s.execution_id
  JOIN elitea_runtime.run_step_heads h ON h.run_id = e.execution_id
 WHERE s.id = $1`},
}

// pageRow returns the page's table row that names store in its first cell.
func pageRow(t *testing.T, page, store string) string {
	t.Helper()
	for _, line := range strings.Split(page, "\n") {
		if strings.HasPrefix(line, "| ") && strings.Contains(strings.SplitN(line, " | ", 2)[0], "`"+store+"`") {
			return line
		}
	}
	return ""
}

// pageDays is the one "N days" default of a row, or 0 when it has none.
func pageDays(t *testing.T, row string) int {
	t.Helper()
	m := regexp.MustCompile(`(\d+) days`).FindAllStringSubmatch(row, -1)
	if len(m) != 1 {
		return 0
	}
	n, _ := strconv.Atoi(m[0][1])
	return n
}

func resolving(t *testing.T, pool *pgxpool.Pool, signalID int64, person objectids.UserID) []string {
	t.Helper()
	var stores []string
	for _, join := range signalJoins {
		rows, err := pool.Query(context.Background(), join.sql, signalID)
		if err != nil {
			t.Fatalf("%s: %v", join.store, err)
		}
		for rows.Next() {
			var id *objectids.UserID
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			if id != nil && *id == person {
				stores = append(stores, join.store)
			}
		}
		rows.Close()
	}
	return stores
}

func TestTheJoinsThatSurviveErasureAreTheListedOnes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(erasurePage))
	if err != nil {
		t.Fatalf("read the erasure page: %v", err)
	}
	page := string(raw)
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	caller := createUser(t, pool, "joins-caller@example.com")
	victim := createUser(t, pool, "joins-victim@example.com")
	surrogate := surrogateOf(t, pool, victim)

	const n = 77
	execution := "exec-" + strconv.Itoa(n) // testEntry's correlation id
	signal := securitysignal.AppendNamingForTest(t, pool, erasureProject, n, surrogate, "198.51.100.9", false)
	now := time.Now().UTC()
	written := now.Add(-24 * time.Hour)
	for _, statement := range []string{
		`INSERT INTO gateway.llm_request_logs (occurred_at, project_id, user_id, execution_id, route, method, status, event_id)
		 VALUES ($1, $2, $3, $4, '/llm/v1/chat/completions', 'POST', 403, $5::uuid)`,
		`INSERT INTO gateway.guardrail_verdicts
		 (occurred_at, project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels, event_id)
		 VALUES ($1, $2, $3, $4, '/llm/v1/chat/completions', 'input', 'row', 'det', 'prompt_injection', 'block', 'blocked', 'open', '{}', $5::uuid)`,
	} {
		if _, err := pool.Exec(ctx, statement, written, testProjectOf(erasureProject), victim, execution, signal.EventID); err != nil {
			t.Fatalf("plant a gateway row: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, actor_user_id, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`,
		execution, testProjectOf(erasureProject), victim, written); err != nil {
		t.Fatalf("plant the run: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.egress_run_summaries (execution_id, replica, project_id, final, first_reported_at, updated_at)
VALUES ($1, 'replica-1', $2, true, $3, $3)`, execution, testProjectOf(erasureProject), written); err != nil {
		t.Fatalf("plant the egress summary: %v", err)
	}
	if got := resolving(t, pool, signal.ID, victim); len(got) != len(signalJoins) {
		t.Fatalf("before the delete only %v resolve; the fixture is wrong", got)
	}

	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	if _, err := securitysignal.Resolve(ctx, pool, surrogate, securitysignal.PurposeExport); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
		t.Fatalf("the signal still resolves through its mapping row: %v", err)
	}

	// Every join that still resolves is a store the page lists, with the
	// default the code uses.
	survivors := resolving(t, pool, signal.ID, victim)
	if len(survivors) == 0 {
		t.Fatal("no join resolves after the delete; the page would list exceptions that do not exist")
	}
	for _, store := range survivors {
		if pageRow(t, page, store) == "" {
			t.Errorf("%s still resolves to the deleted person, and the erasure page has no row for it", store)
		}
	}
	gatewayDays := pageDays(t, pageRow(t, page, "gateway.llm_request_logs"))
	if days := pageDays(t, pageRow(t, page, "gateway.guardrail_verdicts")); days != gatewayDays || gatewayDays != 92 {
		t.Fatalf("the page gives the gateway tables %d and %d days, want the seeded 92", gatewayDays, days)
	}
	egressDays := pageDays(t, pageRow(t, page, "elitea_runtime.egress_run_summaries"))
	if time.Duration(egressDays)*24*time.Hour != egressaudit.DefaultRetention {
		t.Fatalf("the page gives egress summaries %d days, the code %v", egressDays, egressaudit.DefaultRetention)
	}
	if !strings.Contains(pageRow(t, page, "elitea_runtime.run_step_heads"), "`step_record` retention class") {
		t.Fatal("the run row does not name the step_record class")
	}

	// Advance the sweeper clock past each listed retention and run each
	// store's own delete. The gateway prunes in its own module (GOWORK=off),
	// so its predicate is repeated here: occurred_at before now minus the
	// class maximum (requestlog.Store.Prune).
	later := now.Add(time.Duration(gatewayDays+1) * 24 * time.Hour)
	for _, table := range []string{"gateway.llm_request_logs", "gateway.guardrail_verdicts"} {
		if _, err := pool.Exec(ctx, `DELETE FROM `+table+` WHERE occurred_at < $1`,
			later.Add(-time.Duration(gatewayDays)*24*time.Hour)); err != nil {
			t.Fatalf("prune %s: %v", table, err)
		}
	}
	if _, err := repos.NewEgressRunSummaries(pool).DeleteOlderThan(ctx, later.Add(-egressaudit.DefaultRetention)); err != nil {
		t.Fatalf("egress sweep: %v", err)
	}
	// step_record keeps forever by default; with a maximum (7 days, the
	// class minimum) the run goes once the clock is past it.
	runs, err := repos.ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, err := runs.DeleteRun(ctx, execution, later.Add(-7*24*time.Hour), runevidence.ExportWait{}); err != nil || !deleted {
		t.Fatalf("step_record delete of the run: deleted=%v err=%v", deleted, err)
	}
	if left := resolving(t, pool, signal.ID, victim); len(left) != 0 {
		t.Fatalf("after the listed retention %v still resolve to the deleted person", left)
	}
}
