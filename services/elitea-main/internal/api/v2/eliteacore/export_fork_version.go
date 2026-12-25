package eliteacore

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// followedVersionIDs reads `follow_version_ids`: repeated values and
// comma-separated lists, GUIDs only. An empty value or a text that is not a
// GUID names nothing.
func followedVersionIDs(followVersionIDs []string) []string {
	var wanted []string
	for _, raw := range followVersionIDs {
		for _, part := range strings.Split(raw, ",") {
			if id := strings.TrimSpace(part); id != "" {
				if version, ok := objectids.Param[objectids.ApplicationVersionID](id); ok {
					wanted = append(wanted, version.String())
				}
			}
		}
	}
	return wanted
}

// forkVersions picks the one version a fork document carries (#1993).
//
// `?fork=true` keeps a single version. It used to keep the LAST one whatever
// the caller had open, so forking a named version from the agent page copied
// the newest version instead, and the copy's instructions and configuration
// did not match what the author had selected. The caller now names the version
// with `follow_version_ids` (the parameter the contract has always declared,
// and the old UI sent), and the matching version is the one kept.
//
// With no id named the newest version is kept, as before. An id that matches no
// version of the application is reported (found == false) rather than answered
// with a different version: a fork that silently copied something other than
// what was asked for is the bug this exists to close.
func forkVersions(versions []map[string]any, wanted []string) (kept []map[string]any, found bool) {
	if len(versions) == 0 {
		return versions, true
	}
	if len(wanted) == 0 {
		return versions[len(versions)-1:], true
	}
	for _, id := range wanted {
		for _, version := range versions {
			if version["id"] == id {
				return []map[string]any{version}, true
			}
		}
	}
	return nil, false
}

// namedVersions keeps every version a non-fork export names (issue 3010), in
// the application's version order. Names that match no version are reported
// (found == false) only when none matches: an export of the open version must
// not answer with a different one.
func namedVersions(versions []map[string]any, wanted []string) (kept []map[string]any, found bool) {
	named := map[string]bool{}
	for _, id := range wanted {
		named[id] = true
	}
	for _, version := range versions {
		if id, _ := version["id"].(string); named[id] {
			kept = append(kept, version)
		}
	}
	return kept, len(kept) > 0
}

// toolkitsOfVersions keeps the toolkits, sub-agent stand-ins included, that one
// of the versions references. Publishing gives a version its own copy of each
// sub-agent, so two versions of one agent name the same sub-agent by two ids
// (#4334).
func toolkitsOfVersions(toolkits, versions []map[string]any) []map[string]any {
	used := map[string]bool{}
	for _, version := range versions {
		for _, tool := range toAnyMaps(version["tools"]) {
			if ref, _ := tool["import_uuid"].(string); ref != "" {
				used[ref] = true
			}
		}
	}
	kept := make([]map[string]any, 0, len(toolkits))
	for _, toolkit := range toolkits {
		if ref, _ := toolkit["import_uuid"].(string); used[ref] {
			kept = append(kept, toolkit)
		}
	}
	return kept
}
