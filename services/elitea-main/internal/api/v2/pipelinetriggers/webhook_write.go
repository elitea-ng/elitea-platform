package pipelinetriggers

// The reads and the writes behind the webhook routes (ADR-0069, issue 4552).
//
// Every statement names the id of the webhook, and the schema comes from the
// project of the route. A webhook of another project is never reached: the
// route reads the directory first (webhookForRoute), and the row is read in
// the schema of the project the path names.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// errWebhookState is a change that the state of the webhook does not allow.
// It carries the state the row had.
type errWebhookState struct{ state string }

func (e errWebhookState) Error() string {
	return "pipelinetriggers: the webhook is " + e.state
}

// webhookForRoute reads the webhook a route names, and only if the directory
// says it belongs to the project of the path. A webhook of another project
// is "not found", the same as an id that does not exist.
func (h *Handler) webhookForRoute(
	ctx context.Context, schema string, projectID objectids.ProjectID, id uuid.UUID,
) (webhookRow, error) {
	owner, err := h.webhookProject(ctx, id)
	if err != nil {
		return webhookRow{}, err
	}
	if owner != projectID {
		return webhookRow{}, ErrNotFound
	}
	return h.webhookByID(ctx, schema, id)
}

// webhookListLimit is the most rows a list answers. The query reads one more,
// so the answer can say that it stopped there.
const webhookListLimit = 500

// webhookFilter says whose webhooks a list holds. A zero Owner is every owner
// (a holder of ManagePermission). WithPending adds the webhooks that wait for
// the owner to accept, which a member sees beside their own.
type webhookFilter struct {
	Owner       objectids.UserID
	WithPending bool
}

// listWebhooks reads the webhooks of a project, newest first, at most
// webhookListLimit of them; the second result is true when there were more.
// A zero `versionID` means every version, a zero `ownerID` every owner.
func (h *Handler) listWebhooks(
	ctx context.Context, schema string, versionID objectids.ApplicationVersionID, filter webhookFilter, includeRevoked bool,
) ([]webhookRow, bool, error) {
	var versionFilter any
	if versionID.Valid() {
		versionFilter = versionID
	}
	var ownerFilter any
	if filter.Owner.Valid() {
		ownerFilter = filter.Owner
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
SELECT %s FROM %s.inbound_webhooks
 WHERE ($1::uuid IS NULL OR version_id = $1::uuid)
   AND ($2::uuid IS NULL OR owner_id = $2::uuid OR ($4 AND pending_owner_id = $2::uuid))
   AND ($3 OR state <> 'revoked')
 ORDER BY created_at DESC, id DESC
 LIMIT %d`, webhookColumns, schema, webhookListLimit+1), versionFilter, ownerFilter, includeRevoked, filter.WithPending)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer rows.Close()
	var hooks []webhookRow
	for rows.Next() {
		hook, scanErr := scanWebhook(rows)
		if scanErr != nil {
			return nil, false, scanErr
		}
		hooks = append(hooks, hook)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(hooks) > webhookListLimit {
		return hooks[:webhookListLimit], true, nil
	}
	return hooks, false, nil
}

// webhookChanges is what a change writes. A nil field keeps the column.
type webhookChanges struct {
	Name                   *string
	Description            *string
	EventFilter            *[]string // a non-nil pointer to nil is "every event"
	AllowVariableOverrides *bool
	OnApprovalRequired     platformconfig.OnApprovalRequired
	Limits                 limitChanges
}

// changeWebhook writes the changes of a webhook that is not revoked.
func (h *Handler) changeWebhook(
	ctx context.Context, schema string, id uuid.UUID, changes webhookChanges,
) (webhookRow, error) {
	eventsNamed := changes.EventFilter != nil
	var events []string
	if eventsNamed {
		events = *changes.EventFilter
	}
	hook, err := scanWebhook(h.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET name = COALESCE($2, name),
       description = COALESCE($3, description),
       event_filter = CASE WHEN $4 THEN $5::text[] ELSE event_filter END,
       allow_variable_overrides = COALESCE($6, allow_variable_overrides),
       on_approval_required = COALESCE(NULLIF($7, ''), on_approval_required),
       max_in_flight = CASE WHEN $8 THEN $9 ELSE max_in_flight END,
       max_per_window = CASE WHEN $10 THEN $11 ELSE max_per_window END,
       max_waiting_approval = CASE WHEN $12 THEN $13 ELSE max_waiting_approval END
 WHERE id = $1::uuid AND state <> 'revoked'
RETURNING %s`, schema, webhookColumns),
		id.String(), changes.Name, changes.Description, eventsNamed, events,
		changes.AllowVariableOverrides, string(changes.OnApprovalRequired),
		changes.Limits.InFlight.Named, changes.Limits.InFlight.Value,
		changes.Limits.PerWindow.Named, changes.Limits.PerWindow.Value,
		changes.Limits.WaitingApproval.Named, changes.Limits.WaitingApproval.Value))
	return h.afterGuardedWrite(ctx, schema, id, hook, err)
}

// afterGuardedWrite turns "no row updated" into a state error (or not found),
// and a unique violation of the name into ErrWebhookNameTaken.
func (h *Handler) afterGuardedWrite(
	ctx context.Context, schema string, id uuid.UUID, hook webhookRow, err error,
) (webhookRow, error) {
	switch {
	case err == nil:
		return hook, nil
	case isWebhookNameConflict(err):
		return webhookRow{}, ErrWebhookNameTaken
	case !errors.Is(err, ErrNotFound):
		return webhookRow{}, err
	}
	current, readErr := h.webhookByID(ctx, schema, id)
	if readErr != nil {
		return webhookRow{}, readErr
	}
	return webhookRow{}, errWebhookState{state: current.State}
}

func isWebhookNameConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" &&
		strings.Contains(pgErr.ConstraintName, "inbound_webhooks_version_name_key")
}

// moveWebhookState changes the state from one to another and only from that
// one. Leaving `suspended` clears its two columns, as the table's CHECK
// requires.
func (h *Handler) moveWebhookState(
	ctx context.Context, schema string, id uuid.UUID, from, to string,
) (webhookRow, error) {
	hook, err := scanWebhook(h.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET state = $3, suspended_at = NULL, suspended_reason = NULL
 WHERE id = $1::uuid AND state = $2
RETURNING %s`, schema, webhookColumns), id.String(), from, to))
	return h.afterGuardedWrite(ctx, schema, id, hook, err)
}

// revokeWebhook revokes a webhook that is not revoked. The row stays. The
// previous-secret columns are reused as the list of what is left to delete
// from the vault: they keep the name of the previous secret (or, without a
// rotation, of the current one), and the window ends now, so the sweep finds
// the row. They are cleared only after the vault delete worked
// (removeRevokedSecrets, endOneOverlap).
func (h *Handler) revokeWebhook(
	ctx context.Context, schema string, id uuid.UUID, actorID objectids.UserID,
) (webhookRow, error) {
	var hook webhookRow
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		before, err := scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT %s FROM %s.inbound_webhooks WHERE id = $1::uuid FOR UPDATE`, webhookColumns, schema), id.String()))
		if err != nil {
			return err
		}
		if before.State == webhookStateRevoked {
			return errWebhookState{state: before.State}
		}
		hook, err = scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET state = 'revoked', revoked_at = now(), revoked_by = $2,
       suspended_at = NULL, suspended_reason = NULL,
       previous_secret_name = COALESCE(previous_secret_name, secret_name),
       previous_secret_hash = COALESCE(previous_secret_hash, secret_hash),
       previous_valid_until = now()
 WHERE id = $1::uuid
RETURNING %s`, schema, webhookColumns), id.String(), actorID))
		if err != nil {
			return err
		}
		return endDeliveryKeys(ctx, tx, schema, id.String(), nil)
	})
	if err != nil {
		return webhookRow{}, err
	}
	return hook, nil
}

// webhookToolSet is a fingerprint of what a version can call: its tools by
// id and type, each with the tools selected from it. Two versions with the
// same fingerprint hold the same tool set; any other pair differs.
func (h *Handler) webhookToolSet(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) (string, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
SELECT tool.id, tool.type, COALESCE(mapping.selected_tools, 'null'::jsonb)::text
  FROM %[1]s.entity_tool_mapping AS mapping
  JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
 WHERE mapping.entity_version_id = $1
 ORDER BY tool.id`, schema), versionID)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			return "", nil
		}
		return "", err
	}
	defer rows.Close()
	var set strings.Builder
	for rows.Next() {
		var id objectids.ToolkitID
		var toolType, selected string
		if err := rows.Scan(&id, &toolType, &selected); err != nil {
			return "", err
		}
		fmt.Fprintf(&set, "%s|%s|%s\n", id.String(), toolType, canonicalSelection(selected))
	}
	return set.String(), rows.Err()
}

// canonicalSelection sorts the names of a selected_tools array so a changed
// order is not a changed tool set. Anything that is not an array of strings is
// kept as it is.
func canonicalSelection(raw string) string {
	var names []string
	if json.Unmarshal([]byte(raw), &names) != nil {
		return raw
	}
	sort.Strings(names)
	out, err := json.Marshal(names)
	if err != nil {
		return raw
	}
	return string(out)
}

// moveWebhookToVersion binds the webhook to another version of its agent or
// pipeline. The address and the secret stay. The approval setting goes back to
// pause-and-ask when the tool set of the target differs from the old one.
//
// The row is locked for the check and the write, so a change of state between
// them cannot slip in.
func (h *Handler) moveWebhookToVersion(
	ctx context.Context, schema string, id uuid.UUID, target runTarget,
) (hook webhookRow, askAgain bool, err error) {
	err = pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		before, err := scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT %s FROM %s.inbound_webhooks WHERE id = $1::uuid FOR UPDATE`, webhookColumns, schema), id.String()))
		if err != nil {
			return err
		}
		if before.State == webhookStateRevoked {
			return errWebhookState{state: before.State}
		}
		oldSet, err := h.webhookToolSet(ctx, schema, before.VersionID)
		if err != nil {
			return err
		}
		newSet, err := h.webhookToolSet(ctx, schema, target.VersionID)
		if err != nil {
			return err
		}
		askAgain = oldSet != newSet
		action := ""
		if askAgain {
			action = string(platformconfig.OnApprovalRequiredNotifyAndWait)
		}
		hook, err = scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET version_id = $2,
       on_approval_required = COALESCE(NULLIF($3, ''), on_approval_required)
 WHERE id = $1::uuid
RETURNING %s`, schema, webhookColumns), id.String(), target.VersionID, action))
		return err
	})
	if isWebhookNameConflict(err) {
		return webhookRow{}, false, ErrWebhookNameTaken
	}
	return hook, askAgain, err
}
