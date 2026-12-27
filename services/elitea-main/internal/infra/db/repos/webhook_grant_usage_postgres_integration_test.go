package repos

// The use and the limits of the grant of an inbound webhook (ADR-0069 decision
// 14, issue 4588), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - one use of a granted tool is one ledger row with the reason webhook_grant,
//     the grant id, the webhook id and the target of the call, and one count; a
//     replayed frame writes and counts nothing more;
//   - a run is counted by one conditional statement, so deliveries that arrive
//     together get at most the places the limit has;
//   - at a limit the grant stops for the period and the owner is told once;
//   - the spend of the day is read from the chains of the grant;
//   - the day's count is handed to the owner once for each finished day.

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

func newWebhookGrantUsageFixture(t *testing.T, mutate func(*NewWebhookGrant)) (*WebhookGrantStore, WebhookGrant, objectids.UserID) {
	t.Helper()
	pool := newLocalTurnPool(t)
	store := NewWebhookGrantStore(pool, fixedGrantSettings{settings: allowedGrantSettings()}).WithWorld(quietWorld(t, nil))
	owner := objectids.UserIDFromTestNumber(4701)
	if _, err := store.SetProjectSwitch(t.Context(), localTurnProject, true, owner); err != nil {
		t.Fatal(err)
	}
	request := NewWebhookGrant{
		ProjectID: localTurnProject, WebhookID: uuid.New(), VersionID: objectids.ApplicationVersionIDFromTestNumber(4702),
		OwnerID: owner, CreatedBy: owner, Tools: []WebhookGrantTool{{ToolkitName: "github", ToolName: "create_issue", Category: "write"}},
		ToolSetDigest: "sha256:t", ExpiresAt: time.Now().Add(24 * time.Hour), SecretRotatedAt: time.Now(),
	}
	if mutate != nil {
		mutate(&request)
	}
	grant, err := store.Create(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return store, grant, owner
}

func TestPostgresAUseOfAWebhookGrantIsOneLedgerRowAndOneCount(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	pool := store.pool
	ctx := t.Context()
	root := strings.Repeat("c", 32)
	chainGrant := unattended.Grant{
		GrantID:        "7d1f9b5c-3e4a-4b6c-8d7e-8f9a0b1c2d3f",
		SensitiveTools: []unattended.Tool{{ToolkitName: "github", ToolName: "create_issue"}},
		WebhookID:      grant.WebhookID.String(), WebhookGrantID: grant.ID.String(),
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := startRunChain(ctx, tx, unattended.ChainStart{
		RootExecutionID: root, ProjectID: localTurnProject, OwnerUserID: owner,
		ConversationUUID: "8e2a0c6d-4f5b-4c7d-9e8f-9a0b1c2d3e50", Origin: unattended.OriginCloud,
		TriggerOrigin: "webhook", Grant: chainGrant, Limits: unattended.Limits{Deadline: time.Hour},
		ResponseMessageID: "9f3b1d7e-5a6c-4d8e-8f9a-0b1c2d3e4f51",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	project := func(interrupt string) {
		data, _ := json.Marshal(map[string]any{
			"type": unattendedApprovalEventType, "message_id": "9f3b1d7e-5a6c-4d8e-8f9a-0b1c2d3e4f51",
			"response_metadata": map[string]any{unattendedApprovalMetadataKey: map[string]any{
				"grant_id": chainGrant.GrantID, "interrupt_id": interrupt, "toolkit_name": "github", "toolkit_type": "github",
				"tool_name": "create_issue", "argument_digest": "sha256:" + strings.Repeat("b", 64), "target": "acme/service",
			}},
		})
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		frame := outputapp.NodeEventFrame{Fence: runtimedomain.Fence{ExecutionID: root}, BrowserData: data}
		if err := projectUnattendedApproval(ctx, pgxExecutor{queryer: tx}, localTurnProject, frame); err != nil {
			t.Fatalf("project: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	project("hitl_" + strings.Repeat("1", 32))
	project("hitl_" + strings.Repeat("1", 32)) // a replayed frame
	var reason, grantID, webhookID, target string
	var rows int
	if err := pool.QueryRow(ctx, `
SELECT count(*), max(reason), max(grant_id::text), max(webhook_id::text), max(call_target)
  FROM elitea_runtime.approval_ledger WHERE execution_id = $1`, root).Scan(&rows, &reason, &grantID, &webhookID, &target); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || reason != unattended.ReasonWebhookGrant || grantID != grant.ID.String() ||
		webhookID != grant.WebhookID.String() || target != "acme/service" {
		t.Fatalf("ledger: %d rows, reason %q, grant %q, webhook %q, target %q", rows, reason, grantID, webhookID, target)
	}
	var uses int
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(sum(uses), 0) FROM %s.inbound_webhook_grant_usage WHERE grant_id = $1 AND period = 'day'`,
		"p_"+strings.ReplaceAll(localTurnProject.String(), "-", "")), grant.ID).Scan(&uses); err != nil {
		t.Fatal(err)
	}
	if uses != 1 {
		t.Fatalf("uses counted = %d, want 1 for one use (and a replay)", uses)
	}
	// The next delivery finds a day with one use of the limit it has.
	if got, err := store.AdmitRun(ctx, localTurnProject, grant); err != nil || !got.Allowed {
		t.Fatalf("a delivery below the limit: %+v, %v", got, err)
	}
}

func TestPostgresParallelDeliveriesAtTheHourLimitGetAtMostTheLimit(t *testing.T) {
	store, grant, _ := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxRunsPerHour = 3 })
	const deliveries = 12
	var wg sync.WaitGroup
	results := make(chan GrantRunAdmission, deliveries)
	for range deliveries {
		wg.Go(func() {
			got, err := store.AdmitRun(t.Context(), localTurnProject, grant)
			if err != nil {
				t.Error(err)
			}
			results <- got
		})
	}
	wg.Wait()
	close(results)
	allowed, notified := 0, 0
	for got := range results {
		if got.Allowed {
			allowed++
		} else {
			if got.Limit != GrantLimitRunsPerHour {
				t.Fatalf("a refused delivery names the limit %q", got.Limit)
			}
			if got.NotifyOwner {
				notified++
			}
		}
	}
	if allowed != 3 {
		t.Fatalf("%d of %d parallel deliveries took the grant, want exactly the limit of 3", allowed, deliveries)
	}
	if notified != 1 {
		t.Fatalf("the owner was told %d times, want once for the period", notified)
	}
}

func TestPostgresTheUsesPerDayLimitStopsTheGrantForTheDay(t *testing.T) {
	store, grant, _ := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxUsesPerDay = 2 })
	ctx := t.Context()
	_, day := usagePeriodStarts(time.Now())
	schema := "p_" + strings.ReplaceAll(localTurnProject.String(), "-", "")
	if _, err := store.pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.inbound_webhook_grant_usage (grant_id, period, period_start, uses) VALUES ($1, 'day', $2, 2)`, schema), grant.ID, day); err != nil {
		t.Fatal(err)
	}
	first, err := store.AdmitRun(ctx, localTurnProject, grant)
	if err != nil || first.Allowed || first.Limit != GrantLimitUsesPerDay || !first.NotifyOwner {
		t.Fatalf("at the limit: %+v, %v", first, err)
	}
	second, err := store.AdmitRun(ctx, localTurnProject, grant)
	if err != nil || second.Allowed || second.NotifyOwner {
		t.Fatalf("the next delivery at the limit: %+v, %v (the owner is told once)", second, err)
	}
	// The count is the day's: the next day has none.
	tomorrow := NewWebhookGrantStore(store.pool, fixedGrantSettings{settings: allowedGrantSettings()}).
		WithClock(func() time.Time { return time.Now().Add(25 * time.Hour) })
	if got, err := tomorrow.AdmitRun(ctx, localTurnProject, grant); err != nil || !got.Allowed {
		t.Fatalf("on the next day: %+v, %v", got, err)
	}
}

func TestPostgresTheSpendOfTheDayIsReadFromTheChainsOfTheGrant(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxSpendPerDay = 5 })
	ctx := t.Context()
	got, err := store.AdmitRun(ctx, localTurnProject, grant)
	if err != nil || !got.Allowed || got.SpendLeftUSD != 5 {
		t.Fatalf("with nothing spent: %+v, %v", got, err)
	}
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := startRunChain(ctx, tx, unattended.ChainStart{
		RootExecutionID: strings.Repeat("d", 32), ProjectID: localTurnProject, OwnerUserID: owner,
		ConversationUUID: "8e2a0c6d-4f5b-4c7d-9e8f-9a0b1c2d3e60", Origin: unattended.OriginCloud, TriggerOrigin: "webhook",
		Grant: unattended.Grant{
			GrantID:        "7d1f9b5c-3e4a-4b6c-8d7e-8f9a0b1c2d60",
			SensitiveTools: []unattended.Tool{{ToolkitName: "github", ToolName: "create_issue"}},
			WebhookID:      grant.WebhookID.String(), WebhookGrantID: grant.ID.String(),
		},
		Limits: unattended.Limits{Deadline: time.Hour}, ResponseMessageID: "9f3b1d7e-5a6c-4d8e-8f9a-0b1c2d3e4f61",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE elitea_runtime.run_chains SET spend_usd = 3.5 WHERE root_execution_id = $1`, strings.Repeat("d", 32)); err != nil {
		t.Fatal(err)
	}
	got, err = store.AdmitRun(ctx, localTurnProject, grant)
	if err != nil || !got.Allowed || got.SpendLeftUSD != 1.5 {
		t.Fatalf("with 3.5 of 5 spent: %+v, %v; want 1.5 left", got, err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE elitea_runtime.run_chains SET spend_usd = 5 WHERE root_execution_id = $1`, strings.Repeat("d", 32)); err != nil {
		t.Fatal(err)
	}
	got, err = store.AdmitRun(ctx, localTurnProject, grant)
	if err != nil || got.Allowed || got.Limit != GrantLimitSpendPerDay || !got.NotifyOwner {
		t.Fatalf("with the spend reached: %+v, %v", got, err)
	}
}

func TestPostgresTheCountOfAFinishedDayIsHandedOverOnce(t *testing.T) {
	store, grant, _ := newWebhookGrantUsageFixture(t, nil)
	ctx := t.Context()
	schema := "p_" + strings.ReplaceAll(localTurnProject.String(), "-", "")
	_, today := usagePeriodStarts(time.Now())
	for day, uses := range map[time.Time]int{today.Add(-24 * time.Hour): 4, today: 7} {
		if _, err := store.pool.Exec(ctx, fmt.Sprintf(
			`INSERT INTO %s.inbound_webhook_grant_usage (grant_id, period, period_start, uses) VALUES ($1, 'day', $2, $3)`, schema), grant.ID, day, uses); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := store.TakeDailyUses(ctx, localTurnProject)
	if err != nil || len(counts) != 1 || counts[0].Uses != 4 || counts[0].WebhookID != grant.WebhookID || counts[0].OwnerID != grant.OwnerID {
		t.Fatalf("the finished day: %+v, %v (today is not finished)", counts, err)
	}
	if again, err := store.TakeDailyUses(ctx, localTurnProject); err != nil || len(again) != 0 {
		t.Fatalf("the same day again: %+v, %v", again, err)
	}
}

// A withdrawal, a lapse and a limit cancel the runs that carry the grant, and
// no others.
func TestPostgresStoppingAGrantCancelsOnlyTheRunsThatCarryIt(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	ctx := t.Context()
	start := func(root, conversation, grantID, webhookGrantID string) {
		t.Helper()
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		chainGrant := unattended.Grant{
			GrantID: grantID, SensitiveTools: []unattended.Tool{{ToolkitName: "github", ToolName: "create_issue"}},
		}
		if webhookGrantID != "" {
			chainGrant.WebhookID, chainGrant.WebhookGrantID = grant.WebhookID.String(), webhookGrantID
		}
		if err := startRunChain(ctx, tx, unattended.ChainStart{
			RootExecutionID: root, ProjectID: localTurnProject, OwnerUserID: owner, ConversationUUID: conversation,
			Origin: unattended.OriginCloud, TriggerOrigin: "webhook", Grant: chainGrant,
			Limits: unattended.Limits{Deadline: time.Hour}, ResponseMessageID: uuid.NewString(),
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := store.pool.Exec(ctx, `
INSERT INTO elitea_runtime.input_bundles
    (input_bundle_id, immutable_version, resource_project_id, media_type,
     manifest_digest, manifest_size, manifest_bytes, created_by)
VALUES ($1, 'admission:'||$1, $2, 'application/x-protobuf',
        decode(repeat('61', 32), 'hex'), 1, decode('00', 'hex'), 'actor-1')
ON CONFLICT DO NOTHING`, "bundle-"+root, localTurnProject); err != nil {
			t.Fatal(err)
		}
		if _, err := store.pool.Exec(ctx, `
INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id,
    projection_project_id, actor_id, principal_ref, capability_id,
    capability_version, input_bundle_id, request_digest, idempotency_scope,
    idempotency_key, state, desired_state, admitted_at
) VALUES (
    $1, 1, 'cmd-'||$1, $2::uuid::text, $2::uuid, $2::uuid, $3, $3,
    'agent.execute.application.v1', 'v1', $4,
    decode(repeat('61', 32), 'hex'), 'scope-'||$1, 'key-'||$1, 'RUNNING', 'RUNNING', now()
)`, root, localTurnProject, owner.String(), "bundle-"+root); err != nil {
			t.Fatal(err)
		}
	}
	carrying, other := strings.Repeat("e", 32), strings.Repeat("f", 32)
	start(carrying, uuid.NewString(), uuid.NewString(), grant.ID.String())
	start(other, uuid.NewString(), uuid.NewString(), "")
	stopped, err := StopWebhookGrantRuns(ctx, store.pool, []string{grant.ID.String()})
	if err != nil || stopped != 1 {
		t.Fatalf("stopped = %d, %v; want the one run that carries the grant", stopped, err)
	}
	for root, want := range map[string]string{carrying: "CANCELLED", other: "RUNNING"} {
		var got string
		if err := store.pool.QueryRow(ctx, `SELECT desired_state FROM elitea_runtime.execution_jobs WHERE execution_id = $1`, root).Scan(&got); err != nil || got != want {
			t.Fatalf("run %s: %q, %v; want %s", root[:4], got, err, want)
		}
	}
}

// chainStartOf is the start of a webhook run that carries the grant.
func chainStartOf(root, conversation string, grant WebhookGrant, owner objectids.UserID) unattended.ChainStart {
	return unattended.ChainStart{
		RootExecutionID: root, ProjectID: localTurnProject, OwnerUserID: owner, ConversationUUID: conversation,
		Origin: unattended.OriginCloud, TriggerOrigin: "webhook",
		Grant: unattended.Grant{
			GrantID:        uuid.NewString(),
			SensitiveTools: []unattended.Tool{{ToolkitName: "github", ToolName: "create_issue"}},
			WebhookID:      grant.WebhookID.String(), WebhookGrantID: grant.ID.String(),
		},
		Limits: unattended.Limits{Deadline: time.Hour}, ResponseMessageID: uuid.NewString(),
	}
}

// A chain never starts with a grant that has ended: the grant row is held FOR
// SHARE in the transaction that writes the chain.
func TestPostgresAChainDoesNotStartWithAGrantThatHasEnded(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	ctx := t.Context()
	start := func(root string) error {
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := startRunChain(ctx, tx, chainStartOf(root, uuid.NewString(), grant, owner)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := start(strings.Repeat("1", 32)); err != nil {
		t.Fatalf("a chain with an active grant: %v", err)
	}
	if _, err := store.Withdraw(ctx, localTurnProject, grant.WebhookID, owner); err != nil {
		t.Fatal(err)
	}
	err := start(strings.Repeat("2", 32))
	refusal, ok := unattended.AsRefusal(err)
	if !ok || refusal.Reason != unattended.RefusedWebhookGrantGone {
		t.Fatalf("a chain with a withdrawn grant = %v, want the refusal %q", err, unattended.RefusedWebhookGrantGone)
	}
}

func TestPostgresAnExpiredGrantDoesNotStartAChain(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	ctx := t.Context()
	schema := "p_" + strings.ReplaceAll(localTurnProject.String(), "-", "")
	if _, err := store.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.inbound_webhook_grants SET expires_at = now() - interval '1 minute' WHERE id = $1`, schema), grant.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = startRunChain(ctx, tx, chainStartOf(strings.Repeat("3", 32), uuid.NewString(), grant, owner))
	if refusal, ok := unattended.AsRefusal(err); !ok || refusal.Reason != unattended.RefusedWebhookGrantGone {
		t.Fatalf("a chain with an expired grant = %v", err)
	}
}

// A withdrawal that comes while the chain is being written waits for it and then
// finds the chain, so it cancels the run; it does not slip between the check and
// the write.
func TestPostgresAWithdrawalWaitsForTheChainThatHoldsTheGrant(t *testing.T) {
	store, grant, owner := newWebhookGrantUsageFixture(t, nil)
	ctx := t.Context()
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	root := strings.Repeat("4", 32)
	if err := startRunChain(ctx, tx, chainStartOf(root, uuid.NewString(), grant, owner)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.Withdraw(ctx, localTurnProject, grant.WebhookID, owner)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the withdrawal did not wait for the chain that holds the grant: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the withdrawal never finished")
	}
	var chains int
	if err := store.pool.QueryRow(ctx,
		`SELECT count(*) FROM elitea_runtime.run_chains WHERE root_execution_id = $1 AND grant_json ->> 'webhook_grant_id' = $2`,
		root, grant.ID.String()).Scan(&chains); err != nil || chains != 1 {
		t.Fatalf("the chain that the withdrawal waited for: %d, %v", chains, err)
	}
}

// The place a run took in the hour comes back with UndoRun, and never goes
// below zero.
func TestPostgresUndoRunGivesBackThePlace(t *testing.T) {
	store, grant, _ := newWebhookGrantUsageFixture(t, func(g *NewWebhookGrant) { g.MaxRunsPerHour = 1 })
	ctx := t.Context()
	first, err := store.AdmitRun(ctx, localTurnProject, grant)
	if err != nil || !first.Allowed {
		t.Fatalf("first: %+v, %v", first, err)
	}
	if again, err := store.AdmitRun(ctx, localTurnProject, grant); err != nil || again.Allowed {
		t.Fatalf("the only place is taken: %+v, %v", again, err)
	}
	for range 2 { // the second call must not take the counter below zero
		if err := store.UndoRun(ctx, localTurnProject, grant.ID, first.HourStart); err != nil {
			t.Fatal(err)
		}
	}
	if retry, err := store.AdmitRun(ctx, localTurnProject, grant); err != nil || !retry.Allowed {
		t.Fatalf("after the place was given back: %+v, %v", retry, err)
	}
}

// The reads of the grant's chains use the partial index of the shared migration.
func TestPostgresTheGrantChainReadsUseTheirIndex(t *testing.T) {
	store, grant, _ := newWebhookGrantUsageFixture(t, nil)
	ctx := t.Context()
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	for name, query := range map[string]string{
		"the spend of the day": `EXPLAIN SELECT sum(spend_usd) FROM elitea_runtime.run_chains
 WHERE grant_json ? 'webhook_grant_id' AND grant_json ->> 'webhook_grant_id' = $1 AND created_at >= now()`,
		"the stop of a grant": `EXPLAIN SELECT 1 FROM elitea_runtime.run_chains AS chain
 WHERE chain.end_state IS NULL AND chain.grant_json ? 'webhook_grant_id'
   AND chain.grant_json ->> 'webhook_grant_id' = ANY(ARRAY[$1]::text[])`,
	} {
		rows, err := tx.Query(ctx, query, grant.ID.String())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		rows.Close()
		if !strings.Contains(plan.String(), "run_chains_webhook_grant") {
			t.Fatalf("%s does not use run_chains_webhook_grant:\n%s", name, plan.String())
		}
	}
}
