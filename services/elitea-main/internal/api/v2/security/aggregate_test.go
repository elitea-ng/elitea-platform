package security

// The aggregate routes (ADR-0058 E5.2b, issue 2668): the project surface
// counts only the path project, the central one every partition (the
// platform's included), and the bucket parameter is allow-listed with a
// fallback to the default.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// aggregateStore counts the fake ledger as the SQL does: the partition
// filter, the time range, and the top projects.
type aggregateStore struct {
	*fakeStore
	queries []AggregateQuery
}

func (a *aggregateStore) Aggregate(_ context.Context, q AggregateQuery) (AggregateCounts, error) {
	a.queries = append(a.queries, q)
	var out AggregateCounts
	byProject := map[int64]int64{}
	for _, r := range a.records {
		if q.ProjectID != nil && r.ProjectID != *q.ProjectID {
			continue
		}
		if r.OccurredAt.Before(q.Since) || !r.OccurredAt.Before(q.Until) {
			continue
		}
		view, err := decode(r)
		if err != nil {
			return AggregateCounts{}, err
		}
		s := view.canonical.Signal
		out.Series = append(out.Series, SeriesPoint{
			BucketStart: r.OccurredAt.Truncate(q.Bucket), Category: s.Category, Severity: string(s.Severity), Count: 1,
		})
		byProject[numberOfTestProject(r.ProjectID)]++
		if s.Severity == securitysignal.SeverityHigh || s.Severity == securitysignal.SeverityCritical {
			out.OpenHighSeverity++
		}
	}
	for project, n := range byProject {
		out.TopProjects = append(out.TopProjects, ProjectCount{ProjectID: projectOrNull(objectids.ProjectIDFromTestNumber(uint64(project))), Count: n})
	}
	return out, nil
}

func aggregateRouter(h *Handler) chi.Router {
	r := chi.NewRouter()
	r.Get("/console"+AdminAggregatePath, h.AdminAggregate)
	r.Get("/elitea_core"+ProjectAggregatePath, h.ProjectAggregate)
	return r
}

func projectsOf(a Aggregates) map[int64]int64 {
	out := map[int64]int64{}
	for _, p := range a.TopProjects {
		out[numberOfTestProjectOrNull(p.ProjectID)] = p.Count
	}
	return out
}

func TestTheProjectAggregateCountsOnlyThatProject(t *testing.T) {
	base, _, _, _ := threePartitions(t)
	store := &aggregateStore{fakeStore: base}
	r := aggregateRouter(NewHandler(store))
	// The fixture's rows are a few minutes before fixtureTime.
	window := "?since=" + fixtureTime.Add(-time.Hour).Format(time.RFC3339) + "&until=" + fixtureTime.Add(time.Minute).Format(time.RFC3339)

	rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/aggregates"+window)
	if rec.Code != http.StatusOK {
		t.Fatalf("project aggregate: %d %s", rec.Code, rec.Body.String())
	}
	got := decodeBody[Aggregates](t, rec)
	if projects := projectsOf(got); len(projects) != 1 || projects[7] != 1 {
		t.Fatalf("project 7's aggregate counts %v, want project 7 only", projects)
	}
	if last := store.queries[len(store.queries)-1]; last.ProjectID == nil || *last.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) {
		t.Fatalf("the project aggregate asked for partition %v, want 7", last.ProjectID)
	}
	if len(got.Series) != 1 || got.Series[0].Category != "prompt" || got.OpenHighSeverity != 1 {
		t.Fatalf("project series %+v open %d", got.Series, got.OpenHighSeverity)
	}

	// The project surface takes no project_id filter: the partition is the
	// path's.
	if rec := get(t, r, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/aggregates?project_id=00000000-0000-0000-0000-000000000008"); rec.Code != http.StatusBadRequest {
		t.Fatalf("a project_id filter on the project surface: %d, want 400", rec.Code)
	}
}

func TestTheCentralAggregateIncludesThePlatformPartition(t *testing.T) {
	base, _, _, _ := threePartitions(t)
	store := &aggregateStore{fakeStore: base}
	r := aggregateRouter(NewHandler(store))
	window := "?since=" + fixtureTime.Add(-time.Hour).Format(time.RFC3339) + "&until=" + fixtureTime.Add(time.Minute).Format(time.RFC3339)

	got := decodeBody[Aggregates](t, get(t, r, "/console/security_signals/aggregates"+window))
	projects := projectsOf(got)
	if projects[7] != 1 || projects[8] != 1 || projects[0] != 1 {
		t.Fatalf("the central aggregate counts %v, want projects 7, 8 and the platform partition 0", projects)
	}
	if last := store.queries[len(store.queries)-1]; last.ProjectID != nil {
		t.Fatalf("the central aggregate narrowed to %s", *last.ProjectID)
	}
	if got.OpenHighSeverity != 3 {
		t.Fatalf("open high severity %d, want 3 (two high, one critical)", got.OpenHighSeverity)
	}

	// project_id=0 narrows to the platform partition only.
	narrowed := decodeBody[Aggregates](t, get(t, r, "/console/security_signals/aggregates"+window+"&project_id=00000000-0000-0000-0000-000000000000"))
	if p := projectsOf(narrowed); len(p) != 1 || p[0] != 1 {
		t.Fatalf("project_id=0 counts %v, want the platform partition only", p)
	}
}

func TestTheAggregateTakesIncludePlatform(t *testing.T) {
	base, _, _, _ := threePartitions(t)
	store := &aggregateStore{fakeStore: base}
	r := aggregateRouter(NewHandler(store))
	window := "?since=" + fixtureTime.Add(-time.Hour).Format(time.RFC3339) + "&until=" + fixtureTime.Add(time.Minute).Format(time.RFC3339)
	project := "00000000-0000-0000-0000-000000000007"
	for _, tc := range []struct {
		query    string
		hasProj  bool
		platform bool
		noMatch  bool
	}{
		{"", false, false, false},
		{"&include_platform=true", false, true, false},
		{"&project_id=" + project, true, false, false},
		{"&project_id=" + project + "&include_platform=true", true, true, false},
		{"&project_id=7&include_platform=true", false, true, false},
	} {
		if rec := get(t, r, "/console/security_signals/aggregates"+window+tc.query); rec.Code != http.StatusOK {
			t.Fatalf("%q = %d", tc.query, rec.Code)
		}
		if len(store.queries) == 0 {
			t.Fatalf("%q: the store was not asked", tc.query)
		}
		last := store.queries[len(store.queries)-1]
		if (last.ProjectID != nil) != tc.hasProj || last.IncludePlatform != tc.platform || last.NoMatch != tc.noMatch {
			t.Fatalf("%q: project %v include_platform %v no_match %v", tc.query, last.ProjectID, last.IncludePlatform, last.NoMatch)
		}
	}
	if rec := get(t, r, "/console/security_signals/aggregates"+window+"&include_platform=maybe"); rec.Code != http.StatusBadRequest {
		t.Fatalf("include_platform=maybe = %d, want 400", rec.Code)
	}
}

func TestTheBucketIsAllowListed(t *testing.T) {
	base, _, _, _ := threePartitions(t)
	store := &aggregateStore{fakeStore: base}
	r := aggregateRouter(NewHandler(store))
	for _, tc := range []struct {
		param, want string
		width       time.Duration
	}{
		{"", DefaultBucket, time.Hour},
		{"15m", "15m", 15 * time.Minute},
		{"6h", "6h", 6 * time.Hour},
		{"1d", "1d", 24 * time.Hour},
		{"1s", DefaultBucket, time.Hour},
		{"1h;DROP", DefaultBucket, time.Hour},
		{"10000h", DefaultBucket, time.Hour},
	} {
		rec := get(t, r, "/console/security_signals/aggregates?bucket="+tc.param)
		if rec.Code != http.StatusOK {
			t.Fatalf("bucket %q: %d, want 200 (an unknown value falls back)", tc.param, rec.Code)
		}
		var body struct {
			Bucket string `json:"bucket"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Bucket != tc.want || store.queries[len(store.queries)-1].Bucket != tc.width {
			t.Fatalf("bucket %q answered %q (width %v), want %q (%v)", tc.param, body.Bucket,
				store.queries[len(store.queries)-1].Bucket, tc.want, tc.width)
		}
	}
}

func TestTheAggregateRangeIsBounded(t *testing.T) {
	base, _, _, _ := threePartitions(t)
	store := &aggregateStore{fakeStore: base}
	r := aggregateRouter(NewHandler(store))

	// The default: the 24 hours before now.
	if rec := get(t, r, "/console/security_signals/aggregates"); rec.Code != http.StatusOK {
		t.Fatalf("default range: %d", rec.Code)
	}
	if q := store.queries[len(store.queries)-1]; q.Until.Sub(q.Since) != DefaultAggregateRange {
		t.Fatalf("default range %v, want %v", q.Until.Sub(q.Since), DefaultAggregateRange)
	}
	until := fixtureTime
	if rec := get(t, r, "/console/security_signals/aggregates?until="+until.Format(time.RFC3339)); rec.Code != http.StatusOK {
		t.Fatalf("until only: %d", rec.Code)
	}
	if q := store.queries[len(store.queries)-1]; !q.Until.Equal(until) || !q.Since.Equal(until.Add(-DefaultAggregateRange)) {
		t.Fatalf("until only read %v..%v", q.Since, q.Until)
	}
	for name, query := range map[string]string{
		"over 90 days":  "?since=" + until.Add(-MaxAggregateRange-time.Second).Format(time.RFC3339) + "&until=" + until.Format(time.RFC3339),
		"until first":   "?since=" + until.Format(time.RFC3339) + "&until=" + until.Add(-time.Hour).Format(time.RFC3339),
		"bad time":      "?since=yesterday",
		"since in time": "?since=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	} {
		if rec := get(t, r, "/console/security_signals/aggregates"+query); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, rec.Code)
		}
	}
	// A number where the project id is expected answers like an unknown GUID:
	// nothing counted, and the store is not asked.
	asked := len(store.queries)
	rec := get(t, r, "/console/security_signals/aggregates?project_id=7")
	if got := decodeBody[Aggregates](t, rec); rec.Code != http.StatusOK || len(got.Series) != 0 || len(got.TopProjects) != 0 || got.OpenHighSeverity != 0 {
		t.Fatalf("a number as project_id: %d %+v, want 200 and nothing counted", rec.Code, got)
	}
	if len(store.queries) != asked {
		t.Fatal("a number as project_id asked the store")
	}
	exactly := "?since=" + until.Add(-MaxAggregateRange).Format(time.RFC3339) + "&until=" + until.Format(time.RFC3339)
	if rec := get(t, r, "/console/security_signals/aggregates"+exactly); rec.Code != http.StatusOK {
		t.Fatalf("exactly 90 days: %d, want 200", rec.Code)
	}
}

// A store without the aggregate read (a test double of the list) answers
// 503, never a panic.
func TestAStoreWithoutAggregatesAnswers503(t *testing.T) {
	base, _, _, _ := threePartitions(t)
	r := aggregateRouter(NewHandler(base))
	if rec := get(t, r, "/console/security_signals/aggregates"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no aggregator: %d, want 503", rec.Code)
	}
}
