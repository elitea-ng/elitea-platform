package repos

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const releaseKeepReadySchema = "p_00000000000000000000000000000001"

// ADR-0073: a run of a release keeps ready what the release kept ready when it
// was published, not what the rows of a version say now. A published row can go
// back to draft and be edited again (unpublish), and a run rolled back to an
// older release executes the definition of ANOTHER version.
func TestAgentReleases_AReleaseRunKeepsReadyWhatTheReleaseFroze(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedAgentReleaseFixture(t, pool)
	store, resolver := newReleaseTestStores(t, pool)
	version := objectids.ApplicationVersionIDFromTestNumber

	setKeepReady := func(versionNumber uint64, on bool) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `UPDATE `+releaseKeepReadySchema+`.entity_tool_mapping SET keep_ready = $2 WHERE entity_version_id = $1`,
			version(versionNumber), on); err != nil {
			t.Fatal(err)
		}
	}

	setKeepReady(41, true)
	first := releaseTestPublish(t, pool, store, 41, 141, "v1")
	if len(first.ToolkitPins) != 1 || !first.ToolkitPins[0].KeepReady {
		t.Fatalf("the pin of the release does not carry Keep ready: %+v", first.ToolkitPins)
	}

	// The author unpublishes, turns it off, edits the old row and publishes
	// again: the second release pins it off, and the first row says off too.
	releaseTestUnpublish(t, pool, store, 141)
	setKeepReady(141, false)
	setKeepReady(41, false)
	second := releaseTestPublish(t, pool, store, 41, 142, "v2")
	if second.ToolkitPins[0].KeepReady {
		t.Fatalf("the second release kept what the draft had turned off: %+v", second.ToolkitPins)
	}

	// The run of release 1 by id still keeps the toolkit ready.
	target, err := releaseTestResolve(t, resolver, first.ID)
	if err != nil {
		t.Fatalf("run release %d: %v", first.ID, err)
	}
	if target.Release == nil || len(target.Release.KeepReadyToolkits) != 1 {
		t.Fatalf("the release run lost what the release kept ready: %+v", target.Release)
	}
	if len(target.KeepReadyToolkits) != 1 {
		t.Fatalf("the run keeps %v ready; the release froze one toolkit", target.KeepReadyToolkits)
	}
	frozen := target.KeepReadyToolkits

	// The published row of release 2 says off, and its run keeps nothing.
	releaseTestPoint(t, pool, 142)
	target, err = releaseTestResolve(t, resolver, objectids.ReleaseID{})
	if err != nil || target.Release == nil || target.Release.ID != second.ID {
		t.Fatalf("the published version ran %+v (%v)", target.Release, err)
	}
	if len(target.KeepReadyToolkits) != 0 {
		t.Fatalf("release 2 keeps %v ready; it froze none", target.KeepReadyToolkits)
	}

	// A run of a draft reads the rows as they stand.
	setKeepReady(41, true)
	releaseTestPoint(t, pool, 41)
	target, err = releaseTestResolve(t, resolver, objectids.ReleaseID{})
	if err != nil || target.Release != nil {
		t.Fatalf("a draft run resolved release %+v (%v)", target.Release, err)
	}
	if !reflect.DeepEqual(target.KeepReadyToolkits, frozen) {
		t.Fatalf("a draft run keeps %v ready, want %v", target.KeepReadyToolkits, frozen)
	}
}

// A toolkit a release keeps ready that is no longer there is left out of the
// run, and the log says which one: it is not dropped in silence.
func TestAgentReleases_AMissingKeptToolkitIsLoggedNotDroppedInSilence(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedAgentReleaseFixture(t, pool)
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)

	gone := objectids.ToolkitIDFromTestNumber(999)
	names, err := readToolkitNames(t.Context(), pgxExecutor{queryer: pool}, releaseKeepReadySchema, []objectids.ToolkitID{objectids.ToolkitIDFromTestNumber(51), gone})
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 {
		t.Fatalf("names = %v, want the one toolkit that is there", names)
	}
	if !strings.Contains(logged.String(), "keep_ready_toolkit_missing") || !strings.Contains(logged.String(), gone.String()) {
		t.Fatalf("the missing toolkit was not logged: %q", logged.String())
	}
}
