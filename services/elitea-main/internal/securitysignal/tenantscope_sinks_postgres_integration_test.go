package securitysignal_test

// The tenant-scope property of ADR-0058 (story E0.18, issue 2644) over the
// sinks; the fixture, the seeds and the report are in
// tenantscope_postgres_integration_test.go. Two tests:
//
//   - every filter combination (categories, minimum severity, types, the
//     projects list) under every sink scope (an operator sink, an
//     administrator sink, a project sink of A and of B), over the ledger rows
//     of the fixture mapped to export events the way the relay maps them
//     (auditexport.FromSignalRow), decided by the relay's own decision
//     (auditexport.ScopedFilter(...).Admits) and held to the rule restated
//     here: a sink receives exactly the events its filter and its partition
//     allow, and a project sink never an event of another partition;
//   - the export composed as Main composes it, the two environment sinks,
//     operator sinks with filters drawn from the seed and one administrator
//     sink created through the console's sink service, behind loopback
//     receivers: once every sink's relay position is past the fixture's
//     last row in each partition, each receiver holds exactly the fixture
//     events its filter allows, and no identity of a person whose signals it
//     did not receive.
//
// The project-sink property over the relay itself is E4.13a's
// (auditexport/projectsink_property_test.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// tsSinkAdmits is the rule of ADR-0058 decisions 2 and 6 and section 6,
// restated for the test: a project sink (scopeProject != 0) receives only
// its own partition; a floor type reaches every sink that may receive its
// partition; the projects list of a platform sink narrows by partition; a
// named type is received whatever the categories and the minimum severity
// say; an opt-in type only when named; then the categories and the minimum
// severity.
// tsID is the project that a test names by a number.
func tsID(n int64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(uint64(n)) }

func tsSinkAdmits(f auditexport.StoredFilter, scopeProject int64, r tsRow) bool {
	if scopeProject != 0 && r.partition != scopeProject {
		return false
	}
	if securitysignal.IsFloorType(r.typ) {
		return true
	}
	if scopeProject == 0 && len(f.Projects) > 0 && !slices.Contains(f.Projects, tsID(r.partition)) {
		return false
	}
	named := slices.Contains(f.Types, r.typ)
	if slices.Contains(auditexport.OptInSignalTypes, r.typ) {
		return named
	}
	if named {
		return true
	}
	if len(f.Categories) > 0 && !slices.Contains(f.Categories, r.category) {
		return false
	}
	if f.MinSeverity != "" && securitysignal.Severity(r.severity).Rank() < securitysignal.Severity(f.MinSeverity).Rank() {
		return false
	}
	return true
}

// tsAdmits is a sink's decision: the relay's (ScopedFilter, then Admits),
// or a deliberately wrong one for the mutation check.
type tsAdmits func(stored auditexport.StoredFilter, scope auditexport.SinkScope, e auditexport.Event) bool

func relayAdmits(stored auditexport.StoredFilter, scope auditexport.SinkScope, e auditexport.Event) bool {
	return auditexport.ScopedFilter(stored, scope).Admits(e)
}

// tsSinkScopes are the scopes a sink record can have.
var tsSinkScopes = []auditexport.SinkScope{
	{Origin: auditexport.SinkOriginOperator},
	{Origin: auditexport.SinkOriginAdministrator},
	{Origin: auditexport.SinkOriginProject, ProjectID: objectids.ProjectIDFromTestNumber(uint64(tsProjectA))},
	{Origin: auditexport.SinkOriginProject, ProjectID: objectids.ProjectIDFromTestNumber(uint64(tsProjectB))},
}

// subsets is every subset of values, the empty one first.
func subsets[T any](values []T) [][]T {
	out := [][]T{nil}
	for _, v := range values {
		for _, s := range out[:len(out):len(out)] {
			out = append(out, append(slices.Clone(s), v))
		}
	}
	return out
}

// tsFilterCombinations is every combination of the filter's dimensions
// over the fixture: each subset of its categories, each minimum severity
// (and none), each subset of two named types (one of them opt-in), and the
// projects lists none, A, B and both.
func (f *tsFixture) tsFilterCombinations() []auditexport.StoredFilter {
	var categories []string
	for _, r := range f.rows {
		if !slices.Contains(categories, r.category) {
			categories = append(categories, r.category)
		}
	}
	slices.Sort(categories)
	var out []auditexport.StoredFilter
	for _, cats := range subsets(categories) {
		for _, sev := range []string{"", "info", "low", "medium", "high", "critical"} {
			for _, types := range subsets([]string{"content.prompt_injection", "resource.rate_limited"}) {
				for _, projects := range subsets([]objectids.ProjectID{tsID(tsProjectA), tsID(tsProjectB)}) {
					out = append(out, auditexport.StoredFilter{MinSeverity: sev, Categories: cats, Types: types, Projects: projects})
				}
			}
		}
	}
	return out
}

// exportEvents maps the fixture's ledger rows to export events as the
// relay does, and checks that each event names its row's partition.
func (f *tsFixture) exportEvents(t *testing.T) []auditexport.Event {
	t.Helper()
	out := make([]auditexport.Event, len(f.rows))
	for i, r := range f.rows {
		e, err := auditexport.FromSignalRow(auditexport.SignalRow{ID: r.id, Canonical: r.canonical, PrevHash: r.prevHash, Hash: r.hash})
		if err != nil {
			t.Fatalf("seed %d: map row %s: %v", f.seed, r.eventID, err)
		}
		if e.EventID != r.eventID || (r.partition == 0) != (e.Tenant.ProjectID == nil) || (r.partition != 0 && *e.Tenant.ProjectID != tsID(r.partition)) {
			t.Fatalf("seed %d: row %s of partition %d maps to event %s of tenant %v", f.seed, r.eventID, r.partition, e.EventID, e.Tenant.ProjectID)
		}
		out[i] = e
	}
	return out
}

// checkSinkFilters holds admits to tsSinkAdmits for every filter
// combination, every scope and every fixture event.
func checkSinkFilters(f *tsFixture, events []auditexport.Event, admits tsAdmits) []string {
	var out []string
	for _, stored := range f.tsFilterCombinations() {
		for _, scope := range tsSinkScopes {
			for i, e := range events {
				r := f.rows[i]
				got := admits(stored, scope, e)
				want := tsSinkAdmits(stored, numberOfTestProject(scope.Project()), r)
				switch {
				case got && scope.Project() != (objectids.ProjectID{}) && tsID(r.partition) != scope.Project():
					out = append(out, fmt.Sprintf("a project sink of %s with filter %+v admits %s (%s) of partition %d",
						scope.Project(), stored, r.eventID, r.typ, r.partition))
				case got != want:
					out = append(out, fmt.Sprintf("a %s sink of project %s with filter %+v: admits %s (%s %s %s, partition %d) = %v, want %v",
						scope.Origin, scope.ProjectID, stored, r.eventID, r.typ, r.category, r.severity, r.partition, got, want))
				}
			}
		}
	}
	return out
}

// Every filter combination under every sink scope receives exactly the
// events its filter and its partition allow.
func TestTenantScopeOverEverySinkFilter(t *testing.T) {
	forEachTenantScopeSeed(t, func(t *testing.T, seed uint64) {
		f := newTenantScopeFixture(t, seed)
		reportViolations(t, fmt.Sprintf("seed %d", seed), checkSinkFilters(f, f.exportEvents(t), relayAdmits))
	})
}

// The mutation check of the sinks: a decision that ignores the sink's
// scope (a project sink filtered as a platform sink) makes the property
// red, with a project sink receiving another partition's event.
func TestTenantScopeSinkPropertyFailsWhenAFilterIgnoresTheScope(t *testing.T) {
	f := newTenantScopeFixture(t, tenantScopeSeeds(t)[0])
	scopeBlind := func(stored auditexport.StoredFilter, _ auditexport.SinkScope, e auditexport.Event) bool {
		return auditexport.FilterOf(stored).Admits(e)
	}
	violations := checkSinkFilters(f, f.exportEvents(t), scopeBlind)
	if !slices.ContainsFunc(violations, func(v string) bool { return strings.HasPrefix(v, "a project sink of ") }) {
		t.Fatalf("the property did not catch a project sink receiving another partition's events (%d other violations)", len(violations))
	}
}

// tsKey signs the webhook sinks' bodies; the receivers verify it.
var tsKey = exporttest.SigningKey{ID: "tenant-scope-1", Secret: []byte("tenant-scope-webhook-secret-00001"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

// tsSinkBound bounds the wait for the relay to pass the fixture: a bounded
// wait on the relay's positions, never a sleep that asserts time.
const tsSinkBound = 90 * time.Second

// tsSink is one export sink of the composed test and its receiver.
type tsSink struct {
	name    string
	filter  auditexport.StoredFilter
	webhook *exporttest.WebhookReceiver
	otlp    *exporttest.OTLPReceiver
}

func (s tsSink) delivered(eventID string) int {
	if s.otlp != nil {
		return s.otlp.Delivered(eventID)
	}
	return s.webhook.Delivered(eventID)
}

func (s tsSink) bodies() [][]byte {
	if s.otlp != nil {
		return s.otlp.AllBodies()
	}
	return s.webhook.AllBodies()
}

// tsDrawFilter draws a stored filter: a minimum severity always (a stated
// filter without one gets low), and each list on with probability one half.
func tsDrawFilter(r *rand.Rand) auditexport.StoredFilter {
	f := auditexport.StoredFilter{
		MinSeverity: []string{"info", "low", "medium", "high", "critical"}[r.IntN(5)],
		Categories:  []string{}, Types: []string{}, Projects: []objectids.ProjectID{},
	}
	pick := func(all []string) []string {
		var out []string
		for _, v := range all {
			if r.IntN(2) == 0 {
				out = append(out, v)
			}
		}
		if out == nil {
			out = []string{}
		}
		return out
	}
	if r.IntN(2) == 0 {
		f.Categories = pick([]string{"access", "content", "egress", "platform", "resource"})
	}
	if r.IntN(2) == 0 {
		f.Types = pick([]string{"access.authn_failed", "content.prompt_injection", "resource.rate_limited"})
	}
	if r.IntN(2) == 0 {
		for _, p := range []int64{tsProjectA, tsProjectB} {
			if r.IntN(2) == 0 {
				f.Projects = append(f.Projects, tsID(p))
			}
		}
	}
	return f
}

// tsSinksFileEntry is an operator sinks file entry (the chart's form) for
// a loopback webhook receiver with signals on.
func tsSinksFileEntry(name, url string, f auditexport.StoredFilter) (string, error) {
	type filter struct {
		MinSeverity string                `json:"minSeverity,omitempty"`
		Categories  []string              `json:"categories,omitempty"`
		Projects    []objectids.ProjectID `json:"projects,omitempty"`
		Types       []string              `json:"types,omitempty"`
	}
	entry := map[string]any{
		"name": name, "type": "webhook", "url": url, "keysFile": "keys.json", "signalsEnabled": true,
		"options": map[string]any{"egressAllowlist": []string{"127.0.0.1"}},
		"filter":  filter{MinSeverity: f.MinSeverity, Categories: f.Categories, Projects: f.Projects, Types: f.Types},
	}
	raw, err := json.Marshal(entry)
	return string(raw), err
}

// tsExport is the export composed as Main composes it.
type tsExport struct {
	sinks []tsSink
	logs  *syncLog
}

// startTenantScopeExport starts the export over pool with the two
// environment sinks (their filters on their records), the operator sinks
// of the sinks file and one administrator sink, and waits for its first pass (every sink holds
// its start position). The fixture's signals are written after this, so
// every sink receives each partition from the fixture's first row.
func startTenantScopeExport(t *testing.T, pool *pgxpool.Pool, r *rand.Rand) *tsExport {
	t.Helper()
	ctx := context.Background()
	x := &tsExport{logs: &syncLog{}}
	secrets := t.TempDir()
	keys := fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":%q}]}`, tsKey.ID, tsKey.Secret, tsKey.Created.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(secrets, "keys.json"), []byte(keys), 0o600); err != nil {
		t.Fatal(err)
	}

	fileSinks := []tsSink{
		{name: "ts_all", filter: auditexport.StoredFilter{MinSeverity: "info"}},
		{name: "ts_project_a", filter: auditexport.StoredFilter{MinSeverity: "info", Projects: []objectids.ProjectID{tsID(tsProjectA)}}},
		{name: "ts_project_b_content", filter: auditexport.StoredFilter{MinSeverity: "info", Projects: []objectids.ProjectID{tsID(tsProjectB)}, Categories: []string{"content"}}},
		{name: "ts_opt_in", filter: auditexport.StoredFilter{MinSeverity: "critical", Types: []string{"resource.rate_limited"}}},
	}
	for i := range 4 {
		fileSinks = append(fileSinks, tsSink{name: fmt.Sprintf("ts_drawn_%d", i), filter: tsDrawFilter(r)})
	}
	var entries []string
	for i := range fileSinks {
		fileSinks[i].webhook = exporttest.NewWebhookReceiver(t, tsKey)
		entry, err := tsSinksFileEntry(fileSinks[i].name, fileSinks[i].webhook.URL(), fileSinks[i].filter)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	sinksFile := filepath.Join(t.TempDir(), "sinks.json")
	body := fmt.Sprintf(`{"secretsDir":%q,"sinks":[%s]}`, secrets, strings.Join(entries, ","))
	if err := os.WriteFile(sinksFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	otlp := tsSink{name: "otlp", filter: auditexport.StoredFilter{MinSeverity: "info"}, otlp: exporttest.NewOTLPReceiver(t)}
	webhook := tsSink{name: "webhook", filter: tsDrawFilter(r), webhook: exporttest.NewWebhookReceiver(t, tsKey)}
	env := map[string]string{
		auditexport.EnvEgressAllowlist: "127.0.0.1", auditexport.EnvInterval: "1s",
		auditexport.EnvSecuritySignals: "true", auditexport.EnvSignalsEnabled: "true",
		auditexport.EnvOTLPEndpoint: otlp.otlp.URL(), auditexport.EnvWebhookURL: webhook.webhook.URL(),
		auditexport.EnvWebhookKeysFile: filepath.Join(secrets, "keys.json"),
		auditexport.EnvSinksFile:       sinksFile,
		// The administrator sinks (E4.3a): one, created through the
		// console's service before the boot, below.
		auditexport.EnvAdministratorSinksEnabled: "true",
	}
	admin := tsSink{name: "ts_administrator", filter: auditexport.StoredFilter{MinSeverity: "medium", Projects: []objectids.ProjectID{tsID(tsProjectB)}},
		webhook: exporttest.NewWebhookReceiver(t, tsKey)}
	sealer := createTenantScopeAdministratorSink(t, pool, admin, keys)
	// The environment sinks' records, with their filters, before the boot:
	// a record that exists keeps its filter, so the first pass already
	// reads it (a filter written after the boot could race a pass).
	for _, s := range []tsSink{otlp, webhook} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, min_severity, filter_categories, filter_types, filter_projects)
VALUES ($1, $1, 'operator', $2, $3, $4, $5)
ON CONFLICT (name) DO UPDATE
   SET min_severity = EXCLUDED.min_severity, filter_categories = EXCLUDED.filter_categories,
       filter_types = EXCLUDED.filter_types, filter_projects = EXCLUDED.filter_projects`,
			s.name, s.filter.MinSeverity, nonNil(s.filter.Categories), nonNil(s.filter.Types), nonNil(s.filter.Projects)); err != nil {
			t.Fatalf("write the record of the %s sink: %v", s.name, err)
		}
	}
	conf, err := auditexport.ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	// The allowlist an administrator sink's target must be on: the
	// loopback receiver, as the sink service's harness adds it.
	conf.AllowedTargets = append(conf.AllowedTargets, auditexport.AllowedTarget{Host: "127.0.0.1"})
	if err := ocsf.RegisterWebhookFormat(); err != nil {
		t.Fatal(err)
	}
	svc, err := auditexport.Build(ctx, conf, auditexport.Deps{DB: pool, Logger: slog.New(slog.NewJSONHandler(x.logs, nil)),
		SinkSecrets: auditexport.SealedSinkSecrets{DB: pool, Sealer: sealer}})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = svc.Run(runCtx, false)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = svc.Close(context.Background())
	})
	x.sinks = append(append(fileSinks, otlp), webhook, admin)

	deadline := time.Now().Add(tsSinkBound)
	for {
		var records, starts int
		if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE origin IN ('operator', 'administrator')),
       (SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = $1 AND partition_key = '')`,
			auditexport.StreamSecuritySignals).Scan(&records, &starts); err != nil {
			t.Fatal(err)
		}
		if records >= len(x.sinks) && starts >= len(x.sinks) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the export's first pass did not run within %v: %d sink records, %d start positions, want %d; log:\n%s",
				tsSinkBound, records, starts, len(x.sinks), x.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	return x
}

// tsAdminAudit is the admin audit recorder of the sink service: the test
// reads nothing from it.
type tsAdminAudit struct{}

func (tsAdminAudit) Record(context.Context, audit.Event) {}

// createTenantScopeAdministratorSink creates s as an administrator webhook
// sink through the sink service the console uses (sealed signing key, the
// receiver on the sink's own egress allowlist and on the deployment's
// target allowlist), and answers the sealer the export opens it with.
func createTenantScopeAdministratorSink(t *testing.T, pool *pgxpool.Pool, s tsSink, keys string) *auditexport.SinkSecretSealer {
	t.Helper()
	ctx := context.Background()
	sealer, err := auditexport.NewSinkSecretSealer(vaultsealtest.Ring(vaultsealtest.Raw(0x26)))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := auditexport.NewIdentityService(auditexport.IdentityService{DB: pool, AdminAudit: tsAdminAudit{},
		Keys: auditexport.SealedPseudonymKeyStore{Sealer: sealer}})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := auditexport.NewSinkService(auditexport.SinkService{DB: pool, Sealer: sealer, Identity: identity,
		Enabled: func() bool { return true },
		Targets: func() auditexport.TargetPolicy {
			return auditexport.TargetPolicy{Targets: []auditexport.AllowedTarget{{Host: "127.0.0.1"}}}
		}})
	if err != nil {
		t.Fatal(err)
	}
	var admin int64
	if err := pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`,
		"ts-sink-admin@tenant-scope.example").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	signals := true
	filter := s.filter
	if _, err := svc.Create(ctx, auditexport.SinkInput{Name: s.name, Type: auditexport.SinkTypeWebhook, Target: s.webhook.URL(),
		Secrets:        map[string]auditexport.SinkSecret{auditexport.SecretHMACKeys: auditexport.NewSinkSecret([]byte(keys))},
		Options:        map[string]any{auditexport.OptionEgressAllowlist: []any{"127.0.0.1"}},
		Filter:         &filter,
		SignalsEnabled: &signals,
	}, auditexport.SinkActor{UserID: admin}); err != nil {
		t.Fatalf("create the administrator sink: %v", err)
	}
	return sealer
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// behind names every sink whose relay position in a partition is not yet
// past the fixture's last row there; empty when every sink is past.
func (x *tsExport) behind(ctx context.Context, f *tsFixture) []string {
	type head struct{ epoch, seq int64 }
	heads := map[int64]head{}
	for _, r := range f.rows {
		h, ok := heads[r.partition]
		if !ok || r.epoch > h.epoch || (r.epoch == h.epoch && r.seq > h.seq) {
			heads[r.partition] = head{r.epoch, r.seq}
		}
	}
	var out []string
	for _, s := range x.sinks {
		for partition, h := range heads {
			var epoch, seq int64
			err := f.pool.QueryRow(ctx, `
SELECT c.last_txid, c.last_id
  FROM elitea_runtime.audit_export_cursors AS c
  JOIN elitea_runtime.audit_export_sinks AS k ON k.id = c.sink_id
 WHERE k.name = $1 AND c.stream = $2 AND c.partition_key = $3`,
				s.name, auditexport.StreamSecuritySignals, part(strconv.FormatInt(partition, 10))).Scan(&epoch, &seq)
			switch {
			case err != nil:
				out = append(out, fmt.Sprintf("%s holds no position in partition %d (%v)", s.name, partition, err))
			case epoch < h.epoch || (epoch == h.epoch && seq < h.seq):
				out = append(out, fmt.Sprintf("%s is at (%d, %d) in partition %d, the fixture ends at (%d, %d)", s.name, epoch, seq, partition, h.epoch, h.seq))
			}
		}
	}
	return out
}

// checkSinkDeliveries holds each receiver to its filter: every fixture
// event the filter allows arrived, none other did, and no identity of a
// person who is in none of the arrived events is in any body.
func checkSinkDeliveries(f *tsFixture, x *tsExport) []string {
	var out []string
	for _, s := range x.sinks {
		seen := map[string]bool{}
		for _, r := range f.rows {
			want := tsSinkAdmits(s.filter, 0, r)
			got := s.delivered(r.eventID) > 0
			if got != want {
				out = append(out, fmt.Sprintf("sink %s with filter %+v: received %s (%s %s %s, partition %d) = %v, want %v",
					s.name, s.filter, r.eventID, r.typ, r.category, r.severity, r.partition, got, want))
			}
			if want {
				for _, sur := range r.surrogates {
					seen[sur] = true
				}
			}
		}
		all := bytes.ToLower(bytes.Join(s.bodies(), []byte("\n")))
		for _, p := range f.people {
			if p.surrogate == "" || seen[p.surrogate] {
				continue
			}
			for _, v := range []string{p.surrogate, strconv.FormatInt(p.userID, 10), p.email} {
				if bytes.Contains(all, []byte(strings.ToLower(v))) {
					out = append(out, fmt.Sprintf("sink %s holds an identity (%s) of a person in none of its events", s.name, v))
				}
			}
		}
	}
	return out
}

// The composed export: the environment, operator and administrator sinks each
// receive exactly the fixture events their filter allows, from every
// partition, once the relay is past the fixture.
func TestTenantScopeSinksReceiveWhatTheirFilterAllows(t *testing.T) {
	forEachTenantScopeSeed(t, func(t *testing.T, seed uint64) {
		r := rand.New(rand.NewPCG(seed, seed^0x51c5))
		var x *tsExport
		f := newTenantScopeFixtureWith(t, seed, func(pool *pgxpool.Pool) { x = startTenantScopeExport(t, pool, r) })
		for _, s := range x.sinks {
			t.Logf("seed %d: sink %s filter %+v", seed, s.name, s.filter)
		}
		ctx := context.Background()
		deadline := time.Now().Add(tsSinkBound)
		for {
			behind := x.behind(ctx, f)
			if len(behind) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("seed %d: the relay did not pass the fixture within %v:\n  %s\nlog:\n%s",
					seed, tsSinkBound, strings.Join(behind, "\n  "), x.logs.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
		reportViolations(t, fmt.Sprintf("seed %d", seed), checkSinkDeliveries(f, x))
	})
}
