package signalconfig

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionAgenticAdministrationConfigChanged is the action of the
// config.changed event of an agentic_administration section save (ADR-0064
// section 9, issue 3809).
const ActionAgenticAdministrationConfigChanged = "config.agentic_administration.changed"

// MarkAgenticAdminWidened marks event as an access-widening change of ADR-0064
// (change kind agentic_admin_widened), so the audit observer raises
// platform.control_disabled in the transaction that appends it. Every
// widening of agentic administration marks its config.changed event through
// this one helper: the section save here, and the registration of an
// `mcp`-kind native client (#3814).
func MarkAgenticAdminWidened(event *securityaudit.SecurityEvent) {
	securityaudit.MarkControlDisabled(event, securitysignal.ChangeAgenticAdminWidened)
}

// RecordAgenticAdministrationConfigChangeTx appends the one config.changed
// event of an agentic_administration save, in its transaction. prior is the
// section as stored before the save, saved the keys of the save. The reasons
// name the keys whose value changed ("key:<name>"), or "no_change", then each
// widened key ("widened:<name>"), "critical" when writes_enabled or
// critical_in_client was turned on, and the state after the save
// ("state:enabled" or "state:disabled"); never a model name. A save that
// widens anything is marked agentic_admin_widened. A failed append rolls the
// save back.
func RecordAgenticAdministrationConfigChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
	changed := make([]string, 0, len(saved)+1)
	for key, value := range saved {
		if old, ok := prior[key]; ok && decodedJSONEqual(old, value) {
			continue
		}
		if auditReasonPart.MatchString(key) {
			changed = append(changed, "key:"+key)
		}
	}
	sort.Strings(changed)
	if len(changed) == 0 {
		changed = []string{"no_change"}
	}
	widening := agenticadmin.WideningOfSave(prior, saved)
	for _, key := range widening.Keys {
		changed = append(changed, "widened:"+key)
	}
	if widening.Critical {
		changed = append(changed, "critical")
	}
	state := "disabled"
	if agenticadmin.Stored(agenticadmin.Merge(prior, saved)).Enabled {
		state = "enabled"
	}
	changed = append(changed, "state:"+state)
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("agentic administration config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionAgenticAdministrationConfigChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      changed,
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + agenticadmin.Section,
	}
	if widening.Widened() {
		MarkAgenticAdminWidened(&event)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("agentic administration config: append the audit event: %w", err)
	}
	return nil
}
