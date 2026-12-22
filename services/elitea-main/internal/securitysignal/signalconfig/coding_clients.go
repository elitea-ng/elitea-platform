package signalconfig

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ActionCodingClientsConfigChanged is the action of the config.changed event of
// a coding_clients section save (ADR-0064 Amendment 2, A2.11, issue 4275).
const ActionCodingClientsConfigChanged = "config.coding_clients.changed"

// RecordCodingClientsConfigChangeTx appends the one config.changed event of a
// coding_clients save, in its transaction. prior is the section as stored
// before the save, saved the keys of the save. The reasons name the keys whose
// value changed ("key:<name>"), or "no_change", then each widened key
// ("widened:<name>"); never a value. A save that widens anything is marked
// agentic_admin_widened, the one change kind of every widening of agentic
// administration and of the coding resources (MarkAgenticAdminWidened). A
// failed append rolls the save back.
func RecordCodingClientsConfigChangeTx(
	ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, boot codingclients.Boot, author string,
) error {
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
	widening := codingclients.WideningOfSave(prior, saved, boot)
	for _, key := range widening.Keys {
		changed = append(changed, "widened:"+key)
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("coding clients config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionCodingClientsConfigChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      changed,
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + codingclients.Section,
	}
	if widening.Widened() {
		MarkAgenticAdminWidened(&event)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("coding clients config: append the audit event: %w", err)
	}
	return nil
}
