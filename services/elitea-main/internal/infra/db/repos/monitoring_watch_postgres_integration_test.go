package repos

// Project monitoring over a real migrated database (ADR-0040 Amendment 1,
// story 1; issue 4129): the consent record, the watch list and its cap, and the
// rule that withdrawing the consent stops the next read of a chat turn.
// Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

type fixedSettings struct {
	settings agentmonitoring.PlatformSettings
}

func (f *fixedSettings) PlatformSettings(context.Context) (agentmonitoring.PlatformSettings, error) {
	return f.settings, nil
}

// legacyTables creates what the ledgered corpus does not own: the applications
// of a project and the platform configuration table.
func (f *monitoringFixture) legacyTables() {
	f.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.applications (id integer PRIMARY KEY, name text NOT NULL)`)
	f.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.application_versions (id serial PRIMARY KEY)`)
	f.exec(`ALTER TABLE p_00000000000000000000000000000001.application_versions ADD COLUMN IF NOT EXISTS application_id integer, ADD COLUMN IF NOT EXISTS agent_type text`)
	f.exec(`CREATE SCHEMA IF NOT EXISTS p_00000000000000000000000000000002`)
	f.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000002.applications (LIKE p_00000000000000000000000000000001.applications INCLUDING ALL)`)
	f.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000002.application_versions (LIKE p_00000000000000000000000000000001.application_versions INCLUDING ALL)`)
	f.exec(`CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000002.monitoring_runs (LIKE p_00000000000000000000000000000001.monitoring_runs INCLUDING ALL)`)
	f.exec(`CREATE SCHEMA IF NOT EXISTS centry`)
	f.exec(`CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`)
}

func newWatchStore(t *testing.T, f *monitoringFixture) *MonitoringWatch {
	t.Helper()
	f.legacyTables()
	store, err := NewMonitoringWatch(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func (f *monitoringFixture) applications(project string, ids ...int) {
	for _, id := range ids {
		f.exec(fmt.Sprintf(`INSERT INTO %s.applications (id, name, owner_id, created_at, updated_at) VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`, project),
			objectids.ApplicationIDFromTestNumber(uint64(id)), fmt.Sprintf("agent-%d", id))
	}
}

// The 26th agent is refused on the server, and two adds at the same time cannot
// both take the last place.
func TestWatchListCapHoldsUnderConcurrentAdds(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	ids := make([]int, 0, 40)
	for id := 100; id < 140; id++ {
		ids = append(ids, id)
	}
	f.applications("p_00000000000000000000000000000001", ids...)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var created, refused int
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, made, err := store.SaveAgent(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(uint64(id)), "live", 7, 25)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, agentmonitoring.ErrCapReached):
				refused++
			case err != nil:
				t.Errorf("save %d: %v", id, err)
			case made:
				created++
			}
		}()
	}
	wg.Wait()
	var rows int
	f.scan(&rows, `SELECT count(*) FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = '00000000-0000-0000-0000-000000000001'`)
	if rows != 25 || created != 25 || refused != 15 {
		t.Fatalf("rows = %d, created = %d, refused = %d; want 25, 25, 15", rows, created, refused)
	}

	// Changing the mode of a watched agent is not an add: it works at the cap.
	var watched objectids.ApplicationID
	f.scan(&watched, `SELECT application_id FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = '00000000-0000-0000-0000-000000000001' LIMIT 1`)
	if _, made, err := store.SaveAgent(t.Context(), objectids.ProjectIDFromTestNumber(1), watched, "history", 7, 25); err != nil || made {
		t.Fatalf("mode change at the cap: made = %v, err = %v", made, err)
	}
}

// A platform value below 25 lowers the cap, two starts at once included.
func TestWatchListCapFollowsTheLoweredPlatformValueUnderTwoStartsAtOnce(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	f.applications("p_00000000000000000000000000000001", 201, 202)
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, id := range []int64{201, 202} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, results[i] = store.SaveAgent(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(uint64(id)), "live", 7, 1)
		}()
	}
	wg.Wait()
	var refused int
	for _, err := range results {
		if errors.Is(err, agentmonitoring.ErrCapReached) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("results = %v, want exactly one refusal", results)
	}
}

// Another project's agents and runs never appear, and an agent id of another
// project cannot be watched.
func TestWatchListNeverShowsAnotherProjectsAgents(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	f.applications("p_00000000000000000000000000000001", 301)
	f.applications("p_00000000000000000000000000000002", 302)
	if _, _, err := store.SaveAgent(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(301), "live", 7, 25); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.SaveAgent(t.Context(), objectids.ProjectIDFromTestNumber(2), objectids.ApplicationIDFromTestNumber(302), "history", 7, 25); err != nil {
		t.Fatal(err)
	}
	// The id of project 2's agent, offered to project 1.
	if _, _, err := store.SaveAgent(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(302), "live", 7, 25); !errors.Is(err, agentmonitoring.ErrAgentNotFound) {
		t.Fatalf("an agent of another project was accepted: %v", err)
	}
	// A watch row whose application id exists only in another project's schema
	// reads as gone, not as that project's agent.
	f.exec(`INSERT INTO elitea_lifecycle.monitored_agents (tenant_project_id, application_id, mode) VALUES ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000302', 'live')`)
	f.exec(`INSERT INTO p_00000000000000000000000000000002.monitoring_runs (application_id, application_version_id, mode, status, outcome, headline_score, finished_at)
VALUES ('00000000-0000-0000-0000-000000000302', '00000000-0000-0000-0000-000000000005', 'history', 'finished', 'passed', 91, now())`)
	for project, want := range map[int64]int64{1: 301, 2: 302} {
		list, err := store.ListWatched(t.Context(), objectids.ProjectIDFromTestNumber(uint64(project)))
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ApplicationID != objectids.ApplicationIDFromTestNumber(uint64(want)) {
			t.Fatalf("project %d lists %+v, want only agent %d", project, list, want)
		}
	}
	runs, err := store.RecentRuns(t.Context(), objectids.ProjectIDFromTestNumber(1), []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(301), objectids.ApplicationIDFromTestNumber(302)}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("project 1 read the runs of project 2: %+v", runs)
	}
	if runs, _ := store.RecentRuns(t.Context(), objectids.ProjectIDFromTestNumber(2), []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(302)}, 10); len(runs[objectids.ApplicationIDFromTestNumber(302)]) != 1 {
		t.Fatalf("project 2 runs = %+v", runs)
	}
}

func TestConsentRecordIsAppendOnlyAndIdempotent(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	if _, found, err := store.LatestConsent(t.Context(), objectids.ProjectIDFromTestNumber(1)); err != nil || found {
		t.Fatalf("a project that never decided: found = %v, err = %v", found, err)
	}
	if _, changed, err := store.AppendConsent(t.Context(), objectids.ProjectIDFromTestNumber(1), "revoked", 7, "", time.Time{}); err != nil || changed {
		t.Fatalf("revoking what was never granted wrote a row: changed = %v, err = %v", changed, err)
	}
	granted, changed, err := store.AppendConsent(t.Context(), objectids.ProjectIDFromTestNumber(1), "granted", 7, "agreed in the steering group", time.Time{})
	if err != nil || !changed || !granted.Granted() {
		t.Fatalf("grant: %+v changed = %v err = %v", granted, changed, err)
	}
	if again, changed, err := store.AppendConsent(t.Context(), objectids.ProjectIDFromTestNumber(1), "granted", 8, "", time.Time{}); err != nil || changed || again.ID != granted.ID {
		t.Fatalf("a second grant wrote a row: %+v changed = %v err = %v", again, changed, err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE elitea_lifecycle.monitoring_consents SET state = 'revoked'`); err == nil {
		t.Fatal("a consent row was changed")
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM elitea_lifecycle.monitoring_consents`); err == nil {
		t.Fatal("a consent row was deleted")
	}
	revoked, changed, err := store.AppendConsent(t.Context(), objectids.ProjectIDFromTestNumber(1), "revoked", 7, "", time.Time{})
	if err != nil || !changed || revoked.Granted() || revoked.ID <= granted.ID {
		t.Fatalf("revoke: %+v changed = %v err = %v", revoked, changed, err)
	}
	// One audit event per decision, in the project's chain, with no note in it.
	var events int
	f.scan(&events, `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE partition_key = '1' AND (event::text LIKE '%' || $1 || '%' OR event::text LIKE '%' || $2 || '%')`,
		ActionConsentGranted, ActionConsentRevoked)
	if events != 2 {
		t.Fatalf("audit events = %d, want 2", events)
	}
	var withNote int
	f.scan(&withNote, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%steering%'`)
	if withNote != 0 {
		t.Fatal("the note reached the audit event")
	}
}

// The whole path: a grant lets the next read through; withdrawing it stops the
// next read, and the reader reads no text after it. The same holds when the
// platform switch is off, when it is turned off and on again, and for a project
// that never decided.
func TestWithdrawingConsentStopsTheNextRead(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	f.seedEligible(func(i int) string { return fmt.Sprintf("A%d", i) })
	settings := &fixedSettings{settings: agentmonitoring.PlatformSettings{
		Enabled: true, EnabledSince: time.Now().Add(-48 * time.Hour), Caps: agentmonitoring.DefaultCaps(),
	}}
	gate, err := agentmonitoring.NewGate(settings, store)
	if err != nil {
		t.Fatal(err)
	}
	// A grant given long before the turns were written. A grant given now would
	// leave every seeded turn before it, which the reader rightly skips.
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, decided_at)
VALUES ('00000000-0000-0000-0000-000000000001', 'granted', 7, now() - interval '3 hours')`)

	read := func() (int64, error) {
		consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatal(err)
		}
		_, reader, err := f.read(consent, 9, nil)
		return reader.TextRows(), err
	}
	if rows, err := read(); err != nil || rows == 0 {
		t.Fatalf("with the consent: rows = %d, err = %v", rows, err)
	}

	if _, changed, err := store.AppendConsent(t.Context(), objectids.ProjectIDFromTestNumber(1), "revoked", 7, "", time.Time{}); err != nil || !changed {
		t.Fatalf("revoke: changed = %v err = %v", changed, err)
	}
	rows, err := read()
	if code, ok := agentmonitoring.RefusalCode(err); !ok || code != faults.MonitoringConsentMissing || rows != 0 {
		t.Fatalf("after withdrawing: rows = %d, err = %v", rows, err)
	}

	// Granted again, then the platform switch goes off: nothing is read.
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, decided_at)
VALUES ('00000000-0000-0000-0000-000000000001', 'granted', 7, now() - interval '2 hours')`)
	if rows, err := read(); err != nil || rows == 0 {
		t.Fatalf("granted again: rows = %d, err = %v", rows, err)
	}
	settings.settings.Enabled = false
	rows, err = read()
	if code, ok := agentmonitoring.RefusalCode(err); !ok || code != faults.MonitoringPlatformDisabled || rows != 0 {
		t.Fatalf("switch off: rows = %d, err = %v", rows, err)
	}
	// Turned on again AFTER the grant: that consent revives nothing.
	settings.settings.Enabled, settings.settings.EnabledSince = true, time.Now().Add(-time.Hour)
	rows, err = read()
	if code, ok := agentmonitoring.RefusalCode(err); !ok || code != faults.MonitoringConsentMissing || rows != 0 {
		t.Fatalf("switch back on: rows = %d, err = %v", rows, err)
	}
	// A project that never decided reads nothing.
	consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(2))
	if err != nil || consent.Allows() == nil {
		t.Fatalf("project 2 never decided but is allowed: %+v err = %v", consent, err)
	}
}

// A platform section that cannot be read, and one whose tables are missing,
// are off.
func TestGateIsOffWhenTheSettingOrTheConsentCannotBeRead(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	// No row of the section at all: the switch is off.
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(f.pool), store)
	if err != nil {
		t.Fatal(err)
	}
	consent, platform, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
	if err != nil || platform.Enabled || consent.Allows() == nil {
		t.Fatalf("unset section: %+v %+v err = %v", consent, platform, err)
	}
	// A stored switch and a stored cap of the wrong type.
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by) VALUES
('agent_monitoring', 'chat_history_enabled', 'true'::jsonb, now() AT TIME ZONE 'UTC', 'test'),
('agent_monitoring', 'chat_history_enabled_since', '"2020-01-01T00:00:00Z"'::jsonb, now() AT TIME ZONE 'UTC', 'test'),
('agent_monitoring', 'max_turns_per_agent', '"many"'::jsonb, now() AT TIME ZONE 'UTC', 'test')`)
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, decided_at)
VALUES ('00000000-0000-0000-0000-000000000001', 'granted', 7, now() - interval '3 hours')`)
	consent, platform, err = gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
	if err != nil || consent.Allows() != nil {
		t.Fatalf("a valid switch and consent: %+v err = %v", consent, err)
	}
	if err := platform.Caps.Validate(); err == nil {
		t.Fatal("a mistyped cap passed its bounds")
	}
	f.seedEligible(func(int) string { return "A" })
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL search_path TO p_00000000000000000000000000000001, public`); err != nil {
		t.Fatal(err)
	}
	reader := agentmonitoring.NewReader(tx, nil)
	_, err = reader.Read(ctx, consent, agentmonitoring.Request{
		ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), RunID: 21, Now: time.Now(), Caps: platform.Caps,
	})
	if code, _ := agentmonitoring.RefusalCode(err); code != faults.MonitoringCapsInvalid || reader.TextRows() != 0 {
		t.Fatalf("a read ran with caps %+v: err %v rows %d", platform.Caps, err, reader.TextRows())
	}
}

// A missing table is off, never open: without the consent table, the config
// table or the watch table nothing is granted, nothing is listed and the gate
// refuses a read.
func TestMissingTablesMeanOffNeverOpen(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, decided_at)
VALUES ('00000000-0000-0000-0000-000000000001', 'granted', 7, now() - interval '3 hours')`)
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by) VALUES
('agent_monitoring', 'chat_history_enabled', 'true'::jsonb, now() AT TIME ZONE 'UTC', 'test'),
('agent_monitoring', 'chat_history_enabled_since', '"2020-01-01T00:00:00Z"'::jsonb, now() AT TIME ZONE 'UTC', 'test')`)
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(f.pool), store)
	if err != nil {
		t.Fatal(err)
	}
	if consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1)); err != nil || consent.Allows() != nil {
		t.Fatalf("control: with every table present the read is allowed: %+v err = %v", consent, err)
	}

	f.exec(`DROP TABLE elitea_lifecycle.monitoring_consents`)
	consent, _, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
	if err != nil || consent.Allows() == nil {
		t.Fatalf("no consent table must mean no consent: %+v err = %v", consent, err)
	}

	f.exec(`DROP TABLE centry.platform_config`)
	consent, platform, err := gate.Open(t.Context(), objectids.ProjectIDFromTestNumber(1))
	if err != nil || platform.Enabled || consent.Allows() == nil {
		t.Fatalf("no config table must mean the switch is off: %+v %+v err = %v", consent, platform, err)
	}

	f.exec(`DROP TABLE elitea_lifecycle.monitored_agents`)
	rows, err := store.ListWatched(t.Context(), objectids.ProjectIDFromTestNumber(1))
	if err != nil || len(rows) != 0 {
		t.Fatalf("no watch table must list nothing: %v err = %v", rows, err)
	}
}
