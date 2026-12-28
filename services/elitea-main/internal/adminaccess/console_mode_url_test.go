package adminaccess

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consolemode"
)

// The stored administration mode and its spelling in consoleaddr are one
// value; only the URL spelling is allowed to differ.
func TestStoredModeIsThePermissionMode(t *testing.T) {
	if ModeAdministration != consolemode.StoredModeAdministration {
		t.Fatalf("ModeAdministration = %q, consolemode says %q", ModeAdministration, consolemode.StoredModeAdministration)
	}
}

// A `{mode}` route is on the administration surface, and has its actions, for
// the administration mode only. The URL value goes through the mapping of
// consolemode: `console` is the mode, and the stored spelling `administration`
// is refused like any unknown word.
func TestSurfaceDecidesByTheURLModeValue(t *testing.T) {
	const pattern = "/api/v2/console/maintenance/{mode}"
	for _, tc := range []struct {
		value string
		on    bool
	}{
		{"console", true},
		{"administration", false},
		{"default", false},
		{"developer", false},
		{"unknown", false},
		{"Console", false},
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
