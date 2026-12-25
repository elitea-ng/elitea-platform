package pipelinetriggers

// The rows behind an inbound webhook (ADR-0069): inbound_webhooks and
// inbound_webhook_deliveries in the project's tenant schema (tenant 0272) and
// the directory in the shared schema (shared 0419) that says which project a
// webhook belongs to. See those migrations for what each column means.
//
// A webhook row and its directory row are written in ONE transaction, and
// nothing else writes the directory. The reverse also holds: a project delete
// removes the directory rows (projectprovisioning), and CheckWebhookDirectory
// reads both sides at boot.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The states of a webhook (tenant 0272's CHECK; ADR-0069 decision 7).
const (
	webhookStateActive            = "active"
	webhookStatePaused            = "paused"
	webhookStatePendingAcceptance = "pending_acceptance"
	webhookStateSuspended         = "suspended"
	webhookStateRevoked           = "revoked"
)

// webhookSuspendedOwnerAccess is the reason a webhook is suspended when its
// owner has lost access.
const webhookSuspendedOwnerAccess = "owner_access"

// The outcomes of a delivery that passed authentication (tenant 0272's CHECK;
// ADR-0069 decision 9).
const (
	deliveryOutcomeAccepted           = "accepted"
	deliveryOutcomeDuplicate          = "duplicate"
	deliveryOutcomeIgnored            = "ignored"
	deliveryOutcomeRefused            = "refused"
	deliveryOutcomeRefusedOwnerAccess = "refused_owner_access"
	deliveryOutcomeTooManyRuns        = "too_many_runs"
	deliveryOutcomeStartFailed        = "start_failed"
)

// The list keeps the last 100 deliveries of a webhook, for 30 days.
const (
	webhookDeliveriesKept      = 100
	webhookDeliveriesRetention = 30 * 24 * time.Hour
)

// ErrWebhookNameTaken is a create that names a webhook of the same version
// with the same name that is not revoked.
var ErrWebhookNameTaken = errors.New("pipelinetriggers: a webhook of this version has this name")

// errNoWebhookVault is a create on a deployment with no vault: the secret
// could not be shown again.
var errNoWebhookVault = errors.New("pipelinetriggers: the credential store is not available")

// webhookRow is one `inbound_webhooks` row.
type webhookRow struct {
	ID            uuid.UUID
	Name          string
	Description   string
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	TargetKind    string
	Target        threadTarget
	OwnerID       objectids.UserID
	State         string
	AuthMode      string
	Provider      string
	// SignatureHeader is the header a signing mode reads its signature from.
	SignatureHeader string
	SecretName      string
	SecretHash      []byte
	EventFilter     []string
	// AllowVariableOverrides is whether the body's `variables` may re-value
	// the agent's declared variables.
	AllowVariableOverrides bool
	MandateID              *string
	OnApprovalRequired     *string
	CreatedBy              objectids.UserID
	CreatedAt              time.Time
	RotatedAt              *time.Time
	RevokedAt              *time.Time
	LastUsedAt             *time.Time
	LastExecutionID        *string
	// SuspendedReason is why a suspended webhook is suspended; nil otherwise.
	SuspendedReason *string
	// The previous secret of a rotation that is still in its overlap window
	// (ADR-0069 decision 10): its vault name, its digest, and when it ends.
	// All three are nil outside a rotation.
	PreviousSecretName *string
	PreviousSecretHash []byte
	PreviousValidUntil *time.Time
	// The limits this webhook sets for itself (ADR-0069 decision 11); nil
	// takes the platform default.
	Limits platformconfig.WebhookOverrides
	// The request to change the owner, while the webhook is pending_acceptance
	// (ADR-0069 decision 7a): who must accept, who asked and when, and the
	// state to go back to on a decline or a cancel. All nil otherwise.
	PendingOwnerID           *objectids.UserID
	OwnerChangeRequestedBy   *objectids.UserID
	OwnerChangeRequestedAt   *time.Time
	OwnerChangePreviousState *string
	// KeysForSecretLife: the replay keys of this webhook live as long as the
	// secret (ADR-0069 decision 14). Set once a grant was made; never cleared.
	KeysForSecretLife bool
}

const webhookColumns = `id::text, name, description, application_id, version_id, target_kind,
	target_conversation_uuid::text, target_prompt, target_grant, owner_id, state,
	auth_mode, provider, signature_header, secret_name, secret_hash,
	event_filter, allow_variable_overrides, mandate_id, on_approval_required,
	created_by, created_at, rotated_at, revoked_at, last_used_at, last_execution_id,
	suspended_reason, previous_secret_name, previous_secret_hash, previous_valid_until,
	max_in_flight, max_per_window, max_waiting_approval,
	pending_owner_id, owner_change_requested_by, owner_change_requested_at, owner_change_previous_state,
	keys_for_secret_life`

func scanWebhook(row pgx.Row) (webhookRow, error) {
	var hook webhookRow
	var idText string
	if err := row.Scan(
		&idText, &hook.Name, &hook.Description, &hook.ApplicationID, &hook.VersionID, &hook.TargetKind,
		&hook.Target.ConversationUUID, &hook.Target.Prompt, &hook.Target.Grant, &hook.OwnerID, &hook.State,
		&hook.AuthMode, &hook.Provider, &hook.SignatureHeader, &hook.SecretName, &hook.SecretHash,
		&hook.EventFilter, &hook.AllowVariableOverrides, &hook.MandateID, &hook.OnApprovalRequired,
		&hook.CreatedBy, &hook.CreatedAt, &hook.RotatedAt, &hook.RevokedAt, &hook.LastUsedAt, &hook.LastExecutionID,
		&hook.SuspendedReason, &hook.PreviousSecretName, &hook.PreviousSecretHash, &hook.PreviousValidUntil,
		&hook.Limits.InFlight, &hook.Limits.PerWindow, &hook.Limits.WaitingApproval,
		&hook.PendingOwnerID, &hook.OwnerChangeRequestedBy, &hook.OwnerChangeRequestedAt, &hook.OwnerChangePreviousState,
		&hook.KeysForSecretLife,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return webhookRow{}, ErrNotFound
		}
		return webhookRow{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return webhookRow{}, fmt.Errorf("pipelinetriggers: read a webhook id: %w", err)
	}
	hook.ID = id
	return hook, nil
}

// asTrigger presents the webhook to the shared admission path as the trigger
// row it was written for. The owner is the run identity (`CreatedBy`), the id
// of the webhook is the key of the replay set (`TokenID`), and `ID` is 0: no
// code that takes the number of a legacy trigger may mistake it for one.
func (hook webhookRow) asTrigger() triggerRow {
	trigger := triggerRow{
		ApplicationID:          hook.ApplicationID,
		VersionID:              hook.VersionID,
		TokenID:                hook.ID.String(),
		TokenHash:              hook.SecretHash,
		SecretName:             hook.SecretName,
		AuthMode:               hook.AuthMode,
		SignatureHeader:        hook.SignatureHeader,
		Provider:               hook.Provider,
		TargetKind:             hook.TargetKind,
		EventFilter:            hook.EventFilter,
		AllowVariableOverrides: hook.AllowVariableOverrides,
		Target:                 hook.Target,
		LastExecutionID:        hook.LastExecutionID,
		CreatedBy:              hook.OwnerID,
		CreatedAt:              hook.CreatedAt,
		RotatedAt:              hook.RotatedAt,
		RevokedAt:              hook.RevokedAt,
		LastUsedAt:             hook.LastUsedAt,
		WebhookID:              hook.ID.String(),
		State:                  hook.State,
		PreviousTokenHash:      hook.PreviousSecretHash,
		PreviousValidUntil:     hook.PreviousValidUntil,
		Limits:                 hook.Limits,
		KeysForSecretLife:      hook.KeysForSecretLife,
	}
	if hook.PreviousSecretName != nil {
		trigger.PreviousSecretName = *hook.PreviousSecretName
	}
	if hook.OnApprovalRequired != nil {
		trigger.OnApprovalRequired = *hook.OnApprovalRequired
	}
	if hook.MandateID != nil {
		trigger.MandateID = *hook.MandateID
	}
	return trigger
}

// webhookProject reads the directory: which project owns the webhook.
// ErrNotFound is a webhook with no directory row.
func (h *Handler) webhookProject(ctx context.Context, id uuid.UUID) (objectids.ProjectID, error) {
	var project objectids.ProjectID
	err := h.pool.QueryRow(ctx,
		`SELECT project_id FROM elitea_runtime.inbound_webhook_directory WHERE webhook_id = $1::uuid`, id.String(),
	).Scan(&project)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return objectids.ProjectID{}, ErrNotFound
	case err != nil:
		return objectids.ProjectID{}, fmt.Errorf("pipelinetriggers: read the webhook directory: %w", err)
	}
	return project, nil
}

// webhookByID reads the webhook in the schema the directory named.
//
// ErrNotFound is a webhook with no row, and also a schema that does not exist:
// a directory row whose project is gone is a row without a webhook, the same
// case. A schema that exists without its table is an outage and stays an
// error, as it does for a legacy trigger.
func (h *Handler) webhookByID(ctx context.Context, schema string, id uuid.UUID) (webhookRow, error) {
	hook, err := scanWebhook(h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT %s FROM %s.inbound_webhooks WHERE id = $1::uuid`, webhookColumns, schema), id.String()))
	if !undefinedSchemaOrTable(err) {
		return hook, err
	}
	var schemaExists bool
	if lookupErr := h.pool.QueryRow(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, schema).Scan(&schemaExists); lookupErr != nil {
		return webhookRow{}, fmt.Errorf("pipelinetriggers: look up the project of an inbound webhook: %w", lookupErr)
	}
	if schemaExists {
		return webhookRow{}, err
	}
	return webhookRow{}, ErrNotFound
}

// webhookInput is what a create writes.
type webhookInput struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Name          string
	Description   string
	TargetKind    string
	Target        threadTarget
	// OwnerID is the member whose authority a run uses; CreatedBy made the row.
	OwnerID   objectids.UserID
	CreatedBy objectids.UserID
	Mode      triggerAuthMode
	// Secret is the secret the sender made. Empty means the platform makes one.
	Secret string
	// EventFilter nil admits every event.
	EventFilter            []string
	AllowVariableOverrides bool
	MandateID              string
	// OnApprovalRequired empty stores NULL: the platform default applies at run time.
	OnApprovalRequired platformconfig.OnApprovalRequired
}

// createdWebhook is a new webhook and the secret to show once.
type createdWebhook struct {
	Row     webhookRow
	Secret  string
	Address string
}

// createWebhook writes a webhook: the secret into the vault first, then the
// webhook row and its directory row in one transaction.
//
// The order is the one CreateOrRotateTrigger keeps and for the same reason: a
// failed row write leaves an orphan vault entry, which nothing references and
// which is removed at once when it can be, where the other order would leave a
// live webhook whose secret nobody can be shown.
func (h *Handler) createWebhook(ctx context.Context, input webhookInput) (createdWebhook, error) {
	if h.pool == nil {
		return createdWebhook{}, errors.New("pipelinetriggers: no database")
	}
	if h.vault == nil {
		return createdWebhook{}, errNoWebhookVault
	}
	schema, err := tenantschema.Quote(input.ProjectID.String())
	if err != nil {
		return createdWebhook{}, err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return createdWebhook{}, fmt.Errorf("pipelinetriggers: mint webhook id: %w", err)
	}
	secret, hash, err := firstOrNewSecret(input.Secret, input.Mode)
	if err != nil {
		return createdWebhook{}, err
	}
	secretName := webhookSecretName(id)
	if err := h.vault.StoreAdminHiddenSecret(ctx, secretName, secret); err != nil {
		return createdWebhook{}, fmt.Errorf("pipelinetriggers: store the webhook secret: %w", err)
	}

	var hook webhookRow
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var writeErr error
		hook, writeErr = scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.inbound_webhooks
	(id, name, description, application_id, version_id, target_kind,
	 target_conversation_uuid, target_prompt, target_grant, owner_id, created_by,
	 auth_mode, provider, signature_header, secret_name, secret_hash,
	 event_filter, allow_variable_overrides, mandate_id, on_approval_required)
VALUES ($1::uuid, $2, $3, $4, $5, $6, $7::uuid, $8, $9::jsonb, $10, $11, $12, $13, $14, $15, $16,
        $17, $18, NULLIF($19, ''), NULLIF($20, ''))
RETURNING %s`, schema, webhookColumns),
			id.String(), input.Name, input.Description, input.ApplicationID, input.VersionID, input.TargetKind,
			input.Target.ConversationUUID, input.Target.Prompt, input.Target.grantArg(), input.OwnerID, input.CreatedBy,
			input.Mode.AuthMode, input.Mode.Provider, input.Mode.SignatureHeader, secretName, hash,
			input.EventFilter, input.AllowVariableOverrides, input.MandateID, string(input.OnApprovalRequired)))
		if writeErr != nil {
			return writeErr
		}
		_, writeErr = tx.Exec(ctx, `
INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES ($1::uuid, $2)`,
			id.String(), input.ProjectID)
		return writeErr
	})
	if err != nil {
		// Nothing references the new vault entry: remove it.
		if deleteErr := h.vault.DeleteAdminHiddenSecret(context.WithoutCancel(ctx), secretName); deleteErr != nil {
			h.log().Warn("pipelinetriggers: could not remove the unused webhook secret", "err", deleteErr)
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" &&
			strings.Contains(pgErr.ConstraintName, "inbound_webhooks_version_name_key") {
			return createdWebhook{}, ErrWebhookNameTaken
		}
		return createdWebhook{}, fmt.Errorf("pipelinetriggers: write the webhook: %w", err)
	}
	return createdWebhook{Row: hook, Secret: secret, Address: webhookAddress(id)}, nil
}

// stampWebhookUse records that the webhook started a run. The stamp belongs to
// the row and not to the request, as stampTriggerUse does.
func (h *Handler) stampWebhookUse(ctx context.Context, schema string, id uuid.UUID, executionID string) {
	ctx = context.WithoutCancel(ctx)
	var execution *string
	if executionID != "" {
		execution = &executionID
	}
	if _, err := h.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.inbound_webhooks SET last_used_at = now(), last_execution_id = COALESCE($2, last_execution_id)
		 WHERE id = $1::uuid`, schema), id.String(), execution); err != nil {
		h.log().Warn("pipelinetriggers: could not stamp webhook use", "err", err)
	}
}

// suspendWebhookForOwner suspends an active webhook whose owner has lost
// access, and tells the administrators of the project once.
//
// The state change is one conditional UPDATE, so of any number of deliveries
// that find the owner without access at the same time exactly one flips the
// state, and only that one writes the notices. A webhook that is no longer
// active (paused, already suspended) is left as it is.
//
// The notice is written in a savepoint of the same transaction: a failure to
// write it is logged and does not hold the suspension back. The webhook must
// stop even if nobody can be told.
func (h *Handler) suspendWebhookForOwner(
	ctx context.Context, schema string, projectID objectids.ProjectID, hook triggerRow,
) {
	ctx = context.WithoutCancel(ctx)
	id, ok := parseWebhookID(hook.WebhookID)
	if !ok {
		return
	}
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET state = 'suspended', suspended_reason = $2, suspended_at = now()
 WHERE id = $1::uuid AND state = 'active'
RETURNING name`, schema), id.String(), webhookSuspendedOwnerAccess).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if noticeErr := notifyWebhookSuspended(ctx, tx, projectID, id, name, hook); noticeErr != nil {
			h.log().Warn("pipelinetriggers: could not notify the administrators of a suspended webhook", "err", noticeErr)
		}
		return nil
	})
	if err != nil {
		h.log().Error("pipelinetriggers: could not suspend a webhook whose owner lost access", "err", err)
		return
	}
	h.voidGrant(ctx, projectID, id, repos.WebhookGrantLapseOwnerAccess)
}

// notifyWebhookSuspended writes one notice for each administrator of the
// project: its owner and the members with the admin role, apart from system
// accounts. It runs in a savepoint so that its failure leaves the transaction
// usable.
func notifyWebhookSuspended(
	ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, id uuid.UUID, name string, hook triggerRow,
) error {
	meta, err := json.Marshal(map[string]any{
		"message":        "The webhook " + name + " is suspended: its owner has no access to the project.",
		"webhook_id":     id.String(),
		"webhook_name":   name,
		"application_id": hook.ApplicationID.String(),
		"version_id":     hook.VersionID.String(),
		"reason":         webhookSuspendedOwnerAccess,
	})
	if err != nil {
		return err
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := savepoint.Exec(ctx, `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
SELECT gen_random_uuid(), FALSE, $1::uuid, recipient.user_id, $2::jsonb, $3, now(), now()
  FROM (
        SELECT project.owner_id AS user_id FROM centry.project AS project WHERE project.id = $1::uuid
        UNION
        SELECT assignment.user_id
          FROM public.auth_core__project_user_role AS assignment
          JOIN public.auth_core__project_role AS project_role
            ON project_role.id = assignment.role_id AND project_role.project_id = assignment.project_id
         WHERE assignment.project_id = $1::uuid AND project_role.name IN ('admin', 'super_admin')
       ) AS recipient
  JOIN public.auth_core__user AS account ON account.id = recipient.user_id
 WHERE account.email NOT LIKE '%@centry.user'`,
		projectID, string(meta), string(notifications.EventTypeInboundWebhookSuspended)); err != nil {
		_ = savepoint.Rollback(ctx)
		return err
	}
	return savepoint.Commit(ctx)
}

// webhookDelivery is what the list of a webhook keeps of one delivery.
type webhookDelivery struct {
	Outcome          string
	HTTPStatus       int
	Event            string
	SenderDeliveryID string
	BodyBytes        int
	ExecutionID      string
	// VersionID and ReleaseID are the version and the release the run
	// executed; zero for a delivery that started no run.
	VersionID objectids.ApplicationVersionID
	ReleaseID objectids.ReleaseID
	Signed    bool
}

// recordWebhookDelivery writes one row of the list and trims it to the last
// webhookDeliveriesKept rows of the last webhookDeliveriesRetention. A failure
// is logged: the list is a view of what happened, and never holds a delivery
// back.
func (h *Handler) recordWebhookDelivery(ctx context.Context, schema string, id uuid.UUID, d webhookDelivery) {
	ctx = context.WithoutCancel(ctx)
	signature := "not_signed"
	if d.Signed {
		signature = "verified"
	}
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.inbound_webhook_deliveries
	(webhook_id, outcome, http_status, event, sender_delivery_id, body_bytes, execution_id, signature_result,
	 version_id, release_id)
VALUES ($1::uuid, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, NULLIF($7, ''), $8, $9, $10)`, schema),
			id.String(), d.Outcome, d.HTTPStatus, truncateText(d.Event, 128), truncateText(d.SenderDeliveryID, 128),
			d.BodyBytes, truncateText(d.ExecutionID, 64), signature,
			versionOrNil(d.VersionID), releaseOrNil(d.ReleaseID)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, fmt.Sprintf(`
DELETE FROM %[1]s.inbound_webhook_deliveries
 WHERE webhook_id = $1::uuid
   AND (received_at < now() - make_interval(secs => $2)
        OR id NOT IN (SELECT id FROM %[1]s.inbound_webhook_deliveries
                       WHERE webhook_id = $1::uuid ORDER BY received_at DESC, seq DESC LIMIT $3))`, schema),
			id.String(), webhookDeliveriesRetention.Seconds(), webhookDeliveriesKept)
		return err
	})
	if err != nil {
		h.log().Warn("pipelinetriggers: could not record a webhook delivery", "err", err)
	}
}

// versionOrNil and releaseOrNil write "no object" as NULL, never as the nil id.
func versionOrNil(id objectids.ApplicationVersionID) *objectids.ApplicationVersionID {
	if !id.Valid() {
		return nil
	}
	return &id
}

func releaseOrNil(id objectids.ReleaseID) *objectids.ReleaseID {
	if !id.Valid() {
		return nil
	}
	return &id
}

// truncateText cuts text to at most limit bytes without splitting a character.
func truncateText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !isRuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// deliveryOutcomeOf maps what the route answered to the outcome the list
// keeps. `ownerAccess` is the one outcome a status cannot tell: the single
// refusal also answers a wrong provider suffix or a webhook that is paused.
func deliveryOutcomeOf(status int, ownerAccess, repeated bool) string {
	switch {
	case ownerAccess:
		return deliveryOutcomeRefusedOwnerAccess
	case status == http.StatusAccepted && repeated:
		return deliveryOutcomeDuplicate
	case status == http.StatusAccepted:
		return deliveryOutcomeAccepted
	case status == http.StatusNoContent:
		return deliveryOutcomeIgnored
	case status == http.StatusTooManyRequests:
		return deliveryOutcomeTooManyRuns
	case status >= http.StatusInternalServerError:
		return deliveryOutcomeStartFailed
	default:
		return deliveryOutcomeRefused
	}
}
