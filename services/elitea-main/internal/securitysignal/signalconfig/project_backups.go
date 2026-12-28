package signalconfig

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ActionProjectBackupsConfigChanged is the action of the config.changed event
// of a project_backups section save (issue 3920).
const ActionProjectBackupsConfigChanged = "config.project_backups.changed"

// RecordProjectBackupsConfigChangeTx appends the one config.changed event of a
// project_backups save, in its transaction. The reasons name the keys whose
// value changed ("key:<name>") or "no_change", then each key that was turned
// on ("widened:<name>"); never a value. A save that turns a key on is marked
// as a widening of access (the same change kind as the agentic administration
// widening), so the security signal is raised. A failed append rolls the save
// back.
func RecordProjectBackupsConfigChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
	changed := make([]string, 0, len(saved))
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
	widened := platformconfig.ProjectBackupWidened(prior, saved)
	for _, key := range widened {
		changed = append(changed, "widened:"+key)
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("project backups config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionProjectBackupsConfigChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      changed,
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + platformconfig.SectionProjectBackups,
	}
	if len(widened) > 0 {
		MarkAgenticAdminWidened(&event)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("project backups config: append the audit event: %w", err)
	}
	return nil
}
