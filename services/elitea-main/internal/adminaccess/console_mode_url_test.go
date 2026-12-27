package adminaccess

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// The stored administration mode and its spelling in consoleaddr are one
// value; only the URL spelling is allowed to differ.
func TestStoredModeIsThePermissionMode(t *testing.T) {
	if ModeAdministration != consoleaddr.StoredModeAdministration {
		t.Fatalf("ModeAdministration = %q, consoleaddr says %q", ModeAdministration, consoleaddr.StoredModeAdministration)
	}
}

// A `{mode}` route is on the administration surface, and has its actions, for
// the administration mode only. The URL value goes through the mapping of
// consoleaddr; today that changes no answer for any value: the known one, the
// other modes, an unknown word, the empty string and a missing reader.
func TestSurfaceDecidesByTheURLModeValue(t *testing.T) {
	const pattern = "/api/v2/console/maintenance/{mode}"
	for _, tc := range []struct {
		value string
		on    bool
	}{
		{"administration", true},
		{"default", false},
		{"developer", false},
		{"unknown", false},
		{"Administration", false},
		{"", false},
	} {
		param := func(name string) string {
			if name != "mode" {
				t.Fatalf("asked for %q", name)
			}
			return tc.value
		}
		if got := OnAdministrationSurface("GET", pattern, param); got != tc.on {
			t.Errorf("OnAdministrationSurface with mode %q = %v, want %v", tc.value, got, tc.on)
		}
		got := ActionsForRequest("GET", pattern, param)
		want := ActionTable().Route("GET", RoutePattern(pattern))
		if tc.on && !reflect.DeepEqual(got, want) {
			t.Errorf("ActionsForRequest with mode %q = %v, want the table's %v", tc.value, got, want)
		}
		if !tc.on && got != nil {
			t.Errorf("ActionsForRequest with mode %q = %v, want none", tc.value, got)
		}
	}
	if OnAdministrationSurface("GET", pattern, nil) {
		t.Error("a missing reader of parameters must not put a {mode} route on the surface")
	}
}
