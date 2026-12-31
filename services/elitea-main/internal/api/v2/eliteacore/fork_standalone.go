package eliteacore

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A fork of one skill has no agent in it: `applications` is empty and `skills`
// holds the payload of the skill, as GET skill_export_fork builds it. The
// payload names the project the skill lives in, in `project_id` and `owner_id`.
//
// A skill is never forked into the project it already lives in. The import of
// a skill reuses the row that carries the same `import_uuid` in the target, so
// a copy into the source project could write over the source skill itself.
// The check applies only to a body with no agent, because the skills of an
// agent's export name their source project too, and an agent fork keeps its
// own rules.

const forkStandaloneSkillRefusal = "a skill is not forked into the project it is in"

// forkSkillIsFromProject reports whether a skill entry names the target
// project as its own project.
func forkSkillIsFromProject(entry map[string]any, projectID string) bool {
	target, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return false
	}
	for _, key := range []string{"project_id", "owner_id"} {
		text, _ := entry[key].(string)
		if text == "" {
			continue
		}
		if source, ok := objectids.Param[objectids.ProjectID](text); ok && source == target {
			return true
		}
	}
	return false
}
