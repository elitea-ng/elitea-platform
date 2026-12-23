package signalconfig

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionDelegationSecondApproverChanged is the action of the config.changed
// event of a save that changes the delegation setting require_second_approver
// (ADR-0039 Amendment 2, A2.9; issue 4134).
const ActionDelegationSecondApproverChanged = "config.delegation.second_approver.changed"

// RecordDelegationSecondApproverChangeTx appends the config.changed event of a
// save of the delegation section that changes require_second_approver, in the
// save's transaction. A save that leaves the setting as it was writes nothing.
// Turning it off marks the event with the detection-weakening change
// delegation_second_approver_off, so the audit observer raises
// platform.control_disabled in the same transaction. A failed append rolls the
// save back. The reasons carry the setting before and after, never a note.
func RecordDelegationSecondApproverChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
	if _, present := saved[platformconfig.KeyDelegationRequireSecondApprover]; !present {
		return nil
	}
	before := platformconfig.DelegationSettingsFromValues(prior).RequireSecondApprover
	merged := platformconfig.Values{}
	for key, value := range prior {
		merged[key] = value
	}
	for key, value := range saved {
		merged[key] = value
	}
	after := platformconfig.DelegationSettingsFromValues(merged).RequireSecondApprover
	if before == after {
		return nil
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("delegation config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:   securityaudit.TypeConfigChanged,
		Action: ActionDelegationSecondApproverChanged,
		Effect: securityaudit.EffectAllow,
		Reasons: []string{
			fmt.Sprintf("from:%t", before), fmt.Sprintf("to:%t", after),
		},
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + platformconfig.SectionDelegation,
	}
	if before && !after {
		securityaudit.MarkControlDisabled(&event, securitysignal.ChangeDelegationSecondApproverOff)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("delegation config: append the audit event: %w", err)
	}
	return nil
}
