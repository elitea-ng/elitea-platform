package toolkitaccess

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The embedded copy is the shared contract, byte for byte: the worker and Main
// read one list.
func TestContractCopyIsCurrent(t *testing.T) {
	t.Parallel()
	shared, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "libs", "proto", "contracts", "toolkit-access-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shared, contractJSON) {
		t.Fatal("internal/domain/toolkitaccess/toolkit-access-v1.json differs from " +
			"libs/proto/contracts/toolkit-access-v1.json; copy the contract over")
	}
}

// The worker names the toolkit types that must have the setting and refuses one
// with no entry. Main's copy has an entry for each of the same names, and for no
// other type.
func TestTheContractListsTheTypesTheWorkerRequires(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "libs", "rust", "agent-runtime", "src", "toolkits", "toolkit_access.rs"))
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?s)const ACCESS_TYPES: &\[&str\] = &\[(.*?)\];`).FindSubmatch(source)
	if list == nil {
		t.Fatal("ACCESS_TYPES is not in toolkit_access.rs")
	}
	required := regexp.MustCompile(`"([a-z0-9_]+)"`).FindAllSubmatch(list[1], -1)
	if len(required) == 0 {
		t.Fatal("ACCESS_TYPES names no type")
	}
	for _, name := range required {
		if _, listed := toolkits[string(name[1])]; !listed {
			t.Errorf("%s must have the access setting and has no entry in the contract", name[1])
		}
	}
	if len(toolkits) != len(required) {
		t.Errorf("the contract lists %d types and the worker requires %d", len(toolkits), len(required))
	}
}

func TestAMalformedContractIsNotLoaded(t *testing.T) {
	t.Parallel()
	const permissions = `"permissions": {"read_only": ["R"], "read_write": ["W"]}`
	document := func(entry string) string {
		return `{"contract": "elitea.toolkit-access.v1", "toolkits": {"t": {` + entry + `}}}`
	}
	if _, err := load([]byte(document(`"read": ["a"], "change": ["b"], "always_ask": ["b"], ` + permissions))); err != nil {
		t.Fatalf("a good contract was refused: %v", err)
	}
	for name, raw := range map[string]string{
		"not JSON":                "{",
		"another contract":        `{"contract": "x", "toolkits": {}}`,
		"a read listed twice":     document(`"read": ["a", "a"], "change": ["b"], ` + permissions),
		"a tool on both lists":    document(`"read": ["a"], "change": ["a"], ` + permissions),
		"a read that always asks": document(`"read": ["a"], "change": ["b"], "always_ask": ["a"], ` + permissions),
		"no permission":           document(`"read": ["a"], "change": ["b"], "permissions": {"read_only": ["R"]}`),
	} {
		if _, err := load([]byte(raw)); err == nil {
			t.Errorf("%s was loaded", name)
		}
	}
}

func TestOnlyReadWriteLetsAChangeToolIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		access          any
		valid, withheld bool
	}{
		{"absent", nil, true, true},
		{"read only", "read_only", true, true},
		{"read and write", "read_write", true, false},
		{"another word", "write", false, true},
		{"another case", "READ_WRITE", false, true},
		{"not text", true, false, true},
	} {
		settings := map[string]any{}
		if tc.access != nil {
			settings[SettingKey] = tc.access
		}
		if got := Valid("outlook", settings); got != tc.valid {
			t.Errorf("%s: valid = %v, want %v", tc.name, got, tc.valid)
		}
		if got := Withholds("outlook", settings, "send_mail"); got != tc.withheld {
			t.Errorf("%s: send_mail withheld = %v, want %v", tc.name, got, tc.withheld)
		}
		if Withholds("outlook", settings, "list_messages") {
			t.Errorf("%s: a read tool is withheld", tc.name)
		}
	}
}

// A type without the setting is not judged by it: SharePoint toolkits saved
// before the setting existed keep their change tools.
func TestATypeWithoutTheSettingIsNotJudged(t *testing.T) {
	t.Parallel()
	settings := map[string]any{SettingKey: "anything"}
	if !Valid("sharepoint", settings) || Withholds("sharepoint", settings, "upload_file") || AlwaysAsks("sharepoint", "upload_file") {
		t.Fatal("a sharepoint toolkit was judged by the access setting")
	}
}

func TestSendingAndDeletingAlwaysAsk(t *testing.T) {
	t.Parallel()
	for tool, want := range map[string]bool{
		"send_mail": true, "reply_to_message": true, "delete_message": true,
		"move_message": false, "mark_as_read": false, "list_messages": false,
	} {
		if got := AlwaysAsks("outlook", tool); got != want {
			t.Errorf("%s always asks = %v, want %v", tool, got, want)
		}
	}
}
