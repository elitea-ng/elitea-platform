package pipelinetriggers

// Rotation with overlap, regeneration and the end of the overlap (ADR-0069
// decision 10, issue 4556).
//
//   - Rotate makes a new secret the current one. The previous secret stays
//     valid for 24 hours by default, 7 days at most. One rotation runs at a
//     time. The address never changes.
//   - Regenerate makes a new secret and cuts the old one at once, and ends a
//     rotation that is running.
//   - The inbound path compares the two stored digests, always both and in
//     constant time (bearerAccepted), and a signing mode tries the previous
//     secret only inside the window (inboundCredentialAccepted).
//   - A sweep job ends the overlap after its time and deletes the vault entry
//     of the previous secret (WebhookSecretSweepJob).
//   - A GitLab signing token is made by GitLab, not by the platform. The
//     person pastes the new one in `secret`.
//
// The vault holds the plaintext of the current and of the previous secret
// under two names of the webhook (webhook_ids.go), written before the row
// changes and compensated when the row does not change.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// The overlap of a rotation, in hours.
const (
	defaultOverlapHours = 24
	maxOverlapHours     = 7 * 24
)

var (
	errRotationInProgress = errors.New("pipelinetriggers: a rotation of this webhook is still running")
	errSecretUnreadable   = errors.New("pipelinetriggers: the stored secret of the webhook could not be read")
)

// previousSecretValid reports whether the trigger has a previous secret whose
// overlap window (ADR-0069 decision 10) has not ended at now.
func previousSecretValid(trigger triggerRow, now time.Time) bool {
	return trigger.PreviousSecretName != "" && trigger.PreviousValidUntil != nil &&
		now.Before(*trigger.PreviousValidUntil)
}

// noPreviousDigest stands in for the previous digest of a trigger that has
// none, so the second compare of bearerAccepted always runs on two 32-byte
// values. No SHA-256 output equals it in practice.
var noPreviousDigest = make([]byte, sha256.Size)

// bearerAccepted compares the presented digest with the current digest and
// with the previous one, ALWAYS BOTH and each in constant time, and accepts
// the previous one only inside its window. The window is read after both
// compares, so a caller cannot learn from the timing which of the two a
// secret was close to.
func bearerAccepted(presented []byte, trigger triggerRow, now time.Time) bool {
	previousHash := trigger.PreviousTokenHash
	if len(previousHash) != sha256.Size {
		previousHash = noPreviousDigest
	}
	current := subtle.ConstantTimeCompare(presented, trigger.TokenHash)
	previous := subtle.ConstantTimeCompare(presented, previousHash)
	inWindow := 0
	if previousSecretValid(trigger, now) && len(trigger.PreviousTokenHash) == sha256.Size {
		inWindow = 1
	}
	return current|(previous&inWindow) == 1
}

// secretChange says what a replacement of the secret does.
type secretChange struct {
	// Overlap is how long the previous secret stays valid; zero cuts it.
	Overlap time.Duration
	// Supplied is the secret the sender made. Empty means the platform makes
	// one.
	Supplied string
	// Resume moves a suspended webhook to active with the new secret.
	Resume bool
	// NewOwner, when valid, makes a change of owner of this replacement
	// (webhook_owner.go): the owner changes, the approval setting goes back to
	// notify_and_wait, the webhook becomes active and any request ends, all in
	// the one write that replaces the secret. The overlap is zero.
	NewOwner objectids.UserID
	// RequirePending says the change is an acceptance: the webhook must wait
	// for NewOwner to accept.
	RequirePending bool
	// InSameWrite, when set, runs inside the transaction that replaces the
	// secret, after the row is updated. When it fails the transaction is rolled
	// back and the old secret is put back in the vault, so nothing changed.
	InSameWrite func(ctx context.Context, tx pgx.Tx, updated webhookRow) error
}

// platformMakesSecret reports whether the platform can make the secret of the
// webhook. A GitLab signing token is made by GitLab.
func platformMakesSecret(hook webhookRow) bool {
	return hook.Provider != ProviderGitLab || hook.AuthMode != AuthModeStandardWebhooks
}

// RotateWebhook makes a new secret current and keeps the old one for the
// overlap.
func (h *Handler) RotateWebhook(w http.ResponseWriter, r *http.Request) {
	h.replaceSecretRoute(w, r, false)
}

// RegenerateWebhook makes a new secret and cuts the old one at once.
func (h *Handler) RegenerateWebhook(w http.ResponseWriter, r *http.Request) {
	h.replaceSecretRoute(w, r, true)
}

func (h *Handler) replaceSecretRoute(w http.ResponseWriter, r *http.Request, cut bool) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	if _, ok := h.ownerWriter(w, r, route, hook); !ok {
		return
	}
	if h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	change, ok := h.parseSecretChange(w, r, hook, cut)
	if !ok {
		return
	}
	h.replaceSecret(w, r, route, hook, change)
}

// parseSecretChange reads the body of a rotation or a regeneration. It answers
// the refusal itself.
func (h *Handler) parseSecretChange(
	w http.ResponseWriter, r *http.Request, hook webhookRow, cut bool,
) (secretChange, bool) {
	raw, err := readSettingsBody(r)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "the request body is too large")
		return secretChange{}, false
	}
	var body rotateWebhookBody
	if len(raw) > 0 && json.Unmarshal(raw, &body) != nil {
		writeError(w, http.StatusBadRequest, "the body must be a JSON object")
		return secretChange{}, false
	}
	change := secretChange{Supplied: body.Secret}
	if !cut {
		hours := defaultOverlapHours
		if body.OverlapHours != nil {
			hours = *body.OverlapHours
		}
		if hours < 1 || hours > maxOverlapHours {
			writeError(w, http.StatusBadRequest, "`overlap_hours` must be from 1 to 168")
			return secretChange{}, false
		}
		change.Overlap = time.Duration(hours) * time.Hour
	} else if body.OverlapHours != nil {
		writeError(w, http.StatusBadRequest, "a regeneration cuts the old secret at once and takes no `overlap_hours`")
		return secretChange{}, false
	}
	return h.checkSuppliedSecret(w, hook, change)
}

// checkSuppliedSecret enforces who makes the secret: the platform, or for a
// GitLab signing token the person who pastes it.
func (h *Handler) checkSuppliedSecret(
	w http.ResponseWriter, hook webhookRow, change secretChange,
) (secretChange, bool) {
	switch {
	case platformMakesSecret(hook) && change.Supplied != "":
		writeError(w, http.StatusBadRequest, "the platform makes the secret of this webhook; leave `secret` out")
		return secretChange{}, false
	case !platformMakesSecret(hook) && change.Supplied == "":
		writeCodedError(w, http.StatusBadRequest, codeSecretRequired,
			"the new signing secret comes from GitLab: send it in `secret`")
		return secretChange{}, false
	case !platformMakesSecret(hook):
		if _, valid := standardWebhooksKey(change.Supplied); !valid {
			writeError(w, http.StatusBadRequest, "`secret` is not a valid signing secret: the part after whsec_ must be base64")
			return secretChange{}, false
		}
	}
	return change, true
}

// resumeSuspended resumes a suspended webhook with a new secret. The old
// secret is cut at once: the owner lost access, and everyone who held the
// secret then could start runs with the owner's authority.
func (h *Handler) resumeSuspended(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow, _ objectids.UserID,
) {
	if h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	change, ok := h.parseSecretChange(w, r, hook, true)
	if !ok {
		return
	}
	change.Resume = true
	h.replaceSecret(w, r, route, hook, change)
}

// replaceSecret writes the new secret and answers with the webhook and the
// secret, which is shown once.
func (h *Handler) replaceSecret(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow, change secretChange,
) {
	updated, secret, stale, err := h.writeSecret(r.Context(), route.schema, hook.ID, change)
	switch {
	case errors.Is(err, errRotationInProgress):
		writeCodedError(w, http.StatusConflict, codeRotationInProgress,
			"a rotation of the secret of this webhook is still running; regenerate the secret to end it at once")
		return
	case errors.Is(err, errSecretUnreadable):
		writeCodedError(w, http.StatusConflict, codeSecretUnreadable,
			"the stored secret of this webhook could not be read; regenerate the secret")
		return
	case h.failWebhookWrite(w, err, "replace the secret of a webhook"):
		return
	}
	h.deleteWebhookSecrets(r.Context(), stale)
	// A new secret is not the secret the owner accepted a grant for.
	h.voidGrant(r.Context(), route.projectID, hook.ID, repos.WebhookGrantLapseSecretChanged)
	action := webhookActionRotate
	switch {
	case change.Resume:
		action = webhookActionResume
	case change.Overlap == 0:
		action = webhookActionRegenerate
	}
	h.annotateWebhook(r, action, updated, route.projectID)
	view := h.webhookViewOf(r.Context(), updated, time.Now())
	writeJSON(w, http.StatusOK, withWebhookSecret(view, secret))
}

// writeSecret replaces the secret under the row's lock. It returns the new
// row, the new secret and the vault names that are no longer referenced.
//
// The vault is written before the row, as createWebhook does, and put back if
// the row does not change. The lock keeps two rotations apart: the second one
// reads the first one's window and answers "in progress".
func (h *Handler) writeSecret(
	ctx context.Context, schema string, id uuid.UUID, change secretChange,
) (updated webhookRow, secret string, stale []string, err error) {
	var before webhookRow
	var oldSecret string
	var wrotePrevious bool
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var readErr error
		before, readErr = scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT %s FROM %s.inbound_webhooks WHERE id = $1::uuid FOR UPDATE`, webhookColumns, schema), id.String()))
		if readErr != nil {
			return readErr
		}
		if err := checkReplaceable(before, change); err != nil {
			return err
		}
		// Assigned, not declared: the named result `secret` is what the
		// caller shows once.
		var hash []byte
		var newErr error
		secret, hash, newErr = h.nextSecret(before, change)
		if newErr != nil {
			return newErr
		}
		stale = nil
		if change.Overlap == 0 && before.PreviousSecretName != nil {
			stale = append(stale, *before.PreviousSecretName)
		}
		// The current secret is read for the previous entry of a rotation,
		// and to put it back if the row does not change. A regeneration is
		// the repair for a secret that cannot be read, so it goes on.
		oldSecret, readErr = h.vault.LookupAdminHiddenSecret(ctx, before.SecretName)
		if readErr != nil && change.Overlap > 0 {
			return errSecretUnreadable
		}
		var previousName *string
		if change.Overlap > 0 {
			name := webhookPreviousSecretName(id)
			if err := h.vault.StoreAdminHiddenSecret(ctx, name, oldSecret); err != nil {
				return fmt.Errorf("store the previous webhook secret: %w", err)
			}
			wrotePrevious = true
			previousName = &name
		}
		if err := h.vault.StoreAdminHiddenSecret(ctx, before.SecretName, secret); err != nil {
			return fmt.Errorf("store the webhook secret: %w", err)
		}
		updated, readErr = scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET secret_hash = $2, rotated_at = now(),
       previous_secret_name = $3::varchar,
       previous_secret_hash = CASE WHEN $3::varchar IS NULL THEN NULL ELSE $4::bytea END,
       previous_valid_until = CASE WHEN $3::varchar IS NULL THEN NULL ELSE now() + make_interval(secs => $5::double precision) END,
       state = CASE WHEN $6 OR $7::uuid IS NOT NULL THEN 'active' ELSE state END,
       suspended_at = CASE WHEN $6 OR $7::uuid IS NOT NULL THEN NULL ELSE suspended_at END,
       suspended_reason = CASE WHEN $6 OR $7::uuid IS NOT NULL THEN NULL ELSE suspended_reason END,
       owner_id = COALESCE($7::uuid, owner_id),
       on_approval_required = CASE WHEN $7::uuid IS NULL THEN on_approval_required ELSE 'notify_and_wait' END,
       pending_owner_id = CASE WHEN $7::uuid IS NULL THEN pending_owner_id ELSE NULL END,
       owner_change_requested_by = CASE WHEN $7::uuid IS NULL THEN owner_change_requested_by ELSE NULL END,
       owner_change_requested_at = CASE WHEN $7::uuid IS NULL THEN owner_change_requested_at ELSE NULL END,
       owner_change_previous_state = CASE WHEN $7::uuid IS NULL THEN owner_change_previous_state ELSE NULL END
 WHERE id = $1::uuid
RETURNING %s`, schema, webhookColumns),
			id.String(), hash, previousName, before.SecretHash, change.Overlap.Seconds(), change.Resume,
			newOwnerOrNil(change.NewOwner)))
		if readErr != nil {
			return readErr
		}
		// The keys kept for the life of the old secret are forgotten when that
		// secret stops: at the end of its overlap, or now when it is cut.
		var overlapEnd *time.Time
		if change.Overlap > 0 {
			overlapEnd = updated.PreviousValidUntil
		}
		if err := endDeliveryKeys(ctx, tx, schema, id.String(), overlapEnd); err != nil {
			return err
		}
		if change.InSameWrite != nil {
			return change.InSameWrite(ctx, tx, updated)
		}
		return nil
	})
	if err != nil {
		h.putSecretBack(ctx, before, oldSecret, wrotePrevious)
		return webhookRow{}, "", nil, err
	}
	return updated, secret, stale, nil
}

// checkReplaceable refuses a replacement the state or a running rotation does
// not allow.
func checkReplaceable(hook webhookRow, change secretChange) error {
	if change.NewOwner.Valid() {
		return checkOwnerChange(hook, change)
	}
	switch hook.State {
	case webhookStateActive, webhookStatePaused:
		if change.Resume {
			return errWebhookState{state: hook.State}
		}
	case webhookStateSuspended:
		if !change.Resume {
			return errWebhookState{state: hook.State}
		}
	default:
		return errWebhookState{state: hook.State}
	}
	if change.Overlap > 0 && hook.PreviousValidUntil != nil && time.Now().Before(*hook.PreviousValidUntil) {
		return errRotationInProgress
	}
	return nil
}

// checkOwnerChange refuses a change of owner the state does not allow: an
// acceptance needs the webhook to wait for exactly this member, and an
// administrator's own take needs a webhook that is not revoked and not waiting.
func checkOwnerChange(hook webhookRow, change secretChange) error {
	if change.RequirePending {
		if hook.State != webhookStatePendingAcceptance || hook.PendingOwnerID == nil || *hook.PendingOwnerID != change.NewOwner {
			return errWebhookState{state: hook.State}
		}
		return nil
	}
	switch hook.State {
	case webhookStateActive, webhookStatePaused, webhookStateSuspended:
		return nil
	}
	return errWebhookState{state: hook.State}
}

// nextSecret is the new secret and its digest: the one the sender made, or one
// the platform makes in the form the mode reads.
func (h *Handler) nextSecret(hook webhookRow, change secretChange) (string, []byte, error) {
	return firstOrNewSecret(change.Supplied,
		triggerAuthMode{AuthMode: hook.AuthMode, SignatureHeader: hook.SignatureHeader, Provider: hook.Provider})
}

// firstOrNewSecret is the supplied secret when there is one, else a new one in
// the form the mode reads, with its digest.
func firstOrNewSecret(supplied string, mode triggerAuthMode) (string, []byte, error) {
	if supplied != "" {
		return supplied, secretDigest(supplied), nil
	}
	return newSecret(mode)
}

// putSecretBack undoes the vault writes of a replacement whose row did not
// change. A failure is logged: the row still names the old secret, and the
// vault then holds a value it does not match, which a regeneration repairs.
func (h *Handler) putSecretBack(ctx context.Context, before webhookRow, oldSecret string, wrotePrevious bool) {
	if before.SecretName == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if oldSecret != "" {
		if err := h.vault.StoreAdminHiddenSecret(ctx, before.SecretName, oldSecret); err != nil {
			h.log().Error("pipelinetriggers: could not put a webhook secret back", "err", err)
		}
	}
	if wrotePrevious && before.PreviousSecretName == nil {
		if err := h.vault.DeleteAdminHiddenSecret(ctx, webhookPreviousSecretName(before.ID)); err != nil {
			h.log().Warn("pipelinetriggers: could not remove an unused previous secret", "err", err)
		}
	}
}

/* ── the end of the overlap ───────────────────────────────────────────── */

// The sweep job's registered identity. It runs every five minutes: a window
// that has ended is closed for the sender at once (the inbound path reads the
// time), so the sweep only removes what is left.
const (
	WebhookSweepJobID       = "webhook.secret.sweep.v1"
	WebhookSweepJobRevision = "webhook-secret-sweep-r1"
	WebhookSweepJobCadence  = "*/5 * * * *"
	WebhookSweepJobTimeout  = 30 * time.Second
)

// sweepBatch bounds the webhooks one project gives to one pass.
const sweepBatch = 200

// SweepWebhookOverlaps ends the overlap of every webhook whose window has
// passed: the vault entry of the previous secret is deleted first, then the
// columns are cleared. A webhook whose entry cannot be deleted keeps its
// columns and is tried again at the next pass. It returns how many ended.
//
// This is the sweeper of the webhook secrets of the new resource, with the
// names of webhook_ids.go (the prefix `inbound_webhook`, so a name says what
// it belongs to). The sweep of the signing secrets of the OUTBOUND webhooks
// (#2987) is another table and another name shape and is not done here.
func (h *Handler) SweepWebhookOverlaps(ctx context.Context) (int, error) {
	if h.pool == nil || h.vault == nil {
		return 0, nil
	}
	rows, err := h.pool.Query(ctx, `SELECT DISTINCT project_id FROM elitea_runtime.inbound_webhook_directory`)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("pipelinetriggers: list the projects with webhooks: %w", err)
	}
	var projects []objectids.ProjectID
	for rows.Next() {
		var project objectids.ProjectID
		if err := rows.Scan(&project); err != nil {
			rows.Close()
			return 0, err
		}
		projects = append(projects, project)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	ended := 0
	for _, project := range projects {
		if ctx.Err() != nil {
			return ended, ctx.Err()
		}
		count, err := h.sweepProjectOverlaps(ctx, project)
		ended += count
		if err != nil {
			h.log().Error("pipelinetriggers: could not end the overlaps of a project", "err", err)
		}
	}
	return ended, nil
}

// sweepProjectOverlaps ends the overlaps of one project.
func (h *Handler) sweepProjectOverlaps(ctx context.Context, projectID objectids.ProjectID) (int, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return 0, err
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
SELECT id::text FROM %s.inbound_webhooks
 WHERE previous_valid_until IS NOT NULL AND previous_valid_until <= now()
 ORDER BY previous_valid_until LIMIT %d`, schema, sweepBatch))
	if err != nil {
		if undefinedSchemaOrTable(err) {
			return 0, nil
		}
		return 0, err
	}
	type due struct{ id string }
	var found []due
	for rows.Next() {
		var item due
		if err := rows.Scan(&item.id); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	ended := 0
	for _, item := range found {
		cleared, err := h.endOneOverlap(ctx, schema, item.id)
		if err != nil {
			return ended, err
		}
		if cleared {
			ended++
		}
	}
	return ended, nil
}

// endOneOverlap ends the overlap of one webhook under the row's lock, the lock
// a rotation takes too. A rotation that starts after the window has ended
// writes the same vault name, so the sweep must not delete it from a stale
// list: it locks the row, reads the window again, and only then deletes the
// entry. It reports whether it cleared the row.
func (h *Handler) endOneOverlap(ctx context.Context, schema, id string) (bool, error) {
	cleared := false
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var name *string
		var state, currentName string
		err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT previous_secret_name, state, secret_name FROM %s.inbound_webhooks
 WHERE id = $1::uuid AND previous_valid_until IS NOT NULL AND previous_valid_until <= now()
   FOR UPDATE`, schema), id).Scan(&name, &state, &currentName)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // a rotation or another sweep got there first
		}
		if err != nil {
			return err
		}
		// A revoked row names what its revoke could not delete in the same
		// columns: the current secret is deleted too, and the row is cleared
		// only when every entry is gone.
		var names []string
		if name != nil {
			names = append(names, *name)
		}
		if state == webhookStateRevoked && (name == nil || *name != currentName) {
			names = append(names, currentName)
		}
		for _, entry := range names {
			if err := h.vault.DeleteAdminHiddenSecret(ctx, entry); err != nil {
				h.log().Warn("pipelinetriggers: could not remove a secret from the vault, it is tried again", "err", err)
				return nil // the columns stay, the next pass tries again
			}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET previous_secret_name = NULL, previous_secret_hash = NULL, previous_valid_until = NULL
 WHERE id = $1::uuid`, schema), id); err != nil {
			return err
		}
		cleared = true
		return nil
	})
	return cleared, err
}

// WebhookSecretSweepJob is the handler the platform scheduler registers.
type WebhookSecretSweepJob struct{ handler *Handler }

// NewWebhookSecretSweepJob wraps a handler as a scheduled job.
func NewWebhookSecretSweepJob(handler *Handler) (*WebhookSecretSweepJob, error) {
	if handler == nil || handler.pool == nil {
		return nil, errors.New("pipelinetriggers: a handler with a database is required for the webhook sweep job")
	}
	return &WebhookSecretSweepJob{handler: handler}, nil
}

// Name reports the registered job id.
func (*WebhookSecretSweepJob) Name() string { return WebhookSweepJobID }

// Execute performs one pass. Every effect completes inside the pass, so the
// outcome is local.
func (job *WebhookSecretSweepJob) Execute(
	ctx context.Context, occurrence schedulingapp.Occurrence,
) (schedulingapp.Outcome, error) {
	if job == nil || job.handler == nil || ctx == nil ||
		occurrence.InvocationID == "" ||
		occurrence.JobID != WebhookSweepJobID ||
		occurrence.ScheduleRevision != WebhookSweepJobRevision ||
		occurrence.DueAt.IsZero() ||
		occurrence.LeaseEpoch <= 0 ||
		occurrence.ClaimFence == "" {
		return "", errors.New("pipelinetriggers: invalid scheduled occurrence")
	}
	if _, err := job.handler.SweepWebhookOverlaps(ctx); err != nil {
		return "", err
	}
	// The grants: what has reached its end, and everything when the platform
	// switch is off. A failure here must not hide the overlaps that ended.
	if _, err := job.handler.SweepWebhookGrants(ctx); err != nil {
		return "", err
	}
	// The delivery keys whose retention has ended.
	if _, err := job.handler.SweepDeliveryKeys(ctx); err != nil {
		return "", err
	}
	// The count of uses of each finished day, once for each day.
	if _, err := job.handler.SendWebhookGrantUseCounts(ctx); err != nil {
		return "", err
	}
	// The vault entries of the legacy triggers, whose address has ended. The
	// pass goes on after a failure and reports how many there were.
	if retired, err := job.handler.RetireLegacyTriggerSecrets(ctx); err != nil {
		slog.WarnContext(ctx, "the retirement of the legacy trigger secrets did not finish",
			"deleted", retired.Deleted, "failed", retired.Failed, "error", err)
		return "", err
	}
	return schedulingapp.OutcomeLocalCompleted, nil
}

var _ schedulingapp.Handler = (*WebhookSecretSweepJob)(nil)

// newOwnerOrNil writes "no change of owner" as NULL, never as the nil id.
func newOwnerOrNil(id objectids.UserID) *objectids.UserID {
	if !id.Valid() {
		return nil
	}
	return &id
}
