package repos

// Review of project monitoring (ADR-0040 Amendment 1, issue 4129): a consent
// that the platform switch made void can be given again, and an agent in a
// folder that denies a person access is neither listed to them nor watched or
// unwatched by them. Requires ELITEA_TEST_DATABASE_URL.

import (
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

// The platform switch goes off and on again after a project granted. The old
// grant is still the newest row, but it counts for nothing (A1.2). Asking to
// grant again must write a new row; a no-op would leave the project showing a
// grant that reads nothing and unable to renew it.
func TestGrantAgainAfterThePlatformSwitchWasCycledWritesANewRow(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	old, changed, err := store.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), "granted", objectids.UserIDFromTestNumber(7), "", time.Time{})
	if err != nil || !changed {
		t.Fatalf("first grant: %+v changed = %v err = %v", old, changed, err)
	}
	// The switch is turned on again after the grant.
	since := time.Now()
	renewed, changed, err := store.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), "granted", objectids.UserIDFromTestNumber(7), "", since)
	if err != nil || !changed || renewed.ID == old.ID {
		t.Fatalf("a grant the switch cycle voided was not renewed: %+v changed = %v err = %v", renewed, changed, err)
	}
	// A grant newer than the switch is the state the project is in: a second
	// request changes nothing.
	again, changed, err := store.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), "granted", objectids.UserIDFromTestNumber(8), "", since)
	if err != nil || changed || again.ID != renewed.ID {
		t.Fatalf("a grant that counts was written twice: %+v changed = %v err = %v", again, changed, err)
	}
}

func (f *monitoringFixture) foldersDenying(viewer int, applicationIDs ...int) {
	f.exec(`CREATE TABLE IF NOT EXISTS p_00000000000040008000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000040008000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id uuid NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000040008000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
INSERT INTO p_00000000000040008000000000000001.entity_folders (id, entity_type) VALUES (91, 'agent');
INSERT INTO p_00000000000040008000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (91, 91, '` + objectids.UserIDFromTestNumber(uint64(viewer)).String() + `', 'no_access');`)
	for i, id := range applicationIDs {
		f.exec(`INSERT INTO p_00000000000040008000000000000001.social_folder_items (id, folder_id, entity, entity_id) VALUES ($1, 91, 'agent', $2)`, 900+i, objectids.ApplicationIDFromTestNumber(uint64(id)))
	}
}

// ADR-0040 A1.10: the row shows an agent only to a person who may read it. A
// folder that denies a person access hides its agents from them in every other
// list; the monitoring list must not give back the name and the score.
func TestAgentInAFolderThatDeniesAPersonIsHiddenFromThem(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	f.applications("p_00000000000040008000000000000001", 401, 402)
	f.foldersDenying(8, 402)
	// A project admin who sees both agents watches both.
	for _, id := range []int64{401, 402} {
		if _, _, err := store.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(uint64(id)), "live", objectids.UserIDFromTestNumber(7), 25); err != nil {
			t.Fatalf("admin 7 watches %d: %v", id, err)
		}
	}
	names := func(viewer objectids.UserID) []objectids.ApplicationID {
		list, err := store.ListWatchedFor(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), viewer)
		if err != nil {
			t.Fatal(err)
		}
		var ids []objectids.ApplicationID
		for _, w := range list {
			ids = append(ids, w.ApplicationID)
		}
		return ids
	}
	if got := names(objectids.UserIDFromTestNumber(7)); len(got) != 2 {
		t.Fatalf("a person with no denial sees %v, want both", got)
	}
	if got := names(objectids.UserIDFromTestNumber(8)); len(got) != 1 || got[0] != objectids.ApplicationIDFromTestNumber(401) {
		t.Fatalf("a person denied the folder of agent 402 sees %v, want only 401", got)
	}
	// The server's own view (the run starter) lists both.
	if all, err := store.ListWatched(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1)); err != nil || len(all) != 2 {
		t.Fatalf("the server view lists %+v err = %v", all, err)
	}
	// The denied person cannot watch it (and is not told it exists), nor take it off.
	if _, _, err := store.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(402), "history", objectids.UserIDFromTestNumber(8), 25); !errors.Is(err, agentmonitoring.ErrAgentNotFound) {
		t.Fatalf("a person denied the agent watched it: %v", err)
	}
	if removed, err := store.RemoveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(402), objectids.UserIDFromTestNumber(8)); err != nil || removed {
		t.Fatalf("a person denied the agent removed it: removed = %v err = %v", removed, err)
	}
	var mode string
	f.scan(&mode, `SELECT mode FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = '00000000-0000-4000-8000-000000000001' AND application_id = '00000000-0000-0000-0000-000000000402'`)
	if mode != "live" {
		t.Fatalf("the mode of the hidden agent changed to %q", mode)
	}
	if removed, err := store.RemoveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(402), objectids.UserIDFromTestNumber(7)); err != nil || !removed {
		t.Fatalf("a person who sees the agent could not remove it: removed = %v err = %v", removed, err)
	}
}

// The one delete the consent table admits is the project's own, named by the
// transaction. Naming another project, or nothing, still refuses.
func TestConsentRowsAreDeletedOnlyWithTheProjectTheTransactionNames(t *testing.T) {
	f := newMonitoringFixture(t)
	store := newWatchStore(t, f)
	for _, project := range []int64{1, 2} {
		if _, _, err := store.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](uint64(project)), "granted", objectids.UserIDFromTestNumber(7), "", time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	try := func(setting string) error {
		tx, err := f.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if setting != "" {
			if _, err := tx.Exec(t.Context(), `SELECT set_config('elitea.monitoring_consent_delete', $1, true)`, setting); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(t.Context(), `DELETE FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = '00000000-0000-4000-8000-000000000001'`); err != nil {
			return err
		}
		return tx.Commit(t.Context())
	}
	for _, setting := range []string{"", "project:" + objectids.V4FromTestNumber[objectids.ProjectID](2).String(), "project:", "run:1"} {
		if err := try(setting); err == nil {
			t.Fatalf("a delete under the setting %q was admitted", setting)
		}
	}
	if err := try("project:" + objectids.V4FromTestNumber[objectids.ProjectID](1).String()); err != nil {
		t.Fatalf("the delete of project 1 naming project 1: %v", err)
	}
	var left int
	f.scan(&left, `SELECT count(*) FROM elitea_lifecycle.monitoring_consents`)
	if left != 1 {
		t.Fatalf("consent rows left = %d, want only project 2's", left)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE elitea_lifecycle.monitoring_consents SET state = 'revoked'`); err == nil {
		t.Fatal("an update was admitted")
	}
}
