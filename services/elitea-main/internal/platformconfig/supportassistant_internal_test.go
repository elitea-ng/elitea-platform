package platformconfig

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

var (
	testProject      = objectids.ProjectIDFromTestNumber(7)
	testAgentProject = objectids.ProjectIDFromTestNumber(42)
	testAgent        = objectids.ApplicationIDFromTestNumber(9)
)

// A STORED NIL GUID, A NUMBER, A NULL AND OTHER TEXT ARE NOT A CHOICE. This is
// the distinction `ObjectID` exists to preserve, and the one that decides
// whether the assistant refuses or aims a support turn at no agent.
func TestStoredNothingDoesNotReadAsAConfiguredAgent(t *testing.T) {
	for name, stored := range map[string]any{
		"nil GUID":   "00000000-0000-0000-0000-000000000000",
		"null":       nil,
		"old number": float64(9),
		"upper case": "00000000-0000-0000-0000-00000000000A",
		"text":       "nine",
	} {
		t.Run(name, func(t *testing.T) {
			settings := Values{
				KeySupportAssistantEnabled: true,
				KeySupportProjectID:        testProject.String(),
				KeySupportAgentID:          stored,
			}.SupportAssistant()

			if !settings.AgentID.IsZero() {
				t.Fatalf("AgentID = %s, want the zero id", settings.AgentID)
			}
			if settings.Ready() {
				t.Fatal("Ready() is true without an agent; a support turn would be aimed at no agent")
			}
		})
	}
}

// A stored GUID text is read back as the typed ids.
func TestStoredGUIDsReadAsTypedIDs(t *testing.T) {
	settings := Values{
		KeySupportAssistantEnabled: true,
		KeySupportProjectID:        testProject.String(),
		KeySupportAgentProjectID:   testAgentProject.String(),
		KeySupportAgentID:          testAgent.String(),
	}.SupportAssistant()
	if settings.ProjectID != testProject || settings.AgentProjectID != testAgentProject || settings.AgentID != testAgent {
		t.Fatalf("settings = %+v", settings)
	}
	if !settings.Ready() {
		t.Fatal("a fully configured assistant is not Ready()")
	}
}

// Enabled alone is not enough, and each missing piece is enough to refuse.
func TestReadyRequiresTheSwitchTheProjectAndTheAgent(t *testing.T) {
	for name, settings := range map[string]SupportAssistant{
		"switch off":     {Enabled: false, ProjectID: testProject, AgentID: testAgent},
		"no project":     {Enabled: true, AgentID: testAgent},
		"no agent":       {Enabled: true, ProjectID: testProject},
		"nothing at all": {},
	} {
		t.Run(name, func(t *testing.T) {
			if settings.Ready() {
				t.Fatal("Ready() is true; the widget would render and fail on send")
			}
		})
	}
	if !(SupportAssistant{Enabled: true, ProjectID: testProject, AgentID: testAgent}).Ready() {
		t.Fatal("a fully configured assistant is not Ready()")
	}
}

// `agent_project_id` falls back to the support project — `sio/support.py`'s
// `agent_project_id or support_project_id`.
func TestAgentProjectFallsBackToTheSupportProject(t *testing.T) {
	if got := (SupportAssistant{ProjectID: testProject}).AgentProject(); got != testProject {
		t.Fatalf("AgentProject() = %s, want the support project %s", got, testProject)
	}
	if got := (SupportAssistant{ProjectID: testProject, AgentProjectID: testAgentProject}).AgentProject(); got != testAgentProject {
		t.Fatalf("AgentProject() = %s, want the chosen agent project %s", got, testAgentProject)
	}
}

// An operator who has typed nothing still gets the reference's strings, so the
// widget never renders an empty title or greeting.
func TestUnconfiguredStringsFallBackToTheReferenceDefaults(t *testing.T) {
	settings := Values{}.SupportAssistant()
	if settings.Name != DefaultSupportAssistantName {
		t.Errorf("Name = %q, want %q", settings.Name, DefaultSupportAssistantName)
	}
	if settings.WelcomeMessage != DefaultSupportWelcome {
		t.Errorf("WelcomeMessage = %q, want %q", settings.WelcomeMessage, DefaultSupportWelcome)
	}
	if settings.Placeholder != DefaultSupportPlaceholder {
		t.Errorf("Placeholder = %q, want %q", settings.Placeholder, DefaultSupportPlaceholder)
	}
}

// A row of the wrong type is ABSENT, not false — Bool's own rule, restated here
// because this is the switch that turns a platform-wide feature off.
func TestAMistypedSwitchDoesNotDisableTheAssistant(t *testing.T) {
	settings := Values{KeySupportAssistantEnabled: "true"}.SupportAssistant()
	if settings.Enabled {
		t.Fatal("a string row read as enabled")
	}
	// The fallback is `false`, so the assertion above is weak on its own; the
	// point is that the value was not COERCED. A stored `1` must not enable it
	// either.
	if (Values{KeySupportAssistantEnabled: float64(1)}).SupportAssistant().Enabled {
		t.Fatal("a numeric row read as enabled")
	}
}

// A list of GUID texts keeps the real ones; a number, other text and the nil
// GUID name no object and are skipped.
func TestObjectIDsSkipsWhatIsNotAGUID(t *testing.T) {
	values := Values{"list": []any{
		testProject.String(), float64(7), "seven", "00000000-0000-0000-0000-000000000000", testAgentProject.String(),
	}}
	got := ObjectIDs[objectids.ProjectID](values, "list")
	if len(got) != 2 || got[0] != testProject || got[1] != testAgentProject {
		t.Fatalf("ObjectIDs = %v", got)
	}
	if ObjectIDs[objectids.ProjectID](values, "missing") != nil {
		t.Fatal("an absent key must read as no list")
	}
}
