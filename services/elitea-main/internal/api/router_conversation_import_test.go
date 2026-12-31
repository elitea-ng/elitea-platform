package api

// importConversation (issue 4834) writes a new chat of the caller, so its gate
// is the create permission alone: a member without it is refused, a member
// with it reaches the handler, and another project is out of reach.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const conversationImportPath = "/api/v2/elitea_core/conversation_import/prompt_lib/00000000-0000-0000-0000-000000000007"

func TestConversationImportNeedsTheCreatePermission(t *testing.T) {
	const project = "00000000-0000-0000-0000-000000000007"

	t.Run("without it", func(t *testing.T) {
		router := newEliteaCoreProjectScopeRouter(&memberOfProject{project: project},
			fakePermissionResolver{granted: []string{"models.chat.conversation.details"}, forProject: project})
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodPost, conversationImportPath, nil)))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("with it", func(t *testing.T) {
		router := newEliteaCoreProjectScopeRouter(&memberOfProject{project: project},
			fakePermissionResolver{granted: []string{"models.chat.conversations.create"}, forProject: project})
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodPost, conversationImportPath, nil)))
		// The empty repository does not import, so the handler answers 501:
		// the gate let the request through to a registered route.
		if recorder.Code != http.StatusNotImplemented {
			t.Fatalf("status = %d, want the handler's 501; body=%s", recorder.Code, recorder.Body.String())
		}
	})

	t.Run("another project", func(t *testing.T) {
		router := newEliteaCoreProjectScopeRouter(&memberOfProject{project: project}, entitledForProjectSeven())
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodPost,
			"/api/v2/elitea_core/conversation_import/prompt_lib/00000000-0000-0000-0000-000000000008", nil)))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
		}
	})
}
