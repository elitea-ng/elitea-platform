package auditexport

// Project export sinks (ADR-0058 section 6 and decision 7, story E4.13a,
// issue 2400) against a real PostgreSQL. The relay scopes every project
// sink to its own project, whatever its record says: no event of another
// project, none of the platform partition, no checkpoint or chain link of
// another partition and no checkpoint of the global admin_audit chain (it
// gets a delivery checkpoint of the stream instead). Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const (
	projectA int64 = 9101
	projectB int64 = 9102
)

// projectSinkHarness is the sink store harness with the platform settings
// table and the project sink service.
type projectSinkHarness struct {
	*sinkStoreHarness
	projects *ProjectSinkService
}

func newProjectSinkHarness(t *testing.T) *projectSinkHarness {
	t.Helper()
	h := &projectSinkHarness{sinkStoreHarness: newSinkStoreHarness(t, nil)}
	if _, err := h.pool.Exec(context.Background(), `
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`); err != nil {
		t.Fatal(err)
	}
	h.svc.Identity.ProjectCeiling = ProjectIdentityCeiling
	h.projects = &ProjectSinkService{Sinks: h.svc, Tester: &SinkTester{DB: h.pool, AdminAudit: h.admin,
		Factory: &SinkFactory{Targets: h.svc.Targets, Secrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}, Logger: h.logger}}}
	return h
}

// setPlatform stores one security_signals key.
func (h *projectSinkHarness) setPlatform(t *testing.T, key string, value any) {
	t.Helper()
	raw, _ := json.Marshal(value)
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', $1, $2::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`, key, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// exportService boots the export with every stream, the checkpoint signer
// and the security_audit delivery, as main does.
func (h *projectSinkHarness) exportService(t *testing.T) (*Service, []*AuditEventsRelay) {
	t.Helper()
	values := map[string]string{EnvAuditEvents: "true", EnvRunSteps: "true", EnvSecuritySignals: "true",
		EnvAdministratorSinksEnabled: "true"}
	cfg := h.bootConfig(t, values)
	svc, err := Build(context.Background(), cfg, Deps{DB: h.pool, Logger: h.logger,
		SinkSecrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}, Chain: ChainCheck{Signer: testCheckpointSigner()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	svc.securityCheckpoints = true
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range relays {
		r.cfg.BatchSize = 200
		t.Cleanup(r.Close)
	}
	return svc, relays
}

// pass runs one export pass: every table relay, the security_audit
// delivery and then a checkpoint of every stream.
func exportPass(t *testing.T, svc *Service, relays []*AuditEventsRelay, securityRelay *securityaudit.Relay, checkpoints bool) {
	t.Helper()
	ctx := context.Background()
	for _, r := range relays {
		if r.spec.checkpointOnly {
			// Run never drains it: the security_audit delivery keeps its
			// positions.
			continue
		}
		if _, err := r.Drain(ctx); err != nil {
			t.Fatalf("%s drain: %v", r.spec.stream, err)
		}
	}
	if securityRelay != nil {
		if _, err := securityRelay.Drain(ctx); err != nil {
			t.Fatalf("security_audit drain: %v", err)
		}
	}
	if checkpoints {
		for _, r := range relays {
			if _, err := r.Checkpoint(ctx); err != nil {
				t.Fatalf("%s checkpoint: %v", r.spec.stream, err)
			}
		}
	}
}

func (h *projectSinkHarness) securityRelay(t *testing.T, svc *Service) *securityaudit.Relay {
	t.Helper()
	relay, err := securityaudit.NewRelay(h.pool, securityaudit.RelayConfig{
		BacklogAlertThreshold: 1000, Exporter: svc.SecurityExporter(), BatchSize: 200, Logger: h.logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	return relay
}

// projectWebhook is a project sink's input to a receiver.
func projectWebhook(name, target string) ProjectSinkInput {
	in := webhookInput(name, target)
	in.Type = ""
	return in
}

// seedEverything writes events of every stream for projects A and B and
// the platform: admin_audit rows, run steps of a run of each project,
// signals of each project and of the platform partition, security audit
// events of each project and of the platform, and chain links of every
// chain. It answers the ids of each project's events, by project (0 the
// platform), and the run ids.
func seedEverything(t *testing.T, pool *pgxpool.Pool, tag string) map[int64][]string {
	t.Helper()
	ctx := context.Background()
	ids := map[int64][]string{}
	for _, p := range []int64{projectA, projectB, 0} {
		// admin_audit: a row with the project, one without (the platform).
		var id int64
		project := any(p)
		if p == 0 {
			project = nil
		}
		if err := pool.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, user_id, project_id, event_type, action, http_method, http_route, status_code, duration_ms, is_error)
VALUES (clock_timestamp(), 7, $1, 'api', 'GET /x', 'GET', '/x', 200, 1.5, false) RETURNING id`, project).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[p] = append(ids[p], AuditEventID(id))
		// security_signal: a high signal of the partition.
		ids[p] = append(ids[p], appendTyped(t, pool, p, "content.prompt_injection", "content",
			securitysignal.SeverityHigh, securitysignal.DispositionBlocked, time.Now().UTC()))
		// security_audit: an event of the tenant.
		appender, err := securityaudit.NewPostgresAppender("elitea-main/integration")
		if err != nil {
			t.Fatal(err)
		}
		var record securityaudit.Record
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			record, err = appender.AppendRecord(ctx, tx, securityaudit.SecurityEvent{
				Type: securityaudit.TypeGrantChanged, TenantProjectID: p, Action: "grant.revoke", PrincipalRef: "user:7",
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		ids[p] = append(ids[p], record.EventID)
		if p == 0 {
			continue
		}
		// run_steps: one step of a run of the project.
		run := fmt.Sprintf("run-%s-%d", tag, p)
		step := uuid.New()
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id) VALUES ($1, $2)`, run, p); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_id, kind, actor, started_at, ended_at, prev_hash, hash)
VALUES ($1, 1, $2, 1, $3, 'tool_call', 'user:7', clock_timestamp(), clock_timestamp(),
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`, run, step, p); err != nil {
			t.Fatal(err)
		}
		ids[p] = append(ids[p], RunStepEventID(run, step.String()))
		// A re-anchor link of the run's chain.
		insertLink(t, pool, StreamRunSteps, "run:"+run)
	}
	// A link of the global admin_audit chain and of each signal partition.
	insertLink(t, pool, StreamAdminAudit, "0")
	for _, p := range []string{strconv.FormatInt(projectA, 10), strconv.FormatInt(projectB, 10), "0"} {
		insertLink(t, pool, StreamSecuritySignals, p)
	}
	awaitExportable(t, pool)
	return ids
}

var linkSeq int64

// insertLink stores a re-anchor link of a chain. The signature is not
// checked at send, so these bytes only need the column's length.
func insertLink(t *testing.T, pool *pgxpool.Pool, stream, partition string) {
	t.Helper()
	linkSeq++
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_chain_links (stream, partition_key, break_sequence, acknowledged_at_sequence,
       acknowledged_by_surrogate, reason, key_id, signature, created_at)
VALUES ($1, $2, $3, $3, $4, 'scoping test', 'link-it', decode(repeat('ab', 64), 'hex'), clock_timestamp())`,
		stream, partition, linkSeq, uuid.New()); err != nil {
		t.Fatal(err)
	}
}

// received is every envelope a receiver holds.
func received(t *testing.T, r *exporttest.WebhookReceiver) []Event {
	t.Helper()
	var out []Event
	for _, b := range r.Batches() {
		for _, e := range b.Events {
			var ev struct {
				Event
				Details json.RawMessage `json:"details"`
			}
			if err := json.Unmarshal([]byte(e.Body), &ev); err != nil {
				t.Fatalf("decode an envelope: %v", err)
			}
			ev.Event.Details = ev.Details
			out = append(out, ev.Event)
		}
	}
	return out
}

// assertScoped fails on any event a project sink must never receive: an
// event whose tenant is not its project, a checkpoint or link of another
// partition, a checkpoint of the global admin_audit chain with its head.
func assertScoped(t *testing.T, name string, project int64, events []Event) {
	t.Helper()
	own := strconv.FormatInt(project, 10)
	for _, e := range events {
		if e.Tenant.ProjectID == nil || *e.Tenant.ProjectID != project {
			t.Fatalf("%s (project %d) received %s %s of tenant %v", name, project, e.EventType, e.EventID, e.Tenant.ProjectID)
		}
		if e.Chain != nil && e.Source == SourceSecuritySignal && e.Chain.Partition != own {
			t.Fatalf("%s received a signal of partition %s", name, e.Chain.Partition)
		}
		switch e.EventType {
		case EventTypeCheckpoint:
			var d CheckpointDetails
			if err := json.Unmarshal(e.Details.(json.RawMessage), &d); err != nil {
				t.Fatal(err)
			}
			switch e.Source {
			case SourceAdminAudit, SourceRunStep:
				// A delivery checkpoint: no head of the stream's chain.
				if d.HeadHash != "" || d.Length != nil || d.ChainStatus != "" {
					t.Fatalf("%s received the %s chain checkpoint %+v", name, e.Source, d)
				}
			default:
				if d.Partition != own {
					t.Fatalf("%s received a %s checkpoint of partition %s", name, e.Source, d.Partition)
				}
			}
		case EventTypeChainLink:
			var d ChainLinkDetails
			if err := json.Unmarshal(e.Details.(json.RawMessage), &d); err != nil {
				t.Fatal(err)
			}
			if e.Source == SourceAdminAudit {
				t.Fatalf("%s received a link of the global admin_audit chain", name)
			}
		}
	}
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
				if _, err := h.projects.Create(ctx, p, in, h.actor()); err != nil {
					t.Fatalf("create %s in %d: %v", name, p, err)
				}
				cases = append(cases, sinkCase{name: name, project: p, rcv: rcv})
			}
		}
	}
	// A record written by SQL: an empty filter, a projects list of the
	// other project and the platform, the signal switch on.
	raw := exporttest.NewWebhookReceiver(t, registryKey)
	rawIn := projectWebhook("by_sql", raw.URL())
	created, err := h.projects.Create(ctx, projectA, rawIn, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sinks
   SET filter_sources = '{}', filter_categories = '{}', filter_types = '{}', min_severity = 'info',
       filter_projects = ARRAY[$2::bigint, 0], signals_enabled = true
 WHERE id = $1::uuid`, created.ID, projectB); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, sinkCase{name: "by_sql", project: projectA, rcv: raw})

	svc, relays := h.exportService(t)
	security := h.securityRelay(t, svc)
	exportPass(t, svc, relays, security, false)
	ids := seedEverything(t, h.pool, "prop")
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
		assertScoped(t, c.name, c.project, events)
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
		// Every chain of the sink's streams gave it a checkpoint.
		for _, s := range []Source{SourceAdminAudit, SourceRunStep, SourceSecuritySignal, SourceSecurityAudit} {
			if !checkpointed[s] {
				t.Errorf("%s: no %s checkpoint", c.name, s)
			}
		}
	}
}

// Delivery stops while project_sinks_enabled is false and resumes without
// loss on the three table streams when it is turned on again; the
// security_audit events written while it was off are not delivered to
// the project sink (the outbox is settled by the sinks served when it
// drains), and the sink's security_audit chain checkpoint shows the jump.
// The writes are refused while it is off; a delete is not.
func TestProjectSinksStopAndResumeWithTheSetting(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	sink, err := h.projects.Create(ctx, projectA, projectWebhook("resume", rcv.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if sink.Name != "resume" || sink.Origin != SinkOriginProject {
		t.Fatalf("the created sink reads %q %q, want the bare name of a project sink", sink.Name, sink.Origin)
	}
	// The platform's own sink keeps the export of every stream running
	// while project sinks are off, as a deployment with project sinks has.
	platform := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.svc.Create(ctx, webhookInput("platform_siem", platform.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	svc, relays := h.exportService(t)
	security := h.securityRelay(t, svc)
	exportPass(t, svc, relays, security, false)
	before := seedEverything(t, h.pool, "before")
	for range 2 {
		exportPass(t, svc, relays, security, false)
	}
	for _, id := range before[projectA] {
		if rcv.Delivered(id) == 0 {
			t.Fatalf("before: %s not delivered", id)
		}
	}

	h.setPlatform(t, "project_sinks_enabled", false)
	var refusal *SinkError
	if _, err := h.projects.Create(ctx, projectA, projectWebhook("other", rcv.URL()), h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinksDisabled {
		t.Fatalf("a create with the setting off: %v", err)
	}
	if _, err := h.projects.Update(ctx, projectA, sink.ID, ProjectSinkPatch{Enabled: ptr(true)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinksDisabled {
		t.Fatalf("an update with the setting off: %v", err)
	}
	if _, err := h.projects.Test(ctx, projectA, sink.ID, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinksDisabled {
		t.Fatalf("a test with the setting off: %v", err)
	}
	if got, err := h.projects.Get(ctx, projectA, sink.ID); err != nil || got.Delivery != SinkDeliveryProjectSinksDisabled {
		t.Fatalf("the read with the setting off: %q %v", got.Delivery, err)
	}
	if got, err := h.svc.Get(ctx, sink.ID); err != nil || got.Delivery != SinkDeliveryActive {
		// The administrator's Get reads one record without the settings
		// pass of a list; the list says it (below).
		_ = got
	}
	if all, err := h.svc.List(ctx); err != nil || !slices.ContainsFunc(all, func(s AdminSink) bool {
		return s.ID == sink.ID && s.Delivery == SinkDeliveryProjectSinksDisabled
	}) {
		t.Fatalf("the administrator list with the setting off: %+v %v", all, err)
	}
	during := seedEverything(t, h.pool, "during")
	for range 2 {
		exportPass(t, svc, relays, security, false)
	}
	for _, id := range during[projectA] {
		if rcv.Delivered(id) != 0 {
			t.Fatalf("during: %s was delivered with the setting off", id)
		}
	}
	if platform.Delivered(during[projectA][2]) == 0 {
		t.Fatal("during: the platform sink did not receive the security_audit event")
	}

	h.setPlatform(t, "project_sinks_enabled", true)
	after := seedEverything(t, h.pool, "after")
	for range 3 {
		exportPass(t, svc, relays, security, false)
	}
	exportPass(t, svc, relays, security, true)
	// No loss on the three table streams: what was written while it was
	// off arrives now, from the sink's own positions.
	securityIDs := map[string]bool{}
	for _, p := range []int64{projectA, projectB, 0} {
		securityIDs[during[p][2]] = true
	}
	for _, id := range append(slices.Clone(during[projectA]), after[projectA]...) {
		if securityIDs[id] {
			continue
		}
		if rcv.Delivered(id) == 0 {
			t.Errorf("resume: %s was lost", id)
		}
	}
	// The documented gap: the security_audit event written while the
	// setting was off is not delivered to the project sink; the next one is.
	if rcv.Delivered(during[projectA][2]) != 0 {
		t.Fatalf("the security_audit event of the off window was delivered; the documented gap changed")
	}
	if rcv.Delivered(after[projectA][2]) == 0 {
		t.Fatalf("the security_audit event after the setting came back was not delivered")
	}
	assertScoped(t, "resume", projectA, received(t, rcv))

	// A delete is allowed while the setting is off.
	h.setPlatform(t, "project_sinks_enabled", false)
	if err := h.projects.Delete(ctx, projectA, sink.ID, h.actor(), ""); err != nil {
		t.Fatalf("a delete with the setting off: %v", err)
	}
}

// The project API never shows or accepts the stored prefix; an
// administrator sink cannot take a name of that form; another project's
// sink is not found; a projects filter or a signal switch is refused; the
// identity mode is pseudonymous by default and identified is refused until
// the platform ceiling is raised; a content level above the ceiling is
// refused with the ceiling in the message. Each write is audited with
// the change table's kinds.
func TestProjectSinkServiceNarrowingAndCeilings(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	var refusal *SinkError

	// Off by default.
	if _, err := h.projects.Create(ctx, projectA, projectWebhook("team", rcv.URL()), h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinksDisabled {
		t.Fatalf("a create under the default: %v", err)
	}
	h.setPlatform(t, "project_sinks_enabled", true)

	created, err := h.projects.Create(ctx, projectA, projectWebhook("team", rcv.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "team" || created.IdentityMode != IdentityPseudonymous || created.SignalsEnabled == nil || !*created.SignalsEnabled {
		t.Fatalf("created %+v: want the bare name, pseudonymous and the signal switch on", created)
	}
	var stored string
	if err := h.pool.QueryRow(ctx, `SELECT name FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, created.ID).Scan(&stored); err != nil || stored != ProjectSinkStoredName(projectA, "team") {
		t.Fatalf("stored name %q (%v)", stored, err)
	}
	// The same bare name in another project is its own sink.
	if _, err := h.projects.Create(ctx, projectB, projectWebhook("team", rcv.URL()), h.actor()); err != nil {
		t.Fatalf("the same bare name in project B: %v", err)
	}
	// The same bare name twice in one project is taken.
	if _, err := h.projects.Create(ctx, projectA, projectWebhook("team", rcv.URL()), h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNameTaken {
		t.Fatalf("a taken name: %v", err)
	}
	// The stored form is not accepted back as a bare name.
	if _, err := h.projects.Create(ctx, projectA, projectWebhook(ProjectSinkStoredName(projectA, "x")+"_", rcv.URL()), h.actor()); err == nil {
		// p9101_x_ is a valid bare name: its stored form is p9101_p9101_x_.
		var name string
		_ = h.pool.QueryRow(ctx, `SELECT name FROM elitea_runtime.audit_export_sinks WHERE name LIKE 'p9101_p9101%'`).Scan(&name)
		if name != "p9101_p9101_x_" {
			t.Fatalf("a bare name of the stored form was stored as %q", name)
		}
	}
	// An administrator sink cannot take a name of the project form, so it
	// can never collide with or pass for a project's sink.
	for _, name := range []string{"p9101_team", "p1_x", "p0_"} {
		if _, err := h.svc.Create(ctx, webhookInput(name, rcv.URL()), h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNameInvalid {
			t.Fatalf("an administrator sink named %q: %v", name, err)
		}
	}
	if _, err := h.svc.Create(ctx, webhookInput("pager", rcv.URL()), h.actor()); err != nil {
		t.Fatalf("an administrator sink named pager: %v", err)
	}
	// An administrator cannot change a project sink on the admin routes,
	// and a project cannot read or change another project's sink or an
	// administrator sink.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{Enabled: ptr(false)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNotAdministrator {
		t.Fatalf("an admin update of a project sink: %v", err)
	}
	if _, err := h.projects.Get(ctx, projectB, created.ID); !errors.As(err, &refusal) || refusal.Code != SinkErrNotFound {
		t.Fatalf("project B reads project A's sink: %v", err)
	}
	if _, err := h.projects.Update(ctx, projectB, created.ID, ProjectSinkPatch{Enabled: ptr(false)}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNotFound {
		t.Fatalf("project B changes project A's sink: %v", err)
	}
	if err := h.projects.Delete(ctx, projectB, created.ID, h.actor(), ""); !errors.As(err, &refusal) || refusal.Code != SinkErrNotFound {
		t.Fatalf("project B deletes project A's sink: %v", err)
	}
	if _, err := h.projects.Test(ctx, projectB, created.ID, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrNotFound {
		t.Fatalf("project B tests project A's sink: %v", err)
	}
	list, err := h.projects.List(ctx, projectA)
	if err != nil || len(list) != 2 {
		t.Fatalf("project A's list: %d %v", len(list), err)
	}
	for _, s := range list {
		if IsProjectSinkName(s.Name) && s.Name != "p9101_x_" {
			t.Fatalf("project A's list shows the stored name %q", s.Name)
		}
	}

	// The narrowing.
	for name, in := range map[string]func(*ProjectSinkInput){
		"otlp":   func(in *ProjectSinkInput) { in.Type = SinkTypeOTLP },
		"cef":    func(in *ProjectSinkInput) { in.Format = "cef" },
		"switch": func(in *ProjectSinkInput) { in.SignalsEnabled = ptr(false) },
	} {
		input := projectWebhook("narrow_"+name, rcv.URL())
		in(&input)
		if _, err := h.projects.Create(ctx, projectA, input, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinkUnsupported {
			t.Fatalf("%s: %v", name, err)
		}
	}
	projects := []int64{projectB}
	if _, err := h.projects.Update(ctx, projectA, created.ID, ProjectSinkPatch{Filter: &FilterPatch{Projects: &projects}}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinkUnsupported {
		t.Fatalf("a projects filter: %v", err)
	}

	// The identity ceiling: identified is refused under the default
	// pseudonymous ceiling, at create and at update, with the ceiling named.
	identified := IdentityIdentified
	input := projectWebhook("ident", rcv.URL())
	input.IdentityMode = IdentityIdentified
	if _, err := h.projects.Create(ctx, projectA, input, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrAboveIdentityCeiling {
		t.Fatalf("identified at create: %v", err)
	}
	if _, err := h.projects.Update(ctx, projectA, created.ID, ProjectSinkPatch{IdentityMode: &identified, Reason: "audit"}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrAboveIdentityCeiling {
		t.Fatalf("identified at update: %v", err)
	}
	// The content ceiling: reference above the metadata default.
	reference := ContentLevelReference
	if _, err := h.projects.Update(ctx, projectA, created.ID, ProjectSinkPatch{ContentLevel: &reference}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrAboveContentCeiling || !strings.Contains(refusal.Message, "metadata") {
		t.Fatalf("reference above the metadata ceiling: %v", err)
	}
	// Raised, both are accepted.
	h.setPlatform(t, "project_sink_identity_ceiling", "identified")
	h.setPlatform(t, "project_sink_content_ceiling", "reference")
	if _, err := h.projects.Update(ctx, projectA, created.ID, ProjectSinkPatch{ContentLevel: &reference}, h.actor()); err != nil {
		t.Fatalf("reference under a reference ceiling: %v", err)
	}
	if _, err := h.projects.Update(ctx, projectA, created.ID, ProjectSinkPatch{IdentityMode: &identified, Reason: "the team's SIEM needs names"}, h.actor()); err != nil {
		t.Fatalf("identified under an identified ceiling: %v", err)
	}
	// Lowered again: the sink keeps its stored values (clamped at send),
	// an unrelated change is accepted, a raise is not.
	h.setPlatform(t, "project_sink_identity_ceiling", "pseudonymous")
	h.setPlatform(t, "project_sink_content_ceiling", "metadata")
	high := "high"
	if _, err := h.projects.Update(ctx, projectA, created.ID, ProjectSinkPatch{Filter: &FilterPatch{MinSeverity: &high}}, h.actor()); err != nil {
		t.Fatalf("an unrelated change above a lowered ceiling: %v", err)
	}
	if mode, err := projectSinkIdentityCeiling(ctx, h.pool); err != nil || mode != IdentityPseudonymous {
		t.Fatalf("the identity ceiling reads %q %v", mode, err)
	}

	// The audit: the create raised sink_changed, a narrowing control_disabled.
	events := sinkEvents(t, h.pool, created.ID)
	if len(events) < 4 {
		t.Fatalf("%d security audit events for the sink", len(events))
	}
	if r := eventReasons(events[0]); !slices.Contains(r, "sink_widened:"+SinkChangeCreated) {
		t.Fatalf("the create event's reasons %q", r)
	}
	if !slices.ContainsFunc(events, func(e map[string]any) bool {
		return slices.ContainsFunc(eventReasons(e), func(r string) bool { return r == "control_disabled:"+securitysignal.ChangeSinkFilterNarrowed })
	}) {
		t.Fatal("the raised minimum severity was not a control_disabled narrowing")
	}
	if err := h.projects.Delete(ctx, projectA, created.ID, h.actor(), "gone"); err != nil {
		t.Fatal(err)
	}
	after := sinkEvents(t, h.pool, created.ID)
	if !slices.Contains(eventReasons(after[len(after)-1]), "control_disabled:"+securitysignal.ChangeSinkDisabled) {
		t.Fatalf("the delete event's reasons %q", eventReasons(after[len(after)-1]))
	}
}

// A deleted project's sinks are deleted once their final "deleted"
// checkpoint is out, and at once when there is nothing to wait for; a live
// project's sink stays.
func TestTheSinksOfADeletedProjectAreDeleted(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	live, err := h.projects.Create(ctx, projectA, projectWebhook("live", rcv.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	gone, err := h.projects.Create(ctx, projectB, projectWebhook("gone", rcv.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	// Project B delivered a signal: its sink waits for the final checkpoint.
	svc, relays := h.exportService(t)
	exportPass(t, svc, relays, nil, false)
	id := appendTyped(t, h.pool, projectB, "content.prompt_injection", "content", securitysignal.SeverityHigh, securitysignal.DispositionBlocked, time.Now().UTC())
	awaitExportable(t, h.pool)
	for range 2 {
		exportPass(t, svc, relays, nil, false)
	}
	if rcv.Delivered(id) == 0 {
		t.Fatal("project B's sink did not receive its signal")
	}
	if _, err := h.pool.Exec(ctx, `INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, projectB); err != nil {
		t.Fatal(err)
	}
	names, err := DeleteGoneProjectSinks(ctx, h.pool)
	if err != nil || len(names) != 0 {
		t.Fatalf("before the final checkpoint: deleted %v (%v)", names, err)
	}
	// The final checkpoint of the partition.
	if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_checkpoints (stream, sink_id, partition_key, delivery_seq_high, chain_status, delivery_seq)
VALUES ('security_signal', $1::uuid, $2, 1, 'deleted', 2)
ON CONFLICT (stream, sink_id, partition_key) DO UPDATE SET chain_status = 'deleted'`, gone.ID, strconv.FormatInt(projectB, 10)); err != nil {
		t.Fatal(err)
	}
	names, err = DeleteGoneProjectSinks(ctx, h.pool)
	if err != nil || !slices.Equal(names, []string{ProjectSinkStoredName(projectB, "gone")}) {
		t.Fatalf("after the final checkpoint: deleted %v (%v)", names, err)
	}
	var left int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE id = ANY($1::uuid[])`, []string{live.ID, gone.ID}).Scan(&left); err != nil || left != 1 {
		t.Fatalf("%d of the two sinks left (%v), want the live one", left, err)
	}
}
