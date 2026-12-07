package migrations_test

// Shared 0340 (issue 3290, ADR-0058 E10.3b): the lifecycle columns of
// elitea_auth.form_sessions. Rows that existed before the file must not owe
// a back-dated session.start, a live signed-in row must still name its
// person (read from the record) so its end is recorded, and a row that had
// already lapsed is ended and audited quietly. A record that does not decode
// does not stop the migration. The file applies twice with no change, and on
// a database without the table.

import (
	"context"
	"testing"
)

const formSessionLifecycleMigration = "shared/0340_form_session_lifecycle.sql"

func TestFormSessionLifecycleMarksExistingRowsAudited(t *testing.T) {
	pool := newMigratedPool(t)
	ctx := context.Background()

	// Rows as the previous release wrote them: no person column, no marks.
	insert := func(hashByte string, record string, expires string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at, created_at)
			VALUES (repeat($1, 64), convert_to($2, 'UTF8'), now() + $3::interval, NULL)`,
			hashByte, record, expires); err != nil {
			t.Fatal(err)
		}
	}
	insert("a", `{"schema_version":1,"done":true,"user_id":42}`, "1 hour")
	insert("b", `{"schema_version":1,"done":false,"user_id":null}`, "1 hour")
	insert("c", `{"schema_version":1,"done":true,"user_id":43}`, "-1 hour")

	execMigrationFile(t, pool, formSessionLifecycleMigration)

	type row struct {
		user       *int64
		started    bool
		endReason  *string
		endAudited bool
	}
	read := func(hashByte string) row {
		t.Helper()
		var r row
		if err := pool.QueryRow(ctx, `
			SELECT user_id, start_audited_at IS NOT NULL, end_reason, end_audited_at IS NOT NULL
			FROM elitea_auth.form_sessions WHERE id_hash = repeat($1, 64)`, hashByte,
		).Scan(&r.user, &r.started, &r.endReason, &r.endAudited); err != nil {
			t.Fatalf("read row %s: %v", hashByte, err)
		}
		return r
	}
	live := read("a")
	if live.user == nil || *live.user != 42 || !live.started || live.endReason != nil || live.endAudited {
		t.Fatalf("live signed-in row = %+v, want person 42, start marked, no end", live)
	}
	if preLogin := read("b"); preLogin.user != nil || !preLogin.started {
		t.Fatalf("pre-login row = %+v, want no person and the start marked", preLogin)
	}
	lapsed := read("c")
	if lapsed.endReason == nil || *lapsed.endReason != "absolute" || !lapsed.endAudited || !lapsed.started {
		t.Fatalf("lapsed row = %+v, want ended (absolute) with both marks", lapsed)
	}

	// A record that is not UTF-8 JSON does not fail the file, nor the rows
	// beside it: its row keeps no person and its start is still marked.
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.form_sessions (id_hash, record, expires_at)
		VALUES (repeat('d', 64), '\xff'::bytea, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	insert("e", `{"schema_version":1,"done":true,"user_id":44}`, "1 hour")
	execMigrationFile(t, pool, formSessionLifecycleMigration)
	if broken := read("d"); broken.user != nil || !broken.started {
		t.Fatalf("undecodable row = %+v, want no person and the start marked", broken)
	}
	if beside := read("e"); beside.user == nil || *beside.user != 44 || !beside.started {
		t.Fatalf("the row beside the undecodable one = %+v, want person 44 and the start marked", beside)
	}
}

func TestFormSessionLifecycleToleratesADatabaseWithoutTheTable(t *testing.T) {
	pool := newEmptyDatabase(t)
	execMigrationFile(t, pool, formSessionLifecycleMigration)
}
