package eliteacore

// What runs a version without a person (ADR-0070 decision 6, issue 4565).
//
// A webhook, a schedule and a trigger name a version by id, and the run
// reads that version's row when it fires, whatever its status
// (pipelinetriggers.resolveRunTarget). The version an apply rewrites in place
// therefore runs at the next call. These reads list every such binding of the
// version, inside the transaction that holds the version's row lock.

import (
	"context"
	"fmt"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// WebhookGrantReader says which webhooks of a version hold an active "run
// without asking" grant. The grant table belongs to the webhook grants work
// (inbound_webhook_grants, tenant 0279); until it exists in a database the
// default reader answers that nothing is granted, which is true there. Tests
// give it a double (WithWebhookGrantReader).
type WebhookGrantReader interface {
	// ActiveGrantWebhooks answers the ids of the webhooks bound to the
	// version that hold an active grant. schema is the quoted tenant schema.
	ActiveGrantWebhooks(ctx context.Context, q Querier, schema string, version objectids.ApplicationVersionID) (map[string]bool, error)
}

// Querier is the part of a pool or transaction the grant reader needs.
type Querier = relationQuerier

// WithWebhookGrantReader replaces the reader of webhook grants.
func WithWebhookGrantReader(reader WebhookGrantReader) Option {
	return func(handler *Handler) { handler.webhookGrants = reader }
}

// sqlWebhookGrantReader reads inbound_webhook_grants when the table exists.
type sqlWebhookGrantReader struct{}

func (sqlWebhookGrantReader) ActiveGrantWebhooks(ctx context.Context, q Querier, schema string, version objectids.ApplicationVersionID) (map[string]bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass($1 || '.inbound_webhook_grants') IS NOT NULL`, schema).Scan(&exists); err != nil {
		return nil, err
	}
	granted := map[string]bool{}
	if !exists {
		return granted, nil
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT binding_id::text FROM %s.inbound_webhook_grants
		WHERE binding_kind = 'webhook' AND version_id = $1 AND state = 'active'`, schema), version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		granted[strings.ToLower(id)] = true
	}
	return granted, rows.Err()
}

// attachDepthLimit is how many levels of attaching agents a binding is looked
// for through: the nesting the runtime runs (applicationcomposition.MaxPipelineDepth
// and the agent that starts it).
const attachDepthLimit = 8

// readAgentBindings lists what runs the version: its own webhooks and
// schedules, and those (webhooks, schedules and triggers) of every agent that attaches the version, at any depth
// up to attachDepthLimit, because the attachment runs the version as it is
// when the outer agent is called. A table a fixture lacks is skipped; a table
// that exists and cannot be read is an error, never "none".
func (h *Handler) readAgentBindings(ctx context.Context, q relationQuerier, schema string, application objectids.ApplicationID, version objectids.ApplicationVersionID) ([]agentBinding, error) {
	bindings, err := h.versionBindings(ctx, q, schema, version, "")
	if err != nil {
		return nil, err
	}
	seen := map[objectids.ApplicationVersionID]bool{version: true}
	type step struct {
		application objectids.ApplicationID
		version     objectids.ApplicationVersionID
	}
	frontier := []step{{application, version}}
	for depth := 0; depth < attachDepthLimit && len(frontier) > 0; depth++ {
		var next []step
		for _, inner := range frontier {
			rows, err := q.Query(ctx, fmt.Sprintf(`
				SELECT DISTINCT mapping.entity_version_id, v.application_id, a.name
				FROM %[1]s.elitea_tools tool
				JOIN %[1]s.entity_tool_mapping mapping ON mapping.tool_id = tool.id AND mapping.entity_type = 'agent'
				JOIN %[1]s.application_versions v ON v.id = mapping.entity_version_id
				JOIN %[1]s.applications a ON a.id = v.application_id
				WHERE tool.type = 'application' AND tool.settings::jsonb ->> 'application_id' = $1
				  AND COALESCE(`+repos.ApplicationToolSettingsVersionSQL+`, '') = $2 AND %[2]s`, schema, repos.NotSystemApplicationSQL("a")),
				inner.application.String(), inner.version.String())
			if err != nil {
				return nil, fmt.Errorf("read the agents that attach this one: %w", err)
			}
			type found struct {
				step
				name string
			}
			var parents []found
			for rows.Next() {
				var parent found
				if err := rows.Scan(&parent.version, &parent.application, &parent.name); err != nil {
					rows.Close()
					return nil, fmt.Errorf("read the agents that attach this one: %w", err)
				}
				parents = append(parents, parent)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, fmt.Errorf("read the agents that attach this one: %w", err)
			}
			for _, parent := range parents {
				if seen[parent.version] {
					continue
				}
				seen[parent.version] = true
				next = append(next, parent.step)
				outer, err := h.versionBindings(ctx, q, schema, parent.version, parent.name)
				if err != nil {
					return nil, err
				}
				bindings = append(bindings, outer...)
			}
		}
		frontier = next
	}
	return bindings, nil
}

// versionBindings lists the webhooks and schedules of one version. via names
// the agent that attaches the changed version when the version is not it.
func (h *Handler) versionBindings(ctx context.Context, q relationQuerier, schema string, version objectids.ApplicationVersionID, via string) ([]agentBinding, error) {
	grants := h.webhookGrants
	if grants == nil {
		grants = sqlWebhookGrantReader{}
	}
	granted, err := grants.ActiveGrantWebhooks(ctx, q, schema, version)
	if err != nil {
		return nil, fmt.Errorf("read the webhook grants: %w", err)
	}
	var bindings []agentBinding

	if present, err := tableExists(ctx, q, schema, "inbound_webhooks"); err != nil {
		return nil, err
	} else if present {
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT id::text, name, state FROM %s.inbound_webhooks
			WHERE version_id = $1 AND state <> 'revoked' ORDER BY created_at, id`, schema), version)
		if err != nil {
			return nil, fmt.Errorf("read the webhooks: %w", err)
		}
		for rows.Next() {
			var id, name, state string
			if err := rows.Scan(&id, &name, &state); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the webhooks: %w", err)
			}
			bindings = append(bindings, agentBinding{
				Kind: bindingKindWebhook, ID: &id, Name: name, State: state, Grant: granted[strings.ToLower(id)], Via: via,
			})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the webhooks: %w", err)
		}
	}
	if present, err := tableExists(ctx, q, schema, "pipeline_schedules"); err != nil {
		return nil, err
	} else if present {
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT active FROM %s.pipeline_schedules WHERE version_id = $1`, schema), version)
		if err != nil {
			return nil, fmt.Errorf("read the schedules: %w", err)
		}
		for rows.Next() {
			var active bool
			if err := rows.Scan(&active); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the schedules: %w", err)
			}
			state := "inactive"
			if active {
				state = "active"
			}
			bindings = append(bindings, agentBinding{Kind: bindingKindSchedule, State: state, Via: via})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the schedules: %w", err)
		}
	}
	if present, err := tableExists(ctx, q, schema, "pipeline_triggers"); err != nil {
		return nil, err
	} else if present {
		// A trigger that is not revoked can still be rotated and then runs;
		// the owner frees the version by revoking it.
		var count int
		if err := q.QueryRow(ctx, fmt.Sprintf(`
			SELECT count(*) FROM %s.pipeline_triggers WHERE version_id = $1 AND revoked_at IS NULL`, schema), version).Scan(&count); err != nil {
			return nil, fmt.Errorf("read the triggers: %w", err)
		}
		for range count {
			bindings = append(bindings, agentBinding{Kind: bindingKindTrigger, State: "active", Via: via})
		}
	}
	return bindings, nil
}

// tableExists reports whether a tenant table exists. schema is quoted.
func tableExists(ctx context.Context, q relationQuerier, schema, table string) (bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `SELECT to_regclass($1 || '.' || $2) IS NOT NULL`, schema, table).Scan(&exists); err != nil {
		return false, fmt.Errorf("look for %s: %w", table, err)
	}
	return exists, nil
}

// liveBindingProblem is the 409 for a version that something runs. permitted
// is whether the caller's allow_live lifts it; reason says why it does not.
func liveBindingProblem(bindings []agentBinding, tier string) (agentProblem, string) {
	reason := ""
	switch {
	case anyGrant(bindings):
		reason = reasonActiveGrant
	case tier != "low":
		reason = reasonTierNotLow
	}
	message := "A webhook, a schedule or a trigger runs this version, or an agent that attaches it, so a change would run at the next call."
	if reason == "" {
		message += " Send allow_live to apply it anyway."
	} else {
		message += " It cannot be applied while the version runs unattended."
	}
	return agentProblem{
		Code: problemLiveBinding, Path: "version", Message: message, Bindings: bindings, Reason: reason,
	}, reason
}

func anyGrant(bindings []agentBinding) bool {
	for _, binding := range bindings {
		if binding.Grant {
			return true
		}
	}
	return false
}
