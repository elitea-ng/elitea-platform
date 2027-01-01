package toolkitlaunch

import (
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func kit(number uint64) objectids.ToolkitID { return objectids.ToolkitIDFromTestNumber(number) }

func TestTheIDsOfAStartedToolkitAreItsOwn(t *testing.T) {
	t.Parallel()
	if ApplicationID(kit(1)) != ApplicationID(kit(1)) || VersionID(kit(1), "a") != VersionID(kit(1), "a") {
		t.Fatal("the ids are not stable")
	}
	if !ApplicationID(kit(1)).Valid() || !VersionID(kit(1), "a").Valid() {
		t.Fatal("the ids are not valid GUIDs")
	}
	// A receipt is compared with the ids that were stored by an earlier version.
	if got := ApplicationID(kit(1)).String(); got != "71e52a24-91b5-5af9-8020-237a33293aba" {
		t.Errorf("the id of a toolkit changed to %s", got)
	}
	if got := VersionID(kit(1), "sha256:aa").String(); got != "2679529d-8b41-54e7-9f94-07cf7d251f1e" {
		t.Errorf("the version of a toolkit changed to %s", got)
	}
	seen := map[string]string{}
	for name, id := range map[string]string{
		"toolkit": ApplicationID(kit(1)).String(), "another toolkit": ApplicationID(kit(2)).String(),
		"settings": VersionID(kit(1), "a").String(), "other settings": VersionID(kit(1), "b").String(),
		"another toolkit, same settings": VersionID(kit(2), "a").String(),
	} {
		if other, ok := seen[id]; ok {
			t.Errorf("%s and %s have one id", name, other)
		}
		seen[id] = name
	}
}

func TestADefinitionNamesTheToolkitAndNoSetting(t *testing.T) {
	t.Parallel()
	for _, want := range []Definition{
		{ToolkitID: kit(1), Type: "github", Name: "Desk", Tools: []string{"get_issue", "create_issue"}, SettingsSHA256: "sha256:aa"},
		{ToolkitID: kit(2), Type: "jira", Name: "Open desk", SettingsSHA256: "sha256:bb"},
	} {
		raw, err := want.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if again, _ := want.Encode(); string(again) != string(raw) {
			t.Error("the same toolkit has two encodings")
		}
		got, err := Decode(raw)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("read back %+v, %v; want %+v", got, err, want)
		}
		runnable, err := want.Runnable(map[string]any{"url": "https://desk.invalid", "selected_tools": []any{"delete_issue"}}, map[string]any{"mcp": true})
		if err != nil || !strings.Contains(string(runnable), "https://desk.invalid") || strings.Contains(string(runnable), "delete_issue") {
			t.Errorf("runnable = %s, %v", runnable, err)
		}
	}
	for name, raw := range map[string]string{
		"no JSON": `{`, "no toolkit": `{"tools":[],"settings_sha256":"a"}`,
		"other ids": `{"id":"00000000-0000-0000-0000-000000000001","application_id":"00000000-0000-0000-0000-000000000001",` +
			`"settings_sha256":"a","tools":[{"id":"00000000-0000-0000-0000-000000000001","type":"jira"}]}`,
	} {
		if _, err := Decode([]byte(raw)); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}
