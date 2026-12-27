package indexschedule

import (
	"encoding/json"

	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
)

// scheduleTargetNotAllowedReason is the reason a scheduled run gives when the
// repository or project its index stored is no longer on the allowed list of
// its toolkit (ADR-0044 amendment 2, A2.2 rule 5). It names no target: the
// notification goes to the person who made the schedule, who reads the list
// on the toolkit.
const scheduleTargetNotAllowedReason = "target_not_allowed: the repository or project this index reads is no longer on the allowed list of its toolkit"

// holdToStoredTarget holds a scheduled run to the target and branch its index
// stored. The toolkit's own default may have changed since: the run reads the
// stored target, so the index keeps the content it was made from. The copy of
// the settings that is frozen for the run names the stored target; the
// toolkit's own settings are not touched.
//
// It answers false when the toolkit's allowed list no longer holds the stored
// target, or cannot be read: the run does not start. An index that stored no
// target (a family with no targets, or an index from before targets were
// stored) is returned as it is.
func holdToStoredTarget(
	toolkit indexingapp.CurrentToolkitSnapshot,
	index ScheduledIndex,
	parameters json.RawMessage,
) (indexingapp.CurrentToolkitSnapshot, json.RawMessage, bool) {
	if index.Target == "" || !toolkittargets.HasTargets(toolkit.Type) {
		return toolkit, parameters, true
	}
	list, err := toolkittargets.Parse(toolkit.Type, toolkit.Settings)
	if err != nil || !toolkittargets.Allows(list, index.Target) {
		return toolkit, parameters, false
	}
	if settings, held := toolkittargets.WithTarget(toolkit.Type, toolkit.Settings, index.Target); held {
		toolkit.Settings = settings
	}
	return toolkit, withBranch(parameters, index.Branch), true
}

// withBranch names the stored branch in the `index_data` arguments when the
// arguments name none. A branch the arguments name is the run's own.
func withBranch(parameters json.RawMessage, branch string) json.RawMessage {
	if branch == "" {
		return parameters
	}
	var arguments map[string]json.RawMessage
	if err := json.Unmarshal(parameters, &arguments); err != nil || arguments == nil {
		return parameters
	}
	var named string
	if raw, present := arguments["branch"]; present && json.Unmarshal(raw, &named) == nil && named != "" {
		return parameters
	}
	encoded, err := json.Marshal(branch)
	if err != nil {
		return parameters
	}
	arguments["branch"] = encoded
	out, err := json.Marshal(arguments)
	if err != nil {
		return parameters
	}
	return out
}
