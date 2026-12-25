package analytics

// The Users tab's detail branch (ADR-0058 E10.6, issue 2478). It used to answer
// empty lists whatever the person had done, and the screen drew that as "no
// activity". These cases pin the SHAPE: a dimension that is not recorded has a
// false flag and NO list key; a recorded one has its list, even when empty.

import (
	"context"
	"net/http"
	"testing"

	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type userDetailRepo struct {
	stubRepo
	detail domain.UserDetail
	asked  *objectids.UserID
}

func (r userDetailRepo) GetUserDetail(_ context.Context, _ domain.QueryParams, userID objectids.UserID) (domain.UserDetail, error) {
	if r.asked != nil {
		*r.asked = userID
	}
	return r.detail, nil
}

func TestUserDetailOmitsAnUnrecordedDimension(t *testing.T) {
	t.Parallel()

	var asked objectids.UserID
	repo := userDetailRepo{asked: &asked, detail: domain.UserDetail{
		EntityName: "Ada Lovelace",
		Daily:      []domain.UserDailyPoint{{Date: "2026-08-19", LLM: 12}},
	}}
	rec, body := do(t, repo, "/users?user_id=00000000-0000-0000-0000-000000000041")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %v", rec.Code, body)
	}
	if asked != objectids.UserIDFromTestNumber(41) {
		t.Fatalf("repository asked for user %s, want 41", asked)
	}
	if body["entity_name"] != "Ada Lovelace" {
		t.Fatalf("entity_name = %v", body["entity_name"])
	}
	for _, flag := range []string{"tool_dimension_available", "agent_dimension_available"} {
		if body[flag] != false {
			t.Errorf("%s = %#v, want false", flag, body[flag])
		}
	}
	for _, key := range []string{"tools", "agents"} {
		if _, present := body[key]; present {
			t.Errorf("%s is present for an unrecorded dimension: %v", key, body[key])
		}
	}
	days, _ := body["daily_usage"].([]any)
	if len(days) != 1 {
		t.Fatalf("daily_usage = %#v, want one day", body["daily_usage"])
	}
	day, _ := days[0].(map[string]any)
	if day["llm"] != float64(12) {
		t.Fatalf("llm = %v, want 12", day["llm"])
	}
	if _, present := day["tool"]; present {
		t.Fatalf("an unrecorded tool series is drawn as a count: %v", day)
	}
}

func TestUserDetailKeepsARecordedEmptyList(t *testing.T) {
	t.Parallel()

	zero := int64(0)
	repo := userDetailRepo{detail: domain.UserDetail{
		EntityName: "ada@example.com",
		Daily:      []domain.UserDailyPoint{{Date: "2026-08-19", LLM: 3, Tool: &zero}},
		Tools:      domain.ToolBreakdown{Available: true, Tools: nil},
		Agents: domain.AgentBreakdown{Available: true, Agents: []domain.AgentAnalytics{
			{ApplicationID: "5", Name: "Research", RunCount: 3},
		}},
	}}
	rec, body := do(t, repo, "/users?user_id=00000000-0000-0000-0000-000000000007")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %v", rec.Code, body)
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 0 {
		t.Fatalf("tools = %#v, want a present empty list", body["tools"])
	}
	agents, ok := body["agents"].([]any)
	if !ok || len(agents) != 1 {
		t.Fatalf("agents = %#v, want one agent", body["agents"])
	}
	days, _ := body["daily_usage"].([]any)
	day, _ := days[0].(map[string]any)
	if day["tool"] != float64(0) {
		t.Fatalf("tool = %#v, want a recorded zero", day["tool"])
	}
}

func TestUserDetailRefusesAMalformedUserID(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{"abc", "0", "-3"} {
		rec, body := do(t, userDetailRepo{}, "/users?user_id="+raw)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("user_id=%s answered %d, want 400", raw, rec.Code)
		}
		if body["code"] != "bad_user_id" {
			t.Errorf("user_id=%s code = %v, want bad_user_id", raw, body["code"])
		}
	}
}
