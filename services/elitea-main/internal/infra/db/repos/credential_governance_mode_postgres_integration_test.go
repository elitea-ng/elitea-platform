package repos

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/epoch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

func newModeStoreForTest(t *testing.T, pool *pgxpool.Pool) *CredentialGovernanceModeStore {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main-test")
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewCredentialGovernanceModeStore(pool, appender, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func modeDiscardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func modeCfgFor(revision string, mode profile.Mode, generation int64, set bool) profile.Config {
	return profile.Config{Enabled: true, ActivePolicyRevisionID: revision, BootMode: mode, BootGeneration: generation, BootGenerationSet: set}
}

func modeCountRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPostgresCredentialGovernanceModeTables covers shared 0404: the state
// row cannot move without an applied history row of its own transaction, the
// history is append-only, the second person is a CHECK, and one request may
// be pending at a time.
func TestPostgresCredentialGovernanceModeTables(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	revisions, err := NewCredentialGovernanceStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	putIntegrationRevision(t, ctx, revisions, "mode-r1")

	insertChange := func(id, from, to, state, proposer, confirmer, source string) error {
		var fromMode, confirmedBy, decided any
		if from != "" {
			fromMode = from
		}
		if confirmer != "" {
			confirmedBy = confirmer
		}
		if state != "pending" {
			decided = time.Now()
		}
		_, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_changes
    (id, from_mode, to_mode, to_revision_id, change_note, proposed_by, confirmed_by, source, state, decided_at)
VALUES ($1::uuid, $2, $3, 'mode-r1', 'a long enough note', $4, $5, $6, $7, $8)`,
			id, fromMode, to, proposer, confirmedBy, source, state, decided)
		return err
	}
	changeID := uuid.NewString()
	if err := insertChange(changeID, "", "enforce", "applied", "boot", "", "boot"); err != nil {
		t.Fatalf("a boot seed row: %v", err)
	}

	stateInsert := func(mode, last string, version int64) error {
		_, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_state (mode, policy_revision_id, version, last_change_id)
VALUES ($1, 'mode-r1', $2, $3::uuid)`, mode, version, last)
		return err
	}
	// The row cannot disagree with the change it names.
	if err := stateInsert("off", changeID, 1); err == nil {
		t.Fatal("a state whose mode differs from its change must fail")
	}
	if err := stateInsert("enforce", uuid.NewString(), 1); err == nil {
		t.Fatal("a state naming no change must fail")
	}
	if err := stateInsert("enforce", changeID, 1); err != nil {
		t.Fatalf("a state backed by its applied change: %v", err)
	}
	// One row, whatever the writer does.
	if err := stateInsert("enforce", changeID, 1); err == nil {
		t.Fatal("a second state row must fail")
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_state (id, mode, policy_revision_id, version, last_change_id)
VALUES (gen_random_uuid(), 'enforce', 'mode-r1', 1, $1::uuid)`, changeID); err == nil {
		t.Fatal("a state row with another id must fail")
	}
	// No UPDATE moves the mode without a history row.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_state SET mode = 'off', version = 2`); err == nil {
		t.Fatal("a mode update with no history row must fail")
	}
	// A pending or declined change backs nothing.
	pendingID := uuid.NewString()
	if err := insertChange(pendingID, "enforce", "audit", "pending", "alice", "", "console"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_state SET mode = 'audit', version = 2, last_change_id = $1::uuid`, pendingID); err == nil {
		t.Fatal("a pending change must not back the state")
	}
	// One request may be pending at a time.
	if err := insertChange(uuid.NewString(), "enforce", "off", "pending", "bob", "", "console"); err == nil {
		t.Fatal("a second pending request must fail")
	}
	// The proposer cannot confirm: a database CHECK, not only code.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_changes
SET state = 'applied', confirmed_by = 'alice', decided_at = now() WHERE id = $1::uuid`, pendingID); err == nil {
		t.Fatal("the proposer must not confirm their own change")
	}
	// Lowering needs a confirmer; only Off to Audit applies without one.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_changes
SET state = 'applied', decided_at = now() WHERE id = $1::uuid`, pendingID); err == nil {
		t.Fatal("a lowering must not apply without a confirmer")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_changes
SET state = 'applied', confirmed_by = 'bob', decided_at = now() WHERE id = $1::uuid`, pendingID); err != nil {
		t.Fatalf("a second person confirms: %v", err)
	}
	// The change is applied: the state moves to it, in one transaction.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE elitea_runtime.credential_governance_state
SET mode = 'audit', version = 2, last_change_id = $1::uuid`, pendingID)
		return err
	}); err != nil {
		t.Fatalf("the state follows its applied change: %v", err)
	}
	// The version only goes up.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_state SET version = 2`); err == nil {
		t.Fatal("the version must go up with every update")
	}
	// A state cannot name an older applied change once a later one applied.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_state SET mode = 'enforce', version = 3, last_change_id = $1::uuid`, changeID); err == nil {
		t.Fatal("a state must name the newest applied change")
	}
	// Off to Audit applies with no confirmer.
	offToAudit := uuid.NewString()
	if err := insertChange(offToAudit, "off", "audit", "applied", "alice", "", "console"); err != nil {
		t.Fatalf("Off to Audit only needs one person: %v", err)
	}
	// The history is append-only.
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.credential_governance_changes WHERE id = $1::uuid`, changeID); err == nil {
		t.Fatal("a history row must never be deleted")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.credential_governance_changes SET change_note = 'another long note' WHERE id = $1::uuid`, changeID); err == nil {
		t.Fatal("an applied history row is final")
	}
	if err := insertChange(uuid.NewString(), "", "enforce", "applied", "boot", "", "boot"); err == nil {
		// Two applied rows are legal; this guards the unique pending index only.
		t.Log("a second boot row is accepted as history")
	}
	// The change note is 10 to 1000 characters.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_changes
    (id, to_mode, to_revision_id, change_note, proposed_by, source, state, decided_at)
VALUES (gen_random_uuid(), 'enforce', 'mode-r1', 'short', 'boot', 'boot', 'applied', now())`); err == nil {
		t.Fatal("a change note under 10 characters must fail")
	}

	// The invalidation kind reads the version of the state row.
	reader, err := epoch.NewPostgresStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	keys := []epoch.SecurityEpoch{{Kind: epoch.KindGovernanceMode, ID: epoch.GovernanceModeID, Value: epoch.Unpinned}}
	current, err := reader.Read(ctx, keys)
	if err != nil || len(current) != 1 || current[0].Value != 2 {
		t.Fatalf("governance_mode epoch = %+v err=%v, want the state version 2", current, err)
	}
}

// TestPostgresReconcileMode runs the boot rules against the database.
func TestPostgresReconcileMode(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	revisions, err := NewCredentialGovernanceStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	putIntegrationRevision(t, ctx, revisions, "rec-r1")
	putIntegrationRevision(t, ctx, revisions, "rec-r2")
	store := newModeStoreForTest(t, pool)
	run := func(cfg profile.Config, revision string) profile.ModeBoot {
		t.Helper()
		boot, err := profile.ReconcileMode(ctx, cfg, revision, store, revisions, modeDiscardLogger())
		if err != nil {
			t.Fatal(err)
		}
		return boot
	}
	history := func() int {
		return modeCountRows(t, ctx, pool, `SELECT count(*) FROM elitea_runtime.credential_governance_changes`)
	}

	// An upgrade with no new setting: Enforce, the seed is recorded, and the
	// audit event of the seed is chained.
	boot := run(modeCfgFor("rec-r1", "", 0, false), "rec-r1")
	if boot.State.Mode != profile.ModeEnforce || boot.State.Version != 1 || history() != 1 {
		t.Fatalf("seed: %+v history=%d", boot.State, history())
	}
	if n := modeCountRows(t, ctx, pool, `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.config.changed' OR event::text LIKE '%config.credential_governance.confirmed%'`); n != 1 {
		t.Fatalf("audit outbox rows for the seed: %d, want 1", n)
	}
	// The same restart changes nothing.
	again := run(modeCfgFor("rec-r1", "", 0, false), "rec-r1")
	if again.State != boot.State || history() != 1 {
		t.Fatalf("a restart changed the state: %+v history=%d", again.State, history())
	}
	// A leftover MODE=audit with no raised generation is ignored and shown.
	ignored := run(modeCfgFor("rec-r1", profile.ModeAudit, 0, false), "rec-r1")
	if ignored.State.Mode != profile.ModeEnforce || len(ignored.Ignored) != 1 || history() != 1 {
		t.Fatalf("leftover variable: %+v ignored=%+v", ignored.State, ignored.Ignored)
	}
	// A raised generation applies it, with no second person, as a boot change.
	lowered := run(modeCfgFor("rec-r1", profile.ModeAudit, 1, true), "rec-r1")
	if lowered.State.Mode != profile.ModeAudit || lowered.State.BootGeneration != 1 || lowered.State.Version != 2 || history() != 2 {
		t.Fatalf("raised generation: %+v history=%d", lowered.State, history())
	}
	var source, from, to string
	if err := pool.QueryRow(ctx, `SELECT source, from_mode, to_mode FROM elitea_runtime.credential_governance_changes ORDER BY seq DESC LIMIT 1`).Scan(&source, &from, &to); err != nil || source != "boot" || from != "enforce" || to != "audit" {
		t.Fatalf("history row: %q %q %q %v", source, from, to, err)
	}
	// An old pod (generation 0) that restarts late cannot put Enforce back.
	old := run(modeCfgFor("rec-r1", profile.ModeEnforce, 0, true), "rec-r1")
	if old.State.Mode != profile.ModeAudit || history() != 2 {
		t.Fatalf("old pod changed the mode: %+v", old.State)
	}
	// A new revision without a raised generation is ignored; with one it applies.
	same := run(modeCfgFor("rec-r2", "", 1, true), "rec-r2")
	if same.State.PolicyRevisionID != "rec-r1" || len(same.Ignored) != 1 {
		t.Fatalf("revision without generation: %+v ignored=%+v", same.State, same.Ignored)
	}
	revised := run(modeCfgFor("rec-r2", "", 2, true), "rec-r2")
	if revised.State.PolicyRevisionID != "rec-r2" || revised.State.Mode != profile.ModeAudit {
		t.Fatalf("revision with generation: %+v", revised.State)
	}

	// A lost state row on a deployment with history boots Enforce, whatever
	// MODE says without a raised generation.
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.credential_governance_state`); err != nil {
		t.Fatal(err)
	}
	lost := run(modeCfgFor("rec-r2", profile.ModeOff, 2, true), "rec-r2")
	if lost.State.Mode != profile.ModeEnforce || len(lost.Ignored) != 1 {
		t.Fatalf("lost row: %+v ignored=%+v", lost.State, lost.Ignored)
	}
	// The reader answers what the store holds, through the cache.
	reader, err := profile.NewCachedModeReader(store, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := reader.Mode(ctx); got != profile.ModeEnforce {
		t.Fatalf("reader = %q", got)
	}
}

// TestPostgresModeReaderIsEnforceWithNoRow is the fail-closed read: a missing
// row, and a database that cannot be read, answer Enforce.
func TestPostgresModeReaderIsEnforceWithNoRow(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store := newModeStoreForTest(t, pool)
	if _, err := store.ReadModeState(ctx); !errors.Is(err, profile.ErrNoModeState) {
		t.Fatalf("no row: err = %v", err)
	}
	reader, _ := profile.NewCachedModeReader(store, 0, nil, nil)
	if got := reader.Mode(ctx); got != profile.ModeEnforce {
		t.Fatalf("no row: mode = %q", got)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	failing, _ := profile.NewCachedModeReader(store, 0, nil, nil)
	if got := failing.Mode(cancelled); got != profile.ModeEnforce {
		t.Fatalf("failed read: mode = %q", got)
	}
}

func modePinRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, executionID string) (revision string, found bool) {
	t.Helper()
	var revisionID *string
	err := pool.QueryRow(ctx, `SELECT policy_revision_id FROM elitea_runtime.execution_admission_profiles
WHERE execution_id = $1 AND profile = 'elitea.credential-profile.governed.v1'`, executionID).Scan(&revisionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return *revisionID, true
}

// TestPostgresPinFollowsTheResolvedMode: in Off and Audit only a fresh run
// gets no pin and no security context; in Enforce it is pinned to the boot
// revision exactly as before; a continuation of a governed run copies its
// predecessor's pin in every mode.
func TestPostgresPinFollowsTheResolvedMode(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	revisions, err := NewCredentialGovernanceStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	r1 := putIntegrationRevision(t, ctx, revisions, "pin-r1")
	r2 := putIntegrationRevision(t, ctx, revisions, "pin-r2")
	now := time.Now().UTC()
	facts := securityContextFacts{tenantProjectID: 7, actorID: "5", admittedAt: now}

	admit := func(admission profile.Admission, mode profile.Mode, pin admissionPin) securitycontext.Reference {
		t.Helper()
		var out securitycontext.Reference
		runCtx := ctx
		if mode != "" {
			runCtx = profile.WithResolution(ctx, profile.Resolution{Mode: mode})
		}
		if err := pgx.BeginFunc(runCtx, pool, func(tx pgx.Tx) error {
			var err error
			out, err = admitExecutionProfile(runCtx, tx, pgxRows(tx), admission, pin, facts)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	booted := profile.GovernedAdmission(r2)

	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		id := "fresh-" + string(mode)
		if ref := admit(booted, mode, admissionPin{executionID: id}); ref.ContentID != "" {
			t.Fatalf("%s: a fresh run got a security context", mode)
		}
		if _, found := modePinRow(t, ctx, pool, id); found {
			t.Fatalf("%s: a fresh run was pinned governed", mode)
		}
		if modeCountRows(t, ctx, pool, `SELECT count(*) FROM elitea_runtime.execution_security_contexts WHERE execution_id = $1`, id) != 0 {
			t.Fatalf("%s: a security context was stored", mode)
		}
	}
	// Enforce, and no carried resolution (today's callers): the boot revision.
	for _, mode := range []profile.Mode{profile.ModeEnforce, ""} {
		id := "fresh-enforce-" + string(mode)
		if ref := admit(booted, mode, admissionPin{executionID: id}); ref.ContentID == "" {
			t.Fatalf("enforce %q: no security context", mode)
		}
		if revision, found := modePinRow(t, ctx, pool, id); !found || revision != "pin-r2" {
			t.Fatalf("enforce %q: pin = %q found=%v, want the boot revision", mode, revision, found)
		}
	}

	// A run admitted governed under an older revision, then the mode lowered:
	// its continuation copies the predecessor's pin and keeps its revision.
	scope := "agent-response:conv:resp"
	older := profile.GovernedAdmission(r1)
	admit(older, profile.ModeEnforce, admissionPin{executionID: "first-turn", continuationScope: scope})
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit, profile.ModeEnforce} {
		id := "resume-" + string(mode)
		ref := admit(booted, mode, admissionPin{executionID: id, continuationScope: scope, continuation: true})
		if revision, found := modePinRow(t, ctx, pool, id); !found || revision != "pin-r1" {
			t.Fatalf("%s: continuation pin = %q found=%v, want its predecessor's revision", mode, revision, found)
		}
		if ref.ContentID == "" {
			t.Fatalf("%s: a governed continuation has no security context", mode)
		}
	}
	// A continuation of a run that was never governed stays legacy in Off.
	admit(booted, profile.ModeOff, admissionPin{executionID: "legacy-turn", continuationScope: "agent-response:other:resp"})
	admit(booted, profile.ModeOff, admissionPin{executionID: "legacy-resume", continuationScope: "agent-response:other:resp", continuation: true})
	if _, found := modePinRow(t, ctx, pool, "legacy-resume"); found {
		t.Fatal("a continuation of a legacy run was pinned governed")
	}
}

// TestPostgresChildCopiesItsGovernedParentsPinInEveryMode: the code-job
// toolkit calls of a run in flight stay governed after the mode is lowered.
func TestPostgresChildCopiesItsGovernedParentsPinInEveryMode(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	revisions, err := NewCredentialGovernanceStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	r1 := putIntegrationRevision(t, ctx, revisions, "child-r1")
	r2 := putIntegrationRevision(t, ctx, revisions, "child-r2")
	now := time.Now().UTC()
	facts := securityContextFacts{tenantProjectID: 7, actorID: "5", admittedAt: now}
	booted := profile.GovernedAdmission(r2)

	// The parent was admitted governed under the older revision, with a context.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := admitExecutionProfile(ctx, tx, pgxRows(tx), profile.GovernedAdmission(r1),
			admissionPin{executionID: "mode-parent"}, facts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A parent that was admitted legacy.
	if err := pgx.BeginFunc(profile.WithResolution(ctx, profile.Resolution{Mode: profile.ModeOff}), pool, func(tx pgx.Tx) error {
		_, err := admitExecutionProfile(profile.WithResolution(ctx, profile.Resolution{Mode: profile.ModeOff}), tx, pgxRows(tx), booted,
			admissionPin{executionID: "mode-legacy-parent"}, facts)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	child := func(mode profile.Mode, executionID, parent string) securitycontext.Reference {
		t.Helper()
		runCtx := profile.WithResolution(ctx, profile.Resolution{Mode: mode})
		var out securitycontext.Reference
		if err := pgx.BeginFunc(runCtx, pool, func(tx pgx.Tx) error {
			var err error
			out, err = admitChildExecutionProfile(runCtx, tx, pgxRows(tx), booted,
				admissionPin{executionID: executionID}, facts, parent)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit, profile.ModeEnforce} {
		id := "child-of-governed-" + string(mode)
		ref := child(mode, id, "mode-parent")
		if revision, found := modePinRow(t, ctx, pool, id); !found || revision != "child-r1" {
			t.Fatalf("%s: child pin = %q found=%v, want the parent's revision", mode, revision, found)
		}
		if ref.ContentID == "" {
			t.Fatalf("%s: the child has no stored security context", mode)
		}
	}
	// A child of a legacy parent follows the mode, as before.
	if ref := child(profile.ModeOff, "child-of-legacy-off", "mode-legacy-parent"); ref.ContentID != "" {
		t.Fatal("a child of a legacy parent got a context in Off")
	}
	if _, found := modePinRow(t, ctx, pool, "child-of-legacy-off"); found {
		t.Fatal("a child of a legacy parent was pinned governed in Off")
	}
	if revision, found := modePinRow(t, ctx, pool, "child-of-legacy-enforce"); found {
		t.Fatalf("unexpected pin %q", revision)
	}
	child(profile.ModeEnforce, "child-of-legacy-enforce", "mode-legacy-parent")
	if revision, found := modePinRow(t, ctx, pool, "child-of-legacy-enforce"); !found || revision != "child-r2" {
		t.Fatalf("a child of a legacy parent in Enforce = %q found=%v, want the boot revision", revision, found)
	}
	// A flag-off process is as before: no parent pin is copied.
	legacy := profile.LegacyAdmission(true)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := admitChildExecutionProfile(ctx, tx, pgxRows(tx), legacy,
			admissionPin{executionID: "child-flag-off"}, facts, "mode-parent")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, found := modePinRow(t, ctx, pool, "child-flag-off"); found {
		t.Fatal("a flag-off process copied a parent pin")
	}
}
