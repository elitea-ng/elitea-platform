package configurations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"reflect"
	"strings"
	"testing"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
)

// A saved credential value stays with the address it was entered for, on
// every route that can name it.
func TestASavedConfigurationKeepsItsValueWithItsAddress(t *testing.T) {
	pool := newStoredCheckPool(t)
	router := storedCheckRouter(t, pool, &fakeConnectionChecker{})
	list := fmt.Sprintf("/api/v2/configurations/configurations/%s", storedCheckProject.String())
	const one, two = "https://one.example.test", "https://two.example.test"

	created := purgeDo(t, router, http.MethodPost, list, map[string]any{
		"elitea_title": "code", "label": "code", "type": "github", "section": "ai_credentials",
		"data": map[string]any{"base_url": one, "access_token": "typed-value-1"},
	})
	var row struct {
		ID   objectids.ConfigurationID `json:"id"`
		Data map[string]any            `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &row); err != nil || row.ID == (objectids.ConfigurationID{}) {
		t.Fatalf("create answered %d: %s", created.Code, created.Body)
	}
	var saved string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT data->>'access_token' FROM %s.configuration WHERE id = $1`, schemaOf(storedCheckProject)), row.ID).Scan(&saved); err != nil ||
		!savedvalue.IsSealed(saved) {
		t.Fatalf("the row holds %q (%v)", saved, err)
	}
	data := func(address, value string) map[string]any {
		return map[string]any{"base_url": address, "access_token": value}
	}
	path := purgeConfigurationPath(row.ID)
	check := fmt.Sprintf("/api/v2/configurations/check_connection/%s/github", storedCheckProject.String())
	for _, step := range []struct {
		name, method, path string
		body               any
		refused            bool
	}{
		{"new address", http.MethodPut, path, map[string]any{"data": data(two, saved)}, true},
		{"new type", http.MethodPut, path, map[string]any{"type": "gitlab"}, true},
		{"mark", http.MethodPut, path, map[string]any{"data": data(one, savedvalue.Mark)}, true},
		{"new row", http.MethodPost, list, map[string]any{"elitea_title": "copy", "label": "copy", "type": "github", "data": data(one, saved)}, true},
		{"test of a new address", http.MethodPost, check, data(two, saved), true},
		{"test of the saved address", http.MethodPost, check, data(one, saved), false},
		{"same address", http.MethodPut, path, map[string]any{"label": "renamed", "data": data(one, saved)}, false},
		{"rename", http.MethodPut, path, map[string]any{"label": "again"}, false},
		{"new address and value", http.MethodPut, path, map[string]any{"data": data(two, "typed-value-2")}, false},
	} {
		recorder := purgeDo(t, router, step.method, step.path, step.body)
		if refused := strings.Contains(recorder.Body.String(), savedvalue.ReentryCode); refused != step.refused {
			t.Errorf("%s answered %d: %s", step.name, recorder.Code, recorder.Body)
		} else if refused && recorder.Code != http.StatusBadRequest {
			t.Errorf("%s answered %d, want 400", step.name, recorder.Code)
		} else if step.method == http.MethodPut && !refused && recorder.Code != http.StatusOK {
			t.Errorf("%s answered %d: %s", step.name, recorder.Code, recorder.Body)
		}
	}
}

type rowAnnouncements struct{ rows []string }

func (a *rowAnnouncements) RowChanged(_ context.Context, _ objectids.ProjectID, id string) {
	a.rows = append(a.rows, id)
}
func (*rowAnnouncements) VaultChanged(context.Context, objectids.ProjectID)  {}
func (*rowAnnouncements) ModelsChanged(context.Context, objectids.ProjectID) {}

// A refused save of a platform provider leaves the row as it was, tells the
// gateway nothing, and the stored connection still goes to the old address
// with the old key.
func TestAPlatformProviderKeepsItsKeyWithItsAddress(t *testing.T) {
	pool := newStoredCheckPool(t)
	const one, two = "https://one.example.test/v1", "https://two.example.test/v1"
	for _, form := range []struct{ name, stored string }{
		{"sealed", ""}, {"named", "{{secret.team_key}}"}, {"older", "plain-value-1"},
	} {
		t.Run(form.name, func(t *testing.T) {
			checker, announced := &fakeConnectionChecker{}, &rowAnnouncements{}
			router := storedCheckRouter(t, pool, checker, handler.WithCredentialChanges(announced))
			id := createAdminProvider(t, router, map[string]any{
				"elitea_title": "moved_" + form.name, "type": "vllm",
				"data": map[string]any{"api_base": one, "api_key": "typed-value-1"},
			})
			if form.stored != "" {
				if _, err := pool.Exec(context.Background(), fmt.Sprintf(
					`UPDATE %s.configuration SET data = jsonb_set(data, '{api_key}', to_jsonb($2::text)) WHERE id = $1`,
					schemaOf(storedCheckProject)), id, form.stored); err != nil {
					t.Fatal(err)
				}
			}
			before := storedProviderData(t, pool, id)
			path := fmt.Sprintf("/api/v2/console/gateway/providers/%s", id)
			for name, body := range map[string]map[string]any{
				"address":          {"data": map[string]any{"api_base": two}},
				"address and type": {"type": "open_ai", "data": map[string]any{"api_base": two}},
				"type":             {"type": "open_ai"},
				"no address":       {"data": map[string]any{"api_base": ""}},
			} {
				answer := adminProviderDo(t, router, http.MethodPut, path, body)
				if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), savedvalue.ReentryCode) ||
					!strings.Contains(answer.Body.String(), `"field":"data.api_key"`) {
					t.Errorf("%s answered %d: %s", name, answer.Code, answer.Body)
				}
			}
			if after := storedProviderData(t, pool, id); !reflect.DeepEqual(before, after) {
				t.Error("a refused save changed the row")
			}
			if len(announced.rows) != 0 {
				t.Errorf("a refused save announced %v", announced.rows)
			}
			if form.name == "sealed" {
				adminProviderDo(t, router, http.MethodPost, path+"/check", nil)
				calls := checker.recordedCalls()
				if len(calls) != 1 || calls[0].data["api_base"] != one || calls[0].data["api_key"] != "typed-value-1" {
					t.Errorf("the stored connection did not keep the old address and key (%d calls)", len(calls))
				}
			}
			for _, body := range []map[string]any{
				{"data": map[string]any{"api_base": one, "use_anthropic_endpoints": true}},
				{"data": map[string]any{"api_base": one, "api_key": "typed-value-2"}},
				{"data": map[string]any{"api_base": two, "api_key": "typed-value-3"}},
			} {
				if answer := adminProviderDo(t, router, http.MethodPut, path, body); answer.Code != http.StatusOK {
					t.Errorf("an accepted save answered %d: %s", answer.Code, answer.Body)
				}
			}
			if len(announced.rows) != 3 {
				t.Errorf("announced %v, want the three accepted saves", announced.rows)
			}
		})
	}
}

// A provider with no key moves freely: the dash is the platform's mark for no
// value. A key under the older name is asked for as api_key, and a new key
// replaces it.
func TestAPlatformProviderOfAnOlderReleaseMoves(t *testing.T) {
	pool := newStoredCheckPool(t)
	router := storedCheckRouter(t, pool, &fakeConnectionChecker{})
	for _, test := range []struct {
		name, data string
		refused    bool
	}{
		{"dash", `{"api_base":"https://one.example.test","api_key":"-"}`, false},
		{"older_name", `{"api_base":"https://one.example.test","api_token":"{{secret.team_key}}"}`, true},
	} {
		id := createAdminProvider(t, router, map[string]any{
			"elitea_title": test.name, "type": "vllm", "data": map[string]any{"api_base": "https://one.example.test"}})
		if _, err := pool.Exec(context.Background(), fmt.Sprintf(
			`UPDATE %s.configuration SET data = $2::jsonb WHERE id = $1`, schemaOf(storedCheckProject)), id, test.data); err != nil {
			t.Fatal(err)
		}
		path := fmt.Sprintf("/api/v2/console/gateway/providers/%s", id)
		moved := map[string]any{"api_base": "https://two.example.test"}
		answer := adminProviderDo(t, router, http.MethodPut, path, map[string]any{"data": moved})
		if refused := strings.Contains(answer.Body.String(), `"field":"data.api_key"`); refused != test.refused {
			t.Errorf("%s answered %d: %s", test.name, answer.Code, answer.Body)
		}
		moved["api_key"] = "typed-value-1"
		answer = adminProviderDo(t, router, http.MethodPut, path, map[string]any{"data": moved})
		data := storedProviderData(t, pool, id)
		if _, older := data["api_token"]; answer.Code != http.StatusOK || older || !savedvalue.IsSealed(data["api_key"]) {
			t.Errorf("%s with a new key answered %d", test.name, answer.Code)
		}
	}
}

// A provider with workload identity has no key to enter again.
func TestAKeylessProviderMovesWithoutAKey(t *testing.T) {
	pool := newStoredCheckPool(t)
	router := storedCheckRouter(t, pool, &fakeConnectionChecker{})
	id := createAdminProvider(t, router, map[string]any{
		"elitea_title": "keyless", "type": "ai_dial",
		"data": map[string]any{"api_base": "https://one.example.test", "api_key": "typed-value-1"},
	})
	path := fmt.Sprintf("/api/v2/console/gateway/providers/%s", id)
	for _, address := range []string{"https://two.example.test", "https://three.example.test"} {
		answer := adminProviderDo(t, router, http.MethodPut, path, map[string]any{
			"data": map[string]any{"api_base": address, "auth_mode": "workload_identity"}})
		if answer.Code != http.StatusOK {
			t.Fatalf("%s answered %d: %s", address, answer.Code, answer.Body)
		}
	}
	answer := adminProviderDo(t, router, http.MethodPut, path, map[string]any{
		"data": map[string]any{"auth_mode": "key", "api_key": "typed-value-2"}})
	if data := storedProviderData(t, pool, id); answer.Code != http.StatusOK || data["api_base"] != "https://three.example.test" ||
		!savedvalue.IsSealed(data["api_key"]) {
		t.Fatalf("back to a key answered %d", answer.Code)
	}
}

// The project routes and the test of an unsaved form follow the same rule
// for a model provider's credential.
func TestAProjectProviderCredentialKeepsItsKeyWithItsAddress(t *testing.T) {
	pool := newStoredCheckPool(t)
	router := storedCheckRouter(t, pool, &fakeConnectionChecker{result: handler.ConnectionCheckResult{Success: true}})
	const one, two = "https://one.example.test/v1", "https://two.example.test/v1"
	id := createAdminProvider(t, router, map[string]any{
		"elitea_title": "project_provider", "type": "open_ai",
		"data": map[string]any{"api_base": one, "api_key": "typed-value-1"},
	})
	saved := sealedReference(t, storedProviderData(t, pool, id), "api_key")
	list := fmt.Sprintf("/api/v2/configurations/configurations/%s", storedCheckProject.String())
	check := fmt.Sprintf("/api/v2/configurations/check_connection/%s/open_ai", storedCheckProject.String())
	data := func(address string) map[string]any { return map[string]any{"api_base": address, "api_key": saved} }
	for _, step := range []struct {
		name, method, path string
		body               any
		refused            bool
	}{
		{"new address", http.MethodPut, purgeConfigurationPath(id), map[string]any{"data": data(two)}, true},
		{"new type", http.MethodPut, purgeConfigurationPath(id), map[string]any{"type": "anthropic"}, true},
		{"new row", http.MethodPost, list, map[string]any{
			"elitea_title": "copy", "label": "copy", "type": "open_ai", "data": data(one)}, true},
		{"test of a new address", http.MethodPost, check, data(two), true},
		{"test of the saved address", http.MethodPost, check, data(one), false},
		{"same address", http.MethodPut, purgeConfigurationPath(id), map[string]any{"data": data(one)}, false},
	} {
		answer := purgeDo(t, router, step.method, step.path, step.body)
		if refused := strings.Contains(answer.Body.String(), savedvalue.ReentryCode); refused != step.refused {
			t.Errorf("%s answered %d: %s", step.name, answer.Code, answer.Body)
		} else if !refused && answer.Code != http.StatusOK {
			t.Errorf("%s answered %d: %s", step.name, answer.Code, answer.Body)
		}
	}
}
