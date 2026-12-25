package repos

// HTTP action rules (shared/0270) against the migrated corpus: the write
// paths, the per-project limit under a concurrent burst, the revision fence,
// the audit row of every write, and project scoping on every read and write.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
)

var testHTTPActionRuleConfigID = objectids.ConfigurationIDFromTestNumber(701)

func newHTTPActionRulesTestRepo(t *testing.T) (*HTTPActionRulesRepo, *pgxpool.Pool) {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	if _, err := pool.Exec(httpActionRuleContext(t), `
INSERT INTO p_00000000000000000000000000000001.configuration (id,project_id,elitea_title,type,section,data,meta,shared,status_ok,source,author_id,created_at)
VALUES ($1,'00000000-0000-0000-0000-000000000001','shared_openapi','openapi','credentials','{}'::jsonb,'{}'::jsonb,true,true,'user','00000000-0000-0000-0000-000000000007',now() AT TIME ZONE 'UTC')`,
		testHTTPActionRuleConfigID); err != nil {
		t.Fatal(err)
	}
	repo, err := NewHTTPActionRulesRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	return repo, pool
}

func testHTTPActionRule(name string) httpaction.Rule {
	return httpaction.Rule{
		Name: name, Origin: "https://api.example.com", PathTemplate: "/v1/items/{id}", Method: "GET",
		QueryNames: []string{"page"}, ConfigurationID: &testHTTPActionRuleConfigID, Toolkit: "openapi", Tool: "get_item", Enabled: true,
	}
}

func httpActionRuleContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func auditRows(t *testing.T, pool *pgxpool.Pool, ruleID objectids.ObjectID) []struct {
	revision int64
	action   string
	actor    objectids.UserID
	rule     httpaction.Rule
} {
	t.Helper()
	rows, err := pool.Query(httpActionRuleContext(t), `
SELECT revision, action, actor_id, rule_json FROM elitea_runtime.http_action_rule_audit
WHERE rule_id = $1 ORDER BY revision`, ruleID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []struct {
		revision int64
		action   string
		actor    objectids.UserID
		rule     httpaction.Rule
	}
	for rows.Next() {
		var row struct {
			revision int64
			action   string
			actor    objectids.UserID
			rule     httpaction.Rule
		}
		var body []byte
		if err := rows.Scan(&row.revision, &row.action, &row.actor, &body); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &row.rule); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHTTPActionRulesRepoPostgres_CreateListGetUpdateAndAudit(t *testing.T) {
	repo, pool := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)

	second, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("zeta.lookup"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	first, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("alpha.lookup"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !first.ID.Valid() || first.Revision != 1 || first.ProjectID != g7Project(1) || first.SchemaVersion != httpaction.RuleSchema ||
		first.Replay != httpaction.ReplayNever || first.CreatedAt.IsZero() || first.UpdatedAt.IsZero() {
		t.Fatalf("created rule = %+v", first)
	}

	listed, err := repo.List(ctx, g7Project(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || listed[0].Name != "alpha.lookup" || listed[1].Name != "zeta.lookup" {
		t.Fatalf("list is not ordered by name: %+v", listed)
	}
	names, err := repo.ListNames(ctx, g7Project(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != (HTTPActionRuleName{Name: "alpha.lookup", Enabled: true}) {
		t.Fatalf("names = %+v", names)
	}

	got, err := repo.Get(ctx, g7Project(1), second.ID)
	if err != nil || got.Name != "zeta.lookup" || got.Revision != 1 {
		t.Fatalf("get = %+v, %v", got, err)
	}

	edit := testHTTPActionRule("zeta.lookup")
	edit.Enabled = false
	edit.Method = "POST"
	edit.Replay = httpaction.ReplayIdempotencyKey
	updated, err := repo.Update(ctx, g7Project(1), second.ID, objectids.UserIDFromTestNumber(9), edit, 1)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Revision != 2 || updated.Enabled || updated.Method != "POST" || !updated.UpdatedAt.After(second.UpdatedAt) {
		t.Fatalf("updated rule = %+v", updated)
	}
	var updatedBy, createdBy objectids.UserID
	if err := pool.QueryRow(ctx, `SELECT created_by, updated_by FROM elitea_runtime.http_action_rules WHERE id = $1`,
		second.ID).Scan(&createdBy, &updatedBy); err != nil {
		t.Fatal(err)
	}
	if createdBy != objectids.UserIDFromTestNumber(7) || updatedBy != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("created_by=%s updated_by=%s", createdBy, updatedBy)
	}

	audit := auditRows(t, pool, second.ID)
	if len(audit) != 2 {
		t.Fatalf("audit rows = %d, want one per write", len(audit))
	}
	if audit[0].revision != 1 || audit[0].action != "create" || audit[0].actor != objectids.UserIDFromTestNumber(7) || audit[0].rule.Method != "GET" {
		t.Fatalf("create audit = %+v", audit[0])
	}
	if audit[1].revision != 2 || audit[1].action != "update" || audit[1].actor != objectids.UserIDFromTestNumber(9) ||
		audit[1].rule.Method != "POST" || audit[1].rule.Enabled || audit[1].rule.Revision != 2 {
		t.Fatalf("update audit = %+v", audit[1])
	}

	rule, err := readHTTPActionRule(ctx, pgxExecutor{queryer: pool}, g7Project(1), "zeta.lookup", false)
	if err != nil || rule.ID != second.ID || rule.Revision != 2 || rule.ProjectID != g7Project(1) || rule.SchemaVersion != httpaction.RuleSchema {
		t.Fatalf("readHTTPActionRule = %+v, %v", rule, err)
	}
	if _, err := readHTTPActionRule(ctx, pgxExecutor{queryer: pool}, g7Project(2), "zeta.lookup", false); !errors.Is(err, ErrHTTPActionRuleNotFound) {
		t.Fatalf("readHTTPActionRule in another project = %v, want not found", err)
	}
}

func TestHTTPActionRulesRepoPostgres_ReadHTTPActionRuleLocksForShare(t *testing.T) {
	repo, pool := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)
	created, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("locked.rule"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := readHTTPActionRule(ctx, pgxExecutor{queryer: tx}, g7Project(1), "locked.rule", true); err != nil {
		t.Fatal(err)
	}
	// An update must wait behind the share lock.
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := repo.Update(short, g7Project(1), created.ID, objectids.UserIDFromTestNumber(7), testHTTPActionRule("locked.rule"), 1); err == nil {
		t.Fatal("an update passed a rule held FOR SHARE")
	}
}

func TestHTTPActionRulesRepoPostgres_ConflictsAndScoping(t *testing.T) {
	repo, _ := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)
	created, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("same.name"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("same.name")); !errors.Is(err, ErrHTTPActionRuleNameTaken) {
		t.Fatalf("duplicate create = %v, want name taken", err)
	}
	// The same name in another project is a different rule (no config in project 2).
	p2Rule := testHTTPActionRule("same.name")
	p2Rule.ConfigurationID = nil
	if _, err := repo.Create(ctx, g7Project(2), objectids.UserIDFromTestNumber(7), p2Rule); err != nil {
		t.Fatalf("same name in project 2: %v", err)
	}
	other, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("other.name"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(ctx, g7Project(1), other.ID, objectids.UserIDFromTestNumber(7), testHTTPActionRule("same.name"), 1); !errors.Is(err, ErrHTTPActionRuleNameTaken) {
		t.Fatalf("rename onto an existing name = %v, want name taken", err)
	}

	if _, err := repo.Update(ctx, g7Project(1), created.ID, objectids.UserIDFromTestNumber(7), testHTTPActionRule("same.name"), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(ctx, g7Project(1), created.ID, objectids.UserIDFromTestNumber(7), testHTTPActionRule("same.name"), 1); !errors.Is(err, ErrHTTPActionRuleStale) {
		t.Fatalf("stale revision = %v, want stale", err)
	}

	// Another project's id answers exactly what a missing id answers.
	if _, err := repo.Get(ctx, g7Project(2), created.ID); !errors.Is(err, ErrHTTPActionRuleNotFound) {
		t.Fatalf("cross-project get = %v, want not found", err)
	}
	if _, err := repo.Update(ctx, g7Project(2), created.ID, objectids.UserIDFromTestNumber(7), p2Rule, 2); !errors.Is(err, ErrHTTPActionRuleNotFound) {
		t.Fatalf("cross-project update = %v, want not found", err)
	}
	if _, err := repo.Get(ctx, g7Project(1), objectids.ObjectIDFromTestNumber(1000)); !errors.Is(err, ErrHTTPActionRuleNotFound) {
		t.Fatalf("missing get = %v, want not found", err)
	}

	invalid := testHTTPActionRule("bad.origin")
	invalid.Origin = "http://api.example.com"
	if _, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), invalid); err == nil {
		t.Fatal("the repository stored a rule Validate refuses")
	}
}

// A row a newer validator refuses (here: a dot segment the column CHECK does
// not see) is never handed out as a rule, does not break List for sibling
// rules, and can still be repaired or disabled via Update.
func TestHTTPActionRulesRepoPostgres_ReadRevalidatesStoredRows(t *testing.T) {
	repo, pool := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)
	healthy, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("healthy.rule"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("widened.rule"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.http_action_rules SET path_template = '/v1/../admin' WHERE id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, g7Project(1), created.ID); !errors.Is(err, ErrHTTPActionRuleStoredInvalid) {
		t.Fatalf("get of a widened row = %v, want stored-invalid", err)
	}
	if _, err := readHTTPActionRule(ctx, pgxExecutor{queryer: pool}, g7Project(1), "widened.rule", false); !errors.Is(err, ErrHTTPActionRuleStoredInvalid) {
		t.Fatalf("readHTTPActionRule of a widened row = %v, want stored-invalid", err)
	}
	listed, err := repo.List(ctx, g7Project(1))
	if err != nil || len(listed) != 1 || listed[0].ID != healthy.ID {
		t.Fatalf("list with one invalid row = %+v, %v; want only healthy sibling", listed, err)
	}
	// Admin can disable/repair the invalid row via Update.
	repaired := testHTTPActionRule("widened.rule")
	repaired.Enabled = false
	updated, err := repo.Update(ctx, g7Project(1), created.ID, objectids.UserIDFromTestNumber(7), repaired, created.Revision)
	if err != nil || updated.Enabled || updated.Revision != created.Revision+1 {
		t.Fatalf("disable/repair invalid row = %+v, %v", updated, err)
	}
	if listed, err = repo.List(ctx, g7Project(1)); err != nil || len(listed) != 2 {
		t.Fatalf("list after repair = %d rules, %v", len(listed), err)
	}
}

func TestHTTPActionRulesRepoPostgres_ConfigurationAccessCheckedAtWrite(t *testing.T) {
	repo, pool := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.configuration (id,project_id,elitea_title,type,section,data,meta,shared,status_ok,source,author_id,created_at) VALUES
 ('00000000-0000-0000-0000-000000000710','00000000-0000-0000-0000-000000000001','own_private','openapi','credentials','{}'::jsonb,'{}'::jsonb,false,true,'user','00000000-0000-0000-0000-000000000007',now() AT TIME ZONE 'UTC'),
 ('00000000-0000-0000-0000-000000000711','00000000-0000-0000-0000-000000000001','other_private','openapi','credentials','{}'::jsonb,'{}'::jsonb,false,true,'user','00000000-0000-0000-0000-000000000099',now() AT TIME ZONE 'UTC'),
 ('00000000-0000-0000-0000-000000000712','00000000-0000-0000-0000-000000000001','wrong_type','github','credentials','{}'::jsonb,'{}'::jsonb,true,true,'user','00000000-0000-0000-0000-000000000007',now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	// Own private openapi config is accepted.
	own := testHTTPActionRule("own.private")
	own.ConfigurationID = ruleConfiguration(710)
	if _, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), own); err != nil {
		t.Fatalf("own private openapi config refused: %v", err)
	}
	for _, tc := range []struct {
		label    string
		ruleName string
		cfgID    uint64
	}{
		{label: "other user private", ruleName: "bad.other", cfgID: 711},
		{label: "non-openapi type", ruleName: "bad.type", cfgID: 712},
		{label: "missing config", ruleName: "bad.missing", cfgID: 999},
	} {
		rule := testHTTPActionRule(tc.ruleName)
		rule.ConfigurationID = ruleConfiguration(tc.cfgID)
		if _, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), rule); !errors.Is(err, ErrHTTPActionRuleConfigurationInvalid) {
			t.Errorf("%s: err = %v, want ErrHTTPActionRuleConfigurationInvalid", tc.label, err)
		}
	}
	// Foreign project config (testHTTPActionRuleConfigID exists in p_00000000000000000000000000000001, not p_00000000000000000000000000000002).
	foreign := testHTTPActionRule("foreign.cfg")
	foreign.ConfigurationID = &testHTTPActionRuleConfigID
	if _, err := repo.Create(ctx, g7Project(2), objectids.UserIDFromTestNumber(7), foreign); !errors.Is(err, ErrHTTPActionRuleConfigurationInvalid) {
		t.Fatalf("foreign project config err = %v, want ErrHTTPActionRuleConfigurationInvalid", err)
	}
}

func TestHTTPActionRulesRepoPostgres_LimitHoldsAtTheBoundary(t *testing.T) {
	repo, _ := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)
	for i := 0; i < httpaction.MaxRulesPerProject; i++ {
		if _, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule(fmt.Sprintf("rule_%03d", i))); err != nil {
			t.Fatalf("create rule %d of %d: %v", i+1, httpaction.MaxRulesPerProject, err)
		}
	}
	if _, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule("rule_overflow")); !errors.Is(err, ErrHTTPActionRuleLimit) {
		t.Fatalf("rule %d = %v, want the limit", httpaction.MaxRulesPerProject+1, err)
	}
	// The limit is per project.
	overflowP2 := testHTTPActionRule("rule_overflow")
	overflowP2.ConfigurationID = nil
	if _, err := repo.Create(ctx, g7Project(2), objectids.UserIDFromTestNumber(7), overflowP2); err != nil {
		t.Fatalf("project 2 is not bounded by project 1's rules: %v", err)
	}
	listed, err := repo.List(ctx, g7Project(1))
	if err != nil || len(listed) != httpaction.MaxRulesPerProject {
		t.Fatalf("list = %d rules, %v", len(listed), err)
	}
}

func TestHTTPActionRulesRepoPostgres_ConcurrentBurstNeverExceedsTheLimit(t *testing.T) {
	repo, pool := newHTTPActionRulesTestRepo(t)
	ctx := httpActionRuleContext(t)
	const burst = 300
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created int
		limited int
		other   []error
	)
	start := make(chan struct{})
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := repo.Create(ctx, g7Project(1), objectids.UserIDFromTestNumber(7), testHTTPActionRule(fmt.Sprintf("burst_%03d", i)))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, ErrHTTPActionRuleLimit):
				limited++
			default:
				other = append(other, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if len(other) > 0 {
		t.Fatalf("unexpected errors: %v", other[0])
	}
	var stored, audited int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.http_action_rules WHERE project_id = '00000000-0000-0000-0000-000000000001'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.http_action_rule_audit WHERE project_id = '00000000-0000-0000-0000-000000000001'`).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if created != httpaction.MaxRulesPerProject || limited != burst-httpaction.MaxRulesPerProject ||
		stored != httpaction.MaxRulesPerProject || audited != httpaction.MaxRulesPerProject {
		t.Fatalf("created=%d limited=%d stored=%d audited=%d, want %d/%d/%d/%d", created, limited, stored, audited,
			httpaction.MaxRulesPerProject, burst-httpaction.MaxRulesPerProject, httpaction.MaxRulesPerProject, httpaction.MaxRulesPerProject)
	}
}
