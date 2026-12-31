package eliteacore

import (
	"log/slog"
	"net/http"
)

// Permissions of what a fork writes into the target project (#4975). The route
// takes fork.post, which the default Viewer role holds, and applications.create
// at its gate. A fork that carries skills or toolkits also writes those, so it
// needs the permission of the direct create route of each.
const (
	// forkCreateSkillPermission is the permission of POST /skills.
	forkCreateSkillPermission = "models.applications.skills.create"
	// forkCreateToolkitPermission is the permission of POST /tools.
	forkCreateToolkitPermission = "models.applications.tools.create"
	// forkSubAgentToolkitType marks a toolkit entry that stands for a nested
	// agent. The fork skips it, so it creates no toolkit.
	forkSubAgentToolkitType = "application"
	// forkDefaultToolkitType is the type of a toolkit entry that names none.
	forkDefaultToolkitType = "custom"
	// forkRefusedMessage is the text of the refusal, the same as the route gates give.
	forkRefusedMessage = "insufficient permissions"
)

// forkToolkitType is the type the fork loop reads from a toolkit entry. The
// loop and refuseForkWithoutCreate both call it, so they agree on which
// entries are stand-ins for nested agents.
func forkToolkitType(toolkit map[string]any) string {
	toolkitType, _ := toolkit["type"].(string)
	if toolkitType == "" {
		return forkDefaultToolkitType
	}
	return toolkitType
}

// forkWrites reports, from the decoded body, whether the fork loops will write
// a skill or a toolkit. An entry that is not an object only makes an error
// entry, and a stand-in for a nested agent makes nothing, so neither counts.
// Skills and toolkits are written by these two top-level arrays only: the
// applications array creates neither.
func forkWrites(body map[string]any) (skills, toolkits bool) {
	for _, raw := range toAnySlice(body["skills"]) {
		if _, isMap := raw.(map[string]any); isMap {
			skills = true
			break
		}
	}
	for _, raw := range toAnySlice(body["toolkits"]) {
		toolkit, isMap := raw.(map[string]any)
		if isMap && forkToolkitType(toolkit) != forkSubAgentToolkitType {
			toolkits = true
			break
		}
	}
	return skills, toolkits
}

// refuseForkWithoutCreate answers 403 and reports true when the body carries
// skills or toolkits that the caller may not create in this project. It runs
// before the first write. A handler built without the check refuses such a body.
func (h *Handler) refuseForkWithoutCreate(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
	skills, toolkits := forkWrites(body)
	for _, need := range []struct {
		needed     bool
		permission string
	}{
		{skills, forkCreateSkillPermission},
		{toolkits && (h.forkHolds == nil || h.forkChecksToolkits), forkCreateToolkitPermission},
	} {
		if !need.needed {
			continue
		}
		held := false
		if h.forkHolds != nil {
			var err error
			held, err = h.forkHolds(r, need.permission)
			if err != nil {
				slog.ErrorContext(r.Context(), "fork: resolve create permission", "permission", need.permission, "error", err)
			}
		}
		if !held {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": forkRefusedMessage})
			return true
		}
	}
	return false
}
