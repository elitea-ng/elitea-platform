package signalconfig

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ActionAgentClientSaved is the action of the config.changed event of a save
// that registers, enables or changes an `mcp`-kind native client (ADR-0064
// decision 4, issue 3814).
const ActionAgentClientSaved = "config.native_client.agent_saved"

// RecordAgentClientSavedTx appends the config.changed event of a save that
// registers, enables or changes an `mcp`-kind client, in the transaction of the
// save, marked agentic_admin_widened so that platform.control_disabled is raised
// with it. The event names the client by its id, never its addresses. A failed
// append rolls the save back.
func RecordAgentClientSavedTx(ctx context.Context, tx pgx.Tx, clientID string, created bool, author string) error {
	reasons := []string{"client_changed"}
	if created {
		reasons = []string{"client_registered"}
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("agent client save: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionAgentClientSaved,
		Effect:       securityaudit.EffectAllow,
		Reasons:      reasons,
		PrincipalRef: author,
		ResourceType: "native_client",
		ResourceID:   "native_client:" + clientID,
	}
	MarkAgenticAdminWidened(&event)
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("agent client save: append the audit event: %w", err)
	}
	return nil
}
