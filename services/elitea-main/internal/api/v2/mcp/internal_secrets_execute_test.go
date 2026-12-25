package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type recordingInternalSecretHandler struct {
	request   *http.Request
	operation string
	listBody  string
	calls     int
}

func (handler *recordingInternalSecretHandler) List(writer http.ResponseWriter, request *http.Request) {
	handler.record(writer, request, "list")
}

func (handler *recordingInternalSecretHandler) record(
	writer http.ResponseWriter,
	request *http.Request,
	operation string,
) {
	handler.calls++
	handler.request = request
	handler.operation = operation
	writer.Header().Set("Content-Type", "application/json")
	body := handler.listBody
	if body == "" {
		body = "[]"
	}
	_, _ = writer.Write([]byte(body))
}

func TestInternalSecretListUsesPathProjectAndAuthenticatedActor(t *testing.T) {
	handler := &recordingInternalSecretHandler{}
	executor := newHandlerInternalSecretExecutor(handler)
	result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), internalListSecrets, nil)
	if err != nil || result.status != http.StatusOK || handler.calls != 1 ||
		handler.operation != "list" || handler.request.Method != http.MethodGet {
		t.Fatalf("status=%d error=%v calls=%d operation=%q", result.status, err, handler.calls, handler.operation)
	}
	if got := chi.URLParam(handler.request, "projectID"); got != guidText(7) {
		t.Fatalf("project path ID = %q, want 7", got)
	}
	user, ok := auth.UserFromContext(handler.request.Context())
	if !ok || user.UserID != "00000000-0000-0000-0000-000000000041" {
		t.Fatalf("request actor = %+v/%v, want user 41", user, ok)
	}
}

// #3798: create and update store nothing. They answer with the Secrets
// settings link and the {{secret.NAME}} reference, and never reach the vault.
func TestInternalSecretCreateAndUpdateReturnSecureEntryLinkAndStoreNothing(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation internalSecretOperation
		arguments map[string]any
		listed    string
		link      string
		label     string
	}{
		{
			name: "create", operation: internalCreateSecret,
			arguments: map[string]any{"name": "API_TOKEN"}, listed: `[{"name":"OTHER"}]`,
			link:  "/app/settings/secrets?createSecret=1&name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007",
			label: "[Create secret API_TOKEN](/app/settings/secrets?createSecret=1&name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007)",
		},
		{
			name: "update", operation: internalUpdateSecret,
			arguments: map[string]any{"secret": "API_TOKEN", "name": "RENAMED"},
			listed:    `[{"name":"API_TOKEN","secret_name":"{{secret.API_TOKEN}}"}]`,
			link:      "/app/settings/secrets?name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007",
			label:     "[Replace secret API_TOKEN](/app/settings/secrets?name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007)",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &recordingInternalSecretHandler{listBody: test.listed}
			executor := newHandlerInternalSecretExecutor(handler)
			result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), test.operation, test.arguments)
			// The one vault call is the name check's list; nothing is written.
			if err != nil || result.status != http.StatusOK || handler.calls != 1 || handler.operation != "list" {
				t.Fatalf("status=%d error=%v handler calls=%d body=%s", result.status, err, handler.calls, result.body)
			}
			var body map[string]any
			if err := json.Unmarshal(result.body, &body); err != nil {
				t.Fatalf("decode body: %v; %s", err, result.body)
			}
			if body["status"] != "needs_user_input" || body["stored"] != false ||
				body["name"] != "API_TOKEN" || body["secret_name"] != "{{secret.API_TOKEN}}" ||
				body["link"] != test.link || body["project_id"] != guidText(7) {
				t.Fatalf("entry body = %#v", body)
			}
			tell, _ := body["tell_user"].(string)
			if !strings.Contains(tell, test.label) || !strings.Contains(tell, "{{secret.API_TOKEN}}") {
				t.Fatalf("tell_user = %q", tell)
			}
			if _, has := body["value"]; has || strings.Contains(string(result.body), "RENAMED") {
				t.Fatalf("entry body carries a value or a rename: %s", result.body)
			}
		})
	}
}

// A create for a name the project already has, and a replace for one it does
// not, answer with the other link instead of sending the person to a form that
// cannot work.
func TestInternalSecretEntryChecksTheNameAgainstTheProject(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation internalSecretOperation
		arguments map[string]any
		listed    string
		status    int
		state     string
		link      string
	}{
		{"create existing", internalCreateSecret, map[string]any{"name": "API_TOKEN"}, `[{"name":"API_TOKEN"}]`,
			http.StatusConflict, "exists", "/app/settings/secrets?name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007"},
		{"update missing", internalUpdateSecret, map[string]any{"secret": "API_TOKEN"}, `[{"name":"API_TOKEN_2"}]`,
			http.StatusNotFound, "not_found", "/app/settings/secrets?createSecret=1&name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &recordingInternalSecretHandler{listBody: test.listed}
			result, err := newHandlerInternalSecretExecutor(handler).Execute(
				context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), test.operation, test.arguments)
			var body map[string]any
			if err != nil || result.status != test.status || json.Unmarshal(result.body, &body) != nil ||
				body["status"] != test.state || body["link"] != test.link {
				t.Fatalf("status=%d error=%v body=%s", result.status, err, result.body)
			}
		})
	}
}

// #3798: an old caller that still sends `value` is refused with
// CREDENTIALS_VIA_FORM. Nothing reaches the vault and the refusal never
// repeats the value, whatever its type.
func TestInternalSecretValueArgumentIsRefusedNotStoredNotEchoed(t *testing.T) {
	const marker = "sk-private-marker-3798"
	for _, test := range []struct {
		name      string
		operation internalSecretOperation
		arguments map[string]any
		link      string
	}{
		{"create", internalCreateSecret, map[string]any{"name": "API_TOKEN", "value": marker},
			"/app/settings/secrets?createSecret=1&name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007"},
		{"update", internalUpdateSecret, map[string]any{"secret": "API_TOKEN", "value": marker},
			"/app/settings/secrets?name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007"},
		{"create null value", internalCreateSecret, map[string]any{"name": "API_TOKEN", "value": nil},
			"/app/settings/secrets?createSecret=1&name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007"},
		{"create invalid name", internalCreateSecret, map[string]any{"name": "bad-name", "value": marker},
			"/app/settings/secrets?project_id=00000000-0000-0000-0000-000000000007"},
		{"update nested value", internalUpdateSecret, map[string]any{"secret": "API_TOKEN", "value": map[string]any{"v": marker}},
			"/app/settings/secrets?name=API_TOKEN&project_id=00000000-0000-0000-0000-000000000007"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &recordingInternalSecretHandler{}
			executor := newHandlerInternalSecretExecutor(handler)
			result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), test.operation, test.arguments)
			if err != nil || result.status != http.StatusForbidden || handler.calls != 0 {
				t.Fatalf("status=%d error=%v handler calls=%d", result.status, err, handler.calls)
			}
			if strings.Contains(string(result.body), marker) || strings.Contains(string(result.body), "private") {
				t.Fatalf("refusal echoed the value: %s", result.body)
			}
			var body map[string]any
			if err := json.Unmarshal(result.body, &body); err != nil {
				t.Fatalf("decode body: %v; %s", err, result.body)
			}
			if body["code"] != ErrCodeCredentialsViaForm || body["status"] != "refused" || body["link"] != test.link {
				t.Fatalf("refusal body = %#v", body)
			}
		})
	}
}

func TestInternalSecretValidationStopsBeforeHandlerInvocation(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation internalSecretOperation
		arguments map[string]any
	}{
		{name: "create missing name", operation: internalCreateSecret, arguments: map[string]any{}},
		{name: "create invalid name", operation: internalCreateSecret, arguments: map[string]any{"name": "bad-name"}},
		{name: "update missing secret", operation: internalUpdateSecret, arguments: map[string]any{}},
		{name: "update invalid secret", operation: internalUpdateSecret, arguments: map[string]any{"secret": "../TOKEN"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &recordingInternalSecretHandler{}
			executor := newHandlerInternalSecretExecutor(handler)
			result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(41), test.operation, test.arguments)
			if err != nil || result.status != http.StatusBadRequest || handler.calls != 0 {
				t.Fatalf("status=%d error=%v calls=%d body=%s", result.status, err, handler.calls, result.body)
			}
		})
	}
}

func TestInternalSecretExecutorRejectsInvalidRequestsBeforeInvocation(t *testing.T) {
	for _, test := range []struct {
		name      string
		ctx       context.Context
		projectID int64
		actorID   objectids.UserID
		operation internalSecretOperation
	}{
		{name: "nil context", projectID: 7, actorID: objectids.UserIDFromTestNumber(41), operation: internalListSecrets},
		{name: "invalid project", ctx: context.Background(), actorID: objectids.UserIDFromTestNumber(41), operation: internalListSecrets},
		{name: "invalid actor", ctx: context.Background(), projectID: 7, operation: internalListSecrets},
		{name: "unknown operation", ctx: context.Background(), projectID: 7, actorID: objectids.UserIDFromTestNumber(41), operation: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := &recordingInternalSecretHandler{}
			executor := newHandlerInternalSecretExecutor(handler)
			if _, err := executor.Execute(test.ctx, objectids.ProjectIDFromTestNumber(uint64(test.projectID)), test.actorID, test.operation, nil); err == nil {
				t.Fatal("invalid request unexpectedly succeeded")
			}
			if handler.calls != 0 {
				t.Fatalf("handler calls = %d", handler.calls)
			}
		})
	}
}

func FuzzInternalSecretNameMatchesPublishedSchema(f *testing.F) {
	for _, seed := range []string{"A", "API_TOKEN", "abc123", "bad-name", "../TOKEN", "", "é"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		_, refusal := internalSecretName(map[string]any{"name": name}, "name")
		accepted := refusal == nil
		want := len(name) >= 1 && len(name) <= 128
		if want {
			for _, char := range name {
				if (char < 'A' || char > 'Z') && (char < 'a' || char > 'z') &&
					(char < '0' || char > '9') && char != '_' {
					want = false
					break
				}
			}
		}
		if accepted != want {
			t.Fatalf("accepted=%v want=%v name=%q", accepted, want, name)
		}
	})
}
