package adminaccess

import (
	"slices"
	"strings"
	"testing"
)

// A row recorded under the old name resolves to the permissions of the route it
// became, and a route of the new name is answered as it is.
func TestRecordedRoutesOfTheOldNameResolveAsTheNewOnes(t *testing.T) {
	seen := 0
	for _, entry := range ActionTable().Entries() {
		if !strings.HasPrefix(entry.Pattern, "/api/v2/console/") {
			continue
		}
		old := "/api/v2/admin/" + strings.TrimPrefix(entry.Pattern, "/api/v2/console/")
		if _, translated := recordedRouteTranslation[old]; !translated {
			continue // the new name has no old twin (a route that was moved by hand)
		}
		seen++
		want := ResolveRecordedAction(entry.Method, entry.Pattern, entry.Name)
		if got := ResolveRecordedAction(entry.Method, old, entry.Name); !slices.Equal(got, want) {
			t.Errorf("%s %s resolves to %v, its new route to %v", entry.Method, old, got, want)
		}
	}
	if seen < 100 {
		t.Fatalf("checked %d routes; the action table holds far more", seen)
	}
}

func TestEveryTranslatedRouteLeavesTheOldName(t *testing.T) {
	for old, current := range recordedRouteTranslation {
		if old == current || strings.HasPrefix(current, "/api/v2/admin/") || current == "/api/v2/admin" {
			t.Errorf("%s -> %s: the new route still names the old address", old, current)
		}
	}
}

func TestACurrentRouteIsAnsweredAsItIs(t *testing.T) {
	for _, route := range []string{"/api/v2/console/users/{mode}", "/api/v2/elitea_core/audit/{mode}", ""} {
		if got := CurrentRecordedRoute(route); got != route {
			t.Errorf("CurrentRecordedRoute(%q) = %q", route, got)
		}
	}
	if got := CurrentRecordedRoute("/api/v2/admin/users/{mode}/{projectID}"); got != "/api/v2/console/users/{mode}/{projectID}" {
		t.Errorf("got %q", got)
	}
}
