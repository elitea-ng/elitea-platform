package messagetraces

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMergeFallbackDisplayTarget(t *testing.T) {
	t.Run("fast path preserves raw attrs when fallback fields are empty", func(t *testing.T) {
		raw := []byte(`{"tool_meta":{"name":"run_code"}}`)
		got := mergeFallbackDisplayTarget(raw, "", "", nil)
		msg, ok := got.(json.RawMessage)
		if !ok || string(msg) != string(raw) {
			t.Fatalf("got %#v, want raw json %q", got, string(raw))
		}
		if gotNil := mergeFallbackDisplayTarget(nil, "  \x07\n ", "", nil); gotNil != nil {
			t.Fatalf("expected nil on blank fallback, got %#v", gotNil)
		}
	})

	t.Run("injects sanitized display_target and agent_type without clobbering existing values", func(t *testing.T) {
		long := "scripts/" + strings.Repeat("x", 300) + "\x00\n.py"
		got := mergeFallbackDisplayTarget([]byte(`{"tool_meta":{"name":"run_skill_script"}}`), long, "", nil).(map[string]any)
		tm := got["tool_meta"].(map[string]any)
		want := "scripts/" + strings.Repeat("x", 248)
		if tm["display_target"] != want {
			t.Fatalf("display_target = %q (%d), want %q (%d)", tm["display_target"], len(tm["display_target"].(string)), want, len(want))
		}

		// Preserves pre-existing display_target and sets missing agent_type on nil attrs.
		existing := mergeFallbackDisplayTarget([]byte(`{"tool_meta":{"display_target":"Keep Me"}}`), "Override", "pipeline", nil).(map[string]any)
		tmExisting := existing["tool_meta"].(map[string]any)
		if tmExisting["display_target"] != "Keep Me" {
			t.Fatalf("clobbered existing display_target: %#v", tmExisting)
		}
		if tmExisting["agent_type"] != "pipeline" {
			t.Fatalf("missing fallback agent_type: %#v", tmExisting)
		}
	})

	t.Run("injects fallback has_thinking without clobbering existing flag", func(t *testing.T) {
		f := false
		tr := true
		gotFalse := mergeFallbackDisplayTarget(nil, "", "", &f).(map[string]any)
		if gotFalse["has_thinking"] != false {
			t.Fatalf("has_thinking = %#v, want false", gotFalse["has_thinking"])
		}
		if _, hasToolMeta := gotFalse["tool_meta"]; hasToolMeta {
			t.Fatalf("unexpected tool_meta on thinking_step fallback: %#v", gotFalse)
		}
		preserved := mergeFallbackDisplayTarget([]byte(`{"has_thinking":false}`), "", "", &tr).(map[string]any)
		if preserved["has_thinking"] != false {
			t.Fatalf("clobbered explicit has_thinking: %#v", preserved["has_thinking"])
		}
	})
}
