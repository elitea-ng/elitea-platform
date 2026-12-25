package sqlcgen

import (
	"os"
	"strings"
	"testing"
)

// Toolkit and child-agent ids in JSON columns are GUID text (ADR-0068); a
// digits-only guard reads every one of them as invalid.
func TestAgentChatSQLGuardsIdentifiersWithGUIDForm(t *testing.T) {
	src, err := os.ReadFile("agent_chat.sql.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	for _, bad := range []string{
		"entity_meta ->> 'id', '') !~ '^[0-9]+$'",
		"settings ->> 'application_id' ~ '^[1-9][0-9]*$'",
		"settings ->> 'application_version_id' ~ '^[1-9][0-9]*$'",
	} {
		if strings.Contains(text, bad) {
			t.Fatalf("agent_chat SQL still guards a GUID with digits: %s", bad)
		}
	}
	if !strings.Contains(text, "entity_meta ->> 'id', '') !~ '^[0-9a-f]{8}-") {
		t.Fatal("toolkit participant guard lost its GUID form")
	}
}
