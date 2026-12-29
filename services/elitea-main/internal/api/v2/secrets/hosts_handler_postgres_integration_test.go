package secrets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// hostsRoute calls one handler the way the router does.
func hostsRoute(h *Handler, method string, fn http.HandlerFunc, project, name, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/", strings.NewReader(body))
	route := chi.NewRouteContext()
	route.URLParams.Add("projectID", project)
	route.URLParams.Add("name", name)
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, route))
	response := httptest.NewRecorder()
	fn(response, request)
	return response
}

// The list of allowed hosts through the routes: it is stored with the secret
// and normalised, kept by a value change and by a rename, removed by a delete,
// audited with the old and the new list and never the value, and refused on a
// name the platform reads. Each step fails without the change it names.
func TestAllowedHostsThroughTheHandler(t *testing.T) {
	pool := newSecretsPool(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(7).String()
	h := NewHandler(pool)
	if err := h.writeVaultCtx(ctx, project, vaultData{Secrets: map[string]string{}, HiddenSecrets: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	var events []securityaudit.SecurityEvent
	appendHostsEvent = func(_ context.Context, _ pgx.Tx, event securityaudit.SecurityEvent) error {
		events = append(events, event)
		return nil
	}
	t.Cleanup(func() {
		appendHostsEvent = func(ctx context.Context, tx pgx.Tx, event securityaudit.SecurityEvent) error {
			appender, err := secretHostsAppender()
			if err != nil {
				return err
			}
			_, err = appender.AppendRecord(ctx, tx, event)
			return err
		}
	})
	hostsOf := func(name string) []string {
		t.Helper()
		vault, err := h.readVaultCtx(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		return vault.hostsOf(name)
	}

	// Create: the list is normalised and stored; the audit carries the list, not the value.
	response := hostsRoute(h, http.MethodPost, h.Create, project, "", `{"name":"api_key","value":"the-secret-value","allowed_hosts":["API.Example.com.","*.example.org"]}`)
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("create: %d %s", response.Code, response.Body)
	}
	if got := hostsOf("api_key"); !reflect.DeepEqual(got, []string{"api.example.com", "*.example.org"}) {
		t.Fatalf("stored list = %v", got)
	}
	if len(events) != 1 || events[0].Action != ActionSecretHostsChanged || events[0].ResourceID != "api_key" {
		t.Fatalf("audit = %+v", events)
	}
	raw, _ := json.Marshal(events[0])
	if strings.Contains(string(raw), "the-secret-value") || !strings.Contains(string(raw), "new:api.example.com") || !strings.Contains(string(raw), "old:none") {
		t.Fatalf("the event must carry the lists and never the value: %s", raw)
	}

	// A bad entry is a 400 and changes nothing.
	response = hostsRoute(h, http.MethodPost, h.Create, project, "", `{"name":"bad","value":"v","allowed_hosts":["https://api.example.com"]}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("a scheme in an entry: %d %s", response.Code, response.Body)
	}

	// A value change without a list keeps the list; the audit has no new event.
	response = hostsRoute(h, http.MethodPut, h.Update, project, "api_key", `{"value":"rotated"}`)
	if response.Code != http.StatusOK || !reflect.DeepEqual(hostsOf("api_key"), []string{"api.example.com", "*.example.org"}) || len(events) != 1 {
		t.Fatalf("value change: %d %s hosts=%v events=%d", response.Code, response.Body, hostsOf("api_key"), len(events))
	}

	// A list change alone (no value) keeps the value and audits old and new.
	response = hostsRoute(h, http.MethodPut, h.Update, project, "api_key", `{"allowed_hosts":["other.example.com"]}`)
	if response.Code != http.StatusOK || !reflect.DeepEqual(hostsOf("api_key"), []string{"other.example.com"}) || len(events) != 2 {
		t.Fatalf("list change: %d %s hosts=%v events=%d", response.Code, response.Body, hostsOf("api_key"), len(events))
	}
	vault, _ := h.readVaultCtx(ctx, project)
	if vault.Secrets["api_key"] != "rotated" {
		t.Fatalf("a list-only change must keep the value")
	}

	// A rename keeps the list under the new name.
	response = hostsRoute(h, http.MethodPut, h.Update, project, "api_key", `{"name":"api_key_2"}`)
	if response.Code != http.StatusOK || !reflect.DeepEqual(hostsOf("api_key_2"), []string{"other.example.com"}) || len(hostsOf("api_key")) != 0 {
		t.Fatalf("rename: %d %s", response.Code, response.Body)
	}

	// The SDK route refuses a secret with a list; the person's own read returns it.
	response = hostsRoute(h, http.MethodGet, h.GetForRuntime, project, "api_key_2", "")
	if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "rotated") || !strings.Contains(response.Body.String(), "secret.destination_unknown") {
		t.Fatalf("runtime route: %d %s", response.Code, response.Body)
	}
	response = hostsRoute(h, http.MethodGet, h.Get, project, "api_key_2", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "rotated") {
		t.Fatalf("show value: %d %s", response.Code, response.Body)
	}

	// A name the platform reads takes no list, on create, on update and on rename.
	for _, body := range []string{
		`{"name":"context_manager","value":"true","allowed_hosts":["a.example.com"]}`,
		`{"name":"secrets_header_value","value":"v","allowed_hosts":["a.example.com"]}`,
	} {
		if response = hostsRoute(h, http.MethodPost, h.Create, project, "", body); response.Code != http.StatusBadRequest {
			t.Fatalf("reserved create: %d %s", response.Code, response.Body)
		}
	}
	if response = hostsRoute(h, http.MethodPut, h.Update, project, "api_key_2", `{"name":"context_manager"}`); response.Code != http.StatusBadRequest {
		t.Fatalf("a rename of a listed secret onto a reserved name: %d %s", response.Code, response.Body)
	}

	// A delete removes the list with the secret.
	response = hostsRoute(h, http.MethodDelete, h.Delete, project, "api_key_2", "")
	if response.Code >= 300 || len(hostsOf("api_key_2")) != 0 {
		t.Fatalf("delete: %d %s", response.Code, response.Body)
	}
	vault, _ = h.readVaultCtx(ctx, project)
	if len(vault.AllowedHosts) != 0 {
		t.Fatalf("the list outlived the secret: %v", vault.AllowedHosts)
	}
}
