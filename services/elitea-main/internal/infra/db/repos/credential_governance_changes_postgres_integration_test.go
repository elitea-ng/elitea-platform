package repos

// The mode change store and the would-deny aggregate (ADR-0039 Amendment 2,
// A2.2 and A2.6; issue 4133) against a REAL migrated database. It SKIPS
// without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/epoch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/modechange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

type modeRecordingNotifier struct{ changes []epoch.Change }

func (n *modeRecordingNotifier) Notify(_ context.Context, changes ...epoch.Change) {
	n.changes = append(n.changes, changes...)
}

func newChangesForTest(t *testing.T, pool *pgxpool.Pool, notify epoch.Notifier) *CredentialGovernanceChanges {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main-test")
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewCredentialGovernanceChanges(pool, appender, notify)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// seedMode writes the boot seed so the console has a state to move.
func seedMode(t *testing.T, ctx context.Context, pool *pgxpool.Pool, mode profile.Mode) {
	t.Helper()
	revisions, err := NewCredentialGovernanceStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	putIntegrationRevision(t, ctx, revisions, "chg-r1")
	if _, err := profile.ReconcileMode(ctx, modeCfgFor("chg-r1", mode, 1, true), "chg-r1", newModeStoreForTest(t, pool), revisions, modeDiscardLogger()); err != nil {
		t.Fatal(err)
	}
}

func okProbes() modechange.Probes {
	ok := func(context.Context) error { return nil }
	zero := func(context.Context) (int64, error) { return 0, nil }
	return modechange.Probes{
		Revision: ok, SecretStore: ok, AuditOutbox: ok, ActiveBindings: func(context.Context) (int64, error) { return 1, nil },
		UserIdentityVerified: func(context.Context) (bool, error) { return true, nil },
		WouldDeny:            func(context.Context, time.Time) (int64, error) { return 0, nil },
		PausedLegacyRuns:     zero, GovernedRunsInFlight: zero,
	}
}

func auditActions(t *testing.T, ctx context.Context, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT event->'data'->>'action' FROM elitea_runtime.security_audit_outbox
WHERE event->'data'->>'action' LIKE 'config.credential_governance.%' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
	}
	return actions
}

const goodNote = "switching on for the quarterly review"

// Enforce to Audit only needs a second person, lowers the mode, raises the
// weakening signal in the same transaction, and tells the replicas.
func TestPostgresModeChangeLowerNeedsASecondPersonAndSignalsTheWeakening(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	seedMode(t, ctx, pool, profile.ModeEnforce)
	notifier := &modeRecordingNotifier{}
	store := newChangesForTest(t, pool, notifier)
	service, err := modechange.NewService(store, okProbes(), false, "chg-r1")
	if err != nil {
		t.Fatal(err)
	}

	proposed, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeAudit, Note: goodNote})
	if err != nil || proposed.State != "pending" {
		t.Fatalf("propose: %+v %v", proposed, err)
	}
	// The mode has not moved, and a second request is refused.
	if state, _ := store.ModeState(ctx); state.Mode != profile.ModeEnforce {
		t.Fatalf("a pending request moved the mode: %+v", state)
	}
	if _, _, err := service.Propose(ctx, "8", modechange.ProposeRequest{Target: profile.ModeOff, Note: goodNote}); !errors.Is(err, modechange.ErrPendingExists) {
		t.Fatalf("one pending request at a time: %v", err)
	}
	// The proposer cannot confirm; the table agrees past the code.
	if _, err := service.Confirm(ctx, "7", proposed.ID, nil); !errors.Is(err, modechange.ErrSamePerson) {
		t.Fatalf("the proposer confirms: %v", err)
	}
	if _, err := store.Decide(ctx, modechange.Decision{ID: proposed.ID, Outcome: modechange.OutcomeApplied, Actor: "7"}); !errors.Is(err, modechange.ErrSamePerson) {
		t.Fatalf("the store refuses the proposer too: %v", err)
	}
	applied, err := service.Confirm(ctx, "8", proposed.ID, nil)
	if err != nil || applied.State != "applied" || applied.ConfirmedBy != "8" || applied.AuditChainPosition == nil {
		t.Fatalf("confirm: %+v %v", applied, err)
	}
	state, err := store.ModeState(ctx)
	if err != nil || state.Mode != profile.ModeAudit || state.LastChangeID != applied.ID {
		t.Fatalf("state: %+v %v", state, err)
	}
	if len(notifier.changes) != 1 || notifier.changes[0].Epoch.Kind != epoch.KindGovernanceMode || notifier.changes[0].Epoch.Value != state.Version {
		t.Fatalf("the replicas were not told: %+v", notifier.changes)
	}
	// Both audit events exist; the confirmation carries the weakening reason
	// and no note text.
	actions := auditActions(t, ctx, pool)
	if got := strings.Join(actions[len(actions)-2:], ","); got != ActionGovernanceProposed+","+ActionGovernanceConfirmed {
		t.Fatalf("audit actions: %v", actions)
	}
	var weakened int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event->'data'->>'action' = $1 AND event::text LIKE '%control_disabled:credential_governance_weakened%'
  AND event::text NOT LIKE '%quarterly%'`, ActionGovernanceConfirmed).Scan(&weakened); err != nil || weakened != 1 {
		t.Fatalf("weakening reason on the confirmation: %d %v", weakened, err)
	}
}

// Off to Audit only is applied by the proposal itself; declining and
// cancelling end a request without moving the mode; a request expires.
func TestPostgresModeChangeOffToAuditCancelDeclineAndExpiry(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	seedMode(t, ctx, pool, profile.ModeOff)
	store := newChangesForTest(t, pool, nil)
	service, err := modechange.NewService(store, okProbes(), false, "chg-r1")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	service.SetClock(func() time.Time { return now })

	applied, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeAudit, Note: goodNote})
	if err != nil || applied.State != "applied" {
		t.Fatalf("Off to Audit only applies at once: %+v %v", applied, err)
	}
	if state, _ := store.ModeState(ctx); state.Mode != profile.ModeAudit {
		t.Fatalf("state after Off to Audit only: %+v", state)
	}
	// A note outside 10 to 1000 characters, and a change to the same mode.
	if _, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: "short"}); !errors.Is(err, modechange.ErrNoteInvalid) {
		t.Fatalf("short note: %v", err)
	}
	if _, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeAudit, Note: goodNote}); !errors.Is(err, modechange.ErrUnchanged) {
		t.Fatalf("same mode: %v", err)
	}
	// Only the proposer cancels; another person declines.
	first, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Cancel(ctx, "8", first.ID); !errors.Is(err, modechange.ErrProposerOnly) {
		t.Fatalf("cancel by another person: %v", err)
	}
	if cancelled, err := service.Cancel(ctx, "7", first.ID); err != nil || cancelled.State != "cancelled" {
		t.Fatalf("cancel: %+v %v", cancelled, err)
	}
	second, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Decline(ctx, "7", second.ID); !errors.Is(err, modechange.ErrSamePerson) {
		t.Fatalf("decline by the proposer: %v", err)
	}
	if declined, err := service.Decline(ctx, "8", second.ID); err != nil || declined.State != "declined" {
		t.Fatalf("decline: %+v %v", declined, err)
	}
	if state, _ := store.ModeState(ctx); state.Mode != profile.ModeAudit {
		t.Fatalf("declined and cancelled requests moved the mode: %+v", state)
	}
	// A request nobody answers expires after 24 hours.
	third, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote})
	if err != nil {
		t.Fatal(err)
	}
	service.SetClock(func() time.Time { return now.Add(25 * time.Hour) })
	if _, err := service.Confirm(ctx, "8", third.ID, nil); !errors.Is(err, modechange.ErrExpired) {
		t.Fatalf("an expired request is confirmed: %v", err)
	}
	if state, _ := store.ModeState(ctx); state.Mode != profile.ModeAudit {
		t.Fatalf("an expired request moved the mode: %+v", state)
	}
	changes, total, err := service.History(ctx, 50, 0)
	if err != nil || total != int64(len(changes)) || total < 5 {
		t.Fatalf("history: %d %d %v", len(changes), total, err)
	}
}

// The lock refuses a change; a blocking check refuses a rise but never a
// move down; a rise to Enforce must acknowledge the would-deny count.
func TestPostgresModeChangeLockPreflightAndAcknowledgement(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	seedMode(t, ctx, pool, profile.ModeAudit)
	store := newChangesForTest(t, pool, nil)

	locked, err := modechange.NewService(store, okProbes(), true, "chg-r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := locked.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote}); !errors.Is(err, modechange.ErrLocked) {
		t.Fatalf("locked: %v", err)
	}

	probes := okProbes()
	probes.WouldDeny = func(context.Context, time.Time) (int64, error) { return 3, nil }
	service, err := modechange.NewService(store, probes, false, "chg-r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote}); !errors.Is(err, modechange.ErrAcknowledgementRequired) {
		t.Fatalf("no acknowledgement: %v", err)
	}
	wrong := int64(2)
	if _, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote, AcknowledgedWouldDeny: &wrong}); !errors.Is(err, modechange.ErrAcknowledgementRequired) {
		t.Fatalf("the wrong count: %v", err)
	}
	three := int64(3)
	proposed, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote, AcknowledgedWouldDeny: &three})
	if err != nil {
		t.Fatal(err)
	}
	// The confirmer acknowledges the count too.
	if _, err := service.Confirm(ctx, "8", proposed.ID, nil); !errors.Is(err, modechange.ErrAcknowledgementRequired) {
		t.Fatalf("confirm with no acknowledgement: %v", err)
	}
	if _, err := service.Cancel(ctx, "7", proposed.ID); err != nil {
		t.Fatal(err)
	}

	// A failing secret store blocks a rise and never a move down.
	broken := okProbes()
	broken.SecretStore = func(context.Context) error { return errors.New("down") }
	blocked, err := modechange.NewService(store, broken, false, "chg-r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := blocked.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeEnforce, Note: goodNote}); !errors.Is(err, modechange.ErrPreflightBlocked) {
		t.Fatalf("a rise with a failing check: %v", err)
	}
	if _, _, err := blocked.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeOff, Note: goodNote}); err != nil {
		t.Fatalf("a move down is never blocked: %v", err)
	}
}

// Would-deny: one aggregate row per group, one audit event per group per 24
// hours, and the list counts reasons.
func TestPostgresWouldDenyAggregateWritesOneEventPerGroupPerDay(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	appender, err := securityaudit.NewPostgresAppender("elitea-main-test")
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewCredentialWouldDenyStore(pool, appender)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	store.now = func() time.Time { return now }
	denied := WouldDeny{TenantProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(5), ToolkitID: objectids.ToolkitIDFromTestNumber(11), Reasons: []string{"credential_grant_missing", "toolkit_not_bound"}}
	for range 3 {
		if err := store.Record(ctx, denied); err != nil {
			t.Fatal(err)
		}
	}
	events := func() int {
		return modeCountRows(t, ctx, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event->'data'->>'action' = $1`, ActionCredentialWouldDeny)
	}
	if n := events(); n != 1 {
		t.Fatalf("events after 3 occurrences in a day: %d", n)
	}
	// The order of the reasons does not make a second group.
	denied.Reasons = []string{"toolkit_not_bound", "credential_grant_missing"}
	if err := store.Record(ctx, denied); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if err := store.Record(ctx, denied); err != nil {
		t.Fatal(err)
	}
	if n := events(); n != 2 {
		t.Fatalf("events after a day: %d", n)
	}
	if err := store.Record(ctx, WouldDeny{TenantProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(5), ToolkitID: objectids.ToolkitIDFromTestNumber(12), Reasons: []string{"binding_not_active"}}); err != nil {
		t.Fatal(err)
	}
	page, err := store.List(ctx, WouldDenyFilter{Limit: 50})
	if err != nil || page.Total != 2 || len(page.Rows) != 2 || page.ReasonCount["toolkit_not_bound"] != 1 || page.ReasonCount["binding_not_active"] != 1 {
		t.Fatalf("list: %+v %v", page, err)
	}
	var occurrences int64
	if err := pool.QueryRow(ctx, `SELECT occurrences FROM elitea_runtime.credential_would_deny WHERE toolkit_id = '00000000-0000-0000-0000-000000000011'`).Scan(&occurrences); err != nil || occurrences != 5 {
		t.Fatalf("occurrences: %d %v", occurrences, err)
	}
	since, err := store.CountSince(ctx, now.Add(-time.Hour))
	if err != nil || since != 2 {
		t.Fatalf("count since: %d %v", since, err)
	}
}

// The mode a request was judged against is checked again under the lock. A
// one-person Off to Audit only that was judged while the mode was Off must not
// apply once the mode is Enforce: it would lower Enforce with one person.
func TestPostgresModeChangeRefusesARequestJudgedAgainstAnOlderMode(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	seedMode(t, ctx, pool, profile.ModeEnforce)
	store := newChangesForTest(t, pool, nil)
	_, err := store.Create(ctx, modechange.NewChange{
		FromMode: profile.ModeOff, ToMode: profile.ModeAudit, FromRevisionID: "chg-r1", ToRevisionID: "chg-r1",
		Note: goodNote, Proposer: "7", ExpiresAt: time.Now().Add(time.Hour), ApplyNow: true,
	})
	if !errors.Is(err, modechange.ErrPreflightChanged) {
		t.Fatalf("a request judged against Off while the mode is Enforce = %v", err)
	}
	if state, _ := store.ModeState(ctx); state.Mode != profile.ModeEnforce {
		t.Fatalf("the mode moved to %q", state.Mode)
	}

	// A waiting request is refused at its confirmation when the mode moved
	// under it (a boot change applied while it waited).
	service, err := modechange.NewService(store, okProbes(), false, "chg-r1")
	if err != nil {
		t.Fatal(err)
	}
	proposed, _, err := service.Propose(ctx, "7", modechange.ProposeRequest{Target: profile.ModeAudit, Note: goodNote})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
WITH moved AS (
  INSERT INTO elitea_runtime.credential_governance_changes
    (id, from_mode, to_mode, from_revision_id, to_revision_id, change_note, proposed_by, source, state, decided_at)
  VALUES ('00000000-0000-4000-8000-000000000a01', 'enforce', 'off', 'chg-r1', 'chg-r1', 'boot configuration', 'boot', 'boot', 'applied', now())
  RETURNING id)
UPDATE elitea_runtime.credential_governance_state
SET mode = 'off', last_change_id = (SELECT id FROM moved), version = version + 1`); err != nil {
		t.Fatalf("move the mode out of band: %v", err)
	}
	if _, err := store.Decide(ctx, modechange.Decision{ID: proposed.ID, Outcome: modechange.OutcomeApplied, Actor: "8"}); !errors.Is(err, modechange.ErrPreflightChanged) {
		t.Fatalf("a confirmation after the mode moved = %v", err)
	}
}
