package signalconfig

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionSecretHostsRequirementChanged is the action of the config.changed event
// of a save that changes the setting require_secret_hosts (issue 4105).
const ActionSecretHostsRequirementChanged = "config.secrets.require_secret_hosts.changed"

// RecordSecretHostsRequirementChangeTx appends the config.changed event of a
// save of the default_secrets section that changes require_secret_hosts, in
// the save's transaction. A save that leaves the setting as it was writes
// nothing. Turning it off marks the event with the detection-weakening change
// secret_hosts_requirement_off, so the audit observer raises
// platform.control_disabled in the same transaction. A failed append rolls the
// save back. The reasons carry the setting before and after, never a note.
func RecordSecretHostsRequirementChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
	if _, present := saved[platformconfig.KeyRequireSecretHosts]; !present {
		return nil
	}
	before, after, err := platformconfig.RequireSecretHostsChange(prior, saved)
	if err != nil {
		return fmt.Errorf("secret hosts config: %w", err)
	}
	if before == after {
		return nil
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("secret hosts config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:   securityaudit.TypeConfigChanged,
		Action: ActionSecretHostsRequirementChanged,
		Effect: securityaudit.EffectAllow,
		Reasons: []string{
			fmt.Sprintf("from:%t", before), fmt.Sprintf("to:%t", after),
		},
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + platformconfig.SectionDefaultSecrets,
	}
	if off, _ := platformconfig.RequireSecretHostsTurnedOff(prior, saved); off {
		securityaudit.MarkControlDisabled(&event, securitysignal.ChangeSecretHostsRequirementOff)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("secret hosts config: append the audit event: %w", err)
	}
	return nil
}
