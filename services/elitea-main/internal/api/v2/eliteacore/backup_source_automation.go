package eliteacore

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// readAutomation reads what runs by itself or is shown in lists: folders,
// schedules, webhooks and heartbeats. Every statement names its columns. It
// reads no secret, no owner, no mandate, no grant and no run state; a restore
// brings all of it back switched off (issue 3920).
//
// An object that names an agent or an item that the definitions do not hold (a
// system application, for one) is left out, so the file never points at
// something it does not carry.
func (b *BackupSource) readAutomation(ctx context.Context, s string, out *projectbackup.Definitions) error {
	uuids := map[string]map[string]bool{"applications": {}, "toolkits": {}, "skills": {}}
	for _, entry := range out.Applications {
		if id, _ := entry["import_uuid"].(string); id != "" {
			uuids["applications"][id] = true
		}
	}
	for _, entry := range out.Toolkits {
		if id, _ := entry["import_uuid"].(string); id != "" {
			uuids["toolkits"][id] = true
		}
	}
	for _, entry := range out.Skills {
		if id, _ := entry["import_uuid"].(string); id != "" {
			uuids["skills"][id] = true
		}
	}

	// Folders and their items.
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT f.id::text, f.entity_kind, f.name, f.position FROM %s.project_folders f ORDER BY f.entity_kind, f.position, f.id`, s))
	if err != nil {
		return fmt.Errorf("backup: list the folders: %w", err)
	}
	type folder struct {
		kind, name string
		position   int
	}
	var folderList []folder
	var folderIDs []string
	for rows.Next() {
		var id string
		var f folder
		if err := rows.Scan(&id, &f.kind, &f.name, &f.position); err != nil {
			rows.Close()
			return err
		}
		folderIDs = append(folderIDs, id)
		folderList = append(folderList, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	itemRows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT i.folder_id::text, i.entity_id::text, i.position FROM %s.project_folder_items i ORDER BY i.folder_id, i.position, i.entity_id`, s))
	if err != nil {
		return fmt.Errorf("backup: list the folder items: %w", err)
	}
	itemsOf := map[string][]map[string]any{}
	for itemRows.Next() {
		var folderID, entityID string
		var position int
		if err := itemRows.Scan(&folderID, &entityID, &position); err != nil {
			itemRows.Close()
			return err
		}
		itemsOf[folderID] = append(itemsOf[folderID], map[string]any{"import_uuid": entityID, "position": position})
	}
	itemRows.Close()
	if err := itemRows.Err(); err != nil {
		return err
	}
	for index, f := range folderList {
		set := uuids["applications"]
		switch f.kind {
		case "skill":
			set = uuids["skills"]
		case "toolkit", "mcp":
			set = uuids["toolkits"]
		}
		items := []any{}
		for _, item := range itemsOf[folderIDs[index]] {
			if id, _ := item["import_uuid"].(string); set[id] {
				items = append(items, item)
			}
		}
		out.Folders = append(out.Folders, map[string]any{"kind": f.kind, "name": f.name, "position": f.position, "items": items})
	}

	// Schedules of pipelines (a schedule that targets a chat thread is not here).
	schedules, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT sc.application_id::text, v.name, sc.cron, COALESCE(sc.timezone, ''), sc.user_input
		FROM %[1]s.pipeline_schedules sc JOIN %[1]s.application_versions v ON v.id = sc.version_id
		WHERE sc.target_kind = 'pipeline' ORDER BY sc.id`, s))
	if err != nil {
		return fmt.Errorf("backup: list the schedules: %w", err)
	}
	for schedules.Next() {
		var app, version, cron, zone, input string
		if err := schedules.Scan(&app, &version, &cron, &zone, &input); err != nil {
			schedules.Close()
			return err
		}
		if uuids["applications"][app] {
			out.Schedules = append(out.Schedules, map[string]any{"application": app, "version": version, "cron": cron, "timezone": zone, "user_input": input})
		}
	}
	schedules.Close()
	if err := schedules.Err(); err != nil {
		return err
	}

	// Webhooks that are not revoked, and that start an agent or a pipeline.
	hooks, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT w.application_id::text, v.name, w.name, w.description, w.target_kind, w.auth_mode, w.provider, w.signature_header,
		       w.event_filter IS NOT NULL, COALESCE(w.event_filter, '{}'), w.allow_variable_overrides,
		       COALESCE(w.on_approval_required, ''), w.max_in_flight, w.max_per_window
		FROM %[1]s.inbound_webhooks w JOIN %[1]s.application_versions v ON v.id = w.version_id
		WHERE w.revoked_at IS NULL AND w.target_kind IN ('pipeline', 'agent') ORDER BY w.created_at, w.id`, s))
	if err != nil {
		return fmt.Errorf("backup: list the webhooks: %w", err)
	}
	for hooks.Next() {
		var app, version, name, description, kind, mode, provider, header, onApproval string
		var filtered, overrides bool
		var filter []string
		var inFlight, perWindow *int
		if err := hooks.Scan(&app, &version, &name, &description, &kind, &mode, &provider, &header, &filtered, &filter, &overrides, &onApproval, &inFlight, &perWindow); err != nil {
			hooks.Close()
			return err
		}
		if !uuids["applications"][app] {
			continue
		}
		entry := map[string]any{
			"application": app, "version": version, "name": name, "description": description, "target_kind": kind,
			"auth_mode": mode, "provider": provider, "signature_header": header, "allow_variable_overrides": overrides,
			"on_approval_required": onApproval,
		}
		if filtered {
			entry["event_filter"] = filter
		}
		if inFlight != nil {
			entry["max_in_flight"] = *inFlight
		}
		if perWindow != nil {
			entry["max_per_window"] = *perWindow
		}
		out.Webhooks = append(out.Webhooks, entry)
	}
	hooks.Close()
	if err := hooks.Err(); err != nil {
		return err
	}

	// Heartbeats: only the fact that an agent had one.
	beats, err := b.h.pool.Query(ctx, fmt.Sprintf(`SELECT application_id::text FROM %s.agent_heartbeat_settings ORDER BY application_id`, s))
	if err != nil {
		return fmt.Errorf("backup: list the heartbeats: %w", err)
	}
	defer beats.Close()
	for beats.Next() {
		var app string
		if err := beats.Scan(&app); err != nil {
			return err
		}
		if uuids["applications"][app] {
			out.Heartbeats = append(out.Heartbeats, map[string]any{"application": app})
		}
	}
	return beats.Err()
}
