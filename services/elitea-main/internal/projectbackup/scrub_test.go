package projectbackup

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const canaryToken = "ghp_CANARY0123456789abcdefghijklmnopqrstuv"

func hold(text string) bool {
	return strings.Contains(text, "ghp_") || strings.Contains(text, "PRIVATE KEY")
}
func name(n string) bool { return strings.Contains(strings.ToLower(n), "password") }

func TestScrubTextWithholdsLine(t *testing.T) {
	s := NewScrubber(hold, name)
	got, err := s.Text("agent", "A", "instructions", "line one\nuse "+canaryToken+"\nline three")
	if err != nil || strings.Contains(got, canaryToken) || !strings.Contains(got, "line one") || !strings.Contains(got, "line three") {
		t.Fatalf("got %q %v", got, err)
	}
	if w := s.Withheld(); len(w) != 1 || w[0].Field != "instructions" {
		t.Fatalf("withheld %v", w)
	}
	if b, _ := json.Marshal(s.Withheld()); strings.Contains(string(b), canaryToken) {
		t.Fatal("report names the value")
	}
}

func TestScrubTooLongFails(t *testing.T) {
	s := NewScrubber(hold, name)
	if _, err := s.Text("a", "b", "c", strings.Repeat("x", MaxScanBytes+1)); !errors.Is(err, ErrScan) {
		t.Fatalf("got %v", err)
	}
}

func TestScrubDetectorPanicFails(t *testing.T) {
	s := NewScrubber(func(string) bool { panic("boom") }, name)
	if _, err := s.Text("a", "b", "c", "text"); !errors.Is(err, ErrScan) {
		t.Fatalf("got %v", err)
	}
}

func TestScrubValueWalksEverything(t *testing.T) {
	s := NewScrubber(hold, name)
	in := map[string]any{
		"headers": map[string]any{"X": canaryToken},
		"list":    []any{"ok", map[string]any{"db_password": "hunter2hunter2"}},
		"type":    "github",
	}
	out, err := s.Value("toolkit", "T", "settings", in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), canaryToken) || strings.Contains(string(b), "hunter2") {
		t.Fatalf("canary in %s", b)
	}
	if !strings.Contains(string(b), `"type":"github"`) {
		t.Fatalf("structure lost %s", b)
	}
}

func TestScrubDeepFails(t *testing.T) {
	var v any = "x"
	for range maxScanDepth + 5 {
		v = []any{v}
	}
	if _, err := NewScrubber(hold, name).Value("a", "b", "c", v); !errors.Is(err, ErrScan) {
		t.Fatalf("got %v", err)
	}
}

func TestSanitizeRefusesSystemAndStripsAuthority(t *testing.T) {
	defs := Definitions{Applications: []map[string]any{{
		"name": "A", "owner_id": "x", "grants": []any{"y"},
		"versions": []any{map[string]any{"author_id": "u", "meta": map[string]any{"mandate_id": "m"}}},
	}}}
	if err := Sanitize(&defs); err != nil {
		t.Fatal(err)
	}
	app := defs.Applications[0]
	if _, ok := app["owner_id"]; ok {
		t.Fatal("owner kept")
	}
	if _, ok := app["grants"]; ok {
		t.Fatal("grants kept")
	}
	version := app["versions"].([]any)[0].(map[string]any)
	if _, ok := version["author_id"]; ok {
		t.Fatal("author kept")
	}
	if _, ok := version["meta"].(map[string]any)["mandate_id"]; ok {
		t.Fatal("mandate kept")
	}
	bad := Definitions{Applications: []map[string]any{{"meta": map[string]any{"system": true}}}}
	if err := Sanitize(&bad); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("system app: %v", err)
	}
}

func TestRenamesAreAdditive(t *testing.T) {
	defs := Definitions{Applications: []map[string]any{{"name": "Bot"}, {"name": "Bot"}}}
	clashes, plans := PlanRenames(&defs, map[string]map[string]bool{TypeApplication: {"bot": true}})
	if defs.Applications[0]["name"] == defs.Applications[1]["name"] || defs.Applications[0]["name"] == "Bot" {
		t.Fatalf("names %v", defs.Applications)
	}
	if len(clashes) != 2 || plans[0].Rename != 2 {
		t.Fatalf("%v %v", clashes, plans)
	}
}

func TestScrubValueWithholdsTheValueOfASecretNamedVariable(t *testing.T) {
	s := NewScrubber(hold, name)
	in := map[string]any{"variables": []any{
		map[string]any{"name": "db_password", "value": "hunter2hunter2"},
		map[string]any{"name": "greeting", "value": "hello"},
	}}
	out, err := s.Value("agent", "A", "", in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "hunter2") || !strings.Contains(string(b), "hello") {
		t.Fatalf("got %s", b)
	}
}
