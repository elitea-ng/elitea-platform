package adminaccess_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The credential governance mode is changed by a person at the console: no
// scoped token, no MCP tool, no elevation (ADR-0039 Amendment 2, A2.6; issue
// 4133). Admission refuses a `token: never` entry for those callers, so a
// change of one of these entries is a change of who can switch the mode.
func TestEveryModeActionIsForAPersonAtTheConsoleOnly(t *testing.T) {
	const prefix = "/api/v2/console/credential_governance"
	seen := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.Method != http.MethodPost || !strings.HasPrefix(entry.Pattern, prefix) {
			continue
		}
		seen++
		if entry.Token != adminaccess.TokenNever {
			t.Errorf("%s allows a token", entry.Key())
		}
		if !entry.Reason {
			t.Errorf("%s asks for no reason", entry.Key())
		}
		if entry.Danger != adminaccess.DangerDangerous && entry.Danger != adminaccess.DangerCritical {
			t.Errorf("%s is not marked dangerous or critical", entry.Key())
		}
	}
	if seen != 4 {
		t.Fatalf("found %d mode actions, want propose, confirm, decline and cancel", seen)
	}
	confirm, ok := adminaccess.ActionFor(http.MethodPost, prefix+"/changes/{id}:confirm", "")
	if !ok || confirm.Danger != adminaccess.DangerCritical {
		t.Fatalf("the confirmation = %+v, %v; want critical", confirm, ok)
	}
}
