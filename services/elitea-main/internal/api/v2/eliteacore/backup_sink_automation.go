package eliteacore

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// restoreCronParser is the five-field dialect of the schedule routes: no
// descriptors, no seconds.
var restoreCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// The vault names of an inbound webhook. They repeat the constants of the
// webhook routes: a restored webhook has a name here and no vault entry, so
// the first secret that a person makes for it (a rotation) goes where the
// routes read it.
const (
	restoredWebhookFeature = "inbound_webhook"
	restoredWebhookField   = "secret"
)

// restoreAutomation writes folders, schedules, webhooks and heartbeats in the
// transaction of the restore. Everything that can run by itself comes back
// switched off, owned by the person who restores, with no mandate, no grant, no
// release and no history. An entry that names an agent or an item the restore
// did not write is skipped and counted; nothing is guessed (issue 3920).
func restoreAutomation(ctx context.Context, tx pgx.Tx, s, projectID string, person objectids.UserID, outcome importOutcome, defs projectbackup.Definitions) ([]projectbackup.Skipped, []projectbackup.ObjectPlan, error) {
	var skipped []projectbackup.Skipped
	skip := func(counter *int) { *counter++ }
	var folderSkips, scheduleSkips, hookSkips, beatSkips int
	created := map[string]int{}

	versionOf := func(app objectids.ApplicationID, name string) (objectids.ApplicationVersionID, bool, error) {
		var id objectids.ApplicationVersionID
		err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT id FROM %s.application_versions WHERE application_id = $1 AND name = $2 ORDER BY created_at LIMIT 1`, s), app, name).Scan(&id)
		if err == pgx.ErrNoRows {
			return id, false, nil
		}
		return id, err == nil, err
	}
	text := func(entry map[string]any, key string) string { v, _ := entry[key].(string); return v }

	for _, folder := range defs.Folders {
		kind := text(folder, "kind")
		name := strings.TrimSpace(text(folder, "name"))
		switch kind {
		case "agent", "pipeline", "skill", "toolkit", "mcp":
		default:
			skip(&folderSkips)
			continue
		}
		if name == "" || len([]rune(name)) > 128 {
			skip(&folderSkips)
			continue
		}
		position, _ := folder["position"].(float64)
		var folderID objectids.ObjectID
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.project_folders (entity_kind, name, position, created_by) VALUES ($1::varchar, $2, $3, $4) RETURNING id`, s),
			kind, name, int(position), person).Scan(&folderID); err != nil {
			return nil, nil, fmt.Errorf("restore: write a folder: %w", err)
		}
		created["folder"]++
		items, _ := folder["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			uuidText := text(item, "import_uuid")
			var entity string
			switch kind {
			case "agent", "pipeline":
				if ref, ok := outcome.agents[uuidText]; ok && ref.appID.Valid() {
					entity = ref.appID.String()
				}
			case "skill":
				if sk, ok := outcome.skills[uuidText]; ok {
					entity = sk.id.String()
				}
			default:
				if id, ok := outcome.toolkits[uuidText]; ok {
					entity = id.String()
				}
			}
			if entity == "" {
				skip(&folderSkips)
				continue
			}
			itemPosition, _ := item["position"].(float64)
			// An agent whose kind changed is refused by the composite key; that is a skip, not a failure.
			tag, err := tx.Exec(ctx, fmt.Sprintf(`
				INSERT INTO %s.project_folder_items (entity_kind, entity_id, folder_id, position) VALUES ($1::varchar, $2::uuid, $3, $4)
				ON CONFLICT (entity_kind, entity_id) DO NOTHING`, s), kind, entity, folderID, int(itemPosition))
			if err != nil {
				return nil, nil, fmt.Errorf("restore: write a folder item: %w", err)
			}
			if tag.RowsAffected() == 0 {
				skip(&folderSkips)
			}
		}
	}

	for _, schedule := range defs.Schedules {
		ref, ok := outcome.agents[text(schedule, "application")]
		expression := strings.TrimSpace(text(schedule, "cron"))
		zone := text(schedule, "timezone")
		if !ok || !ref.appID.Valid() || expression == "" || strings.Contains(expression, "TZ=") {
			skip(&scheduleSkips)
			continue
		}
		if _, err := restoreCronParser.Parse(expression); err != nil {
			skip(&scheduleSkips)
			continue
		}
		var zonePtr *string
		if zone != "" {
			if _, err := time.LoadLocation(zone); err != nil {
				skip(&scheduleSkips)
				continue
			}
			zonePtr = &zone
		}
		version, found, err := versionOf(ref.appID, text(schedule, "version"))
		if err != nil {
			return nil, nil, fmt.Errorf("restore: find the version of a schedule: %w", err)
		}
		if !found {
			skip(&scheduleSkips)
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.pipeline_schedules (application_id, version_id, cron, active, user_input, author_id, target_kind, timezone)
			VALUES ($1, $2, $3, false, $4, $5, 'pipeline', $6) ON CONFLICT (version_id) DO NOTHING`, s),
			ref.appID, version, expression, text(schedule, "user_input"), person, zonePtr); err != nil {
			return nil, nil, fmt.Errorf("restore: write a schedule: %w", err)
		}
		created["schedule"]++
	}

	for _, hook := range defs.Webhooks {
		ref, ok := outcome.agents[text(hook, "application")]
		name := strings.TrimSpace(text(hook, "name"))
		kind := text(hook, "target_kind")
		mode := text(hook, "auth_mode")
		provider := text(hook, "provider")
		header := text(hook, "signature_header")
		if !ok || !ref.appID.Valid() || name == "" || len([]rune(name)) > 128 || (kind != "pipeline" && kind != "agent") ||
			!oneOf(mode, "token", "hmac_sha256", "standard_webhooks_hmac") || !oneOf(provider, "custom", "github", "gitlab") ||
			(mode != "token" && header == "") || len(header) > 128 {
			skip(&hookSkips)
			continue
		}
		version, found, err := versionOf(ref.appID, text(hook, "version"))
		if err != nil {
			return nil, nil, fmt.Errorf("restore: find the version of a webhook: %w", err)
		}
		if !found {
			skip(&hookSkips)
			continue
		}
		var filter []string
		if raw, present := hook["event_filter"].([]any); present {
			for _, entry := range raw {
				if pattern, ok := entry.(string); ok && pattern != "" && len(pattern) <= 256 {
					filter = append(filter, pattern)
				}
			}
			if len(filter) == 0 {
				filter = nil // an empty filter would admit nothing: store none, and the webhook stays paused
			}
		}
		onApproval := text(hook, "on_approval_required")
		if !oneOf(onApproval, "", "fail", "skip", "notify_and_wait") {
			onApproval = ""
		}
		// The digest is of 32 random bytes that nobody sees, so no sender can
		// match it. The webhook is paused. A person makes a new secret by the
		// rotation of the webhook, which is the only way to switch it on.
		digest := make([]byte, 32)
		if _, err := rand.Read(digest); err != nil {
			return nil, nil, fmt.Errorf("restore: make a webhook digest: %w", err)
		}
		id := uuid.New()
		overrides, _ := hook["allow_variable_overrides"].(bool)
		var inFlight, perWindow *int
		if n, ok := hook["max_in_flight"].(float64); ok && n > 0 {
			v := int(n)
			inFlight = &v
		}
		if n, ok := hook["max_per_window"].(float64); ok && n > 0 {
			v := int(n)
			perWindow = &v
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.inbound_webhooks
				(id, name, description, application_id, version_id, target_kind, owner_id, state, auth_mode, provider, signature_header,
				 secret_name, secret_hash, event_filter, allow_variable_overrides, on_approval_required, max_in_flight, max_per_window, created_by)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, 'paused', $8, $9, $10, $11, $12, $13, $14, NULLIF($15, ''), $16, $17, $7)
			ON CONFLICT DO NOTHING`, s),
			id.String(), name, text(hook, "description"), ref.appID, version, kind, person, mode, provider, header,
			v2secrets.AdminHiddenSecretName(restoredWebhookFeature, id.String(), restoredWebhookField), digest, filter, overrides, onApproval, inFlight, perWindow)
		if err != nil {
			return nil, nil, fmt.Errorf("restore: write a webhook: %w", err)
		}
		if tag.RowsAffected() == 0 {
			skip(&hookSkips)
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO elitea_runtime.inbound_webhook_directory (webhook_id, project_id) VALUES ($1::uuid, $2)`, id.String(), projectID); err != nil {
			return nil, nil, fmt.Errorf("restore: write the webhook directory: %w", err)
		}
		created["webhook"]++
	}

	for _, beat := range defs.Heartbeats {
		ref, ok := outcome.agents[text(beat, "application")]
		if !ok || !ref.appID.Valid() {
			skip(&beatSkips)
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.agent_heartbeat_settings (application_id, enabled, owner_user_id, updated_by)
			VALUES ($1, false, $2, $2) ON CONFLICT (application_id) DO NOTHING`, s), ref.appID, person); err != nil {
			return nil, nil, fmt.Errorf("restore: write a heartbeat: %w", err)
		}
		created["heartbeat"]++
	}

	for _, entry := range []struct {
		n      int
		reason string
	}{{folderSkips, "folder_item_not_written"}, {scheduleSkips, "schedule_not_valid_here"}, {hookSkips, "webhook_not_valid_here"}, {beatSkips, "heartbeat_agent_missing"}} {
		if entry.n > 0 {
			skipped = append(skipped, projectbackup.Skipped{Category: projectbackup.CategoryDefinitions, Reason: entry.reason, Count: entry.n})
		}
	}
	var plans []projectbackup.ObjectPlan
	for _, kind := range []string{"folder", "schedule", "webhook", "heartbeat"} {
		if created[kind] > 0 {
			plans = append(plans, projectbackup.ObjectPlan{Type: kind, Create: created[kind]})
		}
	}
	return skipped, plans, nil
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}
