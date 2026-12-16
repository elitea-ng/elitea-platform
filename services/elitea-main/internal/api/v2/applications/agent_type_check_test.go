package applications

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// #3742: the REST version writes stored any agent_type.
func TestCheckAgentType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value, stored string
		omit, ok            bool
	}{
		{name: "omitted", omit: true, ok: true},
		{name: "empty", value: "", ok: true},
		{name: "openai", value: "openai", ok: true},
		{name: "pipeline", value: "pipeline", ok: true},
		{name: "react refused", value: "react"},
		{name: "dial refused", value: "dial", stored: "react"},
		{name: "unchanged stored type", value: "react", stored: "react", ok: true},
	} {
		body := map[string]any{}
		if !tc.omit {
			body["agent_type"] = tc.value
		}
		rec := httptest.NewRecorder()
		if got := checkAgentType(rec, body, tc.stored); got != tc.ok {
			t.Errorf("%s: ok = %v, want %v", tc.name, got, tc.ok)
		}
		if !tc.ok && (rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "openai, pipeline")) {
			t.Errorf("%s: status %d body %s", tc.name, rec.Code, rec.Body.String())
		}
	}
}
