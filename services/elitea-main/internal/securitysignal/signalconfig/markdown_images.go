package signalconfig

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionMarkdownImagesConfigChanged is the action of the config.changed
// event of a markdown_images section save (ADR-0058 E3.13, issue 2658).
const ActionMarkdownImagesConfigChanged = "config.markdown_images.changed"

// RecordMarkdownImagesConfigChangeTx appends the one config.changed event of
// a markdown_images save, in its transaction. prior is the section as stored
// before the save, saved the keys of the save. The reasons name the keys
// whose value changed ("key:mode", "key:hosts"), or "no_change", and the mode
// in effect after the save ("mode:open" or "mode:allowlist"); never a host.
// A save that widens the list (platformconfig.MarkdownImagesWidened: the
// control switched to open, or a host added in allowlist mode) is marked
// with the detection-weakening change markdown_images_widened, so the audit
// observer raises platform.control_disabled in the same transaction. A
// failed append rolls the save back.
func RecordMarkdownImagesConfigChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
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
	changed = append(changed, "mode:"+string(platformconfig.MarkdownImageSettingsFromValues(after).Mode))
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("markdown images config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionMarkdownImagesConfigChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      changed,
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + platformconfig.SectionMarkdownImages,
	}
	if platformconfig.MarkdownImagesWidened(prior, saved) {
		securityaudit.MarkControlDisabled(&event, securitysignal.ChangeMarkdownImagesWidened)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("markdown images config: append the audit event: %w", err)
	}
	return nil
}
