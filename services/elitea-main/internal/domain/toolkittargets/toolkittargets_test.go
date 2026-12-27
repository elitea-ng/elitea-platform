package toolkittargets

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

type contract struct {
	ListCases []struct {
		Name      string   `json:"name"`
		Type      string   `json:"type"`
		Absent    bool     `json:"absent"`
		Value     any      `json:"value"`
		Valid     bool     `json:"valid"`
		Canonical []string `json:"canonical"`
	} `json:"list_cases"`
	CoversCases []struct {
		Entry  string `json:"entry"`
		Target string `json:"target"`
		Covers bool   `json:"covers"`
	} `json:"covers_cases"`
	DefaultCases []struct {
		Name     string         `json:"name"`
		Type     string         `json:"type"`
		Settings map[string]any `json:"settings"`
		Default  *string        `json:"default"`
	} `json:"default_cases"`
}

// loadContract reads the cases the worker runs too
// (libs/rust/agent-runtime/src/toolkits/target_scope_tests.rs).
func loadContract(t *testing.T) contract {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file),
		"../../../../../libs/proto/contracts/toolkit-target-cases-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases contract
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.ListCases) < 20 || len(cases.CoversCases) < 8 || len(cases.DefaultCases) < 8 {
		t.Fatalf("the contract has %d, %d and %d cases", len(cases.ListCases), len(cases.CoversCases), len(cases.DefaultCases))
	}
	return cases
}

func TestListCasesAgreeWithTheWorker(t *testing.T) {
	t.Parallel()
	for _, c := range loadContract(t).ListCases {
		t.Run(c.Name, func(t *testing.T) {
			settings := map[string]any{}
			if !c.Absent {
				settings[SettingKey] = c.Value
			}
			got, err := Parse(c.Type, settings)
			if !c.Valid {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("Parse = %v, %v; want ErrInvalid", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			want := c.Canonical
			if len(want) == 0 {
				want = nil
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Parse = %q, want %q", got, want)
			}
		})
	}
}

func TestCoversCasesAgreeWithTheWorker(t *testing.T) {
	t.Parallel()
	for _, c := range loadContract(t).CoversCases {
		if got := Covers(c.Entry, c.Target); got != c.Covers {
			t.Errorf("Covers(%q, %q) = %v, want %v", c.Entry, c.Target, got, c.Covers)
		}
	}
}

func TestDefaultCasesAgreeWithTheWorker(t *testing.T) {
	t.Parallel()
	for _, c := range loadContract(t).DefaultCases {
		t.Run(c.Name, func(t *testing.T) {
			got, ok := Default(c.Type, c.Settings)
			switch {
			case c.Default == nil && ok:
				t.Fatalf("Default = %q, want none", got)
			case c.Default != nil && (!ok || got != *c.Default):
				t.Fatalf("Default = %q, %v; want %q", got, ok, *c.Default)
			}
		})
	}
}

func TestAnEmptyListAllowsEveryTarget(t *testing.T) {
	t.Parallel()
	if !Allows(nil, "any/thing") || !Allows([]string{}, "any/thing") {
		t.Fatal("an empty list must allow every target")
	}
	if Allows([]string{"acme/widgets"}, "acme/other") {
		t.Fatal("a one-repository list allowed another repository")
	}
}

func TestADefaultOutsideTheListIsFoundAndAnEmptyListNeverFinds(t *testing.T) {
	t.Parallel()
	github := map[string]any{"repository": "acme/widgets"}
	for _, c := range []struct {
		name string
		typ  string
		set  map[string]any
		list []string
		want bool
	}{
		{"inside", "github", github, []string{"acme/*"}, false},
		{"outside", "github", github, []string{"other/*"}, true},
		{"no list", "github", github, nil, false},
		{"a half default is not checked", "bitbucket", map[string]any{"project": "P"}, []string{"Q/r"}, false},
		{"a project covers its repository", "ado_repos", map[string]any{"project": "P", "repository_id": "R"}, []string{"P"}, false},
		{"another project", "ado_repos", map[string]any{"project": "P", "repository_id": "R"}, []string{"Q"}, true},
		{"qtest outside", "qtest", map[string]any{"qtest_project_id": float64(7)}, []string{"8"}, true},
		{"qtest inside", "qtest", map[string]any{"qtest_project_id": float64(7)}, []string{"7", "8"}, false},
	} {
		if got := DefaultOutside(c.typ, c.set, c.list); got != c.want {
			t.Errorf("%s: DefaultOutside = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEveryFamilyIsListed(t *testing.T) {
	t.Parallel()
	want := []string{"ado_boards", "ado_plans", "ado_repos", "ado_wiki", "bitbucket", "github", "qtest"}
	if got := Types(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Types = %v, want %v", got, want)
	}
	for _, name := range want {
		if !HasTargets(name) {
			t.Errorf("%s has no list", name)
		}
	}
	if HasTargets("jira") {
		t.Error("jira has no targets")
	}
}

func TestTooLongAListOrAnEntryIsRefused(t *testing.T) {
	t.Parallel()
	long := make([]any, MaxTargets+1)
	for i := range long {
		long[i] = "a/b"
	}
	if _, err := Parse("github", map[string]any{SettingKey: long}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a list of %d entries: %v", len(long), err)
	}
	huge := make([]byte, MaxTargetBytes+1)
	for i := range huge {
		huge[i] = 'a'
	}
	if _, err := Parse("ado_boards", map[string]any{SettingKey: []any{string(huge)}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an entry of %d bytes: %v", len(huge), err)
	}
}

// A run held to a stored target reads it back as its default, for every
// family, and the toolkit's own settings are not touched.
func TestWithTargetIsReadBackAsTheDefault(t *testing.T) {
	t.Parallel()
	cases := []struct {
		toolkitType string
		settings    map[string]any
		target      string
	}{
		{"github", map[string]any{"repository": "https://github.com/acme/old.git"}, "acme/widgets"},
		{"bitbucket", map[string]any{"project": "OLD", "repository": "old"}, "PROJ/app"},
		{"ado_repos", map[string]any{"project": "Old", "repository_id": "old"}, "Fabrikam Fiber/web"},
		{"ado_boards", map[string]any{"project": "Old"}, "Fabrikam Fiber"},
		{"ado_plans", map[string]any{}, "Fabrikam Fiber"},
		{"ado_wiki", map[string]any{"project": "Old"}, "Fabrikam Fiber"},
		{"qtest", map[string]any{"qtest_project_id": 1}, "42"},
		{"qtest", map[string]any{"qtest_project_id": "1"}, "42"},
	}
	for _, c := range cases {
		before := len(c.settings)
		got, ok := WithTarget(c.toolkitType, c.settings, c.target)
		if !ok {
			t.Fatalf("%s: the target was refused", c.toolkitType)
		}
		if target, found := Default(c.toolkitType, got); !found || target != c.target {
			t.Fatalf("%s: default is %q, want %q", c.toolkitType, target, c.target)
		}
		if len(c.settings) != before {
			t.Fatalf("%s: the toolkit's own settings were changed", c.toolkitType)
		}
	}
	if got, _ := WithTarget("qtest", map[string]any{"qtest_project_id": "1"}, "42"); got["qtest_project_id"] != "42" {
		t.Fatalf("a text project number stays text: %#v", got["qtest_project_id"])
	}
}

func TestWithTargetRefusesATargetOutsideTheForm(t *testing.T) {
	t.Parallel()
	for toolkitType, target := range map[string]string{
		"github": "no-slash", "bitbucket": "a/b/c", "ado_repos": "only", "ado_boards": "a/b",
		"qtest": "abc", "jira": "acme/widgets",
	} {
		settings := map[string]any{"project": "Keep"}
		got, ok := WithTarget(toolkitType, settings, target)
		if ok || got["project"] != "Keep" || len(got) != 1 {
			t.Fatalf("%s %q: ok=%v settings=%v", toolkitType, target, ok, got)
		}
	}
}

func TestBranchIsTheArgumentThenTheToolkitsOwn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		toolkitType string
		settings    map[string]any
		arguments   map[string]any
		want        string
	}{
		{"github", map[string]any{"active_branch": "dev"}, nil, "dev"},
		{"github", map[string]any{"active_branch": "dev"}, map[string]any{"branch": " release "}, "release"},
		{"bitbucket", map[string]any{"branch": "main"}, map[string]any{"branch": ""}, "main"},
		{"ado_repos", map[string]any{"active_branch": "next"}, nil, "next"},
		{"github", nil, nil, ""},
		{"jira", map[string]any{"branch": "x"}, map[string]any{"branch": "y"}, ""},
	}
	for _, c := range cases {
		if got := Branch(c.toolkitType, c.settings, c.arguments); got != c.want {
			t.Fatalf("%s %v %v: got %q, want %q", c.toolkitType, c.settings, c.arguments, got, c.want)
		}
	}
}
