package itemdiscovery_test

// ADR-0080: the Auto-discovery switch of an agent version and of a toolkit.
// Its own routes are the only writers; a general save keeps the stored value;
// a new version takes the value of the version it is made from; the probe
// behind "nothing to find" skips an item that is off.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	appsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/itemdiscovery"
	toolkitsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

const project = "00000000-0000-0000-0000-000000000001"

type sink struct {
	mu     sync.Mutex
	events []audit.Event
}

func (s *sink) Record(_ context.Context, event audit.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

type flushed struct{ projects []objectids.ProjectID }

func (f *flushed) Forget(id objectids.ProjectID) { f.projects = append(f.projects, id) }

func router(pool *pgxpool.Pool, events *sink, flush *flushed) chi.Router {
	user := auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", Email: "one@elitea.ai"}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), user)))
		})
	})
	// A nil *flushed in an interface would still be called.
	var forget itemdiscovery.Flusher
	if flush != nil {
		forget = flush
	}
	switches := itemdiscovery.NewHandler(pool, events, forget)
	apps := appsapi.NewHandler(repos.NewApplicationsRepo(pool), pool)
	toolkits := toolkitsapi.NewHandler(pool)
	r.Put("/elitea_core"+itemdiscovery.VersionPath, switches.PutVersion)
	r.Put("/elitea_core"+itemdiscovery.ToolkitPath, switches.PutToolkit)
	r.Put("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", apps.UpdateVersion)
	r.Post("/versions/prompt_lib/{projectID}/{applicationID}", apps.CreateVersion)
	r.Get("/application/prompt_lib/{projectID}/{applicationID}", apps.Get)
	r.Put("/tool/prompt_lib/{projectID}/{toolkitID}", toolkits.Update)
	r.Get("/tool/prompt_lib/{projectID}/{toolkitID}", toolkits.Get)
	return r
}

func call(t *testing.T, r http.Handler, method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	r.ServeHTTP(recorder, request)
	var decoded map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder, decoded
}

func versionPath(agent dbtest.Agent) string {
	return "/elitea_core/version_discovery/prompt_lib/" + project + "/" + agent.ID.String() + "/" + agent.VersionID.String()
}

func metaOf(t *testing.T, pool *pgxpool.Pool, table, id string) map[string]any {
	t.Helper()
	var raw string
	if err := pool.QueryRow(context.Background(),
		`SELECT COALESCE(meta, '{}'::jsonb)::text FROM p_00000000000000000000000000000001.`+table+` WHERE id = $1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

func TestAVersionSwitchWritesOnlyItsKeyAndIsAudited(t *testing.T) {
	db := dbtest.New(t)
	agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "findable"})
	events, flush := &sink{}, &flushed{}
	r := router(db.Pool, events, flush)

	rec, body := call(t, r, http.MethodPut, versionPath(agent), map[string]any{"discovery_off": true})
	if rec.Code != http.StatusOK || body["discovery_off"] != true {
		t.Fatalf("switch off: %d %v", rec.Code, body)
	}
	if got := metaOf(t, db.Pool, "application_versions", agent.VersionID.String()); got["discovery_off"] != true {
		t.Fatalf("meta = %v, want discovery_off true", got)
	}
	if len(events.events) != 1 || !strings.Contains(events.events[0].Action, "off") || events.events[0].EntityGUID == nil {
		t.Fatalf("audit = %+v", events.events)
	}
	if len(flush.projects) != 1 {
		t.Fatalf("the findable answer was not forgotten: %v", flush.projects)
	}

	// On removes the key: an item that is findable has none.
	if rec, body = call(t, r, http.MethodPut, versionPath(agent), map[string]any{"discovery_off": false}); rec.Code != http.StatusOK || body["discovery_off"] != false {
		t.Fatalf("switch on: %d %v", rec.Code, body)
	}
	if _, present := metaOf(t, db.Pool, "application_versions", agent.VersionID.String())["discovery_off"]; present {
		t.Fatal("switching on must remove the key")
	}
}

func TestTheSwitchRefusesWhatItCannotSetAndAPublishedVersion(t *testing.T) {
	db := dbtest.New(t)
	draft := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "draft"})
	published := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "published", Status: "published"})
	r := router(db.Pool, &sink{}, nil)

	for name, tc := range map[string]struct {
		path string
		body any
		want int
	}{
		"a text":        {versionPath(draft), map[string]any{"discovery_off": "yes"}, http.StatusBadRequest},
		"null":          {versionPath(draft), map[string]any{"discovery_off": nil}, http.StatusBadRequest},
		"another key":   {versionPath(draft), map[string]any{"discovery_off": true, "name": "x"}, http.StatusBadRequest},
		"no key":        {versionPath(draft), map[string]any{}, http.StatusBadRequest},
		"published":     {versionPath(published), map[string]any{"discovery_off": true}, http.StatusBadRequest},
		"no such agent": {"/elitea_core/version_discovery/prompt_lib/" + project + "/" + published.ID.String() + "/" + draft.VersionID.String(), map[string]any{"discovery_off": true}, http.StatusNotFound},
		"a toolkit":     {"/elitea_core/tool_discovery/prompt_lib/" + project + "/" + draft.ID.String(), map[string]any{"discovery_off": true}, http.StatusNotFound},
	} {
		if rec, body := call(t, r, http.MethodPut, tc.path, tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d %v, want %d", name, rec.Code, body, tc.want)
		}
	}
	if _, present := metaOf(t, db.Pool, "application_versions", published.VersionID.String())["discovery_off"]; present {
		t.Fatal("a published version was changed")
	}
}

func TestAGeneralSaveOfAVersionKeepsTheStoredValueWhateverTheClientSends(t *testing.T) {
	db := dbtest.New(t)
	agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "kept"})
	r := router(db.Pool, &sink{}, nil)
	call(t, r, http.MethodPut, versionPath(agent), map[string]any{"discovery_off": true})

	// A form opened before the switch sends the old value (or none).
	save := "/version/prompt_lib/" + project + "/" + agent.ID.String() + "/" + agent.VersionID.String()
	for _, meta := range []map[string]any{{"discovery_off": false, "step_limit": 5}, {"step_limit": 6}} {
		rec, body := call(t, r, http.MethodPut, save, map[string]any{"meta": meta})
		if rec.Code >= 300 || body["discovery_off"] != true {
			t.Fatalf("save %v: %d %v, want the value kept", meta, rec.Code, body)
		}
	}
	// And a save cannot switch it off either.
	other := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "never off"})
	save = "/version/prompt_lib/" + project + "/" + other.ID.String() + "/" + other.VersionID.String()
	if rec, body := call(t, r, http.MethodPut, save, map[string]any{"meta": map[string]any{"discovery_off": true}}); rec.Code >= 300 || body["discovery_off"] != false {
		t.Fatalf("a save wrote the switch: %d %v", rec.Code, body)
	}
}

func TestANewVersionTakesTheValueOfTheVersionItIsMadeFrom(t *testing.T) {
	db := dbtest.New(t)
	agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "inherits"})
	r := router(db.Pool, &sink{}, nil)
	call(t, r, http.MethodPut, versionPath(agent), map[string]any{"discovery_off": true})

	create := "/versions/prompt_lib/" + project + "/" + agent.ID.String()
	rec, body := call(t, r, http.MethodPost, create, map[string]any{"name": "v2", "meta": map[string]any{"discovery_off": false}})
	if rec.Code != http.StatusCreated || body["discovery_off"] != true {
		t.Fatalf("a new version of an off agent: %d %v, want it off", rec.Code, body)
	}
	// From a named source: the source decides, not the newest version.
	rec, body = call(t, r, http.MethodPost, create, map[string]any{
		"name": "v3", "copy_tools_from_version_id": agent.VersionID.String(),
	})
	if rec.Code != http.StatusCreated || body["discovery_off"] != true {
		t.Fatalf("a copy of an off version: %d %v, want it off", rec.Code, body)
	}
}

func TestAToolkitSwitchAndAGeneralSaveOfTheToolkit(t *testing.T) {
	db := dbtest.New(t)
	toolkit := db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "findable kit"})
	r := router(db.Pool, &sink{}, nil)
	switchPath := "/elitea_core/tool_discovery/prompt_lib/" + project + "/" + toolkit.String()

	if rec, body := call(t, r, http.MethodPut, switchPath, map[string]any{"discovery_off": true}); rec.Code != http.StatusOK || body["discovery_off"] != true {
		t.Fatalf("switch off: %d %v", rec.Code, body)
	}
	// A general save replaces the meta whole; the switch survives it.
	save := "/tool/prompt_lib/" + project + "/" + toolkit.String()
	if rec, body := call(t, r, http.MethodPut, save, map[string]any{"meta": map[string]any{"note": "x", "discovery_off": false}}); rec.Code >= 300 {
		t.Fatalf("save: %d %v", rec.Code, body)
	}
	meta := metaOf(t, db.Pool, "elitea_tools", toolkit.String())
	if meta["discovery_off"] != true || meta["note"] != "x" {
		t.Fatalf("meta = %v, want the note saved and the switch kept", meta)
	}
	if rec, _ := call(t, r, http.MethodPut, switchPath, map[string]any{"discovery_off": false}); rec.Code != http.StatusOK {
		t.Fatalf("switch on: %d", rec.Code)
	}
	if meta = metaOf(t, db.Pool, "elitea_tools", toolkit.String()); meta["note"] != "x" {
		t.Fatalf("switching on dropped another key: %v", meta)
	}
}

func TestNothingToFindIgnoresItemsSwitchedOffOnTheirDefaultVersion(t *testing.T) {
	db := dbtest.New(t)
	probe, err := repos.NewChatDiscoverySwitchRepository(db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	r := router(db.Pool, &sink{}, nil)
	agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "only agent"})
	findable := func() bool {
		t.Helper()
		got, err := probe.ProjectHasFindable(context.Background(), dbtest.DefaultProject, chatdiscovery.ModeGoverned)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if !findable() {
		t.Fatal("a project with an agent has something to find")
	}
	call(t, r, http.MethodPut, versionPath(agent), map[string]any{"discovery_off": true})
	if findable() {
		t.Fatal("a project whose only agent is off has nothing to find")
	}
	call(t, r, http.MethodPut, versionPath(agent), map[string]any{"discovery_off": false})
	if !findable() {
		t.Fatal("switching the agent on makes it findable again")
	}
}

// An MCP toolkit is off until an editor switches it on, and its page shows it
// so. A save, whatever it sends, neither turns it on nor off.
func TestAnMCPToolkitIsOffUntilAnEditorSwitchesItOn(t *testing.T) {
	db := dbtest.New(t)
	r := router(db.Pool, &sink{}, nil)
	for name, toolkitType := range map[string]string{"custom": "mcp", "pre-built": "mcp_notes", "marked": "github"} {
		toolkit := db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: name, Type: toolkitType})
		meta := map[string]any{"note": "x"}
		if name == "marked" {
			meta["mcp"] = true
		}
		page := "/tool/prompt_lib/" + project + "/" + toolkit.String()
		switchPath := "/elitea_core/tool_discovery/prompt_lib/" + project + "/" + toolkit.String()
		shows := func(step string, off bool, stored any) {
			t.Helper()
			if rec, body := call(t, r, http.MethodGet, page, nil); rec.Code != http.StatusOK || body["discovery_off"] != off {
				t.Errorf("%s, %s: %d shows %v, want %v", name, step, rec.Code, body["discovery_off"], off)
			}
			if got := metaOf(t, db.Pool, "elitea_tools", toolkit.String()); got["discovery_off"] != stored || got["note"] != "x" {
				t.Errorf("%s, %s: meta = %v, want %v", name, step, got, stored)
			}
		}
		save := func(sent ...any) {
			t.Helper()
			meta := maps.Clone(meta)
			if len(sent) > 0 {
				meta["discovery_off"] = sent[0]
			}
			if rec, body := call(t, r, http.MethodPut, page, map[string]any{"meta": meta}); rec.Code >= 300 {
				t.Fatalf("save: %d %v", rec.Code, body)
			}
		}
		turn := func(off bool) {
			t.Helper()
			if rec, body := call(t, r, http.MethodPut, switchPath, map[string]any{"discovery_off": off}); rec.Code != http.StatusOK || body["discovery_off"] != off {
				t.Fatalf("switch: %d %v", rec.Code, body)
			}
		}
		save()
		shows("a new toolkit", true, nil)
		save(false)
		shows("a save that says on", true, nil)
		turn(false)
		shows("switched on", false, false)
		save()
		shows("a save that does not know the key", false, false)
		save(true)
		shows("a save that says off", false, false)
		turn(true)
		shows("switched off", true, true)
		save(false)
		shows("a save after that", true, true)
	}
}

// The read shapes say whether a description is too weak for the list in a chat;
// a client cannot write the field.
func TestTheReadShapesSayThatADescriptionIsWeak(t *testing.T) {
	db := dbtest.New(t)
	r := router(db.Pool, &sink{}, nil)
	for description, weak := range map[string]bool{"Helper": true, "Checks the purchase orders of one team.": false} {
		agent := db.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{Name: "Desk", Description: description})
		_, body := call(t, r, http.MethodGet, "/application/prompt_lib/"+project+"/"+agent.ID.String(), nil)
		details, _ := body["version_details"].(map[string]any)
		if details["discovery_weak_description"] != weak {
			t.Errorf("%q: the version says %v, want %v", description, details["discovery_weak_description"], weak)
		}
		_, body = call(t, r, http.MethodPut, "/version/prompt_lib/"+project+"/"+agent.ID.String()+"/"+agent.VersionID.String(),
			map[string]any{"discovery_weak_description": !weak, "meta": map[string]any{"step_limit": 5}})
		if body["discovery_weak_description"] != weak {
			t.Errorf("%q: the save answers %v, want %v", description, body["discovery_weak_description"], weak)
		}
		toolkit := db.SeedToolkit(t, dbtest.DefaultProject, dbtest.ToolkitSeed{Name: "Desk", Description: description})
		if _, body = call(t, r, http.MethodGet, "/tool/prompt_lib/"+project+"/"+toolkit.String(), nil); body["discovery_weak_description"] != weak {
			t.Errorf("%q: the toolkit says %v, want %v", description, body["discovery_weak_description"], weak)
		}
	}
}
