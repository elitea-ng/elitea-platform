package signalconfig

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ActionShareLinksConfigChanged is the action of the config.changed event of
// a share_links section save (issue 3749).
const ActionShareLinksConfigChanged = "config.share_links.changed"

// RecordShareLinksConfigChangeTx appends the one config.changed event of a
// share_links save, in its transaction. prior is the section as stored before
// the save, saved the keys of the save. The reasons name the keys whose value
// changed ("key:share_link_max_lifetime"), or "no_change", and the longest
// lifetime in effect after the save ("max_lifetime:30d"). A failed append
// rolls the save back.
func RecordShareLinksConfigChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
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
	after := platformconfig.Values{}
	for key, value := range prior {
		after[key] = value
	}
	for key, value := range saved {
		after[key] = value
	}
	changed = append(changed, "max_lifetime:"+string(platformconfig.ShareLinkMaxLifetimeFromValues(after)))
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("share links config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionShareLinksConfigChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      changed,
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + platformconfig.SectionShareLinks,
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("share links config: append the audit event: %w", err)
	}
	return nil
}
