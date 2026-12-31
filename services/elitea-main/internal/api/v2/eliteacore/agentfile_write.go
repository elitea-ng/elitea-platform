package eliteacore

// The write of an apply. It runs in the transaction that checked, after the
// lock of the version row. It writes a DRAFT only: it has no statement that
// sets a version's status, the risk tier, the owner of an agent, a tag, the
// heartbeat switch or a toolkit row that exists, and none that deletes an
// agent, a version or a toolkit.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/toolrelation"
)

// errAgentKeyTaken is a key that another agent holds by the time of the write.
var errAgentKeyTaken = errors.New("the key is held by another agent")

// errAgentVersionTaken is a version name that another request made first.
var errAgentVersionTaken = errors.New("the version was made by another request")

// writeAgentFile writes what the evaluation found and records the revision.
func (h *Handler) writeAgentFile(ctx context.Context, tx pgx.Tx, in agentInput, ev *agentEval, user ownership.UserID, ownerProject ownership.ProjectID) (agentApplied, error) {
	s, file := in.schema, in.file
	applied := agentApplied{Key: file.Key, Version: file.Version, FileDigest: file.Digest, Warnings: ev.plan.Warnings, Changes: ev.plan.Changes}
	if applied.Changes == nil {
		applied.Changes = []agentChange{}
	}
	switch {
	case ev.create:
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.applications (name, description, owner_id, "key", created_at, updated_at)
			VALUES ($1, $2, $3, $4, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, s),
			file.Name, file.Description, ownerProject.ID(), file.Key).Scan(&ev.appID); err != nil {
			return applied, keyOrError(err)
		}
		// A new agent has a registry record from its creation, as the editor
		// makes it (ADR-0040 decision 1).
		if err := repos.EnsureRegistryTx(ctx, tx, in.project, ev.appID, user.ID()); err != nil {
			return applied, err
		}
		applied.Action = appliedCreated
	case ev.adopt:
		tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.applications SET "key" = $2, name = $3, description = $4, updated_at = now() AT TIME ZONE 'UTC'
			WHERE id = $1 AND "key" IS NULL`, s), ev.appID, file.Key, file.Name, file.Description)
		if err != nil {
			return applied, keyOrError(err)
		}
		if tag.RowsAffected() != 1 {
			return applied, errAgentKeyTaken
		}
		applied.Action = appliedUpdated
	default:
		// A write to a draft is a save of the agent: updated_at moves with it,
		// which is what a client reads to see that the agent changed.
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.applications SET name = $2, description = $3, updated_at = now() AT TIME ZONE 'UTC' WHERE id = $1`, s),
			ev.appID, file.Name, file.Description); err != nil {
			return applied, fmt.Errorf("update the agent: %w", err)
		}
		applied.Action = appliedUpdated
	}

	var before map[string]any
	if ev.create || ev.newVersion {
		agentType, _ := storedAgentType(file.AgentType)
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_versions (application_id, name, status, agent_type, instructions, welcome_message, llm_settings, conversation_starters, author_id, meta, pipeline_settings, soul, created_at)
			VALUES ($1, $2, 'draft', $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9::jsonb, COALESCE($10::jsonb, '{}'::jsonb), $11::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`, s),
			ev.appID, file.Version, agentType, ev.target.instructions, ev.target.welcome, ev.target.llmJSON, ev.target.startersJSON,
			user.ID(), ev.target.metaJS, ev.target.layoutJSON, ev.target.soulJSON).Scan(&ev.versionID); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return applied, errAgentVersionTaken
			}
			return applied, fmt.Errorf("make the version: %w", err)
		}
	} else {
		before = ev.current
		set := `instructions = $2, welcome_message = $3, llm_settings = $4::jsonb, conversation_starters = $5::jsonb, meta = $6::jsonb`
		args := []any{ev.versionID, ev.target.instructions, ev.target.welcome, ev.target.llmJSON, ev.target.startersJSON, ev.target.metaJS}
		// The soul and the layout are the file's: absent means none.
		args = append(args, ev.target.soulJSON, ev.target.layoutJSON)
		set += fmt.Sprintf(", soul = $%d::jsonb, pipeline_settings = $%d::jsonb", len(args)-1, len(args))
		tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.application_versions SET %s WHERE id = $1 AND status = 'draft'`, s, set), args...)
		if err != nil {
			return applied, fmt.Errorf("write the version: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return applied, errors.New("the version is not a draft")
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.application_variables WHERE application_version_id = $1`, s), ev.versionID); err != nil {
			return applied, fmt.Errorf("replace the variables: %w", err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			DELETE FROM %[1]s.entity_tool_mapping
			WHERE entity_version_id = $1 AND entity_type = $2
			  AND tool_id IN (SELECT id FROM %[1]s.elitea_tools WHERE type <> 'application')`, s), ev.versionID, toolrelation.EntityType); err != nil {
			return applied, fmt.Errorf("replace the toolkit links: %w", err)
		}
	}
	applied.ApplicationID, applied.VersionID = ev.appID.String(), ev.versionID.String()

	for _, variable := range ev.variables {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_variables (application_version_id, name, value, created_at) VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC')`, s),
			ev.versionID, variable.Name, variable.Value); err != nil {
			return applied, fmt.Errorf("write a variable: %w", err)
		}
	}

	links := append([]toolLink(nil), ev.links...)
	for _, wish := range ev.newToolkit {
		settings, _ := unboundToolkitSettings(wish.settings)
		if wish.selected != nil {
			settings["selected_tools"] = wish.selected
		}
		toolID, err := h.insertImportedToolkit(ctx, tx, s, in.projectID, entityName(wish.name), wish.kind, settings, ownerProject.ID(), user.ID(), "", false)
		if err != nil {
			return applied, fmt.Errorf("make the toolkit %q: %w", wish.name, err)
		}
		var selected any = []any{}
		if wish.selected != nil {
			selected = wish.selected
		}
		links = append(links, toolLink{toolID: toolID, name: wish.name, kind: wish.kind, selected: selected, keepReady: wish.keepReady})
	}
	for _, link := range links {
		selected, err := json.Marshal(link.selected)
		if err != nil {
			return applied, fmt.Errorf("write a toolkit link: %w", err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6, now() AT TIME ZONE 'UTC')`, s),
			ev.versionID, ev.appID, toolrelation.EntityType, link.toolID, string(selected), link.keepReady); err != nil {
			return applied, fmt.Errorf("write a toolkit link: %w", err)
		}
	}

	if ev.create {
		if messages := h.importCarriedDefinitions(ctx, tx, s, in.projectID, ev.appID, user, ev.built.entry); len(messages) > 0 {
			return applied, fmt.Errorf("write the carried definitions: %s", messages[0])
		}
	}

	after, err := repos.ReadVersionState(ctx, tx, s, ev.appID, ev.versionID, false)
	if err != nil {
		return applied, fmt.Errorf("read the written version: %w", err)
	}
	plan, err := json.Marshal(map[string]any{
		"action": ev.plan.Action, "adopt": ev.adopt, "creates_version": ev.newVersion, "changes": applied.Changes,
	})
	if err != nil {
		return applied, fmt.Errorf("record the plan: %w", err)
	}
	writtenVariables, err := readVariables(ctx, tx, s, ev.versionID)
	if err != nil {
		return applied, err
	}
	writtenLinks, err := readToolLinks(ctx, tx, s, ev.versionID)
	if err != nil {
		return applied, err
	}
	variablesDigest, toolkitsDigest := companionDigests(writtenVariables, writtenLinks)
	revision, err := repos.AppendApplyRevision(ctx, tx, in.project, ev.appID, ev.versionID, before, after, user.ID(), repos.ApplyRecord{
		Digest: file.Digest, Plan: plan, Force: in.request.Force, AllowLive: in.request.AllowLive,
		Variables: variablesDigest, Toolkits: toolkitsDigest,
	})
	if err != nil {
		return applied, err
	}
	applied.Revision = revision
	return applied, nil
}

// entityName cuts a toolkit name to the limit the import stores.
func entityName(name string) string {
	runes := []rune(name)
	if len(runes) > 128 {
		return string(runes[:128])
	}
	return name
}

// keyOrError turns the unique violation of the key into errAgentKeyTaken.
func keyOrError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "applications_key_unique" {
		return errAgentKeyTaken
	}
	return fmt.Errorf("write the agent: %w", err)
}
