package repos

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestTranscriptToolsCarryRedactedBoundedArguments (#3696): a tool call in
// the run check transcript shows what the agent asked the tool to do, so a
// write that answers with a name and a link can still be checked. The
// arguments never carry a credential and stay bounded.
func TestTranscriptToolsCarryRedactedBoundedArguments(t *testing.T) {
	longInstructions := strings.Repeat("Group commits into Added, Changed and Fixed. ", 200)
	steps := []map[string]any{
		{
			"name": "create_or_update_skill",
			"args": map[string]any{
				"name":         "qa5-chlog-1",
				"description":  "Turns a list of git commit messages into a user-friendly changelog.",
				"instructions": longInstructions,
			},
			"output": "Created Skill: [qa5-chlog-1](/app/skills/all/58).",
		},
		{
			"name": "http_request",
			"args": map[string]any{
				"url":     "https://api.example.com/v1/items",
				"api_key": "not-a-real-key-but-a-secret-name",
				"headers": map[string]any{"Authorization": "Bearer abc", "Accept": "application/json"},
				"body":    "ghp_" + strings.Repeat("A", 36),
				"items":   []any{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
				"nested":  map[string]any{"a": map[string]any{"b": map[string]any{"c": map[string]any{"d": "deep"}}}},
			},
			"output": "ok",
		},
		{"name": "no_args", "args": nil, "output": "done"},
	}
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	text := transcriptTools(raw)

	for _, want := range []string{
		"[tool create_or_update_skill] arguments: {",
		`"name":"qa5-chlog-1"`,
		`"description":"Turns a list of git commit messages into a user-friendly changelog."`,
		"Created Skill: [qa5-chlog-1](/app/skills/all/58).",
		`"url":"https://api.example.com/v1/items"`,
		`"api_key":"[redacted]"`,
		`"Authorization":"[redacted]"`,
		`"Accept":"application/json"`,
		`"body":"[redacted]"`,
		`"..."`,
		"[tool no_args]\ndone",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("transcript lacks %q:\n%s", want, text)
		}
	}
	for _, leak := range []string{"not-a-real-key", "Bearer abc", "ghp_AAAA", "deep"} {
		if strings.Contains(text, leak) {
			t.Errorf("transcript leaks %q:\n%s", leak, text)
		}
	}
	if strings.Contains(text, longInstructions) {
		t.Error("the whole instructions reached the transcript")
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[tool ") && len(line) > transcriptArgsBytes+64 {
			t.Errorf("a call's arguments are not bounded: %d bytes", len(line))
		}
	}
}

func TestTranscriptArgsBoundsAndEdges(t *testing.T) {
	if got := transcriptArgs(json.RawMessage(`{}`)); got != "" {
		t.Errorf("empty arguments = %q", got)
	}
	if got := transcriptArgs(json.RawMessage(`not json`)); got != "" {
		t.Errorf("broken arguments = %q", got)
	}
	many := map[string]any{}
	for _, key := range []string{"a", "b", "c", "d", "e", "f"} {
		many[key] = strings.Repeat("ж", transcriptArgRunes)
	}
	raw, err := json.Marshal(many)
	if err != nil {
		t.Fatal(err)
	}
	got := transcriptArgs(raw)
	if len(got) > transcriptArgsBytes+len("...") || !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Errorf("bounded arguments: %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
	if transcriptTools(nil) != "" || transcriptTools([]byte(`[]`)) != "" {
		t.Error("no tool calls render as text")
	}
}

// Review of #3728: numbers keep their literal form, JSON sent as one string
// is redacted by key, and a credential the output echoes is replaced.
func TestTranscriptToolsKeepNumbersAndRedactEmbeddedJSONAndOutput(t *testing.T) {
	token := "ghp_" + strings.Repeat("B", 36)
	steps := []map[string]any{
		{
			"name":   "update_ticket",
			"args":   json.RawMessage(`{"ticket_id": 9007199254740993, "ratio": 0.25}`),
			"output": "Updated.",
		},
		{
			"name":   "call_api",
			"args":   `{"password": "hunter2-not-a-shape", "path": "/v1/items"}`,
			"output": "ok",
		},
		{
			"name":   "create_or_update_skill",
			"args":   map[string]any{"name": "Deploy"},
			"output": `Created Skill: [Deploy](/app/skills/all/7). Saved instructions: "Use token ` + token + ` when calling".`,
		},
	}
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	text := transcriptTools(raw)
	for _, want := range []string{
		`"ticket_id":9007199254740993`,
		`"ratio":0.25`,
		`"password":"[redacted]"`,
		`"path":"/v1/items"`,
		"[Deploy](/app/skills/all/7)",
		"Use token [redacted] when calling",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("transcript lacks %q:\n%s", want, text)
		}
	}
	for _, leak := range []string{"hunter2", token} {
		if strings.Contains(text, leak) {
			t.Errorf("transcript leaks %q:\n%s", leak, text)
		}
	}
}

func TestKeepEndUTF8(t *testing.T) {
	got := keepEndUTF8(strings.Repeat("ж", 100)+"END", 41)
	if len(got) > 41 || !utf8.ValidString(got) || !strings.HasSuffix(got, "END") || !strings.HasPrefix(got, "...") {
		t.Errorf("keepEndUTF8 = %q (%d bytes)", got, len(got))
	}
	if keepEndUTF8("short", 41) != "short" {
		t.Error("a short text is cut")
	}
}
