package auditexport

// Export dead letters: stream, project and retention class (ADR-0058
// decision 7, E11.3, issue 2483), against a real PostgreSQL.

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
)

// Every relay stream names the retention class its dead letters follow in
// elitea_runtime.audit_export_dead_letter_classes. A stream added to Streams
// without its row (the signal stream of E0.8a, #2335, needs security_signal)
// fails here, so its dead letters can never be kept forever by omission.
func TestEveryRelayStreamHasADeadLetterClass(t *testing.T) {
	pool := newExportPool(t)
	for _, stream := range Streams {
		var class string
		if err := pool.QueryRow(context.Background(),
			`SELECT data_class FROM elitea_runtime.audit_export_dead_letter_classes WHERE stream = $1`, stream).Scan(&class); err != nil {
			t.Errorf("relay stream %q has no dead-letter retention class: %v", stream, err)
			continue
		}
		var known bool
		if err := pool.QueryRow(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM elitea_runtime.retention_policy WHERE scope = 'platform' AND data_class = $1)`, class).Scan(&known); err != nil || !known {
			t.Errorf("relay stream %q maps to %q, which has no platform retention policy (%v)", stream, class, err)
		}
	}
}

// The recorder writes the stream and the project of each dead letter; an
// insert that names neither (a replica of the previous release) gets the
// same values from the trigger of shared 0310.
func TestDeadLettersCarryTheirStreamAndProject(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	project, platform := objectids.V4FromTestNumber[objectids.ProjectID](42), objectids.ProjectID{}
	events := []Event{
		{Schema: SchemaVersion, EventID: "e-1", Source: SourceRunStep, Tenant: Tenant{ProjectID: &project}, ref: "run_step:1"},
		{Schema: SchemaVersion, EventID: "e-2", Source: SourceSecurityAudit, Tenant: Tenant{ProjectID: &platform}, ref: "security_audit:2"},
		{Schema: SchemaVersion, EventID: "e-3", Source: SourceAdminAudit, ref: "admin_audit:3"},
	}
	if err := (DeadLetterRecorder{DB: pool}).RecordDeadLetters(ctx, "webhook", events, "422", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event)
VALUES ('run_step:4', 'e-4', 'webhook', '422', 5, jsonb_build_object('tenant', jsonb_build_object('project_id', $1::text))),
       ('security_audit:5', 'e-5', 'webhook', '422', 5, '{"tenant":{"project_id":null}}')`, project.String()); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		stream  string
		project *objectids.ProjectID
	}{
		"run_step:1": {StreamRunSteps, &project}, "security_audit:2": {StreamSecurityAudit, nil},
		"admin_audit:3": {StreamAdminAudit, nil}, "run_step:4": {StreamRunSteps, &project},
		"security_audit:5": {StreamSecurityAudit, nil},
	}
	rows, err := pool.Query(ctx, `SELECT source_ref, stream, project_id FROM elitea_runtime.audit_export_dead_letters`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var (
			ref, stream string
			projectID   *objectids.ProjectID
		)
		if err := rows.Scan(&ref, &stream, &projectID); err != nil {
			t.Fatal(err)
		}
		w, ok := want[ref]
		if !ok {
			t.Fatalf("unexpected dead letter %s", ref)
		}
		seen++
		if stream != w.stream || (projectID == nil) != (w.project == nil) || (projectID != nil && *projectID != *w.project) {
			t.Errorf("%s: stream %q project %v; want %q %v", ref, stream, projectID, w.stream, w.project)
		}
	}
	if seen != len(want) {
		t.Fatalf("saw %d dead letters, want %d", seen, len(want))
	}
}

// Recording a dead letter again replaces its stored envelope, so a
// re-stamped event's delivery_seq is the one stored (review of #3255).
func TestRecordingADeadLetterAgainReplacesItsEnvelope(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	recorder := DeadLetterRecorder{DB: pool}
	for _, seq := range []int64{5, 8} {
		v := seq
		e := Event{Schema: SchemaVersion, EventID: "e-1", Source: SourceAdminAudit, DeliverySeq: &v, ref: "admin_audit:1"}
		if err := recorder.RecordDeadLetters(ctx, "webhook", []Event{e}, "422", 5); err != nil {
			t.Fatal(err)
		}
	}
	var stored int64
	if err := pool.QueryRow(ctx, `SELECT (event->>'delivery_seq')::bigint FROM elitea_runtime.audit_export_dead_letters
		WHERE source_ref = 'admin_audit:1'`).Scan(&stored); err != nil || stored != 8 {
		t.Fatalf("stored delivery_seq = %d (%v), want 8", stored, err)
	}
}
