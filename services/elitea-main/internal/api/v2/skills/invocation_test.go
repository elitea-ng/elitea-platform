package skills

import (
	"encoding/json"
	"strings"
	"testing"
)

// Issue 3895: what a skill's stored frontmatter says about invoking it from
// the chat composer. Only a plain `false` hides a skill; anything else is the
// safe default (invocable, no hint).
func TestInvocationFromFrontmatterJSON(t *testing.T) {
	long := strings.Repeat("x", MaxArgumentHintLength+1)
	longJSON, _ := json.Marshal(map[string]any{ArgumentHintKey: long})
	cases := []struct {
		name      string
		raw       string
		invocable bool
		hint      string
	}{
		{name: "null column", raw: "", invocable: true},
		{name: "json null", raw: "null", invocable: true},
		{name: "empty object", raw: "{}", invocable: true},
		{name: "hidden", raw: `{"user-invocable": false}`, invocable: false},
		{name: "shown", raw: `{"user-invocable": true}`, invocable: true},
		{name: "underscore spelling", raw: `{"user_invocable": false, "argument_hint": "[x]"}`, invocable: false, hint: "[x]"},
		{name: "spec spelling wins", raw: `{"user-invocable": true, "user_invocable": false}`, invocable: true},
		{name: "string false is not a bool", raw: `{"user-invocable": "false"}`, invocable: true},
		{name: "hint trimmed to one line", raw: `{"argument-hint": "  [file]\n\t[mode]  "}`, invocable: true, hint: "[file] [mode]"},
		{name: "hint of the wrong type", raw: `{"argument-hint": ["a"]}`, invocable: true},
		{name: "blank hint", raw: `{"argument-hint": "   "}`, invocable: true},
		{name: "overlong hint dropped", raw: string(longJSON), invocable: true},
		{name: "astral hint within 256 runes but over 256 UTF-16 units dropped", raw: `{"argument-hint": "` + strings.Repeat("\U0001F600", 200) + `"}`, invocable: true},
		{name: "astral hint within 256 UTF-16 units kept", raw: `{"argument-hint": "` + strings.Repeat("\U0001F600", 128) + `"}`, invocable: true, hint: strings.Repeat("\U0001F600", 128)},
		{name: "not an object", raw: `["user-invocable"]`, invocable: true},
		{name: "not json", raw: `{user-invocable: false`, invocable: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := InvocationFromFrontmatterJSON([]byte(tc.raw))
			if got.UserInvocable != tc.invocable || got.ArgumentHint != tc.hint {
				t.Fatalf("got %+v, want invocable=%t hint=%q", got, tc.invocable, tc.hint)
			}
		})
	}
}

func TestSkillJSONCarriesInvocationOnlyWhenApplied(t *testing.T) {
	var bare Skill
	body, _ := json.Marshal(bare)
	if strings.Contains(string(body), "user_invocable") || strings.Contains(string(body), "argument_hint") {
		t.Fatalf("a row nobody derived must omit both fields: %s", body)
	}
	var hidden Skill
	hidden.ApplyInvocation(Invocation{UserInvocable: false, ArgumentHint: "[file]"})
	body, _ = json.Marshal(hidden)
	if !strings.Contains(string(body), `"user_invocable":false`) || !strings.Contains(string(body), `"argument_hint":"[file]"`) {
		t.Fatalf("an applied invocation must reach the wire: %s", body)
	}
}
