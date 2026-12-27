package consoleaddr

import "testing"

// The values are what the web build, the clients and the mails use. A change of
// them is a change of every address of the console and must come with the rest.
func TestAddressesAreWhatShippedClientsExpect(t *testing.T) {
	if UIBase != "/console" || APIPrefix != "/api/v2/console" || APIVersion != "/api/v2" || APIGroup != "/console" {
		t.Fatalf("addresses changed: %q %q", UIBase, APIPrefix)
	}
	if got := UIPath("/plans/7"); got != "/console/plans/7" {
		t.Fatalf("UIPath = %q", got)
	}
}

func TestInAPIEndsAtASegment(t *testing.T) {
	for pattern, want := range map[string]bool{
		"/api/v2/console":             true,
		"/api/v2/console/users":       true,
		"/api/v2/consoles":            false,
		"/api/v2/console-x/y":         false,
		"/api/v2/elitea_core/console": false,
		"/api/v2/admin":               false,
		"/api/v2/admin/users":         false,
		"":                            false,
		"/api/v2/console/":            true,
		"/console/":                   false,
	} {
		if got := InAPI(pattern); got != want {
			t.Errorf("InAPI(%q) = %v, want %v", pattern, got, want)
		}
	}
}
