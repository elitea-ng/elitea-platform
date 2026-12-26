package pipelinetriggers

// The tenant rows behind both entry points. See 0133_pipeline_triggers_and_
// schedules.sql for what each column means and why the secret is not here.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// ErrNotFound is "no such row", distinguished from a database that would not
// answer. Collapsing the two is how "you have not configured this" gets
// reported to a user as a broken deployment, and the reverse.
var ErrNotFound = errors.New("pipelinetriggers: not found")

// vaultFeature namespaces this package's hidden-bucket entries.
const vaultFeature = "pipeline_trigger"

// vaultField names the one field stored per trigger.
const vaultField = "secret"

// tokenSecretBytes sizes the secret of a credential: 32 bytes, because it is the
// credential itself; it is what the SHA-256 in the row is a digest of.
const tokenSecretBytes = 32

// triggerRow is the shape the admission path reads: an inbound webhook, adapted
// from its own row (webhookRow.asTrigger). The table `pipeline_triggers` of the
// old per-version trigger is not read any more.
type triggerRow struct {
	ID            objectids.ObjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	TokenID       string
	TokenHash     []byte
	SecretName    string
	// AuthMode, SignatureHeader and Provider are 0138's columns — how the
	// inbound call is authenticated, which header carries the signature, and
	// the URL suffix the sender was given. See that migration for why each is
	// a column of its own.
	AuthMode        string
	SignatureHeader string
	Provider        string
	// TargetKind, EventFilter and AllowVariableOverrides are 0142's: the
	// kind of version the credential was issued for, the provider events it
	// admits (nil admits every event), and whether a caller may re-value the
	// agent's declared variables.
	TargetKind             string
	EventFilter            []string
	AllowVariableOverrides bool
	// Target is 0159's: the handed-off thread, the prompt and the grant of
	// a `workspace_thread` trigger; zero for every other kind.
	Target threadTarget
	// LastExecutionID is the execution the last admitted call started
	// (0159).
	LastExecutionID *string
	CreatedBy       objectids.UserID
	CreatedAt       time.Time
	RotatedAt       *time.Time
	RevokedAt       *time.Time
	LastUsedAt      *time.Time

	// The four fields below are set only for an inbound webhook that the hooks
	// route read from inbound_webhooks (webhook_store.go), which presents
	// itself to the shared admission path as a trigger row: its owner is
	// CreatedBy, its id is TokenID (the key of the replay set) and ID is empty.
	//
	// WebhookID is the id of the webhook.
	WebhookID string
	// State is the webhook's state (webhookState*).
	State string
	// OnApprovalRequired is the webhook's own action at an approval; empty
	// takes the platform default.
	OnApprovalRequired string
	// MandateID is the mandate a governed run needs; empty for none.
	MandateID string
	// The previous secret of a rotation in its overlap window
	// (ADR-0069 decision 10). The digest and the end are nil/zero outside
	// one, and the inbound path honours the previous secret only before
	// PreviousValidUntil.
	PreviousTokenHash  []byte
	PreviousSecretName string
	PreviousValidUntil *time.Time
	// Limits are the limits a webhook sets for itself; the zero value takes
	// the platform defaults (ADR-0069 decision 11).
	Limits platformconfig.WebhookOverrides
	// KeysForSecretLife is true when the replay keys of this webhook are kept
	// for as long as its secret is valid, not for 72 hours (ADR-0069 decision
	// 14). It is set when the webhook is given a grant and it stays set.
	KeysForSecretLife bool
}

// scheduleRow is one `pipeline_schedules` row.
type scheduleRow struct {
	ID            objectids.ObjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Cron          string
	// Timezone is the IANA zone the cron is evaluated in (0261). Nil is UTC.
	Timezone        *string
	Active          bool
	UserInput       string
	AuthorID        objectids.UserID
	CreatedAt       time.Time
	UpdatedAt       time.Time
	LastRun         *time.Time
	LastResult      *string
	LastResultAt    *time.Time
	LastResultText  *string
	LastExecutionID *string
	// TargetKind and Target are 0159's: `pipeline` runs the version, and
	// `workspace_thread` starts a cloud turn on a handed-off thread.
	TargetKind string
	Target     threadTarget
}

// The last_result vocabulary. The column CHECK constraint holds the same set,
// so a value invented here is refused by the database rather than rendered as
// an empty cell by the settings tab.
const (
	resultDispatched     = "dispatched"
	resultSkippedOverlap = "skipped_overlap"
	resultSkippedAuth    = "skipped_unauthorized"
	resultSkippedMissing = "skipped_missing_version"
	resultFailed         = "failed"
	// resultSkippedThreadBusy: the workspace thread was not CLOUD_IDLE, so
	// the occurrence started no turn (0159, ADR-0045 decision 9). It uses up
	// the occurrence: it stamps last_run (recordScheduleOutcome).
	resultSkippedThreadBusy = "skipped_thread_busy"
)

// newSecret mints the secret half of a credential, in the form the mode reads
// it, and the digest the inbound path compares against.
//
// The digest is of the TEXT the holder will send, not of the bytes behind
// it. Both are 32 bytes of entropy, so nothing is lost — but `secretDigest`
// hashes the raw request string, and hashing the pre-encoding bytes here
// would make every correct credential compare false. That defect passes a
// unit test of either function on its own; it is the pairing that catches
// it, which is why both call sites go through these two functions and
// neither hashes anything itself.
func newSecret(mode triggerAuthMode) (secret string, hash []byte, err error) {
	secretBytes := make([]byte, tokenSecretBytes)
	if _, err = rand.Read(secretBytes); err != nil {
		return "", nil, fmt.Errorf("pipelinetriggers: mint token secret: %w", err)
	}
	secret = base64.RawURLEncoding.EncodeToString(secretBytes)
	if mode.AuthMode == AuthModeStandardWebhooks {
		secret = standardWebhooksSecretPrefix + base64.StdEncoding.EncodeToString(secretBytes)
	}
	return secret, secretDigest(secret), nil
}

// secretDigest is the one place a presented secret becomes a comparable value.
//
// It hashes the RAW REQUEST STRING rather than decoding it first. A decode step
// would give a malformed secret a different code path — and a different
// duration — from a well-formed wrong one, which is the timing branch rule 3 in
// the package doc forbids.
func secretDigest(presented string) []byte {
	digest := sha256.Sum256([]byte(presented))
	return digest[:]
}

// vaultSecretName derives the hidden-bucket name for one trigger.
//
// The SUBJECT is the token id, which is unique per credential by construction,
// so `AdminHiddenSecretName`'s digest has a genuinely injective subject to work
// from and a rotation cannot collide with the entry it replaces.
func vaultSecretName(tokenID string) string {
	return v2secrets.AdminHiddenSecretName(vaultFeature, tokenID, vaultField)
}

// undefinedSchemaOrTable reports PostgreSQL's undefined_table (42P01) or
// invalid_schema_name (3F000).
func undefinedSchemaOrTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

const scheduleColumns = `id, application_id, version_id, cron, active, user_input, author_id,
	created_at, updated_at, last_run, last_result, last_result_at, last_result_detail, last_execution_id,
	target_kind, target_conversation_uuid::text, target_prompt, target_grant, timezone`

func scanSchedule(row pgx.Row) (scheduleRow, error) {
	var schedule scheduleRow
	if err := row.Scan(
		&schedule.ID, &schedule.ApplicationID, &schedule.VersionID, &schedule.Cron,
		&schedule.Active, &schedule.UserInput, &schedule.AuthorID,
		&schedule.CreatedAt, &schedule.UpdatedAt, &schedule.LastRun,
		&schedule.LastResult, &schedule.LastResultAt, &schedule.LastResultText,
		&schedule.LastExecutionID,
		&schedule.TargetKind, &schedule.Target.ConversationUUID, &schedule.Target.Prompt, &schedule.Target.Grant,
		&schedule.Timezone,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return scheduleRow{}, ErrNotFound
		}
		return scheduleRow{}, err
	}
	return schedule, nil
}

func (h *Handler) scheduleByVersion(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) (scheduleRow, error) {
	return scanSchedule(h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT %s FROM %s.pipeline_schedules WHERE version_id = $1`, scheduleColumns, schema), versionID))
}

// upsertSchedule writes the schedule and RESETS the author to the caller.
//
// That reset is the security-relevant part of this statement. `author_id` is
// who the unattended run executes as, so leaving it at the original author
// while someone else edits the cron would let a caller retarget somebody
// else's identity onto a new time. The person who last saved the schedule owns
// what it does, and they had to hold the write permission to save it.
//
// The target (0159) is written on both arms: the kind, and for
// `workspace_thread` the thread, the prompt and the grant. A pipeline
// target writes NULL into all three.
func upsertSchedule(
	ctx context.Context, db pgx.Tx, schema string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, authorID objectids.UserID,
	cron string, timezone *string, active bool, userInput string, kind string, target threadTarget,
) (scheduleRow, error) {
	return scanSchedule(db.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.pipeline_schedules
	(application_id, version_id, cron, active, user_input, author_id,
	 target_kind, target_conversation_uuid, target_prompt, target_grant, timezone)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::uuid, $9, $10::jsonb, $11)
ON CONFLICT (version_id) DO UPDATE SET
	cron = EXCLUDED.cron,
	timezone = EXCLUDED.timezone,
	active = EXCLUDED.active,
	user_input = EXCLUDED.user_input,
	author_id = EXCLUDED.author_id,
	application_id = EXCLUDED.application_id,
	target_kind = EXCLUDED.target_kind,
	target_conversation_uuid = EXCLUDED.target_conversation_uuid,
	target_prompt = EXCLUDED.target_prompt,
	target_grant = EXCLUDED.target_grant,
	updated_at = now()
RETURNING %s`, schema, scheduleColumns),
		applicationID, versionID, cron, active, userInput, authorID,
		kind, target.ConversationUUID, target.Prompt, target.grantArg(), timezone))
}

func (h *Handler) deleteSchedule(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) error {
	tag, err := h.pool.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.pipeline_schedules WHERE version_id = $1`, schema), versionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// activeSchedules is the scheduler scan for one tenant.
func (h *Handler) activeSchedules(ctx context.Context, schema string) ([]scheduleRow, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(
		`SELECT %s FROM %s.pipeline_schedules WHERE active ORDER BY created_at, seq`, scheduleColumns, schema))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var schedules []scheduleRow
	for rows.Next() {
		schedule, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		schedules = append(schedules, schedule)
	}
	return schedules, rows.Err()
}

// recordScheduleOutcome writes what happened.
//
// `last_run` moves ONLY on a dispatch. Every other outcome leaves it alone, so
// `next(last_run) <= now` still answers true on the next tick and the schedule
// runs once — promptly, and once only — when the reason clears. That is
// elitea-scheduler's rule for a suppressed tick, applied to every non-dispatch
// outcome for the same reason: `last_run` is the record that a run HAPPENED,
// and writing it for one that did not is issue 305 reached by another route.
//
// ONE EXCEPTION: `skipped_thread_busy` (0159) stamps `last_run` and uses up
// the occurrence. A busy thread is a person's (or another run's) work on
// that thread, not a fault that clears, so the next attempt is the next cron
// time: the schedule does not fire every minute until the thread is idle,
// and a thread that becomes idle again does not get a turn off the
// schedule's cadence. `last_execution_id` keeps the last turn that started.
func (h *Handler) recordScheduleOutcome(
	ctx context.Context, schema string, scheduleID objectids.ObjectID,
	result, detail, executionID string, ranAt time.Time,
) error {
	ctx = context.WithoutCancel(ctx)
	var detailValue, executionValue *string
	if detail != "" {
		detailValue = &detail
	}
	if executionID != "" {
		executionValue = &executionID
	}
	if result == resultDispatched {
		_, err := h.pool.Exec(ctx, fmt.Sprintf(`
UPDATE %s.pipeline_schedules
   SET last_run = $2, last_result = $3, last_result_detail = $4,
       last_result_at = $2, last_execution_id = $5
 WHERE id = $1`, schema), scheduleID, ranAt, result, detailValue, executionValue)
		return err
	}
	if result == resultSkippedThreadBusy {
		_, err := h.pool.Exec(ctx, fmt.Sprintf(`
UPDATE %s.pipeline_schedules
   SET last_run = $2, last_result = $3, last_result_detail = $4, last_result_at = $2
 WHERE id = $1`, schema), scheduleID, ranAt, result, detailValue)
		return err
	}
	_, err := h.pool.Exec(ctx, fmt.Sprintf(`
UPDATE %s.pipeline_schedules
   SET last_result = $2, last_result_detail = $3, last_result_at = $4
 WHERE id = $1`, schema), scheduleID, result, detailValue, ranAt)
	return err
}
