package repos

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

func TestCurrentAgentDatabaseIDAcceptsOnlyAGUID(t *testing.T) {
	for _, test := range []struct {
		name  string
		value objectids.ProjectID
		ok    bool
	}{
		{name: "a GUID", value: objectids.ProjectIDFromTestNumber(1), ok: true},
		{name: "another GUID", value: objectids.ProjectIDFromTestNumber(2147483648), ok: true},
		{name: "the zero id", value: objectids.ProjectID{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := currentAgentDatabaseID(test.value)
			if got != test.value || ok != test.ok {
				t.Fatalf("current agent database ID = (%s, %t), want (%s, %t)", got, ok, test.value, test.ok)
			}
		})
	}
}

// A chat without an agent has no agent id: its answer must be regenerated
// too. An agent's answer needs both ids.
func TestRegeneratedAgentKnownFollowsTheKind(t *testing.T) {
	application, version := objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(4)
	for _, test := range []struct {
		name        string
		kind        agentexecutionapp.CurrentRegenerationKind
		application objectids.ApplicationID
		version     objectids.ApplicationVersionID
		want        bool
	}{
		{name: "a chat without an agent", kind: agentexecutionapp.CurrentRegenerationAdhoc, want: true},
		{name: "a chat without an agent that names one", kind: agentexecutionapp.CurrentRegenerationAdhoc, application: application, version: version},
		{name: "an agent", kind: agentexecutionapp.CurrentRegenerationApplication, application: application, version: version, want: true},
		{name: "an agent with no version", kind: agentexecutionapp.CurrentRegenerationApplication, application: application},
		{name: "an agent with no id", kind: agentexecutionapp.CurrentRegenerationApplication},
	} {
		t.Run(test.name, func(t *testing.T) {
			turn := agentexecutionapp.CurrentRegenerateTurn{Kind: test.kind, ApplicationID: test.application, ApplicationVersionID: test.version}
			if got := regeneratedAgentKnown(turn); got != test.want {
				t.Fatalf("regeneratedAgentKnown = %v, want %v", got, test.want)
			}
		})
	}
}
