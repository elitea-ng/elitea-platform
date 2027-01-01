package discoveryclearance

import (
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

// found is a tool of the category in a toolkit that nothing stops.
func found(category toolcategory.Category) Facts {
	return Facts{Kind: KindToolkit, Category: category, Declared: true, MayUse: true, Offered: true}
}

func TestEachCategory(t *testing.T) {
	undeclared := found(toolcategory.Write)
	undeclared.Declared = false
	for name, test := range map[string]struct {
		facts    Facts
		verdict  Verdict
		mayAllow bool
		allowed  Verdict
	}{
		"read":           {found(toolcategory.Read), Run, false, Run},
		"write":          {found(toolcategory.Write), Ask, true, Run},
		"external_send":  {found(toolcategory.ExternalSend), Ask, false, Ask},
		"delete":         {found(toolcategory.Delete), Ask, false, Ask},
		"payment":        {found(toolcategory.Payment), Ask, false, Ask},
		"code_execution": {found(toolcategory.CodeExecution), Ask, false, Ask},
		"undeclared":     {undeclared, Ask, false, Ask},
	} {
		if got := Judge(test.facts); got.Verdict != test.verdict || got.MayAllow != test.mayAllow || got.Cleared {
			t.Errorf("%s = %+v", name, got)
		}
		test.facts.Allowed = true
		if got := Judge(test.facts); got.Verdict != test.allowed || got.Cleared != (test.verdict != test.allowed) {
			t.Errorf("%s with an answer for the chat = %+v, want %s", name, got, test.allowed)
		}
	}
}

func TestWhatNoAnswerChanges(t *testing.T) {
	for want, change := range map[Refusal]func(*Facts){
		RefusedPermission:  func(f *Facts) { f.MayUse = false },
		RefusedSuspended:   func(f *Facts) { f.Suspended = true },
		RefusedBlocked:     func(f *Facts) { f.Blocked = true },
		RefusedNotOffered:  func(f *Facts) { f.Offered = false },
		RefusedByThePerson: func(f *Facts) { f.Denied = true },
	} {
		facts := found(toolcategory.Write)
		facts.Allowed, facts.Consented = true, true
		change(&facts)
		if got := Judge(facts); got.Verdict != Refuse || got.Refusal != want {
			t.Errorf("%s = %+v", want, got)
		}
		if got, refused := facts.Refused(); !refused || got != want {
			t.Errorf("before the call runs: %s = %q", want, got)
		}
		if want.Message() == Refusal("").Message() {
			t.Errorf("%s has no text of its own", want)
		}
	}
	// Without the permission a read of a toolkit of the chat is left, and no more.
	read := found(toolcategory.Read)
	read.MayUse = false
	if got := Judge(read); got.Verdict != Run {
		t.Errorf("a read without the permission = %+v", got)
	}
	read.Kind = KindAgent
	if got := Judge(read); got.Refusal != RefusedPermission {
		t.Errorf("a read of an agent without the permission = %+v", got)
	}
}

func TestWhatIsAskedEveryTime(t *testing.T) {
	for name, change := range map[string]func(*Facts){
		"another rule asks":      func(f *Facts) { f.AlwaysAsk = true },
		"an unknown toolkit":     func(f *Facts) { f.Unresolved = true },
		"a tool of the platform": func(f *Facts) { f.Kind = KindPlatform },
	} {
		facts := found(toolcategory.Write)
		facts.Allowed = true
		change(&facts)
		if got := Judge(facts); got.Verdict != Ask || got.MayAllow {
			t.Errorf("%s = %+v", name, got)
		}
	}
}

func TestTheSignInIsAskedForWithTheFirstCall(t *testing.T) {
	for _, category := range []toolcategory.Category{toolcategory.Read, toolcategory.Write} {
		facts := found(category)
		facts.Allowed, facts.PersonalSignIn = true, true
		if got := Judge(facts); got.Verdict != Ask || !got.NeedsConsent {
			t.Errorf("%s before the consent = %+v", category, got)
		}
		facts.Consented = true
		if got := Judge(facts); got.Verdict != Run {
			t.Errorf("%s after the consent = %+v", category, got)
		}
	}
}

// A yes for the chat that came after a no for the call does not run the call.
func TestAnAnsweredCallStaysAQuestion(t *testing.T) {
	facts := found(toolcategory.Write)
	facts.Answered, facts.Allowed = true, true
	if got := Judge(facts); got.Verdict != Ask {
		t.Fatalf("answer = %+v", got)
	}
}

func TestACallKeyNamesOneCall(t *testing.T) {
	base := CallKey("call", "kit", "tool", "digest")
	if base != CallKey("call", "kit", "tool", "digest") || !strings.HasPrefix(base, "sha256:") {
		t.Fatalf("key = %s", base)
	}
	for _, other := range []string{
		CallKey("call2", "kit", "tool", "digest"), CallKey("call", "kit2", "tool", "digest"),
		CallKey("call", "kit", "tool2", "digest"), CallKey("call", "kit", "tool", "digest2"),
		CallKey("call", "kitt", "ool", "digest"),
	} {
		if other == base {
			t.Fatal("two calls have one key")
		}
	}
}

func TestReferencesFindsTheCredentialsAtAnyDepth(t *testing.T) {
	got := References(map[string]any{
		"b_configuration": map[string]any{"elitea_title": "team", "private": false},
		"a_configuration": map[string]any{"elitea_title": "mine", "private": true, "nested": []any{
			map[string]any{"alita_title": "old"}, map[string]any{"elitea_title": "team"},
		}},
		"name": "no credential",
	})
	want := []Reference{{Title: "mine", Own: true}, {Title: "old"}, {Title: "team"}}
	if !slices.Equal(got, want) {
		t.Fatalf("references = %+v", got)
	}
}
