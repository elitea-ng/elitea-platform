package conversations

import (
	"net/url"
	"strings"
	"testing"
)

func TestParseRunHistoryFilter(t *testing.T) {
	t.Parallel()

	valid := map[string]runHistoryFilter{
		"":                                   {},
		"trigger=schedule":                   {trigger: "schedule"},
		"trigger=webhook&version_id=12":      {trigger: "webhook", versionID: "12"},
		"trigger=chat_message":               {trigger: "chat_message"},
		"version_id=999999999999999999":      {versionID: "999999999999999999"},
		"entity_name=application&limit=5":    {},
		"version_id=7&trigger=schedule&mine": {trigger: "schedule", versionID: "7"},
	}
	for query, want := range valid {
		values, _ := url.ParseQuery(query)
		got, err := parseRunHistoryFilter(values)
		if err != nil || got != want {
			t.Errorf("%q: got %+v err=%v, want %+v", query, got, err, want)
		}
		if got.active() != (want != runHistoryFilter{}) {
			t.Errorf("%q: active()=%v", query, got.active())
		}
	}
	for _, query := range []string{
		"trigger=bogus", "trigger=", "trigger=SCHEDULE", "version_id=0", "version_id=-3", "version_id=x",
		"version_id=", "version_id=007", "version_id=" + strings.Repeat("1", 19),
	} {
		values, _ := url.ParseQuery(query)
		if _, err := parseRunHistoryFilter(values); err == nil {
			t.Errorf("%q: accepted, want a 400", query)
		}
	}
}

// The version is bound, never spliced into the statement, and the trigger
// values are a closed set.
func TestRunHistoryFilterClauseBindsTheVersion(t *testing.T) {
	t.Parallel()

	filter := runHistoryFilter{trigger: runTriggerSchedule, versionID: "12"}
	clause, args, next := filter.clause("p_1", []any{"first"}, 2)
	if len(args) != 2 || args[1] != "12" || next != 3 {
		t.Fatalf("args=%v next=%d, want the version bound as $2", args, next)
	}
	if strings.Contains(clause, "'12'") || !strings.Contains(clause, "$2") {
		t.Errorf("the version must be a bind parameter: %s", clause)
	}
	if !strings.Contains(clause, "'Schedule'") || !strings.Contains(clause, "pipeline_trigger") {
		t.Errorf("the schedule filter must name the trigger conversation and origin: %s", clause)
	}
}
