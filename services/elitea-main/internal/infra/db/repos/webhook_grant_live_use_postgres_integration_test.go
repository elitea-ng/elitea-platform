package repos

// The check of a granted call while the run is going (ADR-0069 decision
// 14.2a, issue 4588), against a real PostgreSQL. Requires
// ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a yes writes the ledger row (reason webhook_grant, the webhook, the
//     target of the call) and takes one place of the day, together; asking again
//     with the same call id is a yes that counts nothing more;
//   - calls that ask together get at most the places the limit has, and a call
//     that the limit refuses leaves no row;
//   - each refusal is a "no": a grant that ended, a grant past its end, a
//     platform or project switch that is off, a tool the grant does not name, a
//     run with no grant, a run that ended, and the spend of the day.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
)

var liveUseSeed uint64 = 5000

// startLiveUseChain starts a webhook chain that carries the grant and returns
// the id of its execution.
func startLiveUseChain(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID, withGrant bool) string {
	t.Helper()
	liveUseSeed++
	root := fmt.Sprintf("%032x", liveUseSeed)
	chainGrant := unattended.Grant{
		GrantID:        fmt.Sprintf("7d1f9b5c-3e4a-4b6c-8d7e-%012x", liveUseSeed),
		SensitiveTools: []unattended.Tool{{ToolkitName: "github", ToolName: "create_issue"}},
	}
	if withGrant {
		chainGrant.WebhookID, chainGrant.WebhookGrantID = grant.WebhookID.String(), grant.ID.String()
	}
	tx, err := store.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := startRunChain(t.Context(), tx, unattended.ChainStart{
		RootExecutionID: root, ProjectID: localTurnProject, OwnerUserID: owner,
		ConversationUUID: uuid.NewString(), Origin: unattended.OriginCloud, TriggerOrigin: "webhook",
		Grant: chainGrant, Limits: unattended.Limits{Deadline: time.Hour}, ResponseMessageID: uuid.NewString(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return root
}

func liveCall(execution, interrupt string) WebhookGrantCall {
	return WebhookGrantCall{
		ProjectID: localTurnProject, ExecutionID: execution, InterruptID: interrupt,
		ToolkitName: "github", ToolkitType: "github", ToolName: "create_issue",
		ArgumentDigest: "sha256:" + strings.Repeat("c", 64), Target: "acme/service",
	}
}

func ledgerRows(t *testing.T, store *WebhookGrantStore, execution string) int {
	t.Helper()
	var rows int
	if err := store.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM elitea_runtime.approval_ledger WHERE execution_id = $1`, execution).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func dayUses(t *testing.T, store *WebhookGrantStore, grant WebhookGrant) int {
	t.Helper()
	var uses int
	if err := store.pool.QueryRow(t.Context(), fmt.Sprintf(
		`SELECT COALESCE(sum(uses), 0) FROM %s.inbound_webhook_grant_usage WHERE grant_id = $1 AND period = 'day'`,
		"p_"+strings.ReplaceAll(localTurnProject.String(), "-", "")), grant.ID).Scan(&uses); err != nil {
		t.Fatal(err)
	}
	return uses
}

func TestPostgresAGrantedCallIsOneRowAndOnePlaceAndAnAskAgainCountsNothing(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	execution := startLiveUseChain(t, store, grant, owner, true)
	call := liveCall(execution, "hitl_"+strings.Repeat("1", 32))
	for range 2 {
		answer, err := store.UseGrantedCall(t.Context(), call)
		if err != nil || !answer.Allowed || answer.Reason != "" {
			t.Fatalf("answer = %+v, err = %v", answer, err)
		}
	}
	var reason, webhook, target string
	if err := store.pool.QueryRow(t.Context(), `
SELECT reason, webhook_id::text, call_target FROM elitea_runtime.approval_ledger WHERE execution_id = $1`, execution).
		Scan(&reason, &webhook, &target); err != nil {
		t.Fatal(err)
	}
	if reason != unattended.ReasonWebhookGrant || webhook != grant.WebhookID.String() || target != "acme/service" {
		t.Fatalf("row: reason %q, webhook %q, target %q", reason, webhook, target)
	}
	if rows, uses := ledgerRows(t, store, execution), dayUses(t, store, grant); rows != 1 || uses != 1 {
		t.Fatalf("rows = %d, uses = %d; want 1 and 1 for one call asked twice", rows, uses)
	}
}

func TestPostgresCallsThatAskTogetherGetAtMostTheLimitAndTheRefusedLeaveNoRow(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxUsesPerDay = 3 })
	execution := startLiveUseChain(t, store, grant, owner, true)
	const asks = 12
	var wg sync.WaitGroup
	answers := make(chan WebhookGrantUseAnswer, asks)
	for i := range asks {
		wg.Go(func() {
			answer, err := store.UseGrantedCall(t.Context(), liveCall(execution, fmt.Sprintf("hitl_%032d", i)))
			if err != nil {
				t.Error(err)
			}
			answers <- answer
		})
	}
	wg.Wait()
	close(answers)
	allowed, told := 0, 0
	for answer := range answers {
		switch {
		case answer.Allowed:
			allowed++
		case answer.Reason != WebhookGrantUseLimit || answer.Limit != GrantLimitUsesPerDay:
			t.Fatalf("a refused ask: %+v", answer)
		case answer.NotifyOwner:
			told++
		}
	}
	if allowed != 3 || told != 1 {
		t.Fatalf("allowed = %d (want 3), the owner told %d times (want once)", allowed, told)
	}
	if rows, uses := ledgerRows(t, store, execution), dayUses(t, store, grant); rows != 3 || uses != 3 {
		t.Fatalf("rows = %d, uses = %d; a refused call must leave no row", rows, uses)
	}
}

func TestPostgresEachRefusalOfAGrantedCallIsANo(t *testing.T) {
	type refusal struct {
		name    string
		reason  string
		arrange func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall)
	}
	for _, test := range []refusal{
		{"a grant the owner withdrew", WebhookGrantUseEnded, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, true)
			if _, err := store.Withdraw(t.Context(), localTurnProject, grant.WebhookID, owner); err != nil {
				t.Fatal(err)
			}
			return store, execution, liveCall(execution, "hitl_a")
		}},
		{"a grant past its end", WebhookGrantUseExpired, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, true)
			later := NewWebhookGrantStore(store.pool, fixedGrantSettings{settings: allowedGrantSettings()}).
				WithClock(func() time.Time { return grant.ExpiresAt.Add(time.Minute) })
			return later, execution, liveCall(execution, "hitl_b")
		}},
		{"the switch of the platform off", WebhookGrantUseSwitchOff, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, true)
			off := allowedGrantSettings()
			off.Allowed = false
			return NewWebhookGrantStore(store.pool, fixedGrantSettings{settings: off}), execution, liveCall(execution, "hitl_c")
		}},
		{"the switch of the project off", WebhookGrantUseSwitchOff, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, true)
			// The switch is turned off under the grant row, as a write that
			// raced the lapse would leave it.
			if _, err := store.pool.Exec(t.Context(), fmt.Sprintf(
				`UPDATE %s.inbound_webhook_project_settings SET webhook_grants = false WHERE singleton`,
				"p_"+strings.ReplaceAll(localTurnProject.String(), "-", ""))); err != nil {
				t.Fatal(err)
			}
			return store, execution, liveCall(execution, "hitl_d")
		}},
		{"a tool the grant does not name", WebhookGrantUseToolNotGranted, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, true)
			call := liveCall(execution, "hitl_e")
			call.ToolName = "delete_repository"
			return store, execution, call
		}},
		{"a run that carries no webhook grant", WebhookGrantUseNoGrant, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, false)
			return store, execution, liveCall(execution, "hitl_f")
		}},
		{"an execution that has no chain", WebhookGrantUseNoGrant, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			return store, strings.Repeat("e", 32), liveCall(strings.Repeat("e", 32), "hitl_g")
		}},
		{"a run that ended", WebhookGrantUseChainEnded, func(t *testing.T, store *WebhookGrantStore, grant WebhookGrant, owner objectids.UserID) (*WebhookGrantStore, string, WebhookGrantCall) {
			execution := startLiveUseChain(t, store, grant, owner, true)
			if _, err := store.pool.Exec(t.Context(),
				`UPDATE elitea_runtime.run_chains SET end_state = 'completed', ended_at = now() WHERE root_execution_id = $1`, execution); err != nil {
				t.Fatal(err)
			}
			return store, execution, liveCall(execution, "hitl_h")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, grant, owner := newWebhookGrantUsageFixture(t, nil)
			asking, execution, call := test.arrange(t, store, grant, owner)
			answer, err := asking.UseGrantedCall(t.Context(), call)
			if err != nil || answer.Allowed || answer.Reason != test.reason {
				t.Fatalf("answer = %+v, err = %v; want a no with %q", answer, err, test.reason)
			}
			if rows, uses := ledgerRows(t, store, execution), dayUses(t, store, grant); rows != 0 || uses != 0 {
				t.Fatalf("a refused call left %d rows and %d uses", rows, uses)
			}
		})
	}
}

func TestPostgresTheSpendOfTheDayRefusesAGrantedCall(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxSpendPerDay = 5 })
	execution := startLiveUseChain(t, store, grant, owner, true)
	call := liveCall(execution, "hitl_spend")
	if answer, err := store.UseGrantedCall(t.Context(), call); err != nil || !answer.Allowed {
		t.Fatalf("with nothing spent: %+v, %v", answer, err)
	}
	if _, err := store.pool.Exec(t.Context(), `UPDATE elitea_runtime.run_chains SET spend_usd = 5 WHERE root_execution_id = $1`, execution); err != nil {
		t.Fatal(err)
	}
	call.InterruptID = "hitl_spend_2"
	answer, err := store.UseGrantedCall(t.Context(), call)
	if err != nil || answer.Allowed || answer.Reason != WebhookGrantUseLimit || answer.Limit != GrantLimitSpendPerDay || !answer.NotifyOwner {
		t.Fatalf("with the spend reached: %+v, %v", answer, err)
	}
	if rows := ledgerRows(t, store, execution); rows != 1 {
		t.Fatalf("rows = %d; the refused call must leave none", rows)
	}
}

func TestPostgresAnIncompleteAskIsAnErrorNotAYes(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	call := liveCall(startLiveUseChain(t, store, grant, owner, true), "")
	if answer, err := store.UseGrantedCall(t.Context(), call); err == nil || answer.Allowed {
		t.Fatalf("answer = %+v, err = %v", answer, err)
	}
}

// The ledger holds a use under (execution, interrupt id). A provider repeats
// call ids, so an id that comes back with another tool or other arguments is
// another call, never a free pass.
func TestPostgresARepeatedInterruptIDWithAnotherCallIsRefusedAndCountsNothing(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) {
		g.Tools = append(g.Tools, WebhookGrantTool{ToolkitName: "github", ToolName: "close_issue", Category: "write"})
	})
	execution := startLiveUseChain(t, store, grant, owner, true)
	first := liveCall(execution, "webhook_grant_call_0")
	if answer, err := store.UseGrantedCall(t.Context(), first); err != nil || !answer.Allowed {
		t.Fatalf("first: %+v, %v", answer, err)
	}
	// The run holds both tools, as the grant does.
	if _, err := store.pool.Exec(t.Context(), `
UPDATE elitea_runtime.run_chains
   SET grant_json = jsonb_set(grant_json, '{sensitive_tools}',
       (grant_json -> 'sensitive_tools') || '[{"toolkit_name": "github", "tool_name": "close_issue"}]'::jsonb)
 WHERE root_execution_id = $1`, execution); err != nil {
		t.Fatal(err)
	}
	other := first
	other.ArgumentDigest = "sha256:" + strings.Repeat("d", 64)
	otherTool := first
	otherTool.ToolName = "close_issue"
	for name, call := range map[string]WebhookGrantCall{"other arguments": other, "another tool": otherTool} {
		answer, err := store.UseGrantedCall(t.Context(), call)
		if err != nil || answer.Allowed || answer.Reason != WebhookGrantUseCallChanged {
			t.Fatalf("%s: %+v, %v; want a no with %q", name, answer, err, WebhookGrantUseCallChanged)
		}
	}
	if rows, uses := ledgerRows(t, store, execution), dayUses(t, store, grant); rows != 1 || uses != 1 {
		t.Fatalf("rows = %d, uses = %d; want 1 and 1", rows, uses)
	}
	// The same call, asked again (a retry, a resume in a new process), still
	// counts nothing more.
	if answer, err := store.UseGrantedCall(t.Context(), first); err != nil || !answer.Allowed {
		t.Fatalf("the same call again: %+v, %v", answer, err)
	}
	if uses := dayUses(t, store, grant); uses != 1 {
		t.Fatalf("uses = %d after the same call asked again; want 1", uses)
	}
	// A later turn of the same id and arguments gets its own interrupt id from
	// the worker, and counts again.
	later := first
	later.InterruptID = "webhook_grant_call_0_1"
	if answer, err := store.UseGrantedCall(t.Context(), later); err != nil || !answer.Allowed {
		t.Fatalf("a later turn: %+v, %v", answer, err)
	}
	if rows, uses := ledgerRows(t, store, execution), dayUses(t, store, grant); rows != 2 || uses != 2 {
		t.Fatalf("rows = %d, uses = %d; want 2 and 2", rows, uses)
	}
}

// A running run's spend counts before it settles.
func TestPostgresTheSpendOfARunThatIsGoingRefusesAGrantedCall(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxSpendPerDay = 5 })
	execution := startLiveUseChain(t, store, grant, owner, true)
	if answer, err := store.UseGrantedCall(t.Context(), liveCall(execution, "hitl_live_1")); err != nil || !answer.Allowed {
		t.Fatalf("with nothing spent: %+v, %v", answer, err)
	}
	// The chain row still says 0; the request log says 6.
	if _, err := store.pool.Exec(t.Context(), `
INSERT INTO gateway.llm_request_logs
    (occurred_at, project_id, user_id, route, method, status, duration_ms, provider, model, execution_id, operation, cost_usd)
SELECT now(), project_id, '00000000-0000-0000-0000-000000000007', '/tools', 'POST', 200, 10, 'firecrawl', 'scrape', $1::text, 'tool', 6
  FROM elitea_runtime.run_chains WHERE root_execution_id::text = $1::text`, execution); err != nil {
		t.Fatal(err)
	}
	answer, err := store.UseGrantedCall(t.Context(), liveCall(execution, "hitl_live_2"))
	if err != nil || answer.Allowed || answer.Reason != WebhookGrantUseLimit || answer.Limit != GrantLimitSpendPerDay {
		t.Fatalf("with the log over the limit: %+v, %v", answer, err)
	}
}

// quietWorld is a world in which nothing has changed: a running webhook, an
// agent that is not suspended, an owner who may run, no sensitive marks and a
// policy that asks for nothing. `change` turns one thing.
func quietWorld(t *testing.T, change func(*WebhookGrantWorldReads)) WebhookGrantWorld {
	t.Helper()
	reads := WebhookGrantWorldReads{
		Rules: func(context.Context) (webhookgrant.Rules, error) { return webhookgrant.Rules{}, nil },
		Marks: func(context.Context) (guardrails.Policy, error) {
			return guardrails.NewPolicy(guardrails.PolicyInput{}), nil
		},
		Webhook: func(context.Context, objectids.ProjectID, uuid.UUID) (WebhookOfGrant, error) {
			return WebhookOfGrant{State: "active"}, nil
		},
		Tier: func(context.Context, objectids.ProjectID, objectids.ApplicationID) (agentlifecycle.Tier, error) {
			return agentlifecycle.TierLow, nil
		},
		OwnerMayRun: func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return true, nil },
		Suspended: func(context.Context, objectids.ProjectID, objectids.ApplicationID, string) (bool, error) {
			return false, nil
		},
	}
	if change != nil {
		change(&reads)
	}
	world, err := NewWebhookGrantWorld(reads)
	if err != nil {
		t.Fatal(err)
	}
	return world
}

// The world is read at each call. What an administrator, the owner's access or
// a kill switch changes under a running run ends the grant for its next call,
// and a world that cannot be read is a "no".
func TestPostgresTheWorldAsItIsNowRefusesAGrantedCall(t *testing.T) {
	type change struct {
		name   string
		reason string
		err    bool
		turn   func(*WebhookGrantWorldReads)
	}
	for _, test := range []change{
		{"the tool marked sensitive", WebhookGrantUsePolicy, false, func(r *WebhookGrantWorldReads) {
			r.Marks = func(context.Context) (guardrails.Policy, error) {
				return guardrails.NewPolicy(guardrails.PolicyInput{SensitiveTools: map[string][]string{"github": {"create_issue"}}}), nil
			}
		}},
		{"the category withheld", WebhookGrantUsePolicy, false, func(r *WebhookGrantWorldReads) {
			r.Rules = func(context.Context) (webhookgrant.Rules, error) {
				return webhookgrant.Rules{Withheld: func(toolcategory.Category) bool { return true }}, nil
			}
		}},
		{"the agent at the critical tier", WebhookGrantUsePolicy, false, func(r *WebhookGrantWorldReads) {
			r.Tier = func(context.Context, objectids.ProjectID, objectids.ApplicationID) (agentlifecycle.Tier, error) {
				return agentlifecycle.TierCritical, nil
			}
		}},
		{"the owner without access", WebhookGrantUseOwnerAccess, false, func(r *WebhookGrantWorldReads) {
			r.OwnerMayRun = func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return false, nil }
		}},
		{"the agent suspended", WebhookGrantUseSuspended, false, func(r *WebhookGrantWorldReads) {
			r.Suspended = func(context.Context, objectids.ProjectID, objectids.ApplicationID, string) (bool, error) {
				return true, nil
			}
		}},
		{"the webhook revoked", WebhookGrantUseWebhookStopped, false, func(r *WebhookGrantWorldReads) {
			r.Webhook = func(context.Context, objectids.ProjectID, uuid.UUID) (WebhookOfGrant, error) {
				return WebhookOfGrant{State: "revoked"}, nil
			}
		}},
		{"a read that fails", "", true, func(r *WebhookGrantWorldReads) {
			r.Marks = func(context.Context) (guardrails.Policy, error) { return guardrails.Policy{}, errors.New("down") }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, grant, owner := newWebhookGrantUsageFixture(t, nil)
			execution := startLiveUseChain(t, store, grant, owner, true)
			asking := NewWebhookGrantStore(store.pool, fixedGrantSettings{settings: allowedGrantSettings()}).
				WithWorld(quietWorld(t, test.turn))
			answer, err := asking.UseGrantedCall(t.Context(), liveCall(execution, "hitl_world"))
			switch {
			case test.err && (err == nil || answer.Allowed):
				t.Fatalf("answer = %+v, err = %v; want an error and no yes", answer, err)
			case !test.err && (err != nil || answer.Allowed || answer.Reason != test.reason):
				t.Fatalf("answer = %+v, err = %v; want a no with %q", answer, err, test.reason)
			}
			if rows, uses := ledgerRows(t, store, execution), dayUses(t, store, grant); rows != 0 || uses != 0 {
				t.Fatalf("a refused call left %d rows and %d uses", rows, uses)
			}
		})
	}
	t.Run("no judge at all", func(t *testing.T) {
		store, grant, owner := newWebhookGrantUsageFixture(t, nil)
		execution := startLiveUseChain(t, store, grant, owner, true)
		bare := NewWebhookGrantStore(store.pool, fixedGrantSettings{settings: allowedGrantSettings()})
		if answer, err := bare.UseGrantedCall(t.Context(), liveCall(execution, "hitl_bare")); err == nil || answer.Allowed {
			t.Fatalf("answer = %+v, err = %v; want an error", answer, err)
		}
	})
}
