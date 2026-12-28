package security

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// fakeStore holds records and applies the partition filter as the SQL does;
// it records the last query so a test can see what the handler asked for.
type fakeStore struct {
	records []Record
	last    Query
	gets    []*int64
}

func (f *fakeStore) List(_ context.Context, q Query) ([]Record, error) {
	f.last = q
	var out []Record
	for _, r := range f.records {
		if q.ProjectID != nil && r.ProjectID != *q.ProjectID {
			continue
		}
		out = append(out, r)
	}
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (f *fakeStore) Get(_ context.Context, eventID string, projectID *objectids.ProjectID) (Record, error) {
	f.gets = append(f.gets, projectOrNil(projectID))
	for _, r := range f.records {
		if r.EventID == eventID && (projectID == nil || r.ProjectID == *projectID) {
			return r, nil
		}
	}
	return Record{}, ErrNotFound
}

var fixtureTime = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func record(t *testing.T, id int64, project int64, c securitysignal.Canonical) Record {
	t.Helper()
	c.Form, c.Partition, c.ProjectGUID = securitysignal.CanonicalForm, securitysignal.PartitionFor(objectids.ProjectIDFromTestNumber(uint64(project))), objectids.ProjectIDFromTestNumber(uint64(project)).String()
	if c.EventID == "" {
		c.EventID = uuid.NewString()
	}
	if c.Actor.Type == "" {
		c.Actor = securitysignal.Actor{Type: "user", ID: uuid.NewString()}
	}
	at := fixtureTime.Add(-time.Duration(id) * time.Minute)
	c.Time = at.Format("2006-01-02T15:04:05.000000Z")
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return Record{ID: id, EventID: c.EventID, ProjectID: objectids.ProjectIDFromTestNumber(uint64(project)), OccurredAt: at, RecordedAt: at, Canonical: raw}
}

func signal(typ string, severity securitysignal.Severity) securitysignal.Signal {
	category, _, _ := strings.Cut(typ, ".")
	return securitysignal.Signal{Type: typ, TaxonomyVersion: "1.10.0", Category: category, Severity: severity,
		Origin: securitysignal.OriginServer}
}

// router mounts the four routes without gates: the gates are the router's
// (production_router_test.go and security_signal_routes_test.go in
// internal/api prove them).
func router(h *Handler) chi.Router {
	r := chi.NewRouter()
	r.Get("/console"+AdminListPath, h.AdminList)
	r.Get("/console"+AdminDetailPath, h.AdminDetail)
	r.Get("/elitea_core"+ProjectListPath, h.ProjectList)
	r.Get("/elitea_core"+ProjectDetailPath, h.ProjectDetail)
	return r
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return v
}

// three partitions: project 7, project 8 and the platform partition.
func threePartitions(t *testing.T) (*fakeStore, Record, Record, Record) {
	t.Helper()
	own := record(t, 1, 7, securitysignal.Canonical{Signal: signal("prompt.injection", "high")})
	other := record(t, 2, 8, securitysignal.Canonical{Signal: signal("prompt.injection", "high")})
	platform := record(t, 3, 0, securitysignal.Canonical{Signal: signal("platform.control_disabled", "critical"),
		Actor: securitysignal.Actor{Type: "system", ID: "elitea-main"}})
	return &fakeStore{records: []Record{own, other, platform}}, own, other, platform
}

func TestProjectAdministratorReadsOnlyThatProject(t *testing.T) {
	store, own, other, platform := threePartitions(t)
	r := router(NewHandler(store))

	rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007")
	if rec.Code != http.StatusOK {
		t.Fatalf("project list = %d: %s", rec.Code, rec.Body.String())
	}
	if store.last.ProjectID == nil || *store.last.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) {
		t.Fatalf("the project list asked the store for partition %v, want 7", store.last.ProjectID)
	}
	list := decodeBody[SignalList](t, rec)
	if len(list.Signals) != 1 || list.Signals[0].SignalID != own.EventID || list.Signals[0].ProjectID == nil || *list.Signals[0].ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) {
		t.Fatalf("project list = %+v, want only the project's signal", list.Signals)
	}

	for name, foreign := range map[string]Record{"another project": other, "the platform partition": platform} {
		rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/"+foreign.EventID)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("detail of a signal of %s on the project route = %d, want 404", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), foreign.EventID) {
			t.Fatalf("the 404 for %s names the signal", name)
		}
	}
	if rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/"+own.EventID); rec.Code != http.StatusOK {
		t.Fatalf("detail of the project's own signal = %d", rec.Code)
	}
	for _, p := range store.gets {
		if p == nil || *p != 7 {
			t.Fatalf("a project detail read asked the store for partition %v", p)
		}
	}

	// A parameter cannot widen the project surface.
	if rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007?project_id=00000000-0000-0000-0000-000000000008"); rec.Code != http.StatusBadRequest {
		t.Fatalf("project_id on the project route = %d, want 400", rec.Code)
	}
	if rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000000"); rec.Code != http.StatusNotFound {
		t.Fatalf("the nil GUID on the project route = %d, want 404, as an unknown project", rec.Code)
	}
	if rec := get(t, r, "/elitea_core/security_signals/prompt_lib/7"); rec.Code != http.StatusNotFound {
		t.Fatalf("a number on the project route = %d, want 404, as an unknown project", rec.Code)
	}
}

func TestCentralSurfaceReadsEveryPartitionAndNarrows(t *testing.T) {
	store, _, other, platform := threePartitions(t)
	r := router(NewHandler(store))

	list := decodeBody[SignalList](t, get(t, r, "/console/security_signals"))
	if len(list.Signals) != 3 || store.last.ProjectID != nil {
		t.Fatalf("central list = %d signals (partition %v), want all 3", len(list.Signals), store.last.ProjectID)
	}
	list = decodeBody[SignalList](t, get(t, r, "/console/security_signals?project_id=00000000-0000-0000-0000-000000000000"))
	if len(list.Signals) != 1 || list.Signals[0].SignalID != platform.EventID || !list.Signals[0].Floor {
		t.Fatalf("central list of the platform partition = %+v", list.Signals)
	}
	if rec := get(t, r, "/console/security_signals/"+other.EventID); rec.Code != http.StatusOK {
		t.Fatalf("central detail of another project's signal = %d", rec.Code)
	}
	if rec := get(t, r, "/console/security_signals/not-a-uuid"); rec.Code != http.StatusNotFound {
		t.Fatalf("a malformed signal id = %d, want 404", rec.Code)
	}
}

func TestIncludePlatformWidensTheCentralListAndIsRefusedOnTheProjectSurface(t *testing.T) {
	store, _, _, _ := threePartitions(t)
	r := router(NewHandler(store))
	project := "00000000-0000-0000-0000-000000000007"
	for _, tc := range []struct {
		query    string
		project  string
		platform bool
		noMatch  bool
	}{
		{"", "", false, false},
		{"?include_platform=false", "", false, false},
		{"?include_platform=true", "", true, false},
		{"?project_id=" + project, project, false, false},
		{"?project_id=" + project + "&include_platform=true", project, true, false},
		{"?project_id=7&include_platform=true", "", true, false},
	} {
		if rec := get(t, r, "/console/security_signals"+tc.query); rec.Code != http.StatusOK {
			t.Fatalf("%q = %d", tc.query, rec.Code)
		}
		q := store.last
		if got := q.ProjectID != nil; got != (tc.project != "") || got && q.ProjectID.String() != tc.project {
			t.Fatalf("%q: project filter %v, want %q", tc.query, q.ProjectID, tc.project)
		}
		if q.IncludePlatform != tc.platform || q.NoMatch != tc.noMatch {
			t.Fatalf("%q: include_platform %v no_match %v, want %v %v", tc.query, q.IncludePlatform, q.NoMatch, tc.platform, tc.noMatch)
		}
	}
	if rec := get(t, r, "/console/security_signals?include_platform=maybe"); rec.Code != http.StatusBadRequest {
		t.Fatalf("include_platform=maybe = %d, want 400", rec.Code)
	}
	if rec := get(t, r, "/elitea_core/security_signals/prompt_lib/"+project+"?include_platform=true"); rec.Code != http.StatusBadRequest {
		t.Fatalf("include_platform on a project's list = %d, want 400", rec.Code)
	}
}

func TestPartitionTextsCoverTheThreeShapes(t *testing.T) {
	nilGUID := objectids.ProjectID{}.String()
	p := objectids.ProjectIDFromTestNumber(7)
	for name, tc := range map[string]struct {
		project  *objectids.ProjectID
		platform bool
		want     []string
	}{
		"every partition":      {nil, false, []string{}},
		"platform only":        {nil, true, []string{nilGUID}},
		"one project":          {&p, false, []string{p.String()}},
		"project and platform": {&p, true, []string{p.String(), nilGUID}},
	} {
		if got := partitionTexts(tc.project, tc.platform); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestListFiltersAreParsedAndBounded(t *testing.T) {
	store, _, _, _ := threePartitions(t)
	r := router(NewHandler(store))
	rec := get(t, r, "/console/security_signals?since=2026-12-01T00:00:00Z&until=2026-12-08T00:00:00Z"+
		"&category=prompt&type=prompt.injection&severity=high,critical&severity=high&min_confidence=medium"+
		"&agent_id="+objectids.ApplicationIDFromTestNumber(31).String()+"&actor_role=affected&triage_state=open&limit=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("filters = %d: %s", rec.Code, rec.Body.String())
	}
	q := store.last
	if q.Since == nil || q.Until == nil || q.Category != "prompt" || q.Type != "prompt.injection" ||
		!slices.Equal(q.Severities, []string{"high", "critical"}) || q.MinConfidence == nil || *q.MinConfidence != 1 ||
		q.AgentID == nil || *q.AgentID != objectids.ApplicationIDFromTestNumber(uint64(31)) || q.ActorRole != ActorRoleAffected || q.TriageState != TriageOpen || q.Limit != 3 {
		t.Fatalf("query = %+v", q)
	}
	for _, bad := range []string{
		"since=yesterday", "since=2026-12-08T00:00:00Z&until=2026-12-01T00:00:00Z", "severity=severe",
		"min_confidence=certain", "actor_role=source", "limit=0", "limit=201", "cursor=%25%25",
		"cursor=" + strings.Repeat("A", 80), "triage_state=closed",
	} {
		if rec := get(t, r, "/console/security_signals?"+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", bad, rec.Code)
		}
	}
	// A number where an id is expected answers like an unknown GUID: an empty
	// list, and the store is not asked.
	for _, number := range []string{"project_id=-1", "project_id=7", "agent_id=0", "agent_id=31"} {
		store.last = Query{Limit: -1}
		rec := get(t, r, "/console/security_signals?"+number)
		if got := decodeBody[SignalList](t, rec); rec.Code != http.StatusOK || len(got.Signals) != 0 {
			t.Errorf("%s = %d with %d signals, want 200 and none", number, rec.Code, len(got.Signals))
		}
		if store.last.Limit != -1 {
			t.Errorf("%s asked the store", number)
		}
	}
}

func TestPagingHandsBackACursor(t *testing.T) {
	store := &fakeStore{}
	for i := int64(1); i <= 5; i++ {
		store.records = append(store.records, record(t, i, 7, securitysignal.Canonical{Signal: signal("prompt.injection", "high")}))
	}
	r := router(NewHandler(store))
	list := decodeBody[SignalList](t, get(t, r, "/console/security_signals?limit=2"))
	if len(list.Signals) != 2 || list.NextCursor == nil {
		t.Fatalf("first page = %d signals, cursor %v", len(list.Signals), list.NextCursor)
	}
	c, ok := decodeCursor(*list.NextCursor)
	if !ok || c.ID != 2 || !c.Time.Equal(store.records[1].OccurredAt) {
		t.Fatalf("cursor %q decodes to %+v (%v), want the second row", *list.NextCursor, c, ok)
	}
	rec := get(t, r, "/console/security_signals?limit=2&cursor="+*list.NextCursor)
	if rec.Code != http.StatusOK || store.last.After == nil || store.last.After.ID != 2 {
		t.Fatalf("second page = %d, after %+v", rec.Code, store.last.After)
	}
	last := decodeBody[SignalList](t, get(t, r, "/console/security_signals?limit=5"))
	if len(last.Signals) != 5 || last.NextCursor != nil {
		t.Fatalf("a full last page = %d signals, cursor %v", len(last.Signals), last.NextCursor)
	}
}

// The detail of a derived signal lists its contributing signals; an
// affected actor keeps the role affected (decision 3: never shown as the
// source).
func TestDetailOfADerivedSignalAndAnAffectedActor(t *testing.T) {
	contributing := []string{uuid.NewString(), uuid.NewString()}
	derived := signal("derived.prompt_attack_burst", "high")
	derived.Count, derived.Folded = 2, contributing
	derivedRow := record(t, 1, 7, securitysignal.Canonical{Signal: derived})

	affected := record(t, 2, 7, securitysignal.Canonical{
		Signal:      signal("prompt.injection", "high"),
		Actor:       securitysignal.Actor{Type: "user", ID: uuid.NewString(), Role: ActorRoleAffected},
		Correlation: &securitysignal.Correlation{CorrelationID: "exec-1", ConversationID: uuid.NewString()},
	})
	plain := signal("prompt.injection", "high")
	plain.Folded = []string{uuid.NewString()}
	coalesced := record(t, 3, 7, securitysignal.Canonical{Signal: plain})
	r := router(NewHandler(&fakeStore{records: []Record{derivedRow, affected, coalesced}}))

	d := decodeBody[SignalDetail](t, get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/"+derivedRow.EventID))
	if !d.Derived || !slices.Equal(d.ContributingSignalIDs, contributing) || d.Count != 2 {
		t.Fatalf("derived detail = derived %v, contributing %v, count %d", d.Derived, d.ContributingSignalIDs, d.Count)
	}

	a := decodeBody[SignalDetail](t, get(t, r, "/console/security_signals/"+affected.EventID))
	if a.Actor.Role != ActorRoleAffected {
		t.Fatalf("affected actor = %+v, want role affected", a.Actor)
	}
	if a.Correlation.ExecutionID == nil || *a.Correlation.ExecutionID != "exec-1" || a.Correlation.ConversationID == nil {
		t.Fatalf("correlation = %+v, want the run and the conversation", a.Correlation)
	}
	var raw map[string]any
	if err := json.Unmarshal(get(t, r, "/console/security_signals/"+affected.EventID).Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if actor, _ := raw["actor"].(map[string]any); actor["role"] != ActorRoleAffected {
		t.Fatalf("the wire actor is %v", raw["actor"])
	}

	c := decodeBody[SignalDetail](t, get(t, r, "/console/security_signals/"+coalesced.EventID))
	if c.Derived || len(c.ContributingSignalIDs) != 0 || c.Actor.Role != ActorRoleSubject {
		t.Fatalf("a non-derived signal = derived %v, contributing %v, role %q", c.Derived, c.ContributingSignalIDs, c.Actor.Role)
	}
}

func TestANilStoreAnswers503(t *testing.T) {
	var nilStore *PostgresStore
	for _, h := range []*Handler{nil, NewHandler(nil), NewHandler(nilStore)} {
		r := router(h)
		for _, path := range []string{"/console/security_signals", "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007"} {
			if rec := get(t, r, path); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s with no store = %d, want 503", path, rec.Code)
			}
		}
	}
}

// No response field of the DTOs can hold a user id for a pseudonymous viewer
// (ADR-0058 decision 7): every field reachable from the two response types
// is walked; a field named like a person's identity fails, an integer field
// must be listed below with why it is not a person, and a string field that
// names a person must be listed as a surrogate. A new field must be listed
// or the test fails.
func TestNoResponseFieldCanHoldAUserID(t *testing.T) {
	personName := regexp.MustCompile(`(?i)(^|_)(user|user_id|userid|email|e_mail|owner_id|created_by|updated_by|person|login|username)$`)
	integers := map[string]string{
		"SignalSummary.project_id": "the owning project, 0 the platform partition",
		"SignalSummary.count":      "a number of occurrences",
		"Signal.count":             "a number of occurrences",
		"SignalLocator.part_index": "a content part index",
		"SignalLocator.byte_start": "a byte offset",
		"SignalLocator.byte_end":   "a byte offset",
		// The aggregates and the reference lookup (E5.2b).
		"Aggregates.open_high_severity": "a number of signals",
		"SeriesPoint.count":             "a number of signals",
		"ProjectCount.project_id":       "a project, 0 the platform partition",
		"ProjectCount.count":            "a number of signals",
		"AgentCount.agent_id":           "an agent's application id",
		"AgentCount.count":              "a number of signals",
		"SourceCount.count":             "a number of signals",
		"WindowSummary.project_id":      "the owning project, 0 the platform partition",
		"WindowSummary.count":           "a number of folded signals",
	}
	// String fields that may name a person, and why they cannot carry a
	// user id: the ledger validates each as an issued surrogate at append.
	surrogates := map[string]string{
		"Actor.id":                "a subject surrogate for a person (ledger validate: surrogateForm)",
		"Target.id":               "an agent id, or a subject surrogate for a person target",
		"SignalProvenance.author": "a subject surrogate",
	}
	seen := map[string]bool{}
	var walk func(owner string, typ reflect.Type)
	walk = func(owner string, typ reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ == reflect.TypeOf(time.Time{}) || seen[typ.Name()] {
			return
		}
		seen[typ.Name()] = true
		for i := range typ.NumField() {
			field := typ.Field(i)
			if field.Anonymous {
				walk(owner, field.Type)
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			key := typ.Name() + "." + name
			if personName.MatchString(name) {
				t.Errorf("%s: a field named like a person's identity", key)
			}
			base := field.Type
			for base.Kind() == reflect.Pointer || base.Kind() == reflect.Slice {
				base = base.Elem()
			}
			switch base.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				if _, ok := integers[key]; !ok {
					t.Errorf("%s: an integer field that is not listed; a user id is an integer", key)
				}
			case reflect.String:
				if strings.HasSuffix(name, "id") && !strings.HasSuffix(name, "_id") && name != "id" {
					t.Errorf("%s: an id field named ambiguously", key)
				}
				if name == "id" || name == "author" {
					if _, ok := surrogates[key]; !ok {
						t.Errorf("%s: a string that may name a person and is not listed as a surrogate", key)
					}
				}
			case reflect.Map, reflect.Interface:
				t.Errorf("%s: an untyped field could hold anything", key)
			}
			walk(owner, field.Type)
		}
	}
	walk("SignalList", reflect.TypeOf(SignalList{}))
	walk("SignalDetail", reflect.TypeOf(SignalDetail{}))
	walk("Aggregates", reflect.TypeOf(Aggregates{}))
	walk("ReferenceResolution", reflect.TypeOf(ReferenceResolution{}))
	for key := range integers {
		owner, _, _ := strings.Cut(key, ".")
		if !seen[owner] {
			t.Errorf("integers lists %s, whose type is not reachable any more; delete the line", key)
		}
	}
}

// A stored target with no field reads as no target (null), as v2.yaml
// declares, never as an empty object.
func TestAnEmptyStoredTargetReadsAsNull(t *testing.T) {
	empty := record(t, 1, 7, securitysignal.Canonical{
		Signal: signal("prompt.injection", "high"), Target: &securitysignal.Target{},
	})
	r := router(NewHandler(&fakeStore{records: []Record{empty}}))
	var raw map[string]any
	if err := json.Unmarshal(get(t, r, "/console/security_signals/"+empty.EventID).Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if target, ok := raw["target"]; !ok || target != nil {
		t.Fatalf("target = %#v, want null", raw["target"])
	}
}

// One row that does not decode is left out of its page; the rest of the page
// and the cursor past it still come back.
func TestAnUndecodableRowIsLeftOutOfTheList(t *testing.T) {
	good := record(t, 1, 7, securitysignal.Canonical{Signal: signal("prompt.injection", "high")})
	bad := Record{ID: 2, EventID: uuid.NewString(), ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), OccurredAt: fixtureTime.Add(-2 * time.Minute),
		RecordedAt: fixtureTime, Canonical: []byte("not json")}
	older := record(t, 3, 7, securitysignal.Canonical{Signal: signal("prompt.injection", "low")})
	r := router(NewHandler(&fakeStore{records: []Record{good, bad, older}}))

	rec := get(t, r, "/console/security_signals?limit=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	page := decodeBody[SignalList](t, rec)
	if len(page.Signals) != 1 || page.Signals[0].SignalID != good.EventID || page.NextCursor == nil {
		t.Fatalf("page = %+v, want the good row and a cursor past the bad one", page)
	}
	c, ok := decodeCursor(*page.NextCursor)
	if !ok || c.ID != bad.ID {
		t.Fatalf("cursor = %+v, want one past ledger row %d", c, bad.ID)
	}
}

// referenceStore counts lookups, so a test sees that a refused parameter
// never reached the store.
type referenceStore struct {
	*fakeStore
	lookups []string
	found   map[string]ResolvedReference
}

func (s *referenceStore) ResolveReference(_ context.Context, reference string, projectID *objectids.ProjectID) (ResolvedReference, error) {
	s.lookups = append(s.lookups, reference)
	got, ok := s.found[reference]
	if !ok {
		return ResolvedReference{}, ErrNotFound
	}
	owner := int64(0)
	if got.Signal != nil {
		owner = numberOfTestProject(got.Signal.ProjectID)
	} else if got.Window != nil {
		owner = numberOfTestProject(got.Window.ProjectID)
	}
	if projectID != nil && objectids.ProjectIDFromTestNumber(uint64(owner)) != *projectID {
		return ResolvedReference{}, ErrNotFound
	}
	return got, nil
}

func referenceRouter(h *Handler) chi.Router {
	r := chi.NewRouter()
	r.Get("/console"+AdminDetailPath, h.AdminDetail)
	r.Get("/console"+AdminReferencePath, h.AdminReference)
	r.Get("/elitea_core"+ProjectDetailPath, h.ProjectDetail)
	r.Get("/elitea_core"+ProjectReferencePath, h.ProjectReference)
	return r
}

// A request that passes an event id where a notice reference is expected is
// refused with 400 before any lookup (ADR-0058 decision 10: the reference is
// never the event id).
func TestAnEventIDInAReferencePositionIsRefusedBeforeAnyLookup(t *testing.T) {
	base, own, _, _ := threePartitions(t)
	store := &referenceStore{fakeStore: base, found: map[string]ResolvedReference{}}
	r := referenceRouter(NewHandler(store))
	eventID := own.EventID // a uuid with dashes: an event id of a stored signal
	for _, path := range []string{
		"/console/security_signals/references/" + eventID,
		"/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/references/" + eventID,
		"/console/security_signals/references/" + strings.ReplaceAll(eventID, "-", "")[:31],
		"/console/security_signals/references/" + strings.ReplaceAll(eventID, "-", "") + "0",
		"/console/security_signals/references/zz" + strings.ReplaceAll(eventID, "-", "")[2:],
	} {
		if rec := get(t, r, path); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", path, rec.Code)
		}
	}
	if len(store.lookups) != 0 {
		t.Fatalf("a refused reference reached the store: %v", store.lookups)
	}

	// The 32-character form is looked up (in lower case); an unknown one and
	// one of another project answer the same 404 body.
	ref := securitysignal.NewReference()
	store.found[ref] = ResolvedReference{Signal: &own}
	if rec := get(t, r, "/console/security_signals/references/"+strings.ToUpper(ref)); rec.Code != http.StatusOK {
		t.Fatalf("a known reference: %d %s", rec.Code, rec.Body.String())
	}
	if got := store.lookups[len(store.lookups)-1]; got != ref {
		t.Fatalf("looked up %q, want the lower-case form %q", got, ref)
	}
	unknown := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/references/"+securitysignal.NewReference())
	otherProject := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000008/references/"+ref)
	if unknown.Code != http.StatusNotFound || otherProject.Code != http.StatusNotFound || unknown.Body.String() != otherProject.Body.String() {
		t.Fatalf("unknown %d %q, other project %d %q: want the same 404", unknown.Code, unknown.Body.String(),
			otherProject.Code, otherProject.Body.String())
	}

	// A reference is never a signal id either: the detail route refuses it
	// as "not found" without treating it as a reference.
	if rec := get(t, r, "/console/security_signals/"+ref); rec.Code != http.StatusNotFound {
		t.Fatalf("a reference on the detail route: %d, want 404", rec.Code)
	}
}

// No route in the package accepts an event id in a reference position: the
// package source is walked, and the reference parameter is read in exactly
// one function, pathReference, which validates it before returning; every
// route pattern that names {reference} names nothing else in that position,
// and no pattern takes an event id under a reference segment.
func TestNoRouteTakesAnEventIDWhereAReferenceIsExpected(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	readers := map[string]bool{}
	validates := false
	var patterns []string
	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				ast.Inspect(d, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "URLParam" && len(call.Args) == 2 {
						if refersToReference(call.Args[1]) {
							readers[d.Name.Name] = true
						}
					}
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "validReference" && d.Name.Name == "pathReference" {
						validates = true
					}
					return true
				})
			case *ast.GenDecl:
				ast.Inspect(d, func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "/security_signals") {
						patterns = append(patterns, strings.Trim(lit.Value, "`\""))
					}
					return true
				})
			}
		}
	}
	if len(readers) != 1 || !readers["pathReference"] {
		t.Fatalf("the reference parameter is read by %v; only pathReference may read it", readers)
	}
	if !validates {
		t.Fatal("pathReference does not call validReference")
	}
	seenReference := 0
	for _, p := range patterns {
		segments := strings.Split(p, "/")
		for i, seg := range segments {
			if seg == "references" {
				if i+1 >= len(segments) || segments[i+1] != "{"+ReferenceParam+"}" {
					t.Errorf("%s: the segment after references is not {%s}", p, ReferenceParam)
				}
				seenReference++
			}
			if seg == "{"+ReferenceParam+"}" && (i == 0 || segments[i-1] != "references") {
				t.Errorf("%s: {%s} outside a references segment", p, ReferenceParam)
			}
			if strings.Contains(seg, "event_id") {
				t.Errorf("%s: a route takes an event id by name", p)
			}
		}
	}
	if seenReference != 2 {
		t.Fatalf("found %d reference patterns, want the central and the project one (patterns %v)", seenReference, patterns)
	}
	// The reference form refuses every event id form.
	for _, id := range []string{uuid.NewString(), "{" + uuid.NewString() + "}", "urn:uuid:" + uuid.NewString()} {
		if validReference(id) {
			t.Errorf("validReference accepts the event id form %q", id)
		}
	}
}

func refersToReference(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return strings.Trim(e.Value, "`\"") == ReferenceParam
	case *ast.Ident:
		return e.Name == "ReferenceParam"
	}
	return false
}

// The reference resolution's three shapes.
func TestTheReferenceResolutionNamesWhatItResolvedTo(t *testing.T) {
	base, own, _, _ := threePartitions(t)
	summary := record(t, 9, 7, securitysignal.Canonical{Signal: signal("prompt.injection", "high")})
	window := &WindowSummary{ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), Type: "prompt.injection", Count: 49,
		WindowStart: fixtureTime.Truncate(time.Minute), WindowEnd: fixtureTime.Truncate(time.Minute).Add(time.Minute)}
	closed := *window
	at := fixtureTime
	closed.ClosedAt = &at
	signalRef, summaryRef, openRef := securitysignal.NewReference(), securitysignal.NewReference(), securitysignal.NewReference()
	store := &referenceStore{fakeStore: base, found: map[string]ResolvedReference{
		signalRef:  {Signal: &own},
		summaryRef: {Signal: &summary, Window: &closed},
		openRef:    {Window: window},
	}}
	r := referenceRouter(NewHandler(store))
	for ref, want := range map[string]string{signalRef: ResolvedSignal, summaryRef: ResolvedWindowSummary, openRef: ResolvedOpenWindow} {
		rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/references/"+ref)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", want, rec.Code, rec.Body.String())
		}
		got := decodeBody[ReferenceResolution](t, rec)
		if got.ResolvedTo != want {
			t.Fatalf("resolved_to %q, want %q", got.ResolvedTo, want)
		}
		switch want {
		case ResolvedSignal:
			if got.Signal == nil || got.Signal.SignalID != own.EventID || got.Window != nil {
				t.Fatalf("signal resolution %+v", got)
			}
		case ResolvedWindowSummary:
			if got.Signal == nil || got.Signal.SignalID != summary.EventID || got.Window == nil || got.Window.Count != 49 {
				t.Fatalf("summary resolution %+v", got)
			}
		case ResolvedOpenWindow:
			if got.Signal != nil || got.Window == nil || got.Window.ClosedAt != nil {
				t.Fatalf("open window resolution %+v", got)
			}
		}
	}
}

func projectOrNil(id *objectids.ProjectID) *int64 {
	if id == nil {
		return nil
	}
	value := numberOfTestProject(*id)
	return &value
}
