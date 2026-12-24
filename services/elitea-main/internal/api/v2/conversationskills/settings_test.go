package conversationskills

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

var settingsTarget = "/conversation_skill_settings/prompt_lib/" + project5 + "/" + testConversation.String()

func TestListCarriesTheConversationSkillSetting(t *testing.T) {
	off := false
	for name, tc := range map[string]struct {
		stored *bool
		want   bool
	}{"never changed is on": {nil, true}, "turned off": {&off, false}} {
		response := do(router(&repoStub{modelSkills: tc.stored}, allow, allow), http.MethodGet, "/conversation_skills/prompt_lib/"+project5+"/"+testConversation.String(), "")
		var body struct {
			ModelSkills *bool `json:"model_skills"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.ModelSkills == nil || *body.ModelSkills != tc.want {
			t.Errorf("%s: body = %s", name, response.Body.String())
		}
	}
}

func TestUpdateSettingsTakesABooleanAndTheWriteRule(t *testing.T) {
	repo := &repoStub{}
	if response := do(router(repo, allow, deny), http.MethodPut, settingsTarget, `{"model_skills": false}`); response.Code != http.StatusNotFound || len(repo.setTo) != 0 {
		t.Fatalf("write denied: status=%d set=%v", response.Code, repo.setTo)
	}
	for _, bad := range []string{`{}`, `{"model_skills": "off"}`, `{"model_skills": false, "x": 1}`, `nope`, `{"model_skills": null}`} {
		if response := do(router(repo, allow, allow), http.MethodPut, settingsTarget, bad); response.Code != http.StatusBadRequest {
			t.Errorf("body %s: status = %d, want 400", bad, response.Code)
		}
	}
	if len(repo.setTo) != 0 {
		t.Fatalf("a refused body stored %v", repo.setTo)
	}
	response := do(router(repo, allow, allow), http.MethodPut, settingsTarget, `{"model_skills": false}`)
	if response.Code != http.StatusOK || len(repo.setTo) != 1 || repo.setTo[0] {
		t.Fatalf("status=%d set=%v body=%s", response.Code, repo.setTo, response.Body.String())
	}
}

// ADR-0050 amendment 3, decision 8: a change of the setting is an audit event
// that names the conversation and the new value.
func TestUpdateSettingsIsAudited(t *testing.T) {
	for body, value := range map[string]string{`{"model_skills": false}`: "off", `{"model_skills": true}`: "on"} {
		request := httptest.NewRequest(http.MethodPut, settingsTarget, strings.NewReader(body))
		ctx, slot := audit.ContextWithAnnotationSlot(context.Background())
		recorder := httptest.NewRecorder()
		router(&repoStub{}, allow, allow).ServeHTTP(recorder, request.WithContext(ctx))
		annotation, ok := slot.Read()
		if !ok || annotation.EntityType != "conversation" || annotation.EntityGUID == nil || annotation.EntityGUID.String() != testConversation.String() || annotation.EntityName != "" ||
			!strings.Contains(annotation.Action, "Turned "+value) {
			t.Errorf("%s: annotation = %+v ok=%v", body, annotation, ok)
		}
	}
}
