package mcp

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestWithAppliedEntityLink(t *testing.T) {
	seven := int64(7)
	for _, tc := range []struct {
		name, entityType, op, body string
		id                         *int64
		status                     int
		wantLink                   string
	}{
		{"agent create reads the new id", "agent", "create", `{"id":101,"name":"A"}`, nil, 200, "/app/agents/all/101"},
		{"pipeline update uses the target id", "pipeline", "update", `{"status":"applied"}`, &seven, 200, "/app/pipelines/all/7"},
		{"skill create", "skill", "create", `{"id":5}`, nil, 201, "/app/skills/all/5"},
		{"delete has nothing to open", "agent", "delete", `{"deleted":true}`, &seven, 200, ""},
		{"project context is not linked", "project_context", "update", `{"content":"x"}`, nil, 200, ""},
		{"failure is untouched", "agent", "create", `{"error":"x"}`, nil, http.StatusBadRequest, ""},
		{"create without an id is untouched", "agent", "create", `{"ok":true}`, nil, 200, ""},
	} {
		got := withAppliedEntityLink(internalApplicationExecution{status: tc.status, body: []byte(tc.body)}, tc.entityType, tc.op, tc.id, "Name")
		var body map[string]any
		if err := json.Unmarshal(got.body, &body); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		link, _ := body["link"].(string)
		if link != tc.wantLink {
			t.Errorf("%s: link=%q want %q", tc.name, link, tc.wantLink)
		}
		if tc.wantLink == "" && string(got.body) != tc.body {
			t.Errorf("%s: body changed: %s", tc.name, got.body)
		}
	}
}
