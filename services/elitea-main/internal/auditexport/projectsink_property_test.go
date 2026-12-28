package auditexport

// The scoping property of project export sinks (ADR-0058 section 6, story
// E4.13a, issue 2400) over the relay, against a real PostgreSQL with the
// test receivers of E0.19 (exporttest). Requires ELITEA_TEST_DATABASE_URL.
//
// Each run draws its sinks from a seed: every one of them a project sink of
// project A or B with a random combination of the filter's dimensions
// (sources, minimum severity, categories, types, and a projects list of the
// other project and the platform that the relay must ignore) and one of the
// three framings, beside a fixed set that covers each dimension alone and
// a record written by SQL. Events of every stream are written for A, B and
// the platform partition, with chain links of every chain, and every
// stream is checkpointed. The four statements of the ADR are asserted on
// what each receiver got. A failure prints the seed; rerun one with
// ELITEA_PROJECT_SINK_SEED=<seed>.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// projectSinkSeeds are the seeds of one run: ELITEA_PROJECT_SINK_SEED, or
// three drawn from the clock.
func projectSinkSeeds(t *testing.T) []uint64 {
	t.Helper()
	if v := os.Getenv("ELITEA_PROJECT_SINK_SEED"); v != "" {
		seed, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("ELITEA_PROJECT_SINK_SEED=%q: %v", v, err)
		}
		return []uint64{seed}
	}
	base := uint64(time.Now().UnixNano())
	return []uint64{base, base + 1, base + 2}
}

// randomProjectFilter draws a combination of the filter's dimensions. Each
// is on with probability one half, so all 32 combinations are reachable.
func randomProjectFilter(r *rand.Rand, other int64) (*StoredFilter, string) {
	f := &StoredFilter{}
	var tag []byte
	if r.IntN(2) == 0 {
		all := []string{"admin_audit", "run_step", "security_signal", "security_audit"}
		r.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		f.Sources = all[:1+r.IntN(len(all))]
		tag = append(tag, 's')
	}
	if r.IntN(2) == 0 {
		f.MinSeverity = []string{"info", "low", "medium", "high"}[r.IntN(4)]
		tag = append(tag, 'v')
	}
	if r.IntN(2) == 0 {
		f.Categories = []string{"content"}
		tag = append(tag, 'c')
	}
	if r.IntN(2) == 0 {
		f.Types = []string{"content.prompt_injection"}
		tag = append(tag, 't')
	}
	if r.IntN(2) == 0 {
		// The relay ignores a project sink's projects list; the service
		// never stores one, so this one is written by SQL.
		f.Projects = []objectids.ProjectID{testProject(other), {}}
		tag = append(tag, 'p')
	}
	if len(tag) == 0 {
		return nil, "none"
	}
	return f, string(tag)
}

// The property over the scoping: for projects A and B and every filter
// (none, a source list naming every source, a severity, categories,
// types, a projects list naming the other project and the platform) and
// each of the three framings, a project sink receives its project's
// events of every stream, never another project's or the platform's, and
// its checkpoints and links are its own. A record written by SQL with an
// empty filter and a projects list naming the other project is scoped all
// the same: the scope is the relay's, not the record's.
func TestProjectSinkReceivesOnlyItsProject(t *testing.T) {
	signaltest.Install(t)
	for _, seed := range projectSinkSeeds(t) {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Logf("rerun with ELITEA_PROJECT_SINK_SEED=%d", seed)
				}
			}()
			projectSinkScopingProperty(t, seed)
		})
	}
}

func projectSinkScopingProperty(t *testing.T, seed uint64) {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)

	type sinkCase struct {
		name    string
		project int64
		rcv     *exporttest.WebhookReceiver
	}
	filters := map[string]*StoredFilter{
		"none":       nil,
		"sources":    {Sources: []string{"admin_audit", "run_step", "security_signal", "security_audit"}},
		"severity":   {MinSeverity: "info"},
		"categories": {Categories: []string{"content"}},
		"types":      {Types: []string{"content.prompt_injection"}},
	}
	var cases []sinkCase
	for _, p := range []int64{projectA, projectB} {
		for fname, f := range filters {
			for _, framing := range []string{FramingEnvelope, FramingJSONArray, FramingNDJSON} {
				name := fmt.Sprintf("f%s_%s", fname[:3], framing[:3])
				rcv := exporttest.NewWebhookReceiver(t, registryKey)
				in := projectWebhook(name, rcv.URL())
				in.Framing, in.Filter = framing, f
				if _, err := h.projects.Create(ctx, testProject(p), in, h.actor()); err != nil {
					t.Fatalf("create %s in %d: %v", name, p, err)
				}
				cases = append(cases, sinkCase{name: name, project: p, rcv: rcv})
			}
		}
	}
	// The drawn sinks: a random combination of the dimensions, a framing
	// and a project each.
	framings := []string{FramingEnvelope, FramingJSONArray, FramingNDJSON}
	for i := range 8 {
		p, other := projectA, projectB
		if r.IntN(2) == 0 {
			p, other = projectB, projectA
		}
		f, tag := randomProjectFilter(r, other)
		framing := framings[r.IntN(len(framings))]
		name := fmt.Sprintf("r%d_%s_%s", i, tag, framing[:3])
		rcv := exporttest.NewWebhookReceiver(t, registryKey)
		in := projectWebhook(name, rcv.URL())
		in.Framing = framing
		var projects []objectids.ProjectID
		if f != nil {
			projects = f.Projects
			g := *f
			g.Projects = nil
			in.Filter = &g
		}
		created, err := h.projects.Create(ctx, testProject(p), in, h.actor())
		if err != nil {
			t.Fatalf("seed %d: create %s in %d: %v", seed, name, p, err)
		}
		if len(projects) > 0 {
			guids := make([]uuid.UUID, len(projects))
			for i, p := range projects {
				guids[i] = uuid.UUID(p)
			}
			if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET filter_projects = $2::uuid[] WHERE id = $1::uuid`, created.ID, guids); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("seed %d: sink %s of project %d, filter %+v", seed, name, p, f)
		cases = append(cases, sinkCase{name: name, project: p, rcv: rcv})
	}
	// A record written by SQL: an empty filter, a projects list of the
	// other project and the platform, the signal switch on.
	raw := exporttest.NewWebhookReceiver(t, registryKey)
	rawIn := projectWebhook("by_sql", raw.URL())
	created, err := h.projects.Create(ctx, testProject(projectA), rawIn, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sinks
   SET filter_sources = '{}', filter_categories = '{}', filter_types = '{}', min_severity = 'info',
       filter_projects = ARRAY[$2::uuid, '00000000-0000-0000-0000-000000000000'::uuid], signals_enabled = true
 WHERE id = $1::uuid`, created.ID, testProject(projectB)); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, sinkCase{name: "by_sql", project: projectA, rcv: raw})
	// And positions planted by SQL on project B's partition and the
	// platform partition of the two partitioned streams, at the start, as
	// if written before the guard: the relay never serves or checkpoints a
	// project sink's position outside its project (ownPartitionSQL), so
	// they are inert.
	for _, stream := range []string{StreamSecuritySignals, StreamSecurityAudit} {
		for _, partition := range []string{strconv.FormatInt(projectB, 10), "0"} {
			if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, partition_key, last_txid, last_id)
VALUES ($1, $2::uuid, $3, 0, 0) ON CONFLICT DO NOTHING`, stream, created.ID, partition); err != nil {
				t.Fatal(err)
			}
		}
	}

	svc, relays := h.exportService(t)
	security := h.securityRelay(t, svc)
	exportPass(t, svc, relays, security, false)
	ids := seedEverything(t, h.pool, fmt.Sprintf("prop%d", seed%1000000))
	for range 3 {
		exportPass(t, svc, relays, security, false)
	}
	exportPass(t, svc, relays, security, true)

	for _, c := range cases {
		events := received(t, c.rcv)
		if testing.Verbose() {
			counts := map[string]int{}
			for _, e := range events {
				counts[string(e.Source)+"/"+e.EventType]++
			}
			t.Logf("%s (%d): %v", c.name, c.project, counts)
		}
		assertScoped(t, fmt.Sprintf("seed %d: %s", seed, c.name), c.project, events)
		// The sink receives what its project wrote of every stream its
		// filter admits; the sink without a filter receives all of it.
		if c.name == "fnon_env" || c.name == "by_sql" {
			for _, id := range ids[c.project] {
				if c.rcv.Delivered(id) == 0 {
					t.Errorf("%s (project %d) did not receive its own event %s", c.name, c.project, id)
				}
			}
		}
		var sources []Source
		checkpointed := map[Source]bool{}
		for _, e := range events {
			if e.EventType == EventTypeCheckpoint {
				checkpointed[e.Source] = true
			} else if !slices.Contains(sources, e.Source) {
				sources = append(sources, e.Source)
			}
		}
		// Every stream that delivered to the sink gave it its checkpoint
		// (a stream whose events the filter all dropped moved no position,
		// and an unchanged position is not checkpointed again).
		for _, s := range sources {
			if !checkpointed[s] {
				t.Errorf("seed %d: %s: no %s checkpoint", seed, c.name, s)
			}
		}
		if c.name == "fnon_env" && len(sources) != 4 {
			t.Errorf("seed %d: the unfiltered sink received the streams %v, want all four", seed, sources)
		}
	}
}
