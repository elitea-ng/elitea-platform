package audit

// The recorded chain exception of shared 0345 (ADR-0058 E11.1c, issue 2710):
// the append-only trigger admits an erasure of user_email and entity_name
// under elitea.audit_erasure and nothing else, the erasure record is written
// by that path only, and VerifyChain reports an erased row in Erased, keeps
// walking past it, and still breaks on a forged hash.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// anaGUID is the person of the rows that carry the number 7: the map of the
// switch (elitea_audit.guid_number_map) says so, as it does after an upgrade.
var anaGUID = mustUserID("4a1a0000-0000-4000-8000-000000000007")

func mustUserID(text string) objectids.UserID {
	id, err := objectids.ParseUserID(text)
	if err != nil {
		panic(err)
	}
	return id
}

// mapPerson writes what the switch writes for one person: the number and the GUID.
func mapPerson(t *testing.T, pool *pgxpool.Pool, number int64, guid objectids.UserID) {
	t.Helper()
	for _, statement := range []string{
		`CREATE SCHEMA IF NOT EXISTS elitea_audit`,
		`CREATE TABLE IF NOT EXISTS elitea_audit.guid_number_map (
    kind text NOT NULL, old_project_number bigint NOT NULL, old_number bigint NOT NULL, guid uuid NOT NULL,
    old_digest bytea, new_digest bytea, run_id text NOT NULL,
    PRIMARY KEY (kind, old_project_number, old_number))`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_audit.guid_number_map (kind, old_project_number, old_number, guid, run_id)
VALUES ('user', 0, $1, $2::uuid, 'test') ON CONFLICT DO NOTHING`, number, guid.String()); err != nil {
		t.Fatal(err)
	}
}

// applyMigrationFile runs one embedded migration file as the runner would
// (the runner wraps it in a transaction; a file is valid on its own).
func applyMigrationFile(t *testing.T, pool *pgxpool.Pool, file string) {
	t.Helper()
	body, err := platformmigrations.Files.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply %s: %v", file, err)
	}
}

// chainV1Rows rebuilds the chain as it was before 0276 (0206's functions,
// no forms), lets seed write rows hashed in form v1, then applies 0276, 0336
// and 0345 again, the files the runner applied: later rows are hashed in v2
// and v3 and the erasure path is installed.
func chainV1Rows(t *testing.T, pool *pgxpool.Pool, seed func()) {
	t.Helper()
	applyMigrationFile(t, pool, "shared/0206_audit_events_chain.sql")
	if _, err := pool.Exec(context.Background(), `DROP TABLE elitea_runtime.audit_events_chain_forms`); err != nil {
		t.Fatal(err)
	}
	seed()
	for _, file := range []string{
		"shared/0276_audit_events_chain_form_v2.sql",
		"shared/0336_audit_events_chain_form_v3.sql",
		"shared/0345_audit_events_erasure_and_indexes.sql",
	} {
		applyMigrationFile(t, pool, file)
	}
}

func insertPersonRow(t *testing.T, pool *pgxpool.Pool, action string, userID int64, email, entityType string, entityID int64, entityName string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error, user_id, user_email,
                                 entity_type, entity_id, entity_name)
VALUES ($1, 'api', $2, 1.5, false, $3, nullif($4, ''), nullif($5, ''), nullif($6::bigint, 0), nullif($7, ''))
RETURNING id`, time.Now().UTC(), action, userID, email, entityType, entityID, entityName).Scan(&id); err != nil {
		t.Fatalf("insert %q: %v", action, err)
	}
	return id
}

// underErasure runs statement in a transaction with the erasure setting on.
func underErasure(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) error {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('elitea.audit_erasure', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func erasedColumns(t *testing.T, pool *pgxpool.Pool, auditID int64) []string {
	t.Helper()
	var columns []string
	err := pool.QueryRow(context.Background(), `
SELECT erased_columns FROM elitea_runtime.audit_events_chain_erasures WHERE audit_id = $1`, auditID).Scan(&columns)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return columns
}

func TestTheErasureSettingAdmitsOnlyANullEmailOrEntityName(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	var v1 int64
	chainV1Rows(t, pool, func() {
		v1 = insertPersonRow(t, pool, "POST /v1", 7, "ana@example.com", "user", 7, "ana@example.com")
	})

	// Without the setting the email of a v1 row is still guarded.
	if _, err := pool.Exec(ctx, `UPDATE centry.audit_events SET user_email = NULL WHERE id = $1`, v1); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE of a v1 row's user_email without the setting: err = %v, want the append-only refusal", err)
	}
	// With it, nothing but NULL, and nothing else the form hashes.
	for _, refused := range []string{
		`UPDATE centry.audit_events SET user_email = 'other@example.com' WHERE id = $1`,
		`UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = $1`,
		`UPDATE centry.audit_events SET user_email = NULL, action = 'POST /forged' WHERE id = $1`,
		`UPDATE centry.audit_events SET entity_name = 'someone else' WHERE id = $1`,
		`UPDATE centry.audit_events SET user_id = '00000000-0000-0000-0000-000000000008', user_email = NULL WHERE id = $1`,
	} {
		if err := underErasure(t, pool, refused, v1); err == nil || !strings.Contains(err.Error(), "erasure path") {
			t.Fatalf("%s under the erasure setting: err = %v, want a refusal", refused, err)
		}
	}
	if columns := erasedColumns(t, pool, v1); columns != nil {
		t.Fatalf("a refused UPDATE left an erasure record: %v", columns)
	}
	if err := underErasure(t, pool, `UPDATE centry.audit_events SET user_email = NULL WHERE id = $1`, v1); err != nil {
		t.Fatalf("erase user_email: %v", err)
	}
	if got := erasedColumns(t, pool, v1); strings.Join(got, ",") != "user_email" {
		t.Fatalf("erasure record after user_email = %v", got)
	}
	if err := underErasure(t, pool, `UPDATE centry.audit_events SET entity_name = NULL WHERE id = $1`, v1); err != nil {
		t.Fatalf("erase entity_name: %v", err)
	}
	if got := erasedColumns(t, pool, v1); strings.Join(got, ",") != "entity_name,user_email" {
		t.Fatalf("erasure record after entity_name = %v", got)
	}

	// The record is written by the erasure path only and goes only with its
	// link. The row it is forged for is another chained row with no record,
	// so only the guard can refuse it (not a missing row or a key conflict).
	other := insertPersonRow(t, pool, "POST /other", 3, "", "", 0, "")
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_events_chain_erasures (audit_id, erased_columns) VALUES ($1, ARRAY['user_email'])`,
		other); err == nil || !strings.Contains(err.Error(), "erasure path only") {
		t.Fatalf("an erasure record written outside the erasure path: err = %v, want the guard's refusal", err)
	}
	// The setting alone does not let a session write one either: only the
	// trigger, from inside the erasing UPDATE.
	if err := underErasure(t, pool, `
INSERT INTO elitea_runtime.audit_events_chain_erasures (audit_id, erased_columns, residual_hash)
VALUES ($1, ARRAY['user_email'], sha256(''::bytea))`, other); err == nil || !strings.Contains(err.Error(), "erasure path only") {
		t.Fatalf("an erasure record written under the setting outside the trigger: err = %v, want the guard's refusal", err)
	}
	if err := underErasure(t, pool, `
UPDATE elitea_runtime.audit_events_chain_erasures SET residual_hash = sha256(''::bytea) WHERE audit_id = $1`, v1); err == nil ||
		!strings.Contains(err.Error(), "erasure path only") {
		t.Fatalf("an erasure record rewritten under the setting outside the trigger: err = %v, want the guard's refusal", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_events_chain_erasures WHERE audit_id = $1`, v1); err == nil ||
		!strings.Contains(err.Error(), "only with its link") {
		t.Fatalf("an erasure record deleted while its link is stored: err = %v, want the guard's refusal", err)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Erased != 1 {
		t.Fatalf("chain after the erasure: %+v (break %+v)", report, report.Break)
	}
}

func TestAnErasedV1RowIsReportedAsErasedAndTheChainContinues(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	mapPerson(t, pool, 7, anaGUID)
	var erased, after int64
	chainV1Rows(t, pool, func() {
		insertPersonRow(t, pool, "POST /before", 3, "keep@example.com", "", 0, "")
		erased = insertPersonRow(t, pool, "POST /erased", 7, "Ana@Example.com", "", 0, "")
		after = insertPersonRow(t, pool, "POST /after", 3, "keep@example.com", "", 0, "")
	})
	insertPersonRow(t, pool, "POST /v3", 3, "", "", 0, "")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ErasePerson(ctx, tx, objectids.UserIDFromTestNumber(7), "ana@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if result.Deferred || result.Rows != 1 {
		t.Fatalf("ErasePerson = %+v, want one row, not deferred", result)
	}
	var email *string
	if err := pool.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE id = $1`, erased).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email != nil {
		t.Fatalf("the erased row still holds %q", *email)
	}

	report := verify(t, pool, 0, 0)
	if report.Break != nil || report.Erased != 1 || report.Checked != 3 {
		t.Fatalf("chain with one erased row: %+v (break %+v), want 3 checked and 1 erased", report, report.Break)
	}

	// A value written back into an erased column is checked in full.
	pastTheGuard(t, pool, `UPDATE centry.audit_events SET user_email = 'forged@example.com' WHERE id = $1`, erased)
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.Seq != erased ||
		!strings.Contains(report.Break.Reason, "hash does not match") {
		t.Fatalf("an erased row given a new email: break %+v", report.Break)
	}
	pastTheGuard(t, pool, `UPDATE centry.audit_events SET user_email = NULL WHERE id = $1`, erased)

	// Another column of the erased row changed later: its content no longer
	// matches the residual hash of its erasure record.
	pastTheGuard(t, pool, `UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = $1`, erased)
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.Seq != erased ||
		!strings.Contains(report.Break.Reason, "erasure record") {
		t.Fatalf("an erased row with another column changed: break %+v", report.Break)
	}
	pastTheGuard(t, pool, `UPDATE centry.audit_events SET action = 'POST /erased' WHERE id = $1`, erased)
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Erased != 1 {
		t.Fatalf("the restored erased row: %+v (break %+v)", report, report.Break)
	}

	// Forging the stored hash of the row after the erased one is still a break.
	forgeStoredHash(t, pool, after)
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.Seq != after ||
		!strings.Contains(report.Break.Reason, "hash does not match") {
		t.Fatalf("forged hash after the erased row: break %+v", report.Break)
	}
}

func TestAForgedHashOfTheErasedRowBreaksAtTheNextRow(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	var erased, after int64
	chainV1Rows(t, pool, func() {
		erased = insertPersonRow(t, pool, "POST /erased", 7, "ana@example.com", "", 0, "")
		after = insertPersonRow(t, pool, "POST /after", 3, "keep@example.com", "", 0, "")
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ErasePerson(ctx, tx, objectids.UserIDFromTestNumber(7), "ana@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The erased row's content is not recomputed, but the next row links to
	// the hash it was written with: a rewritten stored hash breaks there.
	forgeStoredHash(t, pool, erased)
	if report := verify(t, pool, 0, 0); report.Break == nil || report.Break.Seq != after ||
		!strings.Contains(report.Break.Reason, "prev_hash") {
		t.Fatalf("forged stored hash of the erased row: break %+v", report.Break)
	}
}

func TestAnErasureUnderAUserHoldIsDeferredUntilTheRelease(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	mapPerson(t, pool, 7, anaGUID)
	var row int64
	chainV1Rows(t, pool, func() {
		row = insertPersonRow(t, pool, "POST /held", 7, "ana@example.com", "", 0, "")
	})
	var hold int64
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', '00000000-0000-0000-0000-000000000007', 'litigation', '00000000-0000-0000-0000-000000000001')
RETURNING id`).Scan(&hold); err != nil {
		t.Fatal(err)
	}
	erase := func() PersonErasure {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		result, err := ErasePerson(ctx, tx, objectids.UserIDFromTestNumber(7), "ana@example.com")
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return result
	}
	finish := func() int64 {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		n, err := FinishErasure(ctx, tx, objectids.UserIDFromTestNumber(7))
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return n
	}
	emailOf := func() *string {
		var email *string
		if err := pool.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE id = $1`, row).Scan(&email); err != nil {
			t.Fatal(err)
		}
		return email
	}

	if result := erase(); !result.Deferred || result.Rows != 0 {
		t.Fatalf("erasure under a hold = %+v, want deferred", result)
	}
	if emailOf() == nil {
		t.Fatal("a held row lost its email")
	}
	if n := finish(); n != 0 || emailOf() == nil {
		t.Fatalf("finish while the hold is active erased %d rows", n)
	}
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001' WHERE id = $1`, hold); err != nil {
		t.Fatal(err)
	}
	if n := finish(); n != 1 || emailOf() != nil {
		t.Fatalf("finish after the release erased %d rows, email %v", n, emailOf())
	}
	var pending int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_events_erasure_pending_guid`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d pending erasure row(s) left after the finish", pending)
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Erased != 1 {
		t.Fatalf("chain after the deferred erasure: %+v (break %+v)", report, report.Break)
	}
}

// ADR-0058 E11.6a (issue 2486): shared 0345 leaves the composite indexes in
// place of the single-column project and user indexes and the dead
// model_name index, and the chain still verifies over rows written after it.
func TestTheAuditIndexesAfter0345AndTheChainStillVerifies(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	indexes := map[string]string{}
	rows, err := pool.Query(ctx, `SELECT indexname, indexdef FROM pg_indexes WHERE schemaname = 'centry' AND tablename = 'audit_events'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatal(err)
		}
		indexes[name] = def
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"ix_audit_events_model_name", "ix_audit_events_project_id", "ix_audit_events_user_id"} {
		if _, ok := indexes[gone]; ok {
			t.Errorf("%s still exists", gone)
		}
	}
	for name, columns := range map[string]string{
		"ix_audit_events_project_ts": "(project_id, \"timestamp\" DESC NULLS LAST, id DESC)",
		"ix_audit_events_user_ts":    "(user_id, \"timestamp\" DESC NULLS LAST, id DESC)",
	} {
		if def, ok := indexes[name]; !ok || !strings.Contains(def, columns) {
			t.Errorf("%s = %q, want an index on %s", name, def, columns)
		}
	}
	// A second run of the file finds everything in place.
	applyMigrationFile(t, pool, "shared/0345_audit_events_erasure_and_indexes.sql")
	for i := range 3 {
		insertRow(t, pool, "POST /after-0345/"+strconv.Itoa(i), time.Now().UTC())
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Checked != 3 || report.Erased != 0 {
		t.Fatalf("chain after 0345: %+v (break %+v)", report, report.Break)
	}
}

// forgeStoredHash rewrites a link's stored hash past the chain's own guard,
// one statement per Exec (an Exec with arguments is a single prepared
// statement).
func forgeStoredHash(t *testing.T, pool *pgxpool.Pool, auditID int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.audit_events_chain DISABLE TRIGGER audit_events_chain_append_only`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, `ALTER TABLE elitea_runtime.audit_events_chain ENABLE TRIGGER audit_events_chain_append_only`); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_events_chain SET hash = prev_hash WHERE audit_id = $1`, auditID); err != nil {
		t.Fatal(err)
	}
}

// The address is matched as a whole address: deleting al@x.io leaves the
// rows of val@x.io and al@x.io.uk alone, and erases it where it ends a
// sentence or sits in a list.
func TestTheErasureMatchesWholeAddressesOnly(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()
	var whole, sentence, list, prefixed, suffixed, otherEmail int64
	mapPerson(t, pool, 7, anaGUID)
	chainV1Rows(t, pool, func() {
		whole = insertPersonRow(t, pool, "POST /whole", 3, "", "invitation", 1, "AL@x.io")
		sentence = insertPersonRow(t, pool, "POST /sentence", 3, "", "invitation", 2, "invited al@x.io.")
		list = insertPersonRow(t, pool, "POST /list", 3, "", "invitation", 3, "bo@x.io, al@x.io; cy@x.io")
		prefixed = insertPersonRow(t, pool, "POST /prefixed", 3, "", "invitation", 4, "invited val@x.io")
		suffixed = insertPersonRow(t, pool, "POST /suffixed", 3, "", "invitation", 5, "invited al@x.io.uk")
		otherEmail = insertPersonRow(t, pool, "POST /other", 8, "val@x.io", "", 0, "")
	})
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ErasePeople(ctx, tx, []Person{{UserID: objectids.UserIDFromTestNumber(7), Email: "al@x.io"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if result.Rows != 3 || len(result.Deferred) != 0 {
		t.Fatalf("ErasePeople = %+v, want 3 rows, none deferred", result)
	}
	for id, wantErased := range map[int64]bool{whole: true, sentence: true, list: true, prefixed: false, suffixed: false} {
		var name *string
		if err := pool.QueryRow(ctx, `SELECT entity_name FROM centry.audit_events WHERE id = $1`, id).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if (name == nil) != wantErased {
			t.Fatalf("row %d: entity_name %v, want erased %v", id, name, wantErased)
		}
	}
	var email *string
	if err := pool.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE id = $1`, otherEmail).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email == nil {
		t.Fatal("another person's address that contains the erased one was erased")
	}
	if report := verify(t, pool, 0, 0); report.Break != nil || report.Erased != 3 {
		t.Fatalf("chain after the erasure: %+v (break %+v)", report, report.Break)
	}
}
