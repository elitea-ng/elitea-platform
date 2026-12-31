package toolkits_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

func TestAnUnknownAccessIsNotSavedOnCreateOrUpdate(t *testing.T) {
	t.Parallel()
	for _, value := range []string{`"write"`, `"READ_ONLY"`, `""`, `true`, `["read_write"]`} {
		repo := &defaultsRecordingRepo{storedType: "outlook"}
		router := newDefaultsRouter(t, repo)
		settings := `{"access": ` + value + `}`
		assertAccessRefused(t, postToolkit(t, router, `{"name": "kit", "type": "outlook", "settings": `+settings+`}`), "create "+value)

		updated := putAccess(router, settings)
		assertAccessRefused(t, updated, "update "+value)
		if len(repo.creates)+len(repo.updates) != 0 {
			t.Fatalf("%s: a refused save was written", value)
		}
	}
}

// The access check runs before the type is looked up, so it is judged here on
// its own: whatever else a save is refused for, it is not this.
func TestAKnownOrAbsentAccessIsNotRefused(t *testing.T) {
	t.Parallel()
	for _, settings := range []string{`{"access": "read_only"}`, `{"access": "read_write"}`, `{"access": null}`, `{}`} {
		repo := &defaultsRecordingRepo{storedType: "outlook"}
		recorder := putAccess(newDefaultsRouter(t, repo), settings)
		if bytes.Contains(recorder.Body.Bytes(), []byte(faults.ToolkitAccessInvalid)) {
			t.Errorf("%s was refused: %s", settings, recorder.Body.String())
		}
	}
}

// A type without the setting keeps whatever its own setting named access holds.
func TestATypeWithoutTheSettingKeepsItsOwnAccessValue(t *testing.T) {
	t.Parallel()
	repo := &defaultsRecordingRepo{storedType: "custom"}
	recorder := postToolkit(t, newDefaultsRouter(t, repo), `{"name": "kit", "type": "custom", "settings": {"access": "anything"}}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
}

// A SharePoint toolkit with no value can change files, so a save never leaves
// the value out: a new toolkit starts read only and an existing one keeps the
// access it has.
func TestASaveSettlesTheAccessOfASharePointToolkit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, settings, want string }{
		{"no value", `{}`, "read_only"},
		{"null", `{"access": null}`, "read_only"},
		{"read and write", `{"access": "read_write"}`, "read_write"},
	} {
		repo := &defaultsRecordingRepo{}
		recorder := postToolkit(t, newDefaultsRouter(t, repo), `{"name": "kit", "type": "sharepoint", "settings": `+tc.settings+`}`)
		if len(repo.creates) != 1 {
			t.Fatalf("create with %s: status %d, body %s", tc.name, recorder.Code, recorder.Body.String())
		}
		if got := writtenSettings(t, repo.creates[0])["access"]; got != tc.want {
			t.Errorf("create with %s wrote access %v, want %s", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name     string
		stored   map[string]any
		settings string
		want     string
	}{
		{"older toolkit", map[string]any{}, `{}`, "read_write"},
		{"older toolkit, null", map[string]any{"access": nil}, `{"access": null}`, "read_write"},
		{"read only toolkit", map[string]any{"access": "read_only"}, `{}`, "read_only"},
		{"unknown stored value", map[string]any{"access": "write"}, `{}`, "read_only"},
		{"a choice", map[string]any{}, `{"access": "read_only"}`, "read_only"},
	} {
		repo := &defaultsRecordingRepo{storedType: "sharepoint", storedSettings: tc.stored}
		recorder := putAccess(newDefaultsRouter(t, repo), tc.settings)
		if len(repo.updates) != 1 {
			t.Fatalf("update of %s: status %d, body %s", tc.name, recorder.Code, recorder.Body.String())
		}
		if got := writtenSettings(t, repo.updates[0])["access"]; got != tc.want {
			t.Errorf("update of %s wrote access %v, want %s", tc.name, got, tc.want)
		}
	}
}

// putAccess saves the settings of a stored toolkit.
func putAccess(router http.Handler, settings string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000011",
		bytes.NewBufferString(`{"settings": `+settings+`}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func assertAccessRefused(t *testing.T, recorder *httptest.ResponseRecorder, label string) {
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
	if len(body.SettingsErrors) != 1 || body.SettingsErrors[0].Code != string(faults.ToolkitAccessInvalid) ||
		len(body.SettingsErrors[0].Loc) != 2 || body.SettingsErrors[0].Loc[1] != "access" {
		t.Fatalf("%s: settings_errors = %s", label, recorder.Body.String())
	}
}
