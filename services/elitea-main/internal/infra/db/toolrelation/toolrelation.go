// Package toolrelation is the one writer of an agent version's toolkit
// attachments (tenant entity_tool_mapping): the toolkit update route's
// relation branch (api/v2/toolkits, has_relation) and the permission
// trimming report's one-click removals (ADR-0044 decision 5, #1501) both go
// through it, so the published-version refusal and the selection rules are
// the same on both paths.
package toolrelation

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrPublishedVersion refuses a change to a published or embedded version:
// what runs is its release, changed by editing the draft and publishing.
var ErrPublishedVersion = errors.New("cannot change tools on a published version")

// PublishedVersionMessage is the toolkit route's wire text for
// ErrPublishedVersion (clients match it; the web app's ToolMenu shows it).
const PublishedVersionMessage = "Cannot change tools on a published version. Unpublish first."

// EntityType is the one entity_type a toolkit attachment is stored with, for
// agents and pipelines alike (#3349). It is the legacy runtime's only
// ToolEntityTypes value, and every run-time read of the attachments (the turn
// and version projections in internal/db/queries/agent_chat.sql) selects only
// it, so a row stored under any other type is listed by the editor and never
// seen by a run. Tenant migration 0259 rewrote the rows stored otherwise.
const EntityType = "agent"

// DB is a pool or a transaction.
type DB interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CheckVersionEditable refuses a published or embedded version. A version
// whose status cannot be read is not refused here (the route's historical
// behaviour); the write that follows names no row then.
//
// schema is the QUOTED tenant schema.
func CheckVersionEditable(ctx context.Context, db DB, schema string, versionID any) error {
	var status string
	err := db.QueryRow(ctx, fmt.Sprintf(`SELECT status FROM %s.application_versions WHERE id = $1`, schema), versionID).Scan(&status)
	if err == nil && (status == "published" || status == "embedded") {
		return ErrPublishedVersion
	}
	return nil
}

// Attach upserts the version's mapping to the toolkit. selected is the
// JSON array of the agent's selected tools; nil leaves an existing
// selection alone (an attach with nothing to say about it, #248).
// keepReady is "Keep ready" of the link (ADR-0073): nil leaves an existing
// value alone, and a new link starts with it off.
func Attach(ctx context.Context, db DB, schema string, versionID, entityID any, entityType string, toolID any, selected []byte, keepReady *bool) error {
	args := []any{versionID, entityID, entityType, toolID}
	if selected != nil {
		args = append(args, selected)
	}
	if keepReady != nil {
		args = append(args, *keepReady)
	}
	_, err := db.Exec(ctx, AttachSQL(schema, selected != nil, keepReady != nil), args...)
	return err
}

// AttachSQL builds the attach statement. `_entity_tool_unique
// (entity_version_id, tool_id, entity_type)` is the upsert target, so a
// selection edit on an ALREADY-attached toolkit updates the existing
// mapping row instead of conflicting into a no-op. A value the caller does not
// state (the selection, "Keep ready") is not in the statement at all, so an
// older client that sends none never changes the stored one.
func AttachSQL(schema string, withSelectedTools, withKeepReady bool) string {
	columns := "entity_version_id, entity_id, entity_type, tool_id"
	values := "$1, $2, $3, $4"
	updates := ""
	next := 5
	if withSelectedTools {
		columns += ", selected_tools"
		values += fmt.Sprintf(", $%d::jsonb", next)
		updates += ", selected_tools = EXCLUDED.selected_tools"
		next++
	}
	if withKeepReady {
		columns += ", keep_ready"
		values += fmt.Sprintf(", $%d::boolean", next)
		updates += ", keep_ready = EXCLUDED.keep_ready"
	}
	conflict := "DO NOTHING"
	if updates != "" {
		conflict = "DO UPDATE SET " + updates[2:] + ", updated_at = (now() AT TIME ZONE 'UTC')"
	}
	return fmt.Sprintf(`INSERT INTO %s.entity_tool_mapping (%s, created_at) VALUES (%s, now() AT TIME ZONE 'UTC') ON CONFLICT (entity_version_id, tool_id, entity_type) %s`, schema, columns, values, conflict)
}

// Detach removes the version's mapping to the toolkit and reports how many
// rows it removed.
func Detach(ctx context.Context, db DB, schema string, versionID, toolID any) (int64, error) {
	tag, err := db.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.entity_tool_mapping WHERE entity_version_id = $1 AND tool_id = $2`, schema), versionID, toolID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
