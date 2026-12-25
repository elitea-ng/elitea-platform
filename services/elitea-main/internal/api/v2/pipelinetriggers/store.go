package pipelinetriggers

// The tenant rows behind both entry points. See 0133_pipeline_triggers_and_
// schedules.sql for what each column means and why the secret is not here.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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

// tokenIDBytes and tokenSecretBytes size the two halves of a credential.
//
// The ID is 16 bytes because it is a lookup key that appears in a URL: it must
// be unguessable enough that an inbound caller cannot enumerate a deployment's
// triggers, and no longer than that. The SECRET is 32 bytes because it is the
// credential itself; it is what the SHA-256 in the row is a digest of.
const (
	tokenIDBytes     = 16
	tokenSecretBytes = 32
)

// triggerRow is one `pipeline_triggers` row.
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
	// WebhookID is the id of the webhook; empty for a legacy trigger.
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

// newCredential mints one trigger credential.
//
// Both halves come from crypto/rand and neither is derived from the other: an
// id derived from the secret would let anyone holding a URL recover a
// constraint on the secret, and a secret derived from the id would be no secret
// at all.
//
// A Standard Webhooks trigger gets its secret in that specification's own
// form, `whsec_` + standard base64 of the key bytes. A conforming sender (a
// GitLab signing token among them) decodes exactly that form, and
// standardWebhooksKey reads it back the same way.
func newCredential(mode triggerAuthMode) (tokenID, secret string, hash []byte, err error) {
	idBytes := make([]byte, tokenIDBytes)
	if _, err = rand.Read(idBytes); err != nil {
		return "", "", nil, fmt.Errorf("pipelinetriggers: mint token id: %w", err)
	}
	secret, hash, err = newSecret(mode)
	if err != nil {
		return "", "", nil, err
	}
	return hex.EncodeToString(idBytes), secret, hash, nil
}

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

const triggerColumns = `id, application_id, version_id, token_id, token_hash, secret_name,
	auth_mode, signature_header, provider,
	target_kind, event_filter, allow_variable_overrides,
	target_conversation_uuid::text, target_prompt, target_grant, last_execution_id,
	created_by, created_at, rotated_at, revoked_at, last_used_at`

func scanTrigger(row pgx.Row) (triggerRow, error) {
	var trigger triggerRow
	if err := row.Scan(
		&trigger.ID, &trigger.ApplicationID, &trigger.VersionID, &trigger.TokenID,
		&trigger.TokenHash, &trigger.SecretName,
		&trigger.AuthMode, &trigger.SignatureHeader, &trigger.Provider,
		&trigger.TargetKind, &trigger.EventFilter, &trigger.AllowVariableOverrides,
		&trigger.Target.ConversationUUID, &trigger.Target.Prompt, &trigger.Target.Grant, &trigger.LastExecutionID,
		&trigger.CreatedBy, &trigger.CreatedAt,
		&trigger.RotatedAt, &trigger.RevokedAt, &trigger.LastUsedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return triggerRow{}, ErrNotFound
		}
		return triggerRow{}, err
	}
	return trigger, nil
}

func (h *Handler) triggerByVersion(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) (triggerRow, error) {
	return scanTrigger(h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT %s FROM %s.pipeline_triggers WHERE version_id = $1`, triggerColumns, schema), versionID))
}

// triggerByTokenID is the inbound lookup.
//
// It selects on the token id ALONE within the schema the path named. The hash
// is compared afterwards, in Go, in constant time — deliberately not in SQL,
// where `=` on bytea is not constant time and where a non-matching row would be
// indistinguishable from a missing one for a different reason.
//
// An unknown project has no schema, so the read itself fails there. That is
// ErrNotFound too: every unknown address gets one answer. The schema is looked
// up after both misses, so both cost the same two statements. A schema that
// exists without its table is an outage and stays an error.
//
// A token id PostgreSQL cannot hold as text (a NUL, or no UTF-8) is read as
// the empty one, which no row has: it is an unknown trigger, not an outage.
func (h *Handler) triggerByTokenID(ctx context.Context, schema, tokenID string) (triggerRow, error) {
	if !utf8.ValidString(tokenID) || strings.ContainsRune(tokenID, 0) {
		tokenID = ""
	}
	trigger, err := scanTrigger(h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT %s FROM %s.pipeline_triggers WHERE token_id = $1`, triggerColumns, schema), tokenID))
	noTable := undefinedSchemaOrTable(err)
	if !noTable && !errors.Is(err, ErrNotFound) {
		return trigger, err
	}
	var projectExists bool
	if lookupErr := h.pool.QueryRow(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, schema).Scan(&projectExists); lookupErr != nil {
		return triggerRow{}, fmt.Errorf("look up the project of an inbound trigger: %w", lookupErr)
	}
	if noTable && projectExists {
		return triggerRow{}, err
	}
	return triggerRow{}, ErrNotFound
}

// undefinedSchemaOrTable reports PostgreSQL's undefined_table (42P01) or
// invalid_schema_name (3F000).
func undefinedSchemaOrTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}

// ON CONFLICT names the COLUMN and not the constraint: a ledgered tenant
// database carries a different generated constraint name from the bootstrap
// schema, and naming it answered 500 on every real deployment the last time
// this repository tried (repos/conversations.go).
// upsertTrigger creates the row or rotates the existing one.
//
// The three 0138 columns are written on BOTH arms. A rotation that left them
// alone would keep a mode the caller has just replaced — "rotate this trigger
// as a plain token one" would silently keep verifying signatures — and the
// settings dialog offers exactly that change through this one route.
//
// So are the three 0142 columns. `target_kind` in particular: a rotation is
// an explicit re-issue by a writer, so it records the kind the version has
// NOW. That is how a trigger refused because its version changed kind is
// brought back into use.
//
// So are 0159's thread target columns. The caller passes the stored target
// when the body names none (triggers.go), so a rotation keeps the thread,
// the prompt and the grant, and a kind change clears them.
func upsertTrigger(
	ctx context.Context, db pgx.Tx, schema string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, actorID objectids.UserID,
	tokenID string, hash []byte, secretName string, mode triggerAuthMode, controls triggerControls,
	target threadTarget,
) (triggerRow, error) {
	return scanTrigger(db.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.pipeline_triggers
	(application_id, version_id, token_id, token_hash, secret_name, created_by,
	 auth_mode, signature_header, provider,
	 target_kind, event_filter, allow_variable_overrides,
	 target_conversation_uuid, target_prompt, target_grant)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::uuid, $14, $15::jsonb)
ON CONFLICT (version_id) DO UPDATE SET
	token_id = EXCLUDED.token_id,
	token_hash = EXCLUDED.token_hash,
	secret_name = EXCLUDED.secret_name,
	application_id = EXCLUDED.application_id,
	auth_mode = EXCLUDED.auth_mode,
	signature_header = EXCLUDED.signature_header,
	provider = EXCLUDED.provider,
	target_kind = EXCLUDED.target_kind,
	event_filter = EXCLUDED.event_filter,
	allow_variable_overrides = EXCLUDED.allow_variable_overrides,
	target_conversation_uuid = EXCLUDED.target_conversation_uuid,
	target_prompt = EXCLUDED.target_prompt,
	target_grant = EXCLUDED.target_grant,
	rotated_at = now(),
	revoked_at = NULL,
	revoked_by = NULL
RETURNING %s`, schema, triggerColumns),
		applicationID, versionID, tokenID, hash, secretName, actorID,
		mode.AuthMode, mode.SignatureHeader, mode.Provider,
		controls.TargetKind, controls.EventFilter, controls.AllowVariableOverrides,
		target.ConversationUUID, target.Prompt, target.grantArg()))
}

// revokeTrigger stamps the row rather than deleting it. It is idempotent: a
// second revoke of an already revoked trigger keeps the FIRST timestamp, which
// is the one that answers "when did this stop working".
func (h *Handler) revokeTrigger(ctx context.Context, schema string, versionID objectids.ApplicationVersionID, actorID objectids.UserID) (triggerRow, error) {
	return scanTrigger(h.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.pipeline_triggers
   SET revoked_at = COALESCE(revoked_at, now()),
       revoked_by = COALESCE(revoked_by, $2)
 WHERE version_id = $1
RETURNING %s`, schema, triggerColumns), versionID, actorID))
}

func (h *Handler) stampTriggerUse(ctx context.Context, schema string, triggerID objectids.ObjectID, executionID string) {
	// The stamp belongs to the row, not to the request: a caller that hangs up
	// the moment the run is admitted must still leave the evidence that the
	// trigger was used. last_execution_id (0159) links the call to the run
	// it started; its outcome comes as run_finished.
	ctx = context.WithoutCancel(ctx)
	var execution *string
	if executionID != "" {
		execution = &executionID
	}
	if _, err := h.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.pipeline_triggers SET last_used_at = now(), last_execution_id = COALESCE($2, last_execution_id)
		 WHERE id = $1`, schema), triggerID, execution); err != nil {
		h.log().Warn("pipelinetriggers: could not stamp trigger use", "err", err)
	}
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
