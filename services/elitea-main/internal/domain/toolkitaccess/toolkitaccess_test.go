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
	if _, err := load([]byte(document(`"absent": "read_only", "read": ["a"], "change": ["b"], "always_ask": ["b"], ` + permissions))); err != nil {
		t.Fatalf("a good contract was refused: %v", err)
	}
	for name, raw := range map[string]string{
		"not JSON":                   "{",
		"another contract":           `{"contract": "x", "toolkits": {}}`,
		"a read listed twice":        document(`"absent": "read_only", "read": ["a", "a"], "change": ["b"], ` + permissions),
		"a tool on both lists":       document(`"absent": "read_only", "read": ["a"], "change": ["a"], ` + permissions),
		"a read that always asks":    document(`"absent": "read_only", "read": ["a"], "change": ["b"], "always_ask": ["a"], ` + permissions),
		"no word on an absent value": document(`"read": ["a"], "change": ["b"], ` + permissions),
		"another absent value":       document(`"absent": "write", "read": ["a"], "change": ["b"], ` + permissions),
		"no permission":              document(`"absent": "read_only", "read": ["a"], "change": ["b"], "permissions": {"read_only": ["R"]}`),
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

// SharePoint toolkits were saved before the setting existed: with no value they
// keep their change tools. An unknown value is read only for every type.
func TestWhatNoValueMeansIsTheTypesOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		toolkitType, change string
		access              any
		want                string
	}{
		{"outlook", "send_mail", nil, ReadOnly},
		{"outlook_calendar", "create_event", nil, ReadOnly},
		{"onedrive", "delete_file", nil, ReadOnly},
		{"onedrive", "upload_file", "READ_WRITE", ReadOnly},
		{"sharepoint", "upload_file", nil, ReadWrite},
		{"outlook", "send_mail", "READ_WRITE", ReadOnly},
		{"sharepoint", "upload_file", "READ_WRITE", ReadOnly},
		{"sharepoint", "upload_file", "", ReadOnly},
		{"sharepoint", "upload_file", true, ReadOnly},
		{"sharepoint", "upload_file", ReadOnly, ReadOnly},
		{"sharepoint", "upload_file", ReadWrite, ReadWrite},
	} {
		settings := map[string]any{SettingKey: tc.access}
		if got := Of(tc.toolkitType, settings); got != tc.want {
			t.Errorf("%s with access %v is %s, want %s", tc.toolkitType, tc.access, got, tc.want)
		}
		if got := Withholds(tc.toolkitType, settings, tc.change); got != (tc.want == ReadOnly) {
			t.Errorf("%s with access %v: %s withheld = %v", tc.toolkitType, tc.access, tc.change, got)
		}
	}
	if Of("sharepoint", nil) != ReadWrite || !OlderThanTheSetting("sharepoint") || OlderThanTheSetting("outlook") || OlderThanTheSetting("github") {
		t.Error("only a SharePoint toolkit is older than the setting")
	}
}

// Saving a file to the project changes nothing in the site, so a read only
// toolkit has it.
func TestAReadOnlySharePointToolkitSavesToTheProject(t *testing.T) {
	t.Parallel()
	if Withholds("sharepoint", map[string]any{SettingKey: ReadOnly}, "save_file_to_artifacts") {
		t.Error("save_file_to_artifacts is withheld")
	}
	for _, tool := range []string{"create_folder", "move_file", "copy_file", "delete_file", "create_list_item", "onenote_delete_page"} {
		if !Withholds("sharepoint", map[string]any{SettingKey: ReadOnly}, tool) {
			t.Errorf("%s is not withheld", tool)
		}
	}
	if !AlwaysAsks("sharepoint", "delete_file") || AlwaysAsks("sharepoint", "move_file") {
		t.Error("of the SharePoint tools, delete_file always asks")
	}
}

func TestATypeWithoutTheSettingIsNotJudged(t *testing.T) {
	t.Parallel()
	settings := map[string]any{SettingKey: "anything"}
	if !Valid("github", settings) || Of("github", settings) != "" || Withholds("github", settings, "create_file") || AlwaysAsks("github", "create_file") {
		t.Fatal("a github toolkit was judged by the access setting")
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
