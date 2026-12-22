package conversations

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The run history's server-side filters (client contract 1.147, issue 3941).
//
// `trigger` says how a run was started and `version_id` which saved version of
// the entity it ran. Both are optional, both are validated before any SQL is
// built (an unknown value answers 400, never an empty page that reads as "no
// runs"), and both only narrow the list the visibility rule and the source
// filter already bound, so they add no scan the unfiltered list does not make.
// `total` is counted over the same WHERE as the page, so a page count with a
// filter is the filter's.
//
// "Complexity", which the old UI's history also offered, is not here: neither
// the old UI's source nor this platform records such a value on a run.

// The values of the `trigger` filter. They are the trigger types of the
// pipeline editor's trigger selector: a person's chat message, a schedule and
// a webhook.
const (
	runTriggerChatMessage = "chat_message"
	runTriggerSchedule    = "schedule"
	runTriggerWebhook     = "webhook"
)

// pipelineTriggerSource is chat_conversations.source of a run a schedule or an
// inbound webhook started (pipelinetriggers.TriggerConversationSource), and
// those conversations name how they started in meta.trigger_origin, in the
// spelling pipelinetriggers.OriginSchedule and OriginWebhook write.
const (
	pipelineTriggerSource = "pipeline_trigger"
	originSchedule        = "Schedule"
	originWebhook         = "Webhook"
)

// maxRunVersionDigits bounds a version id: a positive whole number that fits
// an int64.
const maxRunVersionDigits = 18

type runHistoryFilter struct {
	trigger   string
	versionID string
}

func (f runHistoryFilter) active() bool { return f.trigger != "" || f.versionID != "" }

// parseRunHistoryFilter reads and checks the two parameters.
func parseRunHistoryFilter(values url.Values) (runHistoryFilter, error) {
	var filter runHistoryFilter
	if values.Has("trigger") {
		switch trigger := values.Get("trigger"); trigger {
		case runTriggerChatMessage, runTriggerSchedule, runTriggerWebhook:
			filter.trigger = trigger
		default:
			return runHistoryFilter{}, apierr.BadRequest("invalid trigger: expected chat_message, schedule or webhook")
		}
	}
	if values.Has("version_id") {
		version := values.Get("version_id")
		parsed, err := strconv.ParseInt(version, 10, 64)
		if err != nil || parsed < 1 || len(version) > maxRunVersionDigits || strconv.FormatInt(parsed, 10) != version {
			return runHistoryFilter{}, apierr.BadRequest("invalid version_id: expected a positive whole number")
		}
		filter.versionID = version
	}
	return filter, nil
}

// mappingExists is the match of a conversation a schedule or a webhook started
// to its pipeline and version. Those conversations are not stamped with
// meta.single_participant: their participant and the saved version they pin
// live on the participant mapping. entityFilter is the optional pipeline
// match, versionFilter the optional version match, each already a SQL fragment
// over the aliases m (mapping) and p (participant).
func mappingExists(schema, entityFilter, versionFilter string) string {
	return fmt.Sprintf(`EXISTS (
		SELECT 1 FROM %[1]s.chat_participant_mapping m
		JOIN %[1]s.chat_participants p ON p.id = m.participant_id
		WHERE m.conversation_id = c.id%[2]s%[3]s)`, schema, entityFilter, versionFilter)
}

// widenEntityFilter lets the entity filter find the conversations a schedule or
// a webhook started: those are matched through their participant, the others
// through meta.single_participant as before. nameArg and idArg are the
// positions of the already bound entity_name and entity_meta_id, 0 when absent.
func (f runHistoryFilter) widenEntityFilter(schema, direct string, nameArg, idArg int) string {
	entity := ""
	if nameArg != 0 {
		entity += fmt.Sprintf(" AND p.entity_name = $%d", nameArg)
	}
	if idArg != 0 {
		entity += fmt.Sprintf(" AND p.entity_meta->>'id' = $%d", idArg)
	}
	return "(" + direct + ") OR (c.source = '" + pipelineTriggerSource + "' AND " + mappingExists(schema, entity, "") + ")"
}

// clause is the filter's WHERE fragment (leading " AND ") with the bound
// version appended to args; the next free argument index comes back.
func (f runHistoryFilter) clause(schema string, args []any, next int) (string, []any, int) {
	out := ""
	switch f.trigger {
	case runTriggerChatMessage:
		out += " AND c.source IS DISTINCT FROM '" + pipelineTriggerSource + "'"
	case runTriggerSchedule:
		out += " AND c.source = '" + pipelineTriggerSource + "' AND c.meta->>'trigger_origin' = '" + originSchedule + "'"
	case runTriggerWebhook:
		out += " AND c.source = '" + pipelineTriggerSource + "' AND c.meta->>'trigger_origin' = '" + originWebhook + "'"
	}
	if f.versionID != "" {
		version := next
		args = append(args, f.versionID)
		next++
		out += fmt.Sprintf(` AND (
			c.meta->'single_participant'->'entity_settings'->>'version_id' = $%[1]d
			OR c.meta->'editor_test'->>'application_version_id' = $%[1]d
			OR (c.source = '%[2]s' AND %[3]s))`,
			version, pipelineTriggerSource,
			mappingExists(schema, "", fmt.Sprintf(" AND m.entity_settings->>'version_id' = $%d", version)))
	}
	return out, args, next
}
