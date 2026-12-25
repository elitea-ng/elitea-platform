package conversations

// The run history's server-side filters (client contract 1.147, issue 3941)
// through the real List handler, against chat tables built by the tenant
// migrations themselves. Which rows a filter keeps, what `total` counts, and
// which values answer 400 are SQL and validation, so a mock cannot answer them.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"

	"github.com/jackc/pgx/v5/pgxpool"
)

// seedApplicationRun gives conversation id its application participant: the
// pipeline it runs and the saved version it pins, on the participant mapping,
// the way a schedule or a webhook (pipelinetriggers) writes it.
func seedApplicationRun(t *testing.T, pool *pgxpool.Pool, conversation objectids.ConversationID, application objectids.ApplicationID, version objectids.ApplicationVersionID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `WITH participant AS (
		INSERT INTO p_00000000000000000000000000000001.chat_participants (entity_name, entity_meta)
		VALUES ('application', jsonb_build_object('id', $1::text, 'project_id', $4::text)) RETURNING id)
		INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
		SELECT $2, id, jsonb_build_object('version_id', $3::text), now() AT TIME ZONE 'UTC' FROM participant`,
		application, conversation, version, dbtest.DefaultProject); err != nil {
		t.Fatal(err)
	}
}

// seedRunConversation is a run of pipeline `application`, the caller's own.
func seedRunConversation(t *testing.T, pool *pgxpool.Pool, name, source string, meta map[string]any) objectids.ConversationID {
	t.Helper()
	id := seedChat(t, pool, name, true, objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(7))
	encoded, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.chat_conversations SET source = $2, meta = $3::jsonb WHERE id = $1`,
		id, source, string(encoded)); err != nil {
		t.Fatal(err)
	}
	return id
}

func pipeline(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func runVersion(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func singleParticipant(application objectids.ApplicationID, version objectids.ApplicationVersionID) map[string]any {
	return map[string]any{"single_participant": map[string]any{
		"entity_name":     "application",
		"entity_meta":     map[string]any{"id": application.String()},
		"entity_settings": map[string]any{"version_id": version.String()},
	}}
}

func seedRunHistory(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	// Pipeline 5: a Test context on version 11 (hidden), a chat on version 12,
	// a schedule run on version 11 and a webhook run on version 12.
	editorTest := singleParticipant(pipeline(5), runVersion(11))
	editorTest["is_hidden"] = true
	editorTest["editor_test"] = map[string]any{
		"application_id": pipeline(5).String(), "application_version_id": runVersion(11).String(), "project_id": testProject, "actor_id": objectids.UserIDFromTestNumber(7).String(),
	}
	seedRunConversation(t, pool, "test v11", "editor_test", editorTest)
	seedRunConversation(t, pool, "chat v12", "elitea", singleParticipant(pipeline(5), runVersion(12)))
	scheduled := seedRunConversation(t, pool, "schedule v11", "pipeline_trigger",
		map[string]any{"trigger_origin": "Schedule", "schedule_id": "00000000-0000-0000-0000-000000000003"})
	seedApplicationRun(t, pool, scheduled, pipeline(5), runVersion(11))
	hooked := seedRunConversation(t, pool, "webhook v12", "pipeline_trigger",
		map[string]any{"trigger_origin": "Webhook", "trigger_id": "00000000-0000-0000-0000-000000000004"})
	seedApplicationRun(t, pool, hooked, pipeline(5), runVersion(12))
	// Pipeline 6 must never leak into pipeline 5's history.
	other := seedRunConversation(t, pool, "other schedule v11", "pipeline_trigger",
		map[string]any{"trigger_origin": "Schedule", "schedule_id": "00000000-0000-0000-0000-000000000009"})
	seedApplicationRun(t, pool, other, pipeline(6), runVersion(11))
	seedRunConversation(t, pool, "other chat v11", "elitea", singleParticipant(pipeline(6), runVersion(11)))
}

type runHistoryAnswer struct {
	status int
	total  int
	names  []string
}

func listRunHistory(t *testing.T, pool *pgxpool.Pool, query string) runHistoryAnswer {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	code, body := listRaw(t, pool, values, "00000000-0000-0000-0000-000000000007")
	answer := runHistoryAnswer{status: code}
	if code != http.StatusOK {
		return answer
	}
	var payload struct {
		Total int `json:"total"`
		Rows  []struct {
			Name string `json:"name"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	answer.total = payload.Total
	answer.names = []string{}
	for _, row := range payload.Rows {
		answer.names = append(answer.names, row.Name)
	}
	sort.Strings(answer.names)
	return answer
}

func TestRunHistoryFiltersKeepTheRunsOfOnePipelineAndTheirCountsRight(t *testing.T) {
	pool := newChangesPool(t)
	seedRunHistory(t, pool)
	pipelineQuery := "entity_name=application&entity_meta_id=" + pipeline(5).String()

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		// Unchanged: no new filter, no widening. The runs a schedule or a webhook
		// started are not in this list, as before.
		{"no run filter keeps the old list", pipelineQuery, []string{"chat v12"}},
		{"schedule", pipelineQuery + "&trigger=schedule", []string{"schedule v11"}},
		{"webhook", pipelineQuery + "&trigger=webhook", []string{"webhook v12"}},
		{"chat message", pipelineQuery + "&trigger=chat_message", []string{"chat v12"}},
		{"version 12", pipelineQuery + "&version_id=" + runVersion(12).String() + "", []string{"chat v12", "webhook v12"}},
		{"version 11 (the Test context is hidden)", pipelineQuery + "&version_id=" + runVersion(11).String() + "", []string{"schedule v11"}},
		{"version 11 hidden only", pipelineQuery + "&version_id=" + runVersion(11).String() + "&hidden=only", []string{"test v11"}},
		{"schedule on version 12", pipelineQuery + "&trigger=schedule&version_id=" + runVersion(12).String() + "", []string{}},
		{"webhook on version 12", pipelineQuery + "&trigger=webhook&version_id=" + runVersion(12).String() + "", []string{"webhook v12"}},
		{"another pipeline", "entity_name=application&entity_meta_id=" + pipeline(6).String() + "&trigger=schedule", []string{"other schedule v11"}},
		// Without an entity the trigger filter still narrows the project's list.
		{"schedule of every pipeline", "trigger=schedule", []string{"other schedule v11", "schedule v11"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listRunHistory(t, pool, tc.query)
			if got.status != http.StatusOK {
				t.Fatalf("answered %d", got.status)
			}
			if !reflect.DeepEqual(got.names, tc.want) {
				t.Errorf("names=%v, want %v", got.names, tc.want)
			}
			if got.total != len(tc.want) {
				t.Errorf("total=%d, want %d (the count must be the filter's)", got.total, len(tc.want))
			}
		})
	}

	// A page narrower than the match: total stays the match count.
	paged := listRunHistory(t, pool, pipelineQuery+"&version_id="+runVersion(12).String()+"&limit=1")
	if len(paged.names) != 1 || paged.total != 2 {
		t.Errorf("limit=1: rows=%v total=%d, want one row of a total of 2", paged.names, paged.total)
	}
	later := listRunHistory(t, pool, pipelineQuery+"&version_id="+runVersion(12).String()+"&limit=1&offset=1")
	if len(later.names) != 1 || later.total != 2 || later.names[0] == paged.names[0] {
		t.Errorf("offset=1: rows=%v total=%d, want the other match of a total of 2", later.names, later.total)
	}
}

func TestRunHistoryFiltersRefuseValuesThatAreNoFilter(t *testing.T) {
	pool := newChangesPool(t)
	seedRunHistory(t, pool)
	for _, query := range []string{
		"trigger=bogus", "trigger=", "trigger=Schedule", "trigger=chat",
		"version_id=0", "version_id=-1", "version_id=abc", "version_id=", "version_id=012",
		"version_id=1.5", "version_id=" + strings.Repeat("9", 19), "version_id=1%3B+DROP+TABLE+x",
	} {
		if got := listRunHistory(t, pool, query); got.status != http.StatusBadRequest {
			t.Errorf("%s answered %d, want 400", query, got.status)
		}
	}
}

// A cursor of a delta list is bound to the filters of that list.
func TestRunHistoryFiltersAreOnTheDeltaListIdentity(t *testing.T) {
	pool := newChangesPool(t)
	seedRunHistory(t, pool)
	page := listChanges(t, pool, "", "00000000-0000-0000-0000-000000000007", url.Values{"trigger": {"schedule"}})
	if len(page.Rows) != 2 {
		t.Fatalf("the full sync of trigger=schedule has %d rows, want 2", len(page.Rows))
	}
	code, _ := listRaw(t, pool, url.Values{"changes_since": {page.NextCursor}, "trigger": {"webhook"}}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusBadRequest {
		t.Errorf("a cursor of trigger=schedule used for trigger=webhook answered %d, want 400", code)
	}
	code, _ = listRaw(t, pool, url.Values{"changes_since": {page.NextCursor}, "trigger": {"schedule"}}, "00000000-0000-0000-0000-000000000007")
	if code != http.StatusOK {
		t.Errorf("a cursor used for its own list answered %d, want 200", code)
	}
}
