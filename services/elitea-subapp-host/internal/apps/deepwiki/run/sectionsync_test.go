package run_test

// The section index sync before a question (#4013): a page edited in the
// reader reaches the index on the next question, a wiki without sections
// is backfilled once, and nothing about the sync can fail the question.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	enginev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/engine/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/deepwiki/run"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/engine/enginetest"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

const syncWiki = "acme--e2e-service--main"

// syncEngine models the engine's sync_wiki_sections: it records a
// fingerprint and the indexed text per page, answers which pages are stale,
// and re-indexes a page whose text changed. Every other tool answers ask.
type syncEngine struct {
	enginev1.UnimplementedEngineServiceServer
	mu sync.Mutex
	// tools is what Health lists.
	tools []string
	// indexed: the index holds the wiki; version: its sections' version
	// ("" when it has none).
	indexed bool
	version string
	// printed and text are what the index recorded per page.
	printed map[string]string
	text    map[string]string
	// calls records each call: the tool, and for the sync which step.
	calls []string
	// onSync sees every sync call's arguments.
	onSync func(arguments map[string]any)
	// received is every page sent with its markdown.
	received []string
}

func newSyncEngine(t *testing.T, version string, text map[string]string) (*syncEngine, string) {
	t.Helper()
	e := &syncEngine{
		tools:   append([]string{"ask", run.SyncWikiSectionsTool}, run.EngineTools...),
		indexed: true, version: version, printed: map[string]string{}, text: text,
	}
	return e, enginetest.Serve(t, e)
}

func (e *syncEngine) Health(context.Context, *enginev1.HealthRequest) (*enginev1.HealthResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return &enginev1.HealthResponse{Status: "UP", Runner: "native", Tools: append([]string(nil), e.tools...)}, nil
}

func (e *syncEngine) Invoke(request *enginev1.InvokeRequest, stream enginev1.EngineService_InvokeServer) error {
	var arguments map[string]any
	_ = json.Unmarshal(request.GetArgumentsJson(), &arguments)
	result := e.answer(request.GetTool(), arguments)
	encoded, _ := json.Marshal(map[string]any{"result": result})
	event, err := enginetest.Event(string(encoded))
	if err != nil {
		return err
	}
	return stream.Send(event)
}

func (e *syncEngine) answer(tool string, arguments map[string]any) map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	if tool != run.SyncWikiSectionsTool {
		e.calls = append(e.calls, tool)
		return map[string]any{"success": true, "answer": "From the wiki."}
	}
	if e.onSync != nil {
		e.onSync(arguments)
	}
	if arguments[run.ProjectArgument] == nil {
		e.calls = append(e.calls, "sync:unstamped")
		return map[string]any{"success": false, "error": "no project"}
	}
	pages, hasPages := arguments["pages"].([]any)
	if !hasPages {
		e.calls = append(e.calls, "sync:probe")
		state := "no_index"
		if e.indexed {
			state = "indexed"
		}
		return map[string]any{"success": true, "wiki_id": syncWiki, "state": state, "indexed_version": e.version}
	}
	version, _ := arguments["wiki_version_id"].(string)
	if e.version != "" && e.version != version {
		e.calls = append(e.calls, "sync:other_version")
		return map[string]any{"success": true, "state": "other_version", "stale": []any{}, "reindexed": []any{}}
	}
	stale, reindexed := []any{}, []any{}
	withText := false
	for _, raw := range pages {
		page, _ := raw.(map[string]any)
		key, _ := page["page_key"].(string)
		printed, _ := page["fingerprint"].(string)
		markdown, given := page["markdown"].(string)
		if !given {
			if e.printed[key] != printed {
				stale = append(stale, key)
			}
			continue
		}
		withText = true
		e.received = append(e.received, key)
		if e.text[key] != markdown {
			e.text[key] = markdown
			reindexed = append(reindexed, key)
		}
		e.printed[key] = printed
	}
	if withText {
		e.calls = append(e.calls, "sync:pages")
		if e.version == "" {
			e.version = version
		}
	} else {
		e.calls = append(e.calls, "sync:compare")
	}
	return map[string]any{"success": true, "state": "synced", "stale": stale, "reindexed": reindexed}
}

func (e *syncEngine) take() (calls, received []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	calls, received = e.calls, e.received
	e.calls, e.received = nil, nil
	return calls, received
}

// pagesStore is a bucket whose listing reports what a real one does: each
// object's size and a modification stamp that changes on every write.
type pagesStore struct {
	mu      sync.Mutex
	objects map[string]string
	stamps  map[string]int
	clock   int
	listErr error
}

func newPagesStore(objects map[string]string) *pagesStore {
	s := &pagesStore{objects: map[string]string{}, stamps: map[string]int{}}
	for key, body := range objects {
		_ = s.Upload(context.Background(), run.DefaultBucket, key, []byte(body))
	}
	return s
}

func (s *pagesStore) Upload(_ context.Context, _, name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock++
	s.objects[name] = string(data)
	s.stamps[name] = s.clock
	return nil
}

func (s *pagesStore) List(_ context.Context, _, prefix string) ([]artifacts.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	var out []artifacts.Object
	for key, body := range s.objects {
		if strings.HasPrefix(key, prefix) {
			out = append(out, artifacts.Object{Key: key, SizeBytes: int64(len(body)),
				ModifiedAt: fmt.Sprintf("2026-12-17T00:00:%02dZ", s.stamps[key])})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (s *pagesStore) Download(_ context.Context, bucket, key string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, ok := s.objects[key]
	if !ok {
		return nil, fmt.Errorf("artifact not found: %s/%s", bucket, key)
	}
	return []byte(body), nil
}

func (s *pagesStore) DeleteBatch(context.Context, string, []string) ([]string, []artifacts.Failure, error) {
	return nil, nil, errors.New("not in this test")
}

const (
	oldVersion = "20261201T000000Z-aaaaaaaa"
	newVersion = "20261215T000000Z-bbbbbbbb"
)

func versionPage(version, name string) string {
	return syncWiki + "/versions/" + version + "/wiki_pages/" + name
}

// wikiBucket holds two versions; the newest has pages a and b.
func wikiBucket() map[string]string {
	manifest := func(version string, names ...string) string {
		var pages []map[string]any
		for _, name := range names {
			pages = append(pages, map[string]any{"key": "versions/" + version + "/wiki_pages/" + name, "title": name})
		}
		encoded, _ := json.Marshal(map[string]any{"version": 3, "wiki_version_id": version, "pages": pages})
		return string(encoded)
	}
	return map[string]string{
		syncWiki + "/wiki_manifest_" + oldVersion + ".json": manifest(oldVersion, "a.md"),
		versionPage(oldVersion, "a.md"):                     "# A\n\nOld version.",
		syncWiki + "/wiki_manifest_" + newVersion + ".json": manifest(newVersion, "a.md", "b.md"),
		versionPage(newVersion, "a.md"):                     "# A\n\nThe registry keeps entries.",
		versionPage(newVersion, "b.md"):                     "# B\n\nSetup.",
	}
}

func syncRunner(t *testing.T, socket string, store artifacts.Store) *run.Runner {
	t.Helper()
	settings, _ := spi.SettingsFromEnv("ELITEA_DEEPWIKI_", func(key string) (string, bool) {
		switch key {
		case "ELITEA_DEEPWIKI_GIT_ALLOWLIST":
			return "github.com,*.github.com", true
		case "ELITEA_DEEPWIKI_ENGINE_SOCKET":
			return socket, true
		}
		return "", false
	})
	runner := run.NewEngineRunner(settings)
	runner.Artifacts = func(map[string]any) (run.ArtifactClient, error) { return store, nil }
	return runner
}

func askOnce(t *testing.T, runner *run.Runner) []string {
	t.Helper()
	request := fixtureRequest("", transport)
	request["parameters"] = map[string]any{"question": "How is the registry stored?"}
	body, events, err := invokeWithEvents(t, runner, spi.Family{Name: "main"}, "ask", request, "")
	if err != nil {
		t.Fatalf("the ask failed: %v %v", body, err)
	}
	return events
}

func TestAnEditedPageReachesTheIndexOnTheNextQuestion(t *testing.T) {
	engine, socket := newSyncEngine(t, newVersion, map[string]string{
		versionPage(newVersion, "a.md"): "# A\n\nThe registry keeps entries.",
		versionPage(newVersion, "b.md"): "# B\n\nSetup.",
	})
	store := newPagesStore(wikiBucket())
	runner := syncRunner(t, socket, store)

	// After a generation nothing is recorded: every page of the NEWEST
	// version is read once, and found unchanged.
	askOnce(t, runner)
	calls, received := engine.take()
	if want := []string{"sync:probe", "sync:compare", "sync:pages", "ask"}; !slices.Equal(calls, want) {
		t.Fatalf("first question: calls %v, want %v", calls, want)
	}
	if want := []string{versionPage(newVersion, "a.md"), versionPage(newVersion, "b.md")}; !slices.Equal(received, want) {
		t.Fatalf("first question read %v, want the newest version's pages %v", received, want)
	}

	// Nothing changed: the listing and the manifest say so, and the engine
	// is not called for the sync at all.
	askOnce(t, runner)
	calls, received = engine.take()
	if want := []string{"ask"}; !slices.Equal(calls, want) || len(received) != 0 {
		t.Fatalf("unchanged wiki: calls %v, read %v", calls, received)
	}

	// The reader saves page a: the next question re-indexes it, and only it.
	edited := "# A\n\nThe registry now lives in Postgres."
	_ = store.Upload(context.Background(), run.DefaultBucket, versionPage(newVersion, "a.md"), []byte(edited))
	events := askOnce(t, runner)
	calls, received = engine.take()
	if want := []string{"sync:probe", "sync:compare", "sync:pages", "ask"}; !slices.Equal(calls, want) {
		t.Fatalf("after the edit: calls %v, want %v", calls, want)
	}
	if !slices.Equal(received, []string{versionPage(newVersion, "a.md")}) {
		t.Fatalf("after the edit the sync read %v, want the edited page only", received)
	}
	if engine.text[versionPage(newVersion, "a.md")] != edited {
		t.Fatal("the edited text did not reach the index")
	}
	if !strings.Contains(strings.Join(events, "\n"), "Re-indexed the sections of 1 edited wiki page(s)") {
		t.Fatalf("no thinking line for the re-index: %v", events)
	}
}

func TestAWikiWithoutSectionsIsBackfilledOnce(t *testing.T) {
	engine, socket := newSyncEngine(t, "", map[string]string{})
	store := newPagesStore(wikiBucket())
	runner := syncRunner(t, socket, store)

	askOnce(t, runner)
	_, received := engine.take()
	if len(received) != 2 || engine.version != newVersion {
		t.Fatalf("backfill read %v into version %q", received, engine.version)
	}
	// The second run finds everything recorded and reads nothing, from a
	// fresh host too (nothing remembered): the engine's record decides.
	askOnce(t, syncRunner(t, socket, store))
	calls, received := engine.take()
	if len(received) != 0 || !slices.Equal(calls, []string{"sync:probe", "sync:compare", "ask"}) {
		t.Fatalf("a second backfill did work: calls %v, read %v", calls, received)
	}
}

func TestTheSyncNeverFailsTheQuestion(t *testing.T) {
	t.Run("the listing fails", func(t *testing.T) {
		engine, socket := newSyncEngine(t, newVersion, map[string]string{})
		store := newPagesStore(wikiBucket())
		store.listErr = errors.New("bucket unavailable")
		askOnce(t, syncRunner(t, socket, store))
		if calls, _ := engine.take(); !slices.Equal(calls, []string{"sync:probe", "ask"}) {
			t.Fatalf("calls %v", calls)
		}
	})
	t.Run("the index does not hold the wiki", func(t *testing.T) {
		engine, socket := newSyncEngine(t, "", map[string]string{})
		engine.indexed = false
		askOnce(t, syncRunner(t, socket, newPagesStore(wikiBucket())))
		if calls, _ := engine.take(); !slices.Equal(calls, []string{"sync:probe", "ask"}) {
			t.Fatalf("calls %v", calls)
		}
	})
	t.Run("the index holds another version", func(t *testing.T) {
		engine, socket := newSyncEngine(t, "20261216T000000Z-cccccccc", map[string]string{})
		askOnce(t, syncRunner(t, socket, newPagesStore(wikiBucket())))
		if calls, received := engine.take(); !slices.Equal(calls, []string{"sync:probe", "ask"}) || len(received) != 0 {
			t.Fatalf("calls %v, read %v", calls, received)
		}
	})
	t.Run("an engine that does not list the tool is not asked", func(t *testing.T) {
		engine, socket := newSyncEngine(t, newVersion, map[string]string{})
		engine.tools = []string{"ask"}
		askOnce(t, syncRunner(t, socket, newPagesStore(wikiBucket())))
		if calls, _ := engine.take(); !slices.Equal(calls, []string{"ask"}) {
			t.Fatalf("calls %v", calls)
		}
	})
}

func TestTheSyncIsNotAToolkitTool(t *testing.T) {
	if !slices.Contains(run.SidecarTools, run.SyncWikiSectionsTool) {
		t.Error("the engine's sync is not on the sidecar's list")
	}
	if slices.Contains(run.EngineTools, run.SyncWikiSectionsTool) {
		t.Error("sync_wiki_sections is invocable as a tool; it is an internal step of a question")
	}
}

func TestTheNewestVersionsPagesAreItsManifestsWithFingerprints(t *testing.T) {
	store := newPagesStore(wikiBucket())
	listed, _ := store.List(context.Background(), run.DefaultBucket, syncWiki+"/")
	version, pages, err := run.NewestVersionPages(context.Background(), syncWiki, listed,
		func(ctx context.Context, key string) ([]byte, error) {
			return store.Download(ctx, run.DefaultBucket, key)
		})
	if err != nil || version != newVersion {
		t.Fatalf("version %q: %v", version, err)
	}
	var keys []string
	for _, page := range pages {
		keys = append(keys, page.Key)
		if page.Fingerprint == "" || page.Size == 0 {
			t.Errorf("%s has no fingerprint", page.Key)
		}
	}
	if want := []string{versionPage(newVersion, "a.md"), versionPage(newVersion, "b.md")}; !slices.Equal(keys, want) {
		t.Fatalf("pages %v, want %v", keys, want)
	}
	// A rewrite changes the fingerprint.
	before := pages[0].Fingerprint
	_ = store.Upload(context.Background(), run.DefaultBucket, versionPage(newVersion, "a.md"), []byte("# A\n\nEdited."))
	listed, _ = store.List(context.Background(), run.DefaultBucket, syncWiki+"/")
	_, pages, _ = run.NewestVersionPages(context.Background(), syncWiki, listed,
		func(ctx context.Context, key string) ([]byte, error) {
			return store.Download(ctx, run.DefaultBucket, key)
		})
	if pages[0].Fingerprint == before {
		t.Fatal("an edited page kept its fingerprint")
	}
	// A folder with no manifest has no version.
	if version, pages, err := run.NewestVersionPages(context.Background(), syncWiki, nil, nil); version != "" || pages != nil || err != nil {
		t.Fatalf("empty folder: %q %v %v", version, pages, err)
	}
}

// resolve_and_ask and resolve_and_deep_research sync the wiki they resolved,
// through the same entry point, before the question reads it.
func TestTheResolvedWikiIsSyncedBeforeTheQuestion(t *testing.T) {
	var order []string
	var synced run.Params
	runner := wikiRunner(registryBucket(t, wikiQueryFixture(t, "list_wikis")), run.WikiQueryDeps{
		Resolve: resolver("acme--notes-service--main", nil),
		Ask: func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
			order = append(order, "ask")
			return map[string]any{"success": true, "answer": "From the wiki."}, nil
		},
		SyncSections: func(_ context.Context, params run.Params, _ *spi.Context) error {
			order = append(order, "sync")
			synced = params
			return nil
		},
	})
	answer(t, runner, "resolve_and_ask", map[string]any{"question": "How does notes-service store notes?"})
	if !slices.Equal(order, []string{"sync", "ask"}) {
		t.Fatalf("order %v", order)
	}
	config, _ := synced["repo_config"].(map[string]any)
	if len(config) == 0 || len(object(synced["llm_settings"])) == 0 {
		t.Fatalf("the sync did not get the resolved wiki and the transport: %v", synced)
	}
	// The engine is told THAT wiki (the resolved repo_config as handed over),
	// not the empty configuration a question's parameter merge would find.
	engine, socket := newSyncEngine(t, newVersion, map[string]string{})
	engine.indexed = false
	runner2 := syncRunner(t, socket, newPagesStore(wikiBucket()))
	request := fixtureRequest("", transport)
	request["parameters"] = map[string]any{"question": "?"}
	var sent map[string]any
	engine.onSync = func(arguments map[string]any) { sent = arguments }
	// The question's own sync runs first; the tool then syncs as the
	// wiki_query family does, with the resolved wiki's params.
	runner2.Tools["ask"] = func(ctx context.Context, _ map[string]any, tc *spi.Context) (map[string]any, error) {
		if err := runner2.SyncWikiSections(ctx, synced, tc); err != nil {
			return nil, err
		}
		return map[string]any{"success": true, "answer": "ok"}, nil
	}
	if _, err := invokeFamily(t, runner2, spi.Family{Name: "main"}, "ask", request); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(sent["repo_config"], synced["repo_config"]) {
		t.Fatalf("the engine was told %v, not the resolved %v", sent["repo_config"], synced["repo_config"])
	}
}

func object(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// A large backfill is spread over the questions: each reads a bounded number
// of pages, and nothing is remembered until the wiki is done.
func TestALargeBackfillIsSpreadOverQuestions(t *testing.T) {
	const total = 70
	var entries []map[string]any
	objects := map[string]string{}
	for i := range total {
		name := fmt.Sprintf("p%02d.md", i)
		entries = append(entries, map[string]any{"key": "versions/" + newVersion + "/wiki_pages/" + name})
		objects[versionPage(newVersion, name)] = "# " + name
	}
	manifest, _ := json.Marshal(map[string]any{"version": 3, "pages": entries})
	objects[syncWiki+"/wiki_manifest_"+newVersion+".json"] = string(manifest)
	engine, socket := newSyncEngine(t, "", map[string]string{})
	runner := syncRunner(t, socket, newPagesStore(objects))

	askOnce(t, runner)
	_, first := engine.take()
	askOnce(t, runner)
	_, second := engine.take()
	askOnce(t, runner)
	calls, third := engine.take()
	if len(first) != 64 || len(second) != total-64 || len(third) != 0 {
		t.Fatalf("pages read per question: %d, %d, %d", len(first), len(second), len(third))
	}
	if !slices.Equal(calls, []string{"ask"}) {
		t.Fatalf("a finished wiki still called the engine: %v", calls)
	}
}

// The memo leaves credentials out: two configurations of one repository
// that differ only in a token name the same wiki.
func TestTheMemoKeyCarriesNoCredential(t *testing.T) {
	one := run.SyncMemoKey("7", run.Params{"repo_config": map[string]any{"repository": "acme/notes", "branch": "main", "provider_config": map[string]any{"token": "a"}}})
	two := run.SyncMemoKey("7", run.Params{"repo_config": map[string]any{"repository": "acme/notes", "branch": "main", "provider_config": map[string]any{"token": "b"}}})
	if one != two || strings.Contains(one, "acme") {
		t.Fatalf("%q %q", one, two)
	}
}

// #4015 (ADR-0039 A1.6): the facade a governed run is served on mints no
// callback grant: a question arrives with the project-only llm_settings
// block, no bearer and no base. The sync needs
// that grant to read the bucket (it uses no repository credential and no
// vault), so it does not run: no engine call, no bucket read, and the
// question is answered from the index as it is.
func TestAQuestionWithoutACallbackGrantSkipsTheSync(t *testing.T) {
	engine, socket := newSyncEngine(t, newVersion, map[string]string{})
	store := newPagesStore(wikiBucket())
	runner := syncRunner(t, socket, store)
	// The production factory: no transport without a bearer and a base.
	runner.Artifacts = func(settings map[string]any) (run.ArtifactClient, error) {
		if settings["api_key"] == nil {
			return nil, nil
		}
		return store, nil
	}
	// The facade's project-only block (material.Unsettled).
	request := fixtureRequest("", map[string]any{"organization": "00000000-0000-0000-0000-000000000007"})
	request["parameters"] = map[string]any{"question": "How is the registry stored?"}
	body, _, err := invokeWithEvents(t, runner, spi.Family{Name: "main"}, "ask", request, "")
	if err != nil {
		t.Fatalf("the question failed: %v %v", body, err)
	}
	calls, received := engine.take()
	if !slices.Equal(calls, []string{"ask"}) || len(received) != 0 {
		t.Fatalf("a question with no grant synced: calls %v, read %v", calls, received)
	}
}
