package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/entitydiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/go-chi/chi/v5"
)

func TestInternalDiscoveryPostgresCountsVisibilityFiltersAndEnvelopes(t *testing.T) {
	t.Setenv("ELITEA_AI_PROJECT_ID", homeProjectText)
	pool := newInternalApplicationsPool(t)
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"})
	// @N stands for the GUID of the test number N; $1 is the home project.
	seedSQL := (`
 INSERT INTO ` + homeSchemaText + `.applications(id,name,description,owner_id, created_at, updated_at) VALUES
 (@10,'Visible agent','agent text',$1, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'),(@20,'Mixed pipeline','pipeline text',$1, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'),(@30,'Hidden agent','hidden text',$1, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC');
 INSERT INTO ` + homeSchemaText + `.application_versions(id,application_id,name,author_id,agent_type,status, created_at) VALUES
 (@101,@10,'base','00000000-0000-0000-0000-000000000041','openai','draft', now() AT TIME ZONE 'UTC'),(@102,@10,'published','00000000-0000-0000-0000-000000000042','openai','published', now() AT TIME ZONE 'UTC'),
 (@201,@20,'base','00000000-0000-0000-0000-000000000041','openai','draft', now() AT TIME ZONE 'UTC'),(@202,@20,'pipeline','00000000-0000-0000-0000-000000000042','pipeline','published', now() AT TIME ZONE 'UTC'),(@301,@30,'base','00000000-0000-0000-0000-000000000041','openai','draft', now() AT TIME ZONE 'UTC');
 INSERT INTO ` + homeSchemaText + `.skills(id,name,description,owner_id,author_id, created_at) VALUES (@40,'Skill option','find skill description',$1,'00000000-0000-0000-0000-000000000041', now() AT TIME ZONE 'UTC');
 INSERT INTO ` + homeSchemaText + `.skill_versions(id,skill_id,name,instructions,author_id, created_at) VALUES (@401,@40,'base','instructions','00000000-0000-0000-0000-000000000041', now() AT TIME ZONE 'UTC');
 ALTER TABLE ` + homeSchemaText + `.tags ALTER COLUMN data TYPE json USING data::json;
 INSERT INTO ` + homeSchemaText + `.tags(id,name,data) VALUES ('00000000-0000-0000-0000-000000000001','common','{"color":"blue"}'),('00000000-0000-0000-0000-000000000002','pipeline-only',NULL),('00000000-0000-0000-0000-000000000003','skill-only',NULL),('00000000-0000-0000-0000-000000000004','hidden-only',NULL),('00000000-0000-0000-0000-000000000005','unattached',NULL);
 INSERT INTO ` + homeSchemaText + `.application_version_tag_association(version_id,tag_id) VALUES (@101,'00000000-0000-0000-0000-000000000001'),(@102,'00000000-0000-0000-0000-000000000001'),(@201,'00000000-0000-0000-0000-000000000001'),(@201,'00000000-0000-0000-0000-000000000002'),(@301,'00000000-0000-0000-0000-000000000004');
 INSERT INTO ` + homeSchemaText + `.skill_version_tag_association(version_id,tag_id) VALUES (@401,'00000000-0000-0000-0000-000000000001'),(@401,'00000000-0000-0000-0000-000000000003');
 INSERT INTO ` + homeSchemaText + `.elitea_tools(id,name,type,owner_id,author_id,settings, created_at) VALUES (@50,'','github',$1,'00000000-0000-0000-0000-000000000041','{"elitea_title":"Readable toolkit","token":"secret-canary"}', now() AT TIME ZONE 'UTC');
 INSERT INTO ` + homeSchemaText + `.configuration(id,project_id,label,elitea_title,type,section,data, created_at) VALUES (gen_random_uuid(),$1,'Credential option','credential_option','github','credentials','{"token":"secret-canary"}', now() AT TIME ZONE 'UTC');
 CREATE TABLE IF NOT EXISTS ` + homeSchemaText + `.entity_folders(id integer PRIMARY KEY);
 CREATE TABLE IF NOT EXISTS ` + homeSchemaText + `.social_folder_items(folder_id integer,entity text,entity_id uuid);
 CREATE TABLE IF NOT EXISTS ` + homeSchemaText + `.folder_access_overrides(folder_id integer,user_id uuid,access_level text);
 INSERT INTO ` + homeSchemaText + `.social_folder_items(folder_id,entity,entity_id) VALUES (1,'agent',@30);
 INSERT INTO ` + homeSchemaText + `.folder_access_overrides(folder_id,user_id,access_level) VALUES (1,'00000000-0000-0000-0000-000000000041','no_access');
 INSERT INTO ` + homeSchemaText + `.social_likes(entity_name,entity_id,user_id, created_at) VALUES ('application',@10,'00000000-0000-0000-0000-000000000041', now() AT TIME ZONE 'UTC');
 `)
	err := execEach(ctx, pool, withGUIDs(seedSQL), dbtest.DefaultProject)
	if err != nil {
		t.Fatal(err)
	}
	svc := entitydiscovery.New(pool)
	page, err := svc.Tags(ctx, homeProjectText, entitydiscovery.Filters{Coverage: "application", Limit: 1000})
	if err != nil || page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].ApplicationCount == nil || *page.Rows[0].ApplicationCount != 1 {
		t.Fatalf("application tags=%+v err=%v", page, err)
	}
	pipeline, err := svc.Tags(ctx, homeProjectText, entitydiscovery.Filters{Coverage: "pipeline", Limit: 1000, Statuses: []string{"published"}, AuthorID: objectids.UserIDFromTestNumber(41)})
	if err != nil || pipeline.Total != 2 {
		t.Fatalf("mixed entity pipeline=%+v err=%v", pipeline, err)
	}
	skill, err := svc.Tags(ctx, homeProjectText, entitydiscovery.Filters{Coverage: "skill", Limit: 1000})
	if err != nil || skill.Total != 2 || skill.Rows[0].SkillCount == nil || *skill.Rows[0].SkillCount != 1 {
		t.Fatalf("skill tags=%+v err=%v", skill, err)
	}
	all, err := svc.Tags(ctx, homeProjectText, entitydiscovery.Filters{Coverage: "all", Limit: 1000})
	if err != nil || all.Total != 3 {
		t.Fatalf("all tags=%+v err=%v", all, err)
	}
	for _, tag := range all.Rows {
		if tag.ID == objectids.ObjectIDFromTestNumber(4) || tag.ID == objectids.ObjectIDFromTestNumber(5) {
			t.Fatalf("hidden or unattached tag=%+v", tag)
		}
	}
	empty, err := svc.Tags(ctx, homeProjectText, entitydiscovery.Filters{Coverage: "application", Limit: 1, Offset: 1})
	if err != nil || empty.Total != 1 || len(empty.Rows) != 0 {
		t.Fatalf("pagination=%+v err=%v", empty, err)
	}
	for _, filters := range []entitydiscovery.Filters{
		{Coverage: "application", Limit: 10, Query: "no-match"}, {Coverage: "pipeline", Limit: 10, MyLiked: true},
		{Coverage: "application", Limit: 10, Search: "no-match"}, {Coverage: "application", Limit: 10, AuthorID: objectids.UserIDFromTestNumber(99)},
	} {
		page, err := svc.Tags(ctx, homeProjectText, filters)
		if err != nil || page.Total != 0 {
			t.Fatalf("filtered=%+v err=%v", page, err)
		}
	}
	values := url.Values{"entities[]": {"application", "pipeline", "toolkit", "credential", "skill", "tag"}}
	result, err := svc.SearchOptions(ctx, homeProjectText, values)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if len(result) != 7 || strings.Contains(string(raw), "secret-canary") || strings.Contains(string(raw), "Hidden agent") || strings.Contains(string(raw), "hidden-only") || !strings.Contains(string(raw), "Readable toolkit") {
		t.Fatalf("result=%s", raw)
	}
	for _, kind := range []string{"application", "pipeline", "skill", "toolkit"} {
		if result[kind].(entitydiscovery.Page[map[string]any]).Total != 1 {
			t.Fatalf("%s result=%v", kind, result[kind])
		}
	}
	if _, ok := result["credential"].(map[string]any)["total"]; ok {
		t.Fatal("credential total changes the current envelope")
	}
	// MCP invokes the same read only after permission and project checks.
	resolver := &recordingInternalPermissionResolver{resolution: auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41), Permissions: []string{"models.promptlib_shared.search"}}}
	mcpHandler := NewHandler(pool, nil, nil, resolver)
	mcpRequest := httptest.NewRequest(http.MethodPost, "/app/00000000-0000-0000-0000-000000000001/mcp/elitea_core/discovery", nil).WithContext(ctx)
	mcpResult := mcpHandler.callInternalDiscoveryTool(mcpRequest, objectids.ProjectIDFromTestNumber(1), internalDiscoveryTools()[1], map[string]any{"entities": []any{"application", "pipeline", "toolkit", "credential", "skill", "tag"}})
	if mcpResult["isError"] == true || textOf(t, mcpResult) != string(raw) || resolver.calls != 1 {
		t.Fatalf("MCP result=%v permission calls=%d", mcpResult, resolver.calls)
	}
	// REST uses the same service and exact singular-section result.
	h := eliteacore.NewHandler(pool)
	req := httptest.NewRequest(http.MethodGet, "/?"+values.Encode(), nil).WithContext(ctx)
	route := chi.NewRouteContext()
	route.URLParams.Add("projectID", homeProjectText)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	rec := httptest.NewRecorder()
	h.SearchOptions(rec, req)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != string(raw) {
		t.Fatalf("REST result=%d %s", rec.Code, rec.Body.String())
	}
	// A different actor does not inherit actor 41's explicit denial.
	actor42 := auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000042", UserID: "00000000-0000-0000-0000-000000000042"})
	visible, err := svc.Tags(actor42, homeProjectText, entitydiscovery.Filters{Coverage: "application", Limit: 10})
	if err != nil || visible.Total != 2 {
		t.Fatalf("actor isolation=%+v err=%v", visible, err)
	}
	if _, err := svc.Tags(context.Background(), homeProjectText, entitydiscovery.Filters{Coverage: "all", Limit: 10}); !errors.Is(err, foldervisibility.ErrIdentity) {
		t.Fatalf("missing identity=%v", err)
	}
	if _, err := svc.Tags(ctx, guidText(999999), entitydiscovery.Filters{Coverage: "all", Limit: 10}); err == nil {
		t.Fatal("missing schema became an empty result")
	}
	// Shared credential options never include private public-project credentials.
	other := dbtest.On(pool).CreateProject(t, objectids.ProjectIDFromTestNumber(2), "Second project")
	if err := execEach(ctx, pool, withGUIDs(`
 INSERT INTO `+dbtest.On(pool).Schema(other)+`.configuration(id,project_id,label,elitea_title,type,section, created_at) VALUES (gen_random_uuid(),$1,'Private project credential','project_credential','github','credentials', now() AT TIME ZONE 'UTC');
 INSERT INTO `+homeSchemaText+`.configuration(id,project_id,label,elitea_title,type,section,shared, created_at) VALUES (gen_random_uuid(),$2,'Shared credential','shared_credential','github','credentials',true, now() AT TIME ZONE 'UTC');`), other, dbtest.DefaultProject); err != nil {
		t.Fatal(err)
	}
	shared, err := svc.SearchOptions(ctx, otherProjectText, url.Values{"entities[]": {"credential"}, "include_shared": {"true"}})
	if err != nil {
		t.Fatal(err)
	}
	sharedBytes, _ := json.Marshal(shared)
	if strings.Contains(string(sharedBytes), "Credential option") || !strings.Contains(string(sharedBytes), "Shared credential") || !strings.Contains(string(sharedBytes), "Private project credential") {
		t.Fatalf("shared options=%s", sharedBytes)
	}
	// Cancellation retains its identity and does not become an empty result.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.Tags(canceled, homeProjectText, entitydiscovery.Filters{Coverage: "all", Limit: 10}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled tags=%v", err)
	}
	if _, err := svc.SearchOptions(canceled, homeProjectText, values); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled search=%v", err)
	}
	// A partial folder projection fails closed.
	if _, err := pool.Exec(ctx, `ALTER TABLE p_00000000000000000000000000000001.social_folder_items RENAME TO unavailable_folder_items`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tags(ctx, homeProjectText, entitydiscovery.Filters{Coverage: "all", Limit: 10}); !errors.Is(err, foldervisibility.ErrPartialProjection) {
		t.Fatalf("partial projection=%v", err)
	}
}
