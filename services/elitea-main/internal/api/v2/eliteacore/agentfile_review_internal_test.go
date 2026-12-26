package eliteacore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTextScanFindsSecretsInAnyTextAndSparesProse(t *testing.T) {
	for _, secret := range []string{
		"Use the key ghp_abcdefghijklmnopqrstuvwxyz0123456789 for the call",
		"Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIE",
		"export AWS=AKIAABCDEFGHIJKLMNOP",
	} {
		if !textHoldsSecret(secret) {
			t.Errorf("not found: %q", secret)
		}
	}
	for _, prose := range []string{
		"Send a Bearer token in the header.", "We use sk-learn for models.", "AKIA is a prefix", "", "plain text",
	} {
		if textHoldsSecret(prose) {
			t.Errorf("flagged: %q", prose)
		}
	}
}

func TestFileSecretScanCoversEveryText(t *testing.T) {
	file, failure := parseAgentFile([]byte(`---
name: A
description: "key ghp_abcdefghijklmnopqrstuvwxyz0123456789"
welcome_message: hi
conversation_starters:
  - "use sk-abcdefghijklmnopqrstuvwxyz"
---
the body holds glpat-abcdefghijklmnopqrstuvwxyz
`))
	if failure != nil {
		t.Fatal(failure)
	}
	got := strings.Join(buildAgentEntry(file).secretPaths, ",")
	for _, want := range []string{"body", "description", "conversation_starters[0]"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s not in %s", want, got)
		}
	}
	if strings.Contains(got, "ghp_") {
		t.Fatal("a path carries the value")
	}
}

func TestMaskSecretValueHidesNestedSecrets(t *testing.T) {
	masked := maskSecretValue(map[string]any{
		"a": "fine", "b": []any{"x ghp_abcdefghijklmnopqrstuvwxyz0123456789 y"}, "c": map[string]any{"d": "Bearer abcdefghijklmnopqrstuvwxyz012345"},
	})
	encoded, _ := json.Marshal(masked)
	if strings.Contains(string(encoded), "ghp_") || strings.Contains(string(encoded), "Bearer ") || !strings.Contains(string(encoded), "fine") {
		t.Fatalf("masked = %s", encoded)
	}
}

func TestVariableChangesNeverShowAValue(t *testing.T) {
	before, after := variableChangeDocuments(
		[]agentVariable{{"region", "stored-private-1"}, {"gone", "stored-private-2"}},
		[]agentVariable{{"region", "file-private-3"}, {"same", "x"}},
	)
	encoded, _ := json.Marshal([]any{before, after})
	for _, value := range []string{"stored-private-1", "stored-private-2", "file-private-3", `"x"`} {
		if strings.Contains(string(encoded), value) {
			t.Fatalf("a value is shown: %s", encoded)
		}
	}
	if !strings.Contains(string(encoded), changedValue) || !strings.Contains(string(encoded), "region") {
		t.Fatalf("no change is shown: %s", encoded)
	}
	unchanged, _ := variableChangeDocuments([]agentVariable{{"a", "1"}}, nil)
	same, sameAfter := variableChangeDocuments([]agentVariable{{"a", "1"}}, []agentVariable{{"a", "1"}})
	if fmt.Sprint(same) != fmt.Sprint(sameAfter) || len(unchanged) != 1 {
		t.Fatalf("an equal value reads as a change: %v %v", same, sameAfter)
	}
}

func TestBusyIncludesADeadlock(t *testing.T) {
	for code, want := range map[string]bool{"55P03": true, "40P01": true, "23505": false} {
		if got := busy(fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("%s: %v", code, got)
		}
	}
	if busy(errors.New("other")) {
		t.Fatal("any error is busy")
	}
}

func TestPermissionRefusalIs403AndBeatsAConflict(t *testing.T) {
	missing := agentProblem{Code: problemPermissionMissing}
	conflict := agentProblem{Code: problemDrift}
	if got := newAgentRefusal([]agentProblem{conflict, missing}).status(); got != 403 {
		t.Fatalf("status %d", got)
	}
	if got := newAgentRefusal([]agentProblem{missing, conflict}).status(); got != 403 {
		t.Fatalf("status %d", got)
	}
	if got := newAgentRefusal([]agentProblem{missing, {Code: problemImportInvalid}}).status(); got != 422 {
		t.Fatalf("a fault of the file: %d", got)
	}
}

func TestWritePermissionsNameEachWrite(t *testing.T) {
	cases := map[string]struct {
		ev    agentEval
		links bool
		want  string
	}{
		"create":   {agentEval{create: true}, false, permissionAppCreate},
		"rename":   {agentEval{nameChanged: true}, false, permissionAppUpdate},
		"adopt":    {agentEval{adopt: true}, false, permissionAppUpdate},
		"version":  {agentEval{newVersion: true}, false, permissionVersionCreate},
		"detach":   {agentEval{}, true, toolkitAttachPermission},
		"toolkit":  {agentEval{newToolkit: []toolkitWish{{}}}, false, permissionToolkitCreate},
		"overwrit": {agentEval{plan: agentPlan{Changes: []agentChange{{Path: "instructions"}}}}, false, permissionVersionUpdate},
	}
	for name, c := range cases {
		ev := c.ev
		got := writePermissions(&ev, c.links)
		found := false
		for _, permission := range got {
			found = found || permission == c.want
		}
		if !found {
			t.Errorf("%s: %v lacks %s", name, got, c.want)
		}
	}
	if got := writePermissions(&agentEval{}, false); len(got) != 0 {
		t.Fatalf("a noop needs %v", got)
	}
}

func TestKeyDerivedIsReadAndWarned(t *testing.T) {
	file, failure := parseAgentFile([]byte("---\nkey: scout\nkey_derived: true\nname: Scout\n---\nbody"))
	if failure != nil || !file.KeyDerived {
		t.Fatalf("%+v %v", file, failure)
	}
	found := false
	for _, warning := range buildAgentEntry(file).warnings {
		found = found || warning.Code == warnKeyDerived
	}
	if !found {
		t.Fatal("no key_derived warning")
	}
}

func TestUnknownFieldsAndCreateOnlyKeysAreNamed(t *testing.T) {
	file, _ := parseAgentFile([]byte("---\nname: A\nflavour: x\nevaluation:\n  datasets: []\nmemory_seeds: []\n---\nb"))
	built := buildAgentEntry(file)
	var unknown []string
	for _, warning := range built.warnings {
		if warning.Code == warnFieldNotRead {
			unknown = warning.Names
		}
	}
	if len(unknown) != 1 || unknown[0] != "flavour" {
		t.Fatalf("unknown = %v", unknown)
	}
	if len(built.createOnly) != 2 {
		t.Fatalf("createOnly = %v", built.createOnly)
	}
	ev := &agentEval{built: built}
	ev.createOnlyIgnored()
	if len(ev.plan.Warnings) != 2 || ev.plan.Warnings[0].Code != warnCreateOnlyIgnored {
		t.Fatalf("warnings = %v", ev.plan.Warnings)
	}
}

func TestSameToolkitWish(t *testing.T) {
	a := toolkitWish{name: "t", kind: "github", settings: map[string]any{"url": "u"}}
	b := toolkitWish{name: "t", kind: "github", settings: map[string]any{"url": "u"}}
	c := toolkitWish{name: "t", kind: "github", settings: map[string]any{"url": "other"}}
	if !sameToolkitWish(a, b) || sameToolkitWish(a, c) {
		t.Fatal("equality of two blocks is wrong")
	}
}

func TestFileLimitsFollowTheEditor(t *testing.T) {
	ev := &agentEval{}
	checkFileLimits(&agentFile{Name: strings.Repeat("n", 129), Description: strings.Repeat("d", 2001), Version: strings.Repeat("v", 129)}, ev)
	if len(ev.plan.Problems) != 3 {
		t.Fatalf("problems = %v", ev.plan.Problems)
	}
	ev = &agentEval{}
	checkFileLimits(&agentFile{Name: strings.Repeat("n", 128), Description: strings.Repeat("d", 2000), Version: "base"}, ev)
	if len(ev.plan.Problems) != 0 {
		t.Fatalf("problems = %v", ev.plan.Problems)
	}
}

func TestCompanionDigestsSeeAVariableAndALinkChange(t *testing.T) {
	v1, l1 := companionDigests([]agentVariable{{"a", "1"}}, nil)
	v2, l2 := companionDigests([]agentVariable{{"a", "2"}}, nil)
	if v1 == v2 || l1 != l2 {
		t.Fatal("a variable change is not seen, or a link digest moved with it")
	}
	_, l3 := companionDigests(nil, []toolLink{{name: "t", kind: "github", selected: []any{}}})
	if l3 == l1 {
		t.Fatal("a link change is not seen")
	}
}
