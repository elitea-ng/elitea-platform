package repos

// The Inventory auto-refresh poller's stores against a real PostgreSQL (issue
// 4213): the claim that gives one source to one replica, the scan that runs
// on one replica per period, the settings read from the Inventory toolkit's
// own row with the person who switched it on (the grant) as the actor, the targeted note, and the rate budget
// shared with the CI poller. Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

const refreshSHA = "0123456789abcdef0123456789abcdef01234567"

func newRefreshRepo(t *testing.T) *InventoryRefreshRepository {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	repo, err := NewInventoryRefreshRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func (r *InventoryRefreshRepository) seedToolkit(t *testing.T, settings string, author objectids.UserID) objectids.ToolkitID {
	t.Helper()
	id := dbtest.On(r.pool).SeedToolkit(t, g7Project(1), dbtest.ToolkitSeed{Type: "inventory", Name: "kg", Settings: json.RawMessage(settings), AuthorID: author})
	return id
}

func TestInventoryRefreshScanFindsOnlySourcesSwitchedOnAndTheActorIsTheRecordedPerson(t *testing.T) {
	repo := newRefreshRepo(t)
	toolkit := repo.seedToolkit(t, `{"sources":["00000000-0000-0000-0000-000000000041","00000000-0000-0000-0000-000000000042","00000000-0000-0000-0000-000000000043"],"source_configs":{
	  "00000000-0000-0000-0000-000000000041":{"auto_refresh":true,"min_interval_minutes":30,"branch":"dev"},
	  "00000000-0000-0000-0000-000000000042":{"auto_refresh":"true"},"00000000-0000-0000-0000-000000000043":{"file_patterns":"*.go"}},"actor_user_id":"00000000-0000-0000-0000-000000000099"}`, objectids.UserIDFromTestNumber(8))
	other := repo.seedToolkit(t, `{"sources":["00000000-0000-0000-0000-000000000007"]}`, objectids.UserIDFromTestNumber(8))
	_ = other
	keys, err := repo.Enabled(t.Context(), g7Project(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != (refreshapp.Key{ProjectID: g7Project(1), ToolkitID: toolkit, SourceID: g7Toolkit(41)}) {
		t.Fatalf("enabled = %+v, want only source 41", keys)
	}
	// Nobody confirmed it: the toolkit's AUTHOR (8) and a value in its settings
	// (99) confer nothing.
	source, found, err := repo.Source(t.Context(), keys[0])
	if err != nil || !found {
		t.Fatalf("source = %v %v", found, err)
	}
	if source.Confirmed || !source.ActorUserID.IsZero() {
		t.Fatalf("an unconfirmed source ran as someone: %+v", source)
	}
	if source.Branch != "dev" || source.MinInterval != 30*time.Minute {
		t.Fatalf("source = %+v", source)
	}
	// A person confirms the scope as saved.
	grant := refreshapp.Grant{Key: keys[0], ActorUserID: objectids.UserIDFromTestNumber(100), ScopeHash: refreshapp.ScopeHash(source.Settings, g7Toolkit(41)),
		Fingerprint: refreshapp.Fingerprint("github", map[string]any{"repository": "o/r"}), EnabledAt: time.Now()}
	if err := repo.Put(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	source, _, err = repo.Source(t.Context(), keys[0])
	if err != nil || !source.Confirmed || source.ActorUserID != objectids.UserIDFromTestNumber(100) || source.Fingerprint != grant.Fingerprint {
		t.Fatalf("confirmed source = %+v %v", source, err)
	}
	// Someone changes the branch behind the handler (no record is written):
	// the confirmation no longer covers it.
	if _, err := repo.pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = jsonb_set(settings, '{source_configs,00000000-0000-0000-0000-000000000041,branch}', '"secrets"') WHERE id = $1`, toolkit); err != nil {
		t.Fatal(err)
	}
	if source, _, err = repo.Source(t.Context(), keys[0]); err != nil || source.Confirmed || !source.ActorUserID.IsZero() {
		t.Fatalf("a changed scope kept its person: %+v %v", source, err)
	}
	// Switched off: found, not enabled; a project that is gone is not found.
	if _, err := repo.pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{"sources":["00000000-0000-0000-0000-000000000041"]}'::jsonb WHERE id = $1`, toolkit); err != nil {
		t.Fatal(err)
	}
	if source, found, err := repo.Source(t.Context(), keys[0]); err != nil || !found || source.Enabled {
		t.Fatalf("a source switched off = %+v found %v err %v", source, found, err)
	}
	if _, found, err := repo.Source(t.Context(), refreshapp.Key{ProjectID: g7Project(4040), ToolkitID: g7Toolkit(1), SourceID: g7Toolkit(1)}); err != nil || found {
		t.Fatalf("a project that does not exist = found %v err %v", found, err)
	}
}

// Review point 4: one project follows at most MaxSourcesPerProject sources.
func TestInventoryRefreshAProjectIsCappedAndClaimsGoRoundTheProjects(t *testing.T) {
	repo := newRefreshRepo(t)
	ids := ""
	configs := ""
	for i := 1; i <= refreshapp.MaxSourcesPerProject+5; i++ {
		if i > 1 {
			ids += ","
			configs += ","
		}
		ids += `"` + g7Toolkit(uint64(100+i)).String() + `"`
		configs += `"` + g7Toolkit(uint64(100+i)).String() + `":{"auto_refresh":true}`
	}
	repo.seedToolkit(t, `{"sources":[`+ids+`],"source_configs":{`+configs+`}}`, objectids.UserIDFromTestNumber(8))
	keys, err := repo.Enabled(t.Context(), g7Project(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != refreshapp.MaxSourcesPerProject {
		t.Fatalf("a project followed %d sources, the cap is %d", len(keys), refreshapp.MaxSourcesPerProject)
	}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	other := refreshapp.Key{ProjectID: g7Project(2), ToolkitID: g7Toolkit(1), SourceID: g7Toolkit(1)}
	if err := repo.Ensure(t.Context(), append(keys, other), now); err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.Claim(t.Context(), now, 2, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	hasOther := false
	for _, state := range claimed {
		hasOther = hasOther || state.Key.ProjectID == g7Project(2)
	}
	if len(claimed) != 2 || !hasOther {
		t.Fatalf("a project with %d sources delayed another: %+v", len(keys), claimed)
	}
}

// Review point 6: switching off parks the row, and a scan that finds the
// source switched on again wakes it without resetting what it remembers.
func TestInventoryRefreshAParkedRowIsWokenByTheScanAndKeepsItsCounters(t *testing.T) {
	repo := newRefreshRepo(t)
	key := refreshapp.Key{ProjectID: g7Project(1), ToolkitID: g7Toolkit(40), SourceID: g7Toolkit(41)}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	if err := repo.Ensure(t.Context(), []refreshapp.Key{key}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Claim(t.Context(), now, 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	parked := refreshapp.State{Key: key, AdmittedHead: refreshSHA, AdmittedAt: now, Attempts: 2, Outcome: refreshapp.OutcomeOff,
		OutcomeAt: now, NextPollAt: now.Add(100 * 365 * 24 * time.Hour)}
	if err := repo.Save(t.Context(), parked); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Claim(t.Context(), now.Add(time.Hour), 1, time.Minute); len(got) != 0 {
		t.Fatalf("a parked row was claimed: %+v", got)
	}
	if err := repo.Ensure(t.Context(), []refreshapp.Key{key}, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Claim(t.Context(), now.Add(time.Hour), 1, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("the scan did not wake the row: %v %v", got, err)
	}
	if got[0].Attempts != 2 || got[0].AdmittedHead != refreshSHA || !got[0].AdmittedAt.Equal(now) {
		t.Fatalf("waking reset the counters: %+v", got[0])
	}
}

func TestInventoryRefreshKeepForgetsTheGrantsOfSourcesSwitchedOff(t *testing.T) {
	repo := newRefreshRepo(t)
	for _, source := range []objectids.ToolkitID{g7Toolkit(41), g7Toolkit(42)} {
		key := refreshapp.Key{ProjectID: g7Project(1), ToolkitID: g7Toolkit(40), SourceID: source}
		if err := repo.Put(t.Context(), refreshapp.Grant{Key: key, ActorUserID: objectids.UserIDFromTestNumber(100), ScopeHash: refreshSHA + refreshSHA[:24], EnabledAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Keep(t.Context(), g7Project(1), g7Toolkit(40), []objectids.ToolkitID{g7Toolkit(41)}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := repo.Grant(t.Context(), refreshapp.Key{ProjectID: g7Project(1), ToolkitID: g7Toolkit(40), SourceID: g7Toolkit(42)}); ok {
		t.Fatal("a source switched off kept its grant")
	}
	if _, ok, _ := repo.Grant(t.Context(), refreshapp.Key{ProjectID: g7Project(1), ToolkitID: g7Toolkit(40), SourceID: g7Toolkit(41)}); !ok {
		t.Fatal("a source still on lost its grant")
	}
}

func TestInventoryRefreshNoteTouchesOnlyTheTwoDisplayKeys(t *testing.T) {
	repo := newRefreshRepo(t)
	toolkit := repo.seedToolkit(t, `{"sources":["00000000-0000-0000-0000-000000000041"],"llm_model":"m","source_configs":{"00000000-0000-0000-0000-000000000041":{"auto_refresh":true,"branch":"dev"}}}`, objectids.UserIDFromTestNumber(8))
	key := refreshapp.Key{ProjectID: g7Project(1), ToolkitID: toolkit, SourceID: g7Toolkit(41)}
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	if err := repo.Note(t.Context(), key, "inventory.refresh_actor_lost_access", at); err != nil {
		t.Fatal(err)
	}
	var settings string
	if err := repo.pool.QueryRow(t.Context(), `SELECT settings::text FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1`, toolkit).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	got := decodeSettings(settings)
	entry := got["source_configs"].(map[string]any)["00000000-0000-0000-0000-000000000041"].(map[string]any)
	if entry["auto_refresh_reason"] != "inventory.refresh_actor_lost_access" || entry["auto_refresh_checked_at"] != "2026-12-23T10:00:00Z" ||
		entry["auto_refresh"] != true || entry["branch"] != "dev" || got["llm_model"] != "m" {
		t.Fatalf("settings after the note = %s", settings)
	}
	// An entry that is not there is not created.
	gone := refreshapp.Key{ProjectID: g7Project(1), ToolkitID: toolkit, SourceID: g7Toolkit(99)}
	if err := repo.Note(t.Context(), gone, "up_to_date", at); err != nil {
		t.Fatal(err)
	}
	if err := repo.pool.QueryRow(t.Context(), `SELECT settings::text FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1`, toolkit).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if _, made := decodeSettings(settings)["source_configs"].(map[string]any)["00000000-0000-0000-0000-000000000099"]; made {
		t.Fatalf("a note created an entry: %s", settings)
	}
}

// One source, many replicas: a claim gives a row to one pass, and a pass that
// stopped gives it back when its lease ends.
func TestInventoryRefreshClaimGivesOneRowToOneReplica(t *testing.T) {
	repo := newRefreshRepo(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	key := refreshapp.Key{ProjectID: g7Project(1), ToolkitID: g7Toolkit(40), SourceID: g7Toolkit(41)}
	if err := repo.Ensure(t.Context(), []refreshapp.Key{key, key}, now); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	won := 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := repo.Claim(context.Background(), now, 16, 2*time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			won += len(claimed)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("8 replicas claimed %d rows, want exactly 1", won)
	}
	// The pass stopped (no Save): inside the lease nobody gets it, after it one does.
	if claimed, _ := repo.Claim(t.Context(), now.Add(time.Minute), 16, time.Minute); len(claimed) != 0 {
		t.Fatalf("a leased row was claimed again inside its lease")
	}
	if claimed, _ := repo.Claim(t.Context(), now.Add(3*time.Minute), 16, time.Minute); len(claimed) != 1 {
		t.Fatalf("a row whose pass stopped was not given back after its lease")
	}
}

func TestInventoryRefreshSaveKeepsWhatWasAdmittedAndMergesTheSharedBudget(t *testing.T) {
	repo := newRefreshRepo(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	key := refreshapp.Key{ProjectID: g7Project(1), ToolkitID: g7Toolkit(40), SourceID: g7Toolkit(41)}
	if err := repo.Ensure(t.Context(), []refreshapp.Key{key}, now); err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.Claim(t.Context(), now, 4, time.Minute)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %v %v", claimed, err)
	}
	state := claimed[0]
	state.HeadSHA, state.ETag, state.Pending = refreshSHA, `"e1"`, true
	state.InvocationID, state.AdmittedHead, state.AdmittedAt, state.Attempts = "run-1", refreshSHA, now, 1
	state.NextPollAt, state.Outcome, state.OutcomeAt = now.Add(time.Minute), "admitted", now
	state.CredentialKey, state.Charged = "toolkit:1:41", 1
	state.Budget = externalwait.Budget{}.Observe(5000, 4990, now.Add(time.Hour))
	if err := repo.Save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	back, err := repo.Claim(t.Context(), now.Add(2*time.Minute), 4, time.Minute)
	if err != nil || len(back) != 1 {
		t.Fatalf("claim after save = %v %v", back, err)
	}
	got := back[0]
	if got.InvocationID != "run-1" || got.AdmittedHead != refreshSHA || got.Attempts != 1 || got.ETag != `"e1"` ||
		!got.Pending || got.Outcome != "admitted" || !got.AdmittedAt.Equal(now) {
		t.Fatalf("saved state came back as %+v", got)
	}
	budget, err := repo.ReadBudget(t.Context(), "toolkit:1:41")
	if err != nil || budget.PollsUsed != 1 || budget.Limit != 5000 {
		t.Fatalf("budget = %+v %v", budget, err)
	}
	if err := repo.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if rows, _ := repo.Claim(t.Context(), now.Add(time.Hour), 4, time.Minute); len(rows) != 0 {
		t.Fatalf("a deleted row was claimed")
	}
}

func TestInventoryRefreshScanRunsOnceAPeriodAndGoesOnFromItsCursor(t *testing.T) {
	repo := newRefreshRepo(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	claim := func(at time.Time) refreshapp.ScanClaim {
		got, err := repo.ScanDue(t.Context(), at, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := claim(now)
	if !first.Due || first.Cursor != (objectids.ProjectID{}) {
		t.Fatalf("the first scan is due from the start: %+v", first)
	}
	if claim(now.Add(10 * time.Second)).Due {
		t.Fatal("a second replica worked on a round that is claimed")
	}
	// The round stops after project 5 (out of time): it goes on from there on
	// the next pass, not after a period.
	if err := repo.ScanAdvance(t.Context(), g7Project(5), false); err != nil {
		t.Fatal(err)
	}
	if got := claim(now.Add(time.Minute)); !got.Due || got.Cursor != g7Project(5) {
		t.Fatalf("the round did not go on after project 5: %+v", got)
	}
	// Finished: the next round is due after the period, from the start.
	if err := repo.ScanAdvance(t.Context(), g7Project(9), true); err != nil {
		t.Fatal(err)
	}
	if claim(now.Add(2*time.Minute)).Due || claim(now.Add(4*time.Minute)).Due {
		t.Fatal("a round started inside the period")
	}
	if got := claim(now.Add(7 * time.Minute)); !got.Due || got.Cursor != (objectids.ProjectID{}) {
		t.Fatalf("the round is due again from the start after the period: %+v", got)
	}
}
