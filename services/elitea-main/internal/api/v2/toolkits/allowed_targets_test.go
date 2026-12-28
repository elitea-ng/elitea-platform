package toolkits_test

// The allowed-targets list of a toolkit (ADR-0044 amendment 2, #4582): the
// settings form of every family that has targets offers it as an optional
// field, a list saves and reads back, a default outside a non-empty list is
// refused at save, and a toolkit with no list saves exactly as before.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// targetFamily is one family with targets: the settings that make a valid
// toolkit, the default those settings name, and a list that holds it.
type targetFamily struct {
	toolkitType string
	settings    string
	list        string
	outside     string
	itemType    string
}

var targetFamilies = []targetFamily{
	{"github", `"github_configuration": {"elitea_title": "c", "private": false}, "repository": "acme/widgets"`,
		`["acme/*", "other/tool"]`, `["other/tool"]`, "string"},
	{"bitbucket", `"bitbucket_configuration": {"elitea_title": "c", "private": false}, "project": "PRJ", "repository": "app"`,
		`["PRJ/app", "PRJ/lib"]`, `["PRJ/lib"]`, "string"},
	{"ado_repos", `"ado_configuration": {"elitea_title": "c", "private": false}, "project": "Proj", "repository_id": "Repo"`,
		`["Proj"]`, `["Other"]`, "string"},
	{"ado_boards", `"ado_configuration": {"elitea_title": "c", "private": false}, "project": "Proj"`,
		`["Proj", "Other"]`, `["Other"]`, "string"},
	{"ado_plans", `"ado_configuration": {"elitea_title": "c", "private": false}, "project": "Proj"`,
		`["Proj"]`, `["Other"]`, "string"},
	{"ado_wiki", `"ado_configuration": {"elitea_title": "c", "private": false}, "project": "Proj"`,
		`["Proj"]`, `["Other"]`, "string"},
	{"qtest", `"qtest_configuration": {"elitea_title": "c", "private": false}, "qtest_project_id": 7`,
		`[7, 8]`, `[8]`, "integer"},
}

func TestEveryFamilyWithTargetsOffersTheAllowedTargetsSetting(t *testing.T) {
	t.Parallel()
	body := getToolkitTypeCatalogue(t, catalogueOptions(t, "rust")...)
	for _, family := range targetFamilies {
		schema := typeSchemaOf(t, body, family.toolkitType)
		properties, _ := schema["properties"].(map[string]any)
		field, ok := properties["allowed_targets"].(map[string]any)
		if !ok {
			t.Errorf("%s settings have no allowed_targets; have %v", family.toolkitType, keysOf(properties))
			continue
		}
		// An optional list that reads as empty: no default value, and not
		// required, so a toolkit saved without it stays valid.
		if value, hasDefault := field["default"]; !hasDefault || value != nil {
			t.Errorf("%s allowed_targets = %#v, want a null default", family.toolkitType, field)
		}
		if required, _ := schema["required"].([]any); slices.Contains(required, any("allowed_targets")) {
			t.Errorf("%s requires allowed_targets: %v", family.toolkitType, required)
		}
		anyOf, _ := field["anyOf"].([]any)
		first, _ := anyOf[0].(map[string]any)
		items, _ := first["items"].(map[string]any)
		if first["type"] != "array" || items["type"] != family.itemType {
			t.Errorf("%s allowed_targets = %#v, want a list of %s", family.toolkitType, field, family.itemType)
		}
	}
	if properties, _ := typeSchemaOf(t, body, "jira")["properties"].(map[string]any); properties["allowed_targets"] != nil {
		t.Error("jira has no targets, and was given a list")
	}
}

func TestAListSavesAndReadsBackForEachFamily(t *testing.T) {
	t.Parallel()
	for _, family := range targetFamilies {
		t.Run(family.toolkitType, func(t *testing.T) {
			t.Parallel()
			payload := `{"name": "kit", "type": "` + family.toolkitType + `", "settings": {` + family.settings +
				`, "allowed_targets": ` + family.list + `}}`
			repo := &defaultsRecordingRepo{storedType: family.toolkitType}
			recorder := postToolkit(t, newDefaultsRouter(t, repo), payload)
			if recorder.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
			}
			if len(repo.creates) != 1 {
				t.Fatalf("%d writes, want 1", len(repo.creates))
			}
			var want any
			if err := json.Unmarshal([]byte(family.list), &want); err != nil {
				t.Fatal(err)
			}
			wantJSON, _ := json.Marshal(want)
			got, _ := json.Marshal(writtenSettings(t, repo.creates[0])["allowed_targets"])
			if string(got) != string(wantJSON) {
				t.Fatalf("stored allowed_targets = %s, want %s", got, wantJSON)
			}
		})
	}
}

func TestADefaultOutsideTheListIsNotSavedOnCreateOrUpdate(t *testing.T) {
	t.Parallel()
	for _, family := range targetFamilies {
		t.Run(family.toolkitType, func(t *testing.T) {
			t.Parallel()
			settings := `{` + family.settings + `, "allowed_targets": ` + family.outside + `}`
			repo := &defaultsRecordingRepo{storedType: family.toolkitType}
			router := newDefaultsRouter(t, repo)
			created := postToolkit(t, router, `{"name": "kit", "type": "`+family.toolkitType+`", "settings": `+settings+`}`)
			assertTargetsRefused(t, created, faults.ToolkitDefaultTargetOutsideAllowedTargets, "create")

			request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011",
				bytes.NewBufferString(`{"settings": `+settings+`}`))
			request.Header.Set("Content-Type", "application/json")
			updated := httptest.NewRecorder()
			router.ServeHTTP(updated, request)
			assertTargetsRefused(t, updated, faults.ToolkitDefaultTargetOutsideAllowedTargets, "update")
			if len(repo.creates)+len(repo.updates) != 0 {
				t.Fatal("a refused save was written")
			}
		})
	}
}

func TestAListInTheWrongFormIsNotSaved(t *testing.T) {
	t.Parallel()
	const github = `"github_configuration": {"elitea_title": "c", "private": false}, "repository": "acme/widgets"`
	for name, list := range map[string]string{
		"not a list":          `"acme/widgets"`,
		"an owner alone":      `["acme"]`,
		"a number":            `[5]`,
		"too many segments":   `["acme/widgets/x"]`,
		"a pattern with tail": `["acme/*/x"]`,
	} {
		repo := &defaultsRecordingRepo{storedType: "github"}
		recorder := postToolkit(t, newDefaultsRouter(t, repo),
			`{"name": "kit", "type": "github", "settings": {`+github+`, "allowed_targets": `+list+`}}`)
		assertTargetsRefused(t, recorder, faults.ToolkitAllowedTargetsInvalid, name)
		if len(repo.creates) != 0 {
			t.Fatalf("%s: a refused save was written", name)
		}
	}
	// qTest reads numbers only.
	repo := &defaultsRecordingRepo{storedType: "qtest"}
	recorder := postToolkit(t, newDefaultsRouter(t, repo),
		`{"name": "kit", "type": "qtest", "settings": {"qtest_configuration": {"elitea_title": "c", "private": false}, "qtest_project_id": 7, "allowed_targets": ["seven"]}}`)
	assertTargetsRefused(t, recorder, faults.ToolkitAllowedTargetsInvalid, "qtest text")
}

// A toolkit with no list, a null list or an empty list saves as before: the
// setting is not added, and a default is never judged against nothing.
func TestAToolkitWithNoListSavesAsBefore(t *testing.T) {
	t.Parallel()
	const github = `"github_configuration": {"elitea_title": "c", "private": false}, "repository": "acme/widgets"`
	for name, extra := range map[string]string{
		"absent": ``,
		"null":   `, "allowed_targets": null`,
		"empty":  `, "allowed_targets": []`,
	} {
		repo := &defaultsRecordingRepo{storedType: "github"}
		recorder := postToolkit(t, newDefaultsRouter(t, repo),
			`{"name": "kit", "type": "github", "settings": {`+github+extra+`}}`)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("%s: status = %d, want 201; body=%s", name, recorder.Code, recorder.Body.String())
		}
		stored := writtenSettings(t, repo.creates[0])
		if name == "absent" {
			if _, added := stored["allowed_targets"]; added {
				t.Fatalf("absent: a default added allowed_targets: %v", stored["allowed_targets"])
			}
		}
	}
	// Another type is not judged by the list.
	repo := &defaultsRecordingRepo{storedType: "jira"}
	if recorder := postToolkit(t, newDefaultsRouter(t, repo),
		`{"name": "j", "type": "jira", "settings": {"allowed_targets": "anything"}}`); recorder.Code == http.StatusBadRequest &&
		bytes.Contains(recorder.Body.Bytes(), []byte("allowed_targets")) {
		t.Fatalf("jira was judged by the list: %s", recorder.Body.String())
	}
}

func assertTargetsRefused(t *testing.T, recorder *httptest.ResponseRecorder, code faults.Code, label string) {
	t.Helper()
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("%s: status = %d, want 400; body=%s", label, recorder.Code, recorder.Body.String())
	}
	var body struct {
		SettingsErrors []struct {
			Loc  []string `json:"loc"`
			Code string   `json:"code"`
		} `json:"settings_errors"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: body %s: %v", label, recorder.Body.String(), err)
	}
	if len(body.SettingsErrors) != 1 || body.SettingsErrors[0].Code != string(code) ||
		len(body.SettingsErrors[0].Loc) != 2 || body.SettingsErrors[0].Loc[1] != "allowed_targets" {
		t.Fatalf("%s: settings_errors = %+v, want %s", label, body.SettingsErrors, code)
	}
}
