package inventory_test

// The Ask panel's saved conversation (issue 3973) at the ROUTE surface: the
// recorder is mounted on the invoke, the headers never reach the engine, and
// an investigate turn is filed under `source = 'inventory'`. The recorder's
// own decisions are tested in providerhost/chathistory.

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/providerchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/chathistory"
)

type chatStore struct {
	mutex     sync.Mutex
	questions []providerchat.Question
}

func (s *chatStore) RecordQuestion(_ context.Context, question providerchat.Question) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.questions = append(s.questions, question)
	return nil
}

func (s *chatStore) RecordAnswer(context.Context, providerchat.Answer) (bool, error) {
	return false, nil
}

func askRequest(toolkitName, toolName string) *http.Request {
	request := httptest.NewRequest(http.MethodPost,
		"/api/v2/inventory/tools/00000000-0000-0000-0000-000000000042/"+toolkitName+"/"+toolName+"/invoke",
		strings.NewReader(`{"configuration":{"application_id":"00000000-0000-0000-0000-000000000007"},"parameters":{"question":"who refunds?"}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(inventory.ChatHistory.ChatHeader, "ask-session-1")
	request.Header.Set(inventory.ChatHistory.ToolkitHeader, "00000000-0000-0000-0000-000000000007")
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	return request
}

func TestTheAskChatIsFiledUnderTheInventorySource(t *testing.T) {
	if inventory.ChatHistory.Source != providerchat.InventorySource {
		t.Fatalf("source = %q, want %q", inventory.ChatHistory.Source, providerchat.InventorySource)
	}
	if inventory.ChatHistory.ChatHeader != "X-Elitea-Inventory-Chat" ||
		inventory.ChatHistory.ToolkitHeader != "X-Elitea-Inventory-Toolkit" {
		t.Fatalf("headers = %q, %q; v2.yaml documents X-Elitea-Inventory-Chat and X-Elitea-Inventory-Toolkit",
			inventory.ChatHistory.ChatHeader, inventory.ChatHistory.ToolkitHeader)
	}
}

// The recorder is MOUNTED: an investigate invoke through the real route, with
// the real source rewrite, files its question.
func TestAnInvestigateInvokeThroughTheRouteRecordsItsQuestion(t *testing.T) {
	store := &chatStore{}
	_, cfg := provider(t, http.StatusOK)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission),
		sources(t, &countingSettings{}, &recordingMinter{}, config()),
		chathistory.New(inventory.ChatHistory, store, silent()),
		slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("compose the Inventory route: %v", err)
	}
	response := httptest.NewRecorder()
	built.ServeHTTP(response, askRequest("inventory_search", "investigate"))
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	store.mutex.Lock()
	defer store.mutex.Unlock()
	if len(store.questions) != 1 {
		t.Fatalf("recorded %d questions, want 1", len(store.questions))
	}
	got := store.questions[0]
	if got.Source != providerchat.InventorySource || got.ToolkitID != objectids.ToolkitIDFromTestNumber(7) ||
		got.ChatKey != "ask-session-1" || got.Question != "who refunds?" || got.UserID != objectids.UserIDFromTestNumber(11) {
		t.Errorf("question = %+v", got)
	}
}

// The two headers are elitea-main's bookkeeping and are stripped from EVERY
// invoke on the route, chat or not.
func TestTheAskHeadersNeverReachTheEngine(t *testing.T) {
	for _, pair := range [][2]string{{"inventory_search", "investigate"}, {"inventory", "get_stats"}} {
		t.Run(pair[0]+"/"+pair[1], func(t *testing.T) {
			seen, cfg := recordingProvider(t)
			built, err := inventory.NewRoute(cfg, authConfig(),
				permissions(inventory.ReadPermission, inventory.InvokePermission), nil,
				chathistory.New(inventory.ChatHistory, &chatStore{}, silent()), silent())
			if err != nil {
				t.Fatal(err)
			}
			built.ServeHTTP(httptest.NewRecorder(), askRequest(pair[0], pair[1]))
			if len(*seen) != 1 {
				t.Fatalf("the provider saw %d requests, want 1", len(*seen))
			}
			for _, name := range []string{inventory.ChatHistory.ChatHeader, inventory.ChatHistory.ToolkitHeader} {
				if value := (*seen)[0].header.Get(name); value != "" {
					t.Errorf("%s reached the engine as %q", name, value)
				}
			}
		})
	}
}

// A deployment with NO source expansion forwards investigate unrewritten, and
// its Ask conversations must still be saved: the plain invoke reports to the
// recorder too (material.ObservedForward).
func TestAnUnrewrittenInvestigateIsStillRecorded(t *testing.T) {
	store := &chatStore{}
	bodies, cfg := provider(t, http.StatusOK)
	built, err := inventory.NewRoute(cfg, authConfig(),
		permissions(inventory.ReadPermission, inventory.InvokePermission), nil,
		chathistory.New(inventory.ChatHistory, store, silent()), silent())
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	built.ServeHTTP(response, askRequest("inventory_search", "investigate"))
	if response.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", response.Code, response.Body.String())
	}
	if len(*bodies) != 1 || !strings.Contains((*bodies)[0], "who refunds?") {
		t.Fatalf("the engine did not receive the whole body: %v", *bodies)
	}
	store.mutex.Lock()
	defer store.mutex.Unlock()
	if len(store.questions) != 1 || store.questions[0].ToolkitID != objectids.ToolkitIDFromTestNumber(7) {
		t.Fatalf("questions = %+v, want one filed under toolkit 7", store.questions)
	}
}
