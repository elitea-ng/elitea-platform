package mcp

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestWithAppliedEntityLink(t *testing.T) {
	seven := objectids.ObjectIDFromTestNumber(7)
	for _, tc := range []struct {
		name, entityType, op, body string
		id                         *objectids.ObjectID
		status                     int
		wantLink                   string
	}{
		{"agent create reads the new id", "agent", "create", `{"id":"00000000-0000-0000-0000-000000000101","name":"A"}`, nil, 200, "/app/agents/all/00000000-0000-0000-0000-000000000101"},
		{"pipeline update uses the target id", "pipeline", "update", `{"status":"applied"}`, &seven, 200, "/app/pipelines/all/" + seven.String()},
		{"skill create", "skill", "create", `{"id":"00000000-0000-0000-0000-000000000005"}`, nil, 201, "/app/skills/all/00000000-0000-0000-0000-000000000005"},
		{"a number id is not a GUID and is untouched", "skill", "create", `{"id":847,"name":"x"}`, nil, 201, ""},
		{"a number id as text is untouched", "skill", "create", `{"id":"847","name":"x"}`, nil, 201, ""},
		{"an upper-case GUID is untouched", "skill", "create", `{"id":"00000000-0000-0000-0000-00000000ABCD","name":"x"}`, nil, 201, ""},
		{"the nil GUID is untouched", "skill", "create", `{"id":"00000000-0000-0000-0000-000000000000","name":"x"}`, nil, 201, ""},
		// #3936, #4106: every create path may answer its id as a string.
		{"agent create answers its id as a string", "agent", "create", `{"id":"00000000-0000-0000-0000-000000000101","name":"A"}`, nil, 201, "/app/agents/all/00000000-0000-0000-0000-000000000101"},
		{"pipeline create answers its id as a string", "pipeline", "create", `{"id":"00000000-0000-0000-0000-000000000102","name":"P"}`, nil, 201, "/app/pipelines/all/00000000-0000-0000-0000-000000000102"},
		{"a string id that is not a GUID is untouched", "skill", "create", `{"id":"abc"}`, nil, 201, ""},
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

func TestWithAppliedEntityLinkNamesTheEntityNotItsVersion(t *testing.T) {
	seven := objectids.ObjectIDFromTestNumber(7)
	got := withAppliedEntityLink(internalApplicationExecution{status: 200, body: []byte(`{"id":"00000000-0000-0000-0000-000000000202","name":"base"}`)}, "agent", "update", &seven, "Reviewer")
	var body map[string]any
	if err := json.Unmarshal(got.body, &body); err != nil {
		t.Fatal(err)
	}
	if body["name"] != "Reviewer" || body["tell_user"] != "Refer to it as [Reviewer](/app/agents/all/"+seven.String()+")." {
		t.Fatalf("body=%v", body)
	}
}

func TestWithAppliedEntityLinkEscapesTheLabel(t *testing.T) {
	got := withAppliedEntityLink(internalApplicationExecution{status: 200, body: []byte(`{"id":"00000000-0000-0000-0000-000000000009"}`)}, "agent", "create", nil, "Foo](https://evil.example) [Bar\nx")
	var body map[string]any
	if err := json.Unmarshal(got.body, &body); err != nil {
		t.Fatal(err)
	}
	if want := "Refer to it as [Foo https://evil.example Bar x](/app/agents/all/00000000-0000-0000-0000-000000000009)."; body["tell_user"] != want {
		t.Fatalf("tell_user=%q want %q", body["tell_user"], want)
	}
}
