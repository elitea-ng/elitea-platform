package consoleaddr

import "testing"

// The values are what installed clients, mails already sent and the web build
// use today. A change of them is the rename of the console and must come with
// the rest of it (epic 4671), never alone.
func TestAddressesAreWhatShippedClientsExpect(t *testing.T) {
	if UIBase != "/admin/app" || APIPrefix != "/api/v2/admin" || APIVersion != "/api/v2" || APIGroup != "/admin" {
		t.Fatalf("addresses changed: %q %q", UIBase, APIPrefix)
	}
	if got := UIPath("/plans/7"); got != "/admin/app/plans/7" {
		t.Fatalf("UIPath = %q", got)
	}
}

func TestInAPIEndsAtASegment(t *testing.T) {
	for pattern, want := range map[string]bool{
		"/api/v2/admin":             true,
		"/api/v2/admin/users":       true,
		"/api/v2/administrator":     false,
		"/api/v2/administration/x":  false,
		"/api/v2/elitea_core/admin": false,
		"":                          false,
		"/api/v2/admin/":            true,
		"/admin/app/":               false,
	} {
		if got := InAPI(pattern); got != want {
			t.Errorf("InAPI(%q) = %v, want %v", pattern, got, want)
		}
	}
}
