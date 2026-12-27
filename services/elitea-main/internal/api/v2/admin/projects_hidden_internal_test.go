package admin

import (
	"strings"
	"testing"
)

// Every filter of the project listing, with or without a search, leaves the
// admin assistant's hidden project out (ADR-0064 section 4): the page and the
// count share the filter, so the tab counts and the rows agree.
func TestTheProjectListingFilterLeavesTheHiddenProjectOut(t *testing.T) {
	for _, params := range []projectListingParams{{}, {projectType: "team"}, {projectType: "personal", search: "x"}} {
		where, _ := projectFilters(params)
		if !strings.Contains(where, "admin_assistant_project") {
			t.Fatalf("the filter %+v does not leave the hidden project out: %q", params, where)
		}
	}
}
