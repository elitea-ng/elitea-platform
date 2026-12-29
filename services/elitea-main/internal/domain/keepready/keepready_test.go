package keepready

import (
	"reflect"
	"strings"
	"testing"
)

func TestCheckAcceptsAbsentNullAndAList(t *testing.T) {
	for name, meta := range map[string]map[string]any{
		"absent": {},
		"null":   {MetaKey: nil},
		"empty":  {MetaKey: []any{}},
		"names":  {MetaKey: []any{"planner", "attachments"}},
	} {
		if err := Check(meta); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckRefusesEveryOtherShape(t *testing.T) {
	many := make([]any, 33)
	for i := range many {
		many[i] = "m"
	}
	for name, value := range map[string]any{
		"string":       "planner",
		"object":       map[string]any{"planner": true},
		"number":       3,
		"number entry": []any{1},
		"empty name":   []any{""},
		"long name":    []any{strings.Repeat("x", 65)},
		"too many":     many,
	} {
		if err := Check(map[string]any{MetaKey: value}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestModulesKeepsOrderWithoutDuplicates(t *testing.T) {
	got := Modules(map[string]any{MetaKey: []any{"planner", "attachments", "planner"}})
	if want := []string{"planner", "attachments"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := Modules(map[string]any{MetaKey: "planner"}); len(got) != 0 {
		t.Fatalf("a malformed value kept %v ready", got)
	}
	if got := Modules(nil); len(got) != 0 {
		t.Fatalf("no meta kept %v ready", got)
	}
}

func TestDropRemovesOnlyAnInvalidValue(t *testing.T) {
	bad := map[string]any{MetaKey: "x", "other": 1}
	if !Drop(bad) {
		t.Fatal("an invalid value was not dropped")
	}
	if _, present := bad[MetaKey]; present || bad["other"] != 1 {
		t.Fatalf("meta after drop: %v", bad)
	}
	good := map[string]any{MetaKey: []any{"planner"}}
	if Drop(good) || len(Modules(good)) != 1 {
		t.Fatal("a valid value was dropped")
	}
}

func TestTokensOfBytesIsThreeEighthsRoundedUp(t *testing.T) {
	for bytes, want := range map[int]int{-5: 0, 0: 0, 1: 1, 8: 3, 100: 38, 8000: 3000} {
		if got := TokensOfBytes(bytes); got != want {
			t.Errorf("TokensOfBytes(%d) = %d, want %d", bytes, got, want)
		}
	}
}

func TestModuleTokensFollowTheTableAndTheFormula(t *testing.T) {
	bytes := ModuleBytes()
	for name, tokens := range ModuleTokens() {
		if tokens != TokensOfBytes(bytes[name]) {
			t.Errorf("%s: %d tokens for %d bytes", name, tokens, bytes[name])
		}
	}
}
