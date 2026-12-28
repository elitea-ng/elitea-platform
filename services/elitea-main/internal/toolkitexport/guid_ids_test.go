package toolkitexport

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A reference to a saved configuration names its project, and the platform
// keys name agents and versions, by GUID text. No GUID may be taken for a
// credential, whatever its digits are.
func TestSettingsKeepsGUIDReferences(t *testing.T) {
	for range 500 {
		project := objectids.New[objectids.ProjectID]().String()
		agent := objectids.New[objectids.ApplicationID]().String()
		version := objectids.New[objectids.ApplicationVersionID]().String()
		out := Settings(map[string]any{
			"jira_configuration": map[string]any{
				"elitea_title": "team", "private": false, "configuration_uuid": "cfg-1",
				"configuration_project_id": project, "configuration_type": "jira",
			},
			"application_id": agent, "application_version_id": version,
		}, map[string]any{"jira_configuration": map[string]any{"type": "object"}})
		ref, _ := out["jira_configuration"].(map[string]any)
		if ref["configuration_project_id"] != project || out["application_id"] != agent ||
			out["application_version_id"] != version {
			t.Fatalf("a GUID was withheld or changed: %v", out)
		}
	}
}
