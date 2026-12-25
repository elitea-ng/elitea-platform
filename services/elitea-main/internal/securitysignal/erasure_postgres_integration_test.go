package securitysignal_test

// Erasure of a deleted person's signals (ADR-0058 E0.7d1, issue 2334)
// through the admin bulk delete, against a real PostgreSQL built from the
// migration corpus, which holds the reviews table of shared 0361 (E5.5a)
// with the column contract of securitysignal.DefaultReviewColumns. Runs
// when ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// erasureProject is the project partition of the signals of these tests.
const erasureProject = 41

// createReviews checks that the reviews table of shared 0361 (E5.5a) is
// in the corpus, with the column contract of
// securitysignal.DefaultReviewColumns: signal_id, note, reviewer_user_id,
// reviewer_surrogate.
func createReviews(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var columns int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name = 'security_signal_reviews'
   AND column_name IN ('signal_id', 'note', 'reviewer_user_id', 'reviewer_surrogate')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 4 {
		t.Fatalf("the reviews table of shared 0361 has %d of the 4 erasure columns", columns)
	}
}

func review(t *testing.T, pool *pgxpool.Pool, signalID int64, reviewer objectids.UserID, note string) objectids.ObjectID {
	t.Helper()
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.security_signal_reviews (signal_id, state, reason_code, note, reviewer_user_id)
VALUES ($1, 'acknowledged', 'other', $2, $3) RETURNING id`,
		signalID, note, reviewer).Scan(&id); err != nil {
		t.Fatalf("review: %v", err)
	}
	return id
}

type reviewRow struct {
	note      *string
	reviewer  *objectids.UserID
	surrogate *string
}

func reviewOf(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) reviewRow {
	t.Helper()
	var r reviewRow
	if err := pool.QueryRow(context.Background(), `
SELECT note, reviewer_user_id, reviewer_surrogate::text FROM elitea_runtime.security_signal_reviews WHERE id = $1`, id).
		Scan(&r.note, &r.reviewer, &r.surrogate); err != nil {
		t.Fatalf("read review: %v", err)
	}
	return r
}

func createUser(t *testing.T, pool *pgxpool.Pool, email string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id); err != nil {
		t.Fatalf("create user %s: %v", email, err)
	}
	return id
}

func surrogateOf(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) string {
	t.Helper()
	var s string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		s, err = securitysignal.SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatalf("SurrogateFor: %v", err)
	}
	return s
}

// deleteThroughAdmin runs the admin bulk delete with the eraser wired as
// the composition root wires it, as the account callerID.
func deleteThroughAdmin(t *testing.T, pool *pgxpool.Pool, eraser admin.SignalEraser, callerID objectids.UserID, ids ...objectids.UserID) int {
	t.Helper()
	handler := admin.NewHandler(pool, admin.WithSignalEraser(eraser))
	router := chi.NewRouter()
	caller := callerID.String()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: caller, UserID: caller})))
		})
	})
	router.Post("/admin/auth_users/{mode}", handler.AuthUsersAction)
	users := make([]map[string]any, len(ids))
	for i, id := range ids {
		users[i] = map[string]any{"id": id}
	}
	body, _ := json.Marshal(map[string]any{"action": "delete", "users": users})
	request := httptest.NewRequest(http.MethodPost, "/admin/auth_users/administration", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder.Code
}

func userExists(t *testing.T, pool *pgxpool.Pool, id objectids.UserID) bool {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM public.auth_core__user WHERE id = $1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// mapping reads the mapping row of a user: present, and erasure_pending.
func mapping(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) (bool, bool) {
	t.Helper()
	var pending bool
	err := pool.QueryRow(context.Background(),
		`SELECT erasure_pending FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, userID).Scan(&pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true, pending
}

func clientKey(t *testing.T, pool *pgxpool.Pool, row securitysignal.Row) *string {
	t.Helper()
	var key *string
	if err := pool.QueryRow(context.Background(),
		`SELECT client_key FROM elitea_runtime.security_signals WHERE id = $1`, row.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func placeHold(t *testing.T, pool *pgxpool.Pool, scope string, projectID int64, agentID int64, userID objectids.UserID) objectids.ObjectID {
	t.Helper()
	// A hold names its project and agent by GUID, its person by GUID.
	var project, agent, user any
	if projectID != 0 {
		project = testProjectOf(projectID)
	}
	if agentID != 0 {
		agent = objectids.ApplicationIDFromTestNumber(uint64(agentID))
	}
	if !userID.IsZero() {
		user = userID
	}
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, agent_guid, user_guid, reason, created_by)
VALUES ($1, $2, $3, $4, 'matter 17', '00000000-0000-0000-0000-000000000001') RETURNING id`, scope, project, agent, user).Scan(&id); err != nil {
		t.Fatalf("place %s hold: %v", scope, err)
	}
	return id
}

func releaseHold(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001', release_reason = 'closed' WHERE id = $1`, id); err != nil {
		t.Fatalf("release hold: %v", err)
	}
}

// chainVerifies runs the verifier of E0.2 on every epoch of the partition.
func chainVerifies(t *testing.T, pool *pgxpool.Pool, partition string) {
	partition = part(partition)
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := securitysignal.VerifyEpoch(ctx, tx, partition, 1, nil)
	if err != nil || report.Break != nil || report.Checked == 0 {
		t.Fatalf("the chain of partition %s does not verify after erasure: %+v %v", partition, report.Break, err)
	}
}

var everyPurpose = map[string]securitysignal.Purpose{
	"export":       securitysignal.PurposeExport,
	"notification": securitysignal.PurposeNotification,
	"console":      securitysignal.PurposeConsole,
}

// After a user with no hold is deleted through the admin bulk action the
// surrogate resolves to nobody for every purpose, no triage note on the
// person's signals remains, the reviewer id is the surrogate, the person's
// clear client keys are gone, and the chain still verifies. Other people's
// rows are untouched.
func TestDeletingAUserWithNoHoldErasesTheirSignals(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	createReviews(t, pool)
	caller := createUser(t, pool, "erasure-caller@example.com")
	victim := createUser(t, pool, "erasure-victim@example.com")
	other := createUser(t, pool, "erasure-other@example.com")
	victimSurrogate, otherSurrogate := surrogateOf(t, pool, victim), surrogateOf(t, pool, other)

	asActor := securitysignal.AppendNamingForTest(t, pool, erasureProject, 1, victimSurrogate, "198.51.100.1", false)
	asAuthor := securitysignal.AppendNamingForTest(t, pool, erasureProject, 2, victimSurrogate, "198.51.100.1", true)
	others := securitysignal.AppendNamingForTest(t, pool, erasureProject, 3, otherSurrogate, "198.51.100.2", false)
	victimNote := review(t, pool, asActor.ID, other, "looked at the address")
	authorNote := review(t, pool, asAuthor.ID, other, "attachment checked")
	otherNote := review(t, pool, others.ID, victim, "reviewed by the victim")

	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	if userExists(t, pool, victim) {
		t.Fatal("the account was not deleted")
	}
	if present, _ := mapping(t, pool, victim); present {
		t.Fatal("the mapping row of a person with no hold was kept")
	}
	for name, purpose := range everyPurpose {
		if _, err := securitysignal.Resolve(ctx, pool, victimSurrogate, purpose); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
			t.Fatalf("%s resolves an erased person: %v", name, err)
		}
	}
	if _, err := securitysignal.Resolve(ctx, pool, victimSurrogate, securitysignal.ConsoleForHold(objectids.ObjectIDFromTestNumber(1))); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
		t.Fatalf("console for a hold resolves an erased person: %v", err)
	}
	for _, id := range []objectids.ObjectID{victimNote, authorNote} {
		if r := reviewOf(t, pool, id); r.note != nil {
			t.Fatalf("review %s of the erased person's signal kept its note %q", id, *r.note)
		}
	}
	kept := reviewOf(t, pool, otherNote)
	if kept.note == nil || *kept.note != "reviewed by the victim" {
		t.Fatalf("another person's signal lost its note: %+v", kept)
	}
	if kept.reviewer != nil || kept.surrogate == nil || *kept.surrogate != victimSurrogate {
		t.Fatalf("the erased reviewer's id was not replaced by the surrogate: %+v", kept)
	}
	if k := clientKey(t, pool, asActor); k != nil {
		t.Fatalf("the erased person's client key was kept: %s", *k)
	}
	if k := clientKey(t, pool, others); k == nil {
		t.Fatal("another person's client key was nulled")
	}
	if id, err := securitysignal.Resolve(ctx, pool, otherSurrogate, securitysignal.PurposeExport); err != nil || id != other {
		t.Fatalf("another person no longer resolves: %s %v", id, err)
	}
	chainVerifies(t, pool, strconv.Itoa(erasureProject))
}

// With an active user hold the mapping row is kept, erasure-pending: it
// resolves only for the console naming that hold, never for an export, a
// notification or the console without the hold. The clear client keys stay
// with the held rows; the notes are cleared and the reviewer id replaced as
// for any deletion. After the release nothing resolves it.
func TestDeletingAHeldUserKeepsTheMappingForTheHoldOnly(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	createReviews(t, pool)
	caller := createUser(t, pool, "held-caller@example.com")
	victim := createUser(t, pool, "held-victim@example.com")
	bystander := createUser(t, pool, "held-bystander@example.com")
	surrogate := surrogateOf(t, pool, victim)
	row := securitysignal.AppendNamingForTest(t, pool, erasureProject, 1, surrogate, "198.51.100.9", false)
	note := review(t, pool, row.ID, caller, "first look")
	hold := placeHold(t, pool, "user", 0, 0, victim)
	otherHold := placeHold(t, pool, "user", 0, 0, bystander)

	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	if userExists(t, pool, victim) {
		t.Fatal("the account was not deleted")
	}
	if present, pending := mapping(t, pool, victim); !present || !pending {
		t.Fatalf("held mapping: present %v pending %v, want kept and erasure-pending", present, pending)
	}
	for name, purpose := range everyPurpose {
		if _, err := securitysignal.Resolve(ctx, pool, surrogate, purpose); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
			t.Fatalf("%s resolves an erasure-pending person: %v", name, err)
		}
	}
	if id, err := securitysignal.Resolve(ctx, pool, surrogate, securitysignal.ConsoleForHold(hold)); err != nil || id != victim {
		t.Fatalf("console naming the hold: %s %v, want the person", id, err)
	}
	if _, err := securitysignal.Resolve(ctx, pool, surrogate, securitysignal.ConsoleForHold(otherHold)); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
		t.Fatalf("console naming another person's hold: %v", err)
	}
	if k := clientKey(t, pool, row); k == nil || *k != "198.51.100.9" {
		t.Fatalf("a held person's client key was not kept: %v", k)
	}
	if r := reviewOf(t, pool, note); r.note != nil {
		t.Fatalf("the note of a held person's signal was kept: %q", *r.note)
	}
	chainVerifies(t, pool, strconv.Itoa(erasureProject))

	releaseHold(t, pool, hold)
	if _, err := securitysignal.Resolve(ctx, pool, surrogate, securitysignal.ConsoleForHold(hold)); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
		t.Fatalf("console naming a released hold: %v", err)
	}
}

// A project or agent hold does not delay erasure: the mapping row goes, and
// the rows stay pinned by the hold.
func TestAProjectOrAgentHoldDoesNotDelayErasure(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	caller := createUser(t, pool, "project-hold-caller@example.com")
	victim := createUser(t, pool, "project-hold-victim@example.com")
	surrogate := surrogateOf(t, pool, victim)
	row := securitysignal.AppendNamingForTest(t, pool, erasureProject, 1, surrogate, "198.51.100.4", false)
	placeHold(t, pool, "project", erasureProject, 0, objectids.UserID{})
	placeHold(t, pool, "agent", erasureProject, 42, objectids.UserID{})

	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("bulk delete status %d", code)
	}
	if present, _ := mapping(t, pool, victim); present {
		t.Fatal("a project or agent hold kept the mapping row")
	}
	if _, err := securitysignal.Resolve(ctx, pool, surrogate, securitysignal.PurposeConsole); !errors.Is(err, securitysignal.ErrSubjectNotFound) {
		t.Fatalf("an erased person under a project hold resolves: %v", err)
	}
	var pinned bool
	if err := pool.QueryRow(ctx, `SELECT elitea_runtime.security_signal_epoch_pinned($1, $2)`, row.Partition, row.Epoch).Scan(&pinned); err != nil || !pinned {
		t.Fatalf("the held rows are no longer pinned: %v %v", pinned, err)
	}
}

// Without the reviews table the review steps are a no-op, not an error.
func TestNotesClearingIsANoOpWithoutTheReviewsTable(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	victim := createUser(t, pool, "no-reviews-victim@example.com")
	surrogate := surrogateOf(t, pool, victim)
	securitysignal.AppendNamingForTest(t, pool, erasureProject, 1, surrogate, "198.51.100.5", false)
	var got securitysignal.Erasure
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		got, err = securitysignal.NewEraser(securitysignal.ErasureConfig{}).EraseUsers(ctx, tx, []objectids.UserID{victim})
		return err
	}); err != nil {
		t.Fatalf("EraseUsers without the reviews table: %v", err)
	}
	if got.Erased != 1 || got.NotesCleared != 0 || got.ReviewersReplaced != 0 {
		t.Fatalf("erasure %+v", got)
	}
	if present, _ := mapping(t, pool, victim); present {
		t.Fatal("the mapping row was kept")
	}
}

// An erasure that fails rolls the whole account delete back: the account,
// its mapping row and its client keys are all still there.
func TestAFailedErasureRollsTheAccountDeleteBack(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	// A reviews table that breaks the contract (its note column renamed
	// away) fails the notes step.
	if _, err := pool.Exec(context.Background(),
		`ALTER TABLE elitea_runtime.security_signal_reviews RENAME COLUMN note TO note_withheld`); err != nil {
		t.Fatal(err)
	}
	caller := createUser(t, pool, "failing-caller@example.com")
	victim := createUser(t, pool, "failing-victim@example.com")
	surrogate := surrogateOf(t, pool, victim)
	row := securitysignal.AppendNamingForTest(t, pool, erasureProject, 1, surrogate, "198.51.100.6", false)

	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusInternalServerError {
		t.Fatalf("bulk delete with a failing erasure: status %d, want 500", code)
	}
	if !userExists(t, pool, victim) {
		t.Fatal("the account was deleted although its erasure failed")
	}
	if present, pending := mapping(t, pool, victim); !present || pending {
		t.Fatalf("the mapping row changed: present %v pending %v", present, pending)
	}
	if k := clientKey(t, pool, row); k == nil {
		t.Fatal("the client key was nulled by a rolled-back erasure")
	}
	// The retry, once the table is right, erases.
	if _, err := pool.Exec(context.Background(), `ALTER TABLE elitea_runtime.security_signal_reviews RENAME COLUMN note_withheld TO note`); err != nil {
		t.Fatal(err)
	}
	if code := deleteThroughAdmin(t, pool, securitysignal.NewEraser(securitysignal.ErasureConfig{}), caller, victim); code != http.StatusOK {
		t.Fatalf("retry status %d", code)
	}
	if userExists(t, pool, victim) {
		t.Fatal("the retry did not delete the account")
	}
	if present, _ := mapping(t, pool, victim); present {
		t.Fatal("the retry kept the mapping row")
	}
}

// The account delete clears the deleted person as the author of a detection
// rule override (shared 0348), and leaves another author's row alone: no
// row of the table names a deleted person.
func TestDeletingAUserClearsThemAsRuleOverrideAuthor(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	victim := createUser(t, pool, "rule-author-victim@example.com")
	other := createUser(t, pool, "rule-author-other@example.com")
	for rule, author := range map[string]objectids.UserID{"derived.erasure_fixture_a": victim, "derived.erasure_fixture_b": other} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_rules (rule_id, enabled, updated_by) VALUES ($1, false, $2)`, rule, author); err != nil {
			t.Fatal(err)
		}
	}
	var got securitysignal.Erasure
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		got, err = securitysignal.NewEraser(securitysignal.ErasureConfig{}).EraseUsers(ctx, tx, []objectids.UserID{victim})
		return err
	}); err != nil {
		t.Fatalf("EraseUsers: %v", err)
	}
	if got.RuleAuthorsCleared != 1 {
		t.Fatalf("erasure %+v, want one rule author cleared", got)
	}
	authors := map[string]*objectids.UserID{}
	rows, err := pool.Query(ctx, `SELECT rule_id, updated_by FROM elitea_runtime.security_signal_rules`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var by *objectids.UserID
		if err := rows.Scan(&id, &by); err != nil {
			t.Fatal(err)
		}
		authors[id] = by
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	if a, ok := authors["derived.erasure_fixture_a"]; !ok || a != nil {
		t.Fatalf("the deleted author is still named: %v", a)
	}
	if b := authors["derived.erasure_fixture_b"]; b == nil || *b != other {
		t.Fatalf("another author's row changed: %v", b)
	}
	// The override itself stands: the rule stays turned off.
	var enabled bool
	if err := pool.QueryRow(ctx, `SELECT enabled FROM elitea_runtime.security_signal_rules WHERE rule_id = 'derived.erasure_fixture_a'`).Scan(&enabled); err != nil || enabled {
		t.Fatalf("the override changed: enabled=%v %v", enabled, err)
	}
}
