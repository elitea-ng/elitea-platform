package securitysignal

// Erasure of a deleted person's signals (ADR-0058 decision 7 "Erasure" and
// "Legal hold on a surrogate subject", story E0.7d1, issue 2334).
//
// The ledger never holds a user id: the person is the mapping row of
// elitea_runtime.security_signal_subjects (subjects.go). The account delete
// of the admin bulk action calls Eraser.EraseUsers inside its own
// transaction, so a failure here rolls the account delete back and a person
// is never half-erased. For each deleted user, in that transaction:
//
//  1. The user's advisory lock (the one SurrogateFor and Delete take), then
//     the user's ACTIVE `user` legal holds, locked FOR SHARE: a release that
//     runs meanwhile waits for this transaction, so the hold this erasure
//     saw is the hold that keeps the row.
//  2. The reviews (elitea_runtime.security_signal_reviews, E5.5a, when the
//     table exists, ReviewColumns): the reviewer id becomes the reviewer's
//     surrogate (ReplaceReviewerWithSurrogate), and the triage notes on
//     every signal that names the person's surrogate as actor, target or
//     author are cleared. Both happen hold or not: the user id goes with the
//     account, and a note must hold no personal data.
//  3. The detection rule overrides (elitea_runtime.security_signal_rules,
//     shared 0348, when the table exists): the author id is cleared, hold
//     or not. The change stays in the audit trail.
//     The project severity overrides (elitea_runtime.
//     security_signal_project_settings, shared 0303, nullable author since
//     shared 0363) lose the author the same way (issue 3346); the override
//     stays in force and its change stays in the security audit trail.
//     The project excerpt switch (elitea_runtime.
//     security_signal_project_content, shared 0383, E7.2a) the same way.
//     Every platform_config section names its author by e-mail (or id),
//     which is gone once the account is: ClearSettingsAuthors clears both
//     before the account rows are deleted, in the same transaction, whether
//     or not the signal erasure is wired; EraseUsers clears the project
//     overrides again (a no-op then).
//  4. The bell rows of the security signal notification routes
//     (centry.notifications, event type security_signal, E5.6b) that name
//     the person by the surrogate in meta.subject_ref: the stored name
//     becomes "a person" (UnnameInNotifications), hold or not. A
//     notification is no evidence, and a held person resolves to nobody
//     for a notification anyway.
//  5. The client telemetry window (decision 12, epic E9) clears the user's
//     entries through TelemetryWindowCleaner (repos.ClientTelemetryRecent,
//     E9.1c, shared 0347).
//  6. With an active `user` hold the mapping row is KEPT and marked
//     erasure_pending: it serves the hold and nothing else (Resolve), and
//     the clear client keys on the person's access.* rows stay with the
//     held rows as evidence until the release. The elitea-scheduler pass
//     (securitysignalretention) deletes the row, nulls those keys and
//     clears any triage note written on the person's signals meanwhile, in
//     the same transaction, once no active `user` hold names the person.
//     Without one (a `project` or `agent` hold does not count: those rows
//     stay held and become unresolvable) the row is deleted now by Delete,
//     which nulls the clear client keys first.
//
// The ledger rows and the chain are never touched (the client key is a side
// column outside the chained form), so the chain still verifies. A `user`
// hold placed after the mapping row is gone resolves to nothing: the person
// is already erased (the documented limit). Nothing here logs a surrogate
// together with a user id.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrErasureFailed wraps every failure of EraseUsers; the caller rolls its
// account delete back.
var ErrErasureFailed = errors.New("security signal erasure failed")

// TelemetryWindowCleaner clears deleted users' entries of the recent client
// telemetry window (ADR-0058 decision 12) in the account-delete
// transaction. repos.ClientTelemetryRecent implements it (E9.1c); Main
// wires it into the eraser.
type TelemetryWindowCleaner interface {
	ClearUsers(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) error
}

// ReviewColumns names the signal reviews table and the columns erasure
// writes. The table is created by E5.5a (issue 2407); until it exists the
// review steps are skipped, not failed. The contract E5.5a must keep:
// signal_id (bigint, the ledger row id: the review of one signal), note
// (nullable text, the free-text triage note), reviewer_user_id (nullable
// bigint) and reviewer_surrogate (nullable uuid).
type ReviewColumns struct {
	Schema, Table                                 string
	SignalIDColumn, NoteColumn                    string
	ReviewerUserIDColumn, ReviewerSurrogateColumn string
}

// DefaultReviewColumns is elitea_runtime.security_signal_reviews.
var DefaultReviewColumns = ReviewColumns{
	Schema: "elitea_runtime", Table: "security_signal_reviews",
	SignalIDColumn: "signal_id", NoteColumn: "note",
	ReviewerUserIDColumn: "reviewer_user_id", ReviewerSurrogateColumn: "reviewer_surrogate",
}

func (c ReviewColumns) valid() bool {
	return c.Schema != "" && c.Table != "" && c.SignalIDColumn != "" && c.NoteColumn != "" &&
		c.ReviewerUserIDColumn != "" && c.ReviewerSurrogateColumn != ""
}

func (c ReviewColumns) qualified() string { return pgx.Identifier{c.Schema, c.Table}.Sanitize() }

func (c ReviewColumns) reviewerTable() ReviewerColumns {
	return ReviewerColumns{Schema: c.Schema, Table: c.Table,
		UserIDColumn: c.ReviewerUserIDColumn, SurrogateColumn: c.ReviewerSurrogateColumn}
}

// clearNotesSQL clears the notes on the reviews of every signal that names
// the surrogate as actor, target or author, through the hold key columns of
// shared 0308 (indexed). An epoch link names nobody (its hold keys are NULL)
// and is left out explicitly.
func (c ReviewColumns) clearNotesSQL() string {
	note := pgx.Identifier{c.NoteColumn}.Sanitize()
	return fmt.Sprintf(`
UPDATE %s AS r SET %s = NULL
 WHERE r.%s IS NOT NULL
   AND r.%s IN (SELECT s.id FROM elitea_runtime.security_signals AS s
                 WHERE s.signal_type <> 'chain.epoch_link'
                   AND (s.actor_surrogate = $1::text::uuid
                        OR s.target_surrogate = $1::text::uuid
                        OR s.author_surrogate = $1::text::uuid))`,
		c.qualified(), note, note, pgx.Identifier{c.SignalIDColumn}.Sanitize())
}

func (c ReviewColumns) reviewerRowsSQL() string {
	return fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE %s = $1)`,
		c.qualified(), pgx.Identifier{c.ReviewerUserIDColumn}.Sanitize())
}

// ErasureConfig configures an Eraser. The zero value erases with the
// default reviews table and no telemetry window.
type ErasureConfig struct {
	// Reviews overrides DefaultReviewColumns (tests).
	Reviews *ReviewColumns
	// Telemetry clears the client telemetry window; nil clears nothing.
	Telemetry TelemetryWindowCleaner
}

// Eraser erases deleted users' signals inside the account-delete
// transaction.
type Eraser struct {
	reviews   ReviewColumns
	telemetry TelemetryWindowCleaner
}

// NewEraser builds the eraser.
func NewEraser(cfg ErasureConfig) *Eraser {
	reviews := DefaultReviewColumns
	if cfg.Reviews != nil {
		reviews = *cfg.Reviews
	}
	return &Eraser{reviews: reviews, telemetry: cfg.Telemetry}
}

// Erasure is what EraseUsers did, by count only (it names no person).
type Erasure struct {
	// Erased: mapping rows deleted. Pending: rows kept erasure-pending for
	// a `user` hold.
	Erased, Pending int
	// NotesCleared and ReviewersReplaced count review rows.
	NotesCleared, ReviewersReplaced int64
	// RuleAuthorsCleared counts rule override rows whose author was cleared.
	RuleAuthorsCleared int64
	// SettingsAuthorsCleared counts project severity override and excerpt
	// switch rows whose author was cleared (issue 3346, E7.2a).
	SettingsAuthorsCleared int64
	// NotificationsUnnamed counts bell rows whose stored name was replaced.
	NotificationsUnnamed int64
	// ResponsesEnded counts the active security signal responses of the
	// deleted users that the delete ended (E5.14a #2416).
	ResponsesEnded int64
}

// The active user holds of one person, locked against a concurrent release
// until the account delete commits. A hold of another scope has no user id
// (legal_holds_scope_key), so it never matches; scope is read anyway, and
// erasureDeferred decides on it.
const lockUserHoldsSQL = `
SELECT scope FROM elitea_runtime.legal_holds
 WHERE user_guid = $1 AND released_at IS NULL
 ORDER BY id
   FOR SHARE`

const holdsTablePresentSQL = `SELECT to_regclass('elitea_runtime.legal_holds') IS NOT NULL`

const markErasurePendingSQL = `
UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true
 WHERE user_id = $1 AND NOT erasure_pending`

const selectSubjectExistsSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_subjects WHERE user_id = $1)`

const tablePresentSQL = `SELECT to_regclass($1::text) IS NOT NULL`

// ruleOverridesTable and clearRuleAuthorsSQL: the deleted users stop being
// the author of a rule override (shared 0348).
const (
	ruleOverridesTable  = "elitea_runtime.security_signal_rules"
	clearRuleAuthorsSQL = `
UPDATE elitea_runtime.security_signal_rules SET updated_by = NULL
 WHERE updated_by = ANY($1::uuid[])`
)

// erasureDeferred reports whether active holds of these scopes keep the
// mapping row: only a `user` hold does. A `project` or `agent` hold keeps
// its rows (they become unresolvable) and never delays erasure.
func erasureDeferred(scopes []string) bool {
	for _, s := range scopes {
		if s == "user" {
			return true
		}
	}
	return false
}

// EraseUsers erases each user's signals in tx, the transaction that
// deletes the accounts. Any error is wrapped in ErrErasureFailed and the
// caller must roll back. Users with no mapping row are not an error.
func (e *Eraser) EraseUsers(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) (Erasure, error) {
	var out Erasure
	if e == nil {
		return out, fmt.Errorf("%w: no eraser", ErrErasureFailed)
	}
	if tx == nil {
		return out, fmt.Errorf("%w: %w", ErrErasureFailed, ErrNoTransaction)
	}
	for _, id := range userIDs {
		if !id.Valid() {
			return out, fmt.Errorf("%w: %w", ErrErasureFailed, ErrInvalidUserID)
		}
	}
	reviews, err := e.reviewsPresent(ctx, tx)
	if err != nil {
		return out, err
	}
	var holdsTable bool
	if err := tx.QueryRow(ctx, holdsTablePresentSQL).Scan(&holdsTable); err != nil {
		return out, fmt.Errorf("%w: holds table: %w", ErrErasureFailed, err)
	}
	for _, id := range userIDs {
		if err := e.eraseOne(ctx, tx, id, reviews, holdsTable, &out); err != nil {
			return out, err
		}
	}
	if err := clearRuleAuthors(ctx, tx, userIDs, &out); err != nil {
		return out, err
	}
	if err := endErasedResponses(ctx, tx, userIDs, &out); err != nil {
		return out, err
	}
	cleared, err := clearProjectSettingsAuthors(ctx, tx, userIDs)
	if err != nil {
		return out, err
	}
	out.SettingsAuthorsCleared += cleared
	if e.telemetry != nil {
		if err := e.telemetry.ClearUsers(ctx, tx, userIDs); err != nil {
			return out, fmt.Errorf("%w: client telemetry window: %w", ErrErasureFailed, err)
		}
	}
	return out, nil
}

func (e *Eraser) reviewsPresent(ctx context.Context, tx pgx.Tx) (bool, error) {
	if !e.reviews.valid() {
		return false, fmt.Errorf("%w: the reviews table needs a schema, a table and four columns", ErrErasureFailed)
	}
	var present bool
	if err := tx.QueryRow(ctx, tablePresentSQL, e.reviews.qualified()).Scan(&present); err != nil {
		return false, fmt.Errorf("%w: reviews table: %w", ErrErasureFailed, err)
	}
	return present, nil
}

func (e *Eraser) eraseOne(ctx context.Context, tx pgx.Tx, userID objectids.UserID, reviews, holdsTable bool, out *Erasure) error {
	if _, err := tx.Exec(ctx, lockSubjectUserSQL, userID); err != nil {
		return fmt.Errorf("%w: lock: %w", ErrErasureFailed, err)
	}
	deferred := false
	if holdsTable {
		scopes, err := lockedHoldScopes(ctx, tx, userID)
		if err != nil {
			return err
		}
		deferred = erasureDeferred(scopes)
	}
	if reviews {
		if err := e.eraseReviews(ctx, tx, userID, out); err != nil {
			return err
		}
	}
	if err := unnameUser(ctx, tx, userID, out); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, selectSubjectExistsSQL, userID).Scan(&exists); err != nil {
		return fmt.Errorf("%w: read the mapping: %w", ErrErasureFailed, err)
	}
	if deferred {
		if exists {
			if _, err := tx.Exec(ctx, markErasurePendingSQL, userID); err != nil {
				return fmt.Errorf("%w: mark erasure pending: %w", ErrErasureFailed, err)
			}
			out.Pending++
		}
		return nil
	}
	if err := Delete(ctx, tx, userID); err != nil {
		return fmt.Errorf("%w: %w", ErrErasureFailed, err)
	}
	if exists {
		out.Erased++
	}
	return nil
}

func lockedHoldScopes(ctx context.Context, tx pgx.Tx, userID objectids.UserID) ([]string, error) {
	rows, err := tx.Query(ctx, lockUserHoldsSQL, userID)
	if err != nil {
		return nil, fmt.Errorf("%w: lock the user's holds: %w", ErrErasureFailed, err)
	}
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("%w: lock the user's holds: %w", ErrErasureFailed, err)
	}
	return scopes, nil
}

// eraseReviews replaces the user as reviewer by the user's surrogate and
// clears the notes on the signals that name the user. A user who reviewed
// nothing and has no mapping row gets none.
func (e *Eraser) eraseReviews(ctx context.Context, tx pgx.Tx, userID objectids.UserID, out *Erasure) error {
	var reviewed bool
	if err := tx.QueryRow(ctx, e.reviews.reviewerRowsSQL(), userID).Scan(&reviewed); err != nil {
		return fmt.Errorf("%w: read the user's reviews: %w", ErrErasureFailed, err)
	}
	if reviewed {
		n, err := ReplaceReviewerWithSurrogate(ctx, tx, userID, e.reviews.reviewerTable())
		if err != nil {
			return fmt.Errorf("%w: %w", ErrErasureFailed, err)
		}
		out.ReviewersReplaced += n
	}
	var surrogate string
	switch err := tx.QueryRow(ctx, selectSubjectSurrogateSQL, userID).Scan(&surrogate); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("%w: read the mapping: %w", ErrErasureFailed, err)
	}
	tag, err := tx.Exec(ctx, e.reviews.clearNotesSQL(), surrogate)
	if err != nil {
		return fmt.Errorf("%w: clear triage notes: %w", ErrErasureFailed, err)
	}
	out.NotesCleared += tag.RowsAffected()
	return nil
}

// clearRuleAuthors clears the deleted users as authors of rule overrides.
// Before shared 0348 there is no table and nothing to clear.
func clearRuleAuthors(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID, out *Erasure) error {
	var present bool
	if err := tx.QueryRow(ctx, tablePresentSQL, ruleOverridesTable).Scan(&present); err != nil {
		return fmt.Errorf("%w: rule overrides table: %w", ErrErasureFailed, err)
	}
	if !present {
		return nil
	}
	tag, err := tx.Exec(ctx, clearRuleAuthorsSQL, userIDs)
	if err != nil {
		return fmt.Errorf("%w: clear rule authors: %w", ErrErasureFailed, err)
	}
	out.RuleAuthorsCleared += tag.RowsAffected()
	return nil
}

// The security signal responses (shared 0379, E5.14a #2416 and E5.14b
// #2676): the delete ends the deleted users' active responses (ended_by
// erasure) and deletes the governance entry of each throttle, so no entry
// names a deleted person, then clears the users from every response row.
// No signal and no audit event: the person is being erased.
const (
	responsesTable          = "elitea_runtime.security_signal_responses"
	governanceTable         = "gateway.governance_config"
	deleteErasedThrottleSQL = `
DELETE FROM gateway.governance_config AS g
 USING elitea_runtime.security_signal_responses AS r
 WHERE r.governance_id = g.id AND r.ended_at IS NULL AND r.target_user_id = ANY($1::uuid[])`
	endErasedResponsesSQL = `
UPDATE elitea_runtime.security_signal_responses
   SET ended_at = greatest(clock_timestamp(), started_at), ended_by = 'erasure'
 WHERE ended_at IS NULL AND target_user_id = ANY($1::uuid[])`
	clearErasedResponsesSQL = `
UPDATE elitea_runtime.security_signal_responses
   SET target_user_id     = CASE WHEN target_user_id = ANY($1::uuid[]) THEN NULL ELSE target_user_id END,
       started_by_user_id = CASE WHEN started_by_user_id = ANY($1::uuid[]) THEN NULL ELSE started_by_user_id END,
       ended_by_user_id   = CASE WHEN ended_by_user_id = ANY($1::uuid[]) THEN NULL ELSE ended_by_user_id END
 WHERE target_user_id = ANY($1::uuid[]) OR started_by_user_id = ANY($1::uuid[])
    OR ended_by_user_id = ANY($1::uuid[])`
)

// endErasedResponses ends and clears the deleted users' responses. Before
// shared 0379 there is no table and nothing to do.
func endErasedResponses(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID, out *Erasure) error {
	var present, governance bool
	if err := tx.QueryRow(ctx, tablePresentSQL, responsesTable).Scan(&present); err != nil {
		return fmt.Errorf("%w: responses table: %w", ErrErasureFailed, err)
	}
	if !present {
		return nil
	}
	if err := tx.QueryRow(ctx, tablePresentSQL, governanceTable).Scan(&governance); err != nil {
		return fmt.Errorf("%w: governance table: %w", ErrErasureFailed, err)
	}
	if governance {
		if _, err := tx.Exec(ctx, deleteErasedThrottleSQL, userIDs); err != nil {
			return fmt.Errorf("%w: delete the throttles: %w", ErrErasureFailed, err)
		}
	}
	tag, err := tx.Exec(ctx, endErasedResponsesSQL, userIDs)
	if err != nil {
		return fmt.Errorf("%w: end the responses: %w", ErrErasureFailed, err)
	}
	out.ResponsesEnded += tag.RowsAffected()
	if _, err := tx.Exec(ctx, clearErasedResponsesSQL, userIDs); err != nil {
		return fmt.Errorf("%w: clear the responses: %w", ErrErasureFailed, err)
	}
	return nil
}

// projectSettingsAuthorTables are the project settings stores whose author
// column the account delete clears: the severity overrides (shared 0303;
// nullable since shared 0363, issue 3346) and the excerpt switch (shared
// 0383, E7.2a). Each statement is fixed text, keyed by its table.
var projectSettingsAuthorTables = []struct{ table, clear string }{
	{"elitea_runtime.security_signal_project_settings", `
UPDATE elitea_runtime.security_signal_project_settings SET updated_by = NULL
 WHERE updated_by = ANY($1::bigint[])`},
	{"elitea_runtime.security_signal_project_content", `
UPDATE elitea_runtime.security_signal_project_content SET updated_by = NULL
 WHERE updated_by = ANY($1::bigint[])`},
}

// clearProjectSettingsAuthors clears the deleted users as authors of the
// project settings (severity overrides, the excerpt switch) and returns the
// rows cleared. The settings stay in force. A table its migration has not
// created yet has nothing to clear.
func clearProjectSettingsAuthors(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) (int64, error) {
	var cleared int64
	for _, t := range projectSettingsAuthorTables {
		var present bool
		if err := tx.QueryRow(ctx, tablePresentSQL, t.table).Scan(&present); err != nil {
			return 0, fmt.Errorf("%w: project settings table: %w", ErrErasureFailed, err)
		}
		if !present {
			continue
		}
		tag, err := tx.Exec(ctx, t.clear, userIDs)
		if err != nil {
			return 0, fmt.Errorf("%w: clear project settings authors: %w", ErrErasureFailed, err)
		}
		cleared += tag.RowsAffected()
	}
	return cleared, nil
}

// clearPlatformSettingsAuthorsSQL clears the author of every
// centry.platform_config row, in every section (issue 3436), that names one
// of the deleted accounts ($1 the ids) by its e-mail (the admin forms'
// author), by its decimal id (an author without an e-mail) or as
// user:<id> (the Microsoft apps settings and permission trimming). The
// e-mail is read from the account row, so this runs before the account is
// deleted. An address a living account other than the deleted ones holds
// now is never matched: it is no longer the deleted person's. A system
// author (elitea-main, helm-seed, connector-request:<id>, ...) names no
// person and is never matched. The values are not touched. A bare decimal
// author is always a user id: every writer that stores one stores the
// signed-in principal's id, and no system writer uses a number, so the
// unscoped id match cannot clear a non-person author.
const clearPlatformSettingsAuthorsSQL = `
UPDATE centry.platform_config AS c SET updated_by = NULL
 WHERE c.updated_by IS NOT NULL
   AND (c.updated_by = ANY (SELECT u.id::text FROM unnest($1::uuid[]) AS u(id))
        OR c.updated_by = ANY (SELECT 'user:' || u.id::text FROM unnest($1::uuid[]) AS u(id))
        OR (lower(c.updated_by) = ANY (SELECT lower(u.email) FROM public.auth_core__user AS u
                                         WHERE u.id = ANY($1::uuid[]) AND u.email IS NOT NULL)
            AND NOT EXISTS (SELECT 1 FROM public.auth_core__user AS o
                             WHERE lower(o.email) = lower(c.updated_by) AND NOT o.id = ANY($1::uuid[]))))`

// ClearSettingsAuthors clears the deleted users as authors of the platform
// settings, in tx, the account delete's transaction, BEFORE the account rows
// are deleted: the project severity overrides (by user id, issue 3346) and
// every section of centry.platform_config (issue 3436; the admin forms name
// their author by e-mail, read from the account). It does not depend on the
// signal erasure being wired. The settings stay as they are, and each save
// stays in the security audit trail. It returns the rows
// cleared; any error is wrapped in ErrErasureFailed and the caller rolls
// back. A database without the tables has nothing to clear.
func ClearSettingsAuthors(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) (int64, error) {
	if tx == nil {
		return 0, fmt.Errorf("%w: %w", ErrErasureFailed, ErrNoTransaction)
	}
	if len(userIDs) == 0 {
		return 0, nil
	}
	for _, id := range userIDs {
		if !id.Valid() {
			return 0, fmt.Errorf("%w: %w", ErrErasureFailed, ErrInvalidUserID)
		}
	}
	cleared, err := clearProjectSettingsAuthors(ctx, tx, userIDs)
	if err != nil {
		return 0, err
	}
	for _, table := range []string{"centry.platform_config", "public.auth_core__user"} {
		var present bool
		if err := tx.QueryRow(ctx, tablePresentSQL, table).Scan(&present); err != nil {
			return cleared, fmt.Errorf("%w: platform settings table: %w", ErrErasureFailed, err)
		}
		if !present {
			return cleared, nil
		}
	}
	tag, err := tx.Exec(ctx, clearPlatformSettingsAuthorsSQL, userIDs)
	if err != nil {
		return cleared, fmt.Errorf("%w: clear platform settings authors: %w", ErrErasureFailed, err)
	}
	return cleared + tag.RowsAffected(), nil
}

// notificationsTable and unnameNotificationsSQL: the bell rows of the
// signal notification routes that carry this surrogate stop naming the
// person (E5.6b). The meta keeps the surrogate: it is no user id, and the
// ledger holds it anyway.
const (
	notificationsTable     = "centry.notifications"
	unnameNotificationsSQL = `
UPDATE centry.notifications
   SET meta = jsonb_set(meta, '{subject}', to_jsonb('a person'::text)), updated_at = now()
 WHERE event_type = 'security_signal'
   AND meta->>'subject_ref' = $1::text
   AND meta->>'subject' IS DISTINCT FROM 'a person'`
)

// UnnameInNotifications replaces the stored name of the person behind the
// surrogate with "a person" in every security_signal bell row, in tx. A
// database without the notifications table has nothing to unname.
func UnnameInNotifications(ctx context.Context, tx pgx.Tx, surrogate string) (int64, error) {
	var present bool
	if err := tx.QueryRow(ctx, tablePresentSQL, notificationsTable).Scan(&present); err != nil {
		return 0, fmt.Errorf("notifications table: %w", err)
	}
	if !present || surrogate == "" {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, unnameNotificationsSQL, surrogate)
	if err != nil {
		return 0, fmt.Errorf("unname notifications: %w", err)
	}
	return tag.RowsAffected(), nil
}

// unnameUser unnames the user in the bell rows, by the user's surrogate. A
// user with no mapping row was never named in one.
func unnameUser(ctx context.Context, tx pgx.Tx, userID objectids.UserID, out *Erasure) error {
	var surrogate string
	switch err := tx.QueryRow(ctx, selectSubjectSurrogateSQL, userID).Scan(&surrogate); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("%w: read the mapping: %w", ErrErasureFailed, err)
	}
	n, err := UnnameInNotifications(ctx, tx, surrogate)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrErasureFailed, err)
	}
	out.NotificationsUnnamed += n
	return nil
}
