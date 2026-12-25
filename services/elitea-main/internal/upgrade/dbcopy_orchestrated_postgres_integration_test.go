package upgrade_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

// pgConverter is the conversion of the test: it changes the copy, the way the
// real one does, so that the new database can be told from the original. The
// other parts of the upgrade are the fakes of upgradetest; the databases are a
// real PostgreSQL server and the real PgCopier.
type pgConverter struct {
	upgradetest.FakeConverter
	pw *pgWorld
}

func (c pgConverter) Convert(ctx context.Context, env upgrade.Env, place upgrade.Place) error {
	if err := c.FakeConverter.Convert(ctx, env, place); err != nil {
		return err
	}
	for _, d := range env.Run.Databases {
		c.pw.exec(d.Physical(place), "ALTER TABLE items ADD COLUMN IF NOT EXISTS converted boolean NOT NULL DEFAULT true")
	}
	return nil
}

// realHarness is the harness of the orchestrator with the databases of a real
// server.
func realHarness(t *testing.T) (*harness, *pgWorld) {
	t.Helper()
	pw := newPGWorld(t)
	h := newHarness(t)
	h.w.WatchEvery = 100 * time.Millisecond
	c := pw.copier()
	h.mutate = func(d *upgrade.Deps) {
		d.DB = c
		d.Databases = pw.databases()
		d.Converter = pgConverter{FakeConverter: upgradetest.FakeConverter{W: h.w}, pw: pw}
	}
	return h, pw
}

// requireConverted: the names are swapped, the new databases are open and hold
// the conversion, and the originals are kept closed and untouched.
func (pw *pgWorld) requireConverted(t *testing.T, orig map[string]string) {
	t.Helper()
	for _, d := range pw.databases() {
		require.True(t, pw.exists(d.Name), d.Name)
		require.True(t, pw.exists(d.PreName()), d.PreName())
		require.False(t, pw.exists(d.CopyName()), "no copy keeps its name")
		require.True(t, pw.allows(d.Name), "the new database is open")
		require.False(t, pw.allows(d.PreName()), "the original refuses connections under its old name")
		pw.exec(d.Name, "SELECT converted FROM items LIMIT 1")
		require.Equal(t, orig[d.Name], pw.signatureOfPre(d.Name), "the original is kept untouched")
	}
}

// requireOriginal: the platform is back as it was.
func (pw *pgWorld) requireOriginal(t *testing.T, orig map[string]string) {
	t.Helper()
	ctx := context.Background()
	for _, d := range pw.databases() {
		require.True(t, pw.exists(d.Name), d.Name)
		require.False(t, pw.exists(d.CopyName()), "the copy is gone")
		require.False(t, pw.exists(d.PreName()), "no name was swapped")
		require.True(t, pw.allows(d.Name), "the original accepts connections again")
		require.Equal(t, orig[d.Name], pw.signature(d.Name), "the original holds what it held")
	}
	app, err := pgx.Connect(ctx, pw.dsnAs(pw.app, pw.main))
	require.NoError(t, err, "the app role connects again")
	var columns int
	require.NoError(t, app.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'items' AND column_name = 'converted'`).Scan(&columns))
	require.Zero(t, columns, "the original has no trace of the conversion")
	_ = app.Close(ctx)
}

func (pw *pgWorld) signatures() map[string]string {
	return map[string]string{pw.main: pw.signature(pw.main), pw.agent: pw.signature(pw.agent)}
}

func TestTheWholeUpgradeOnARealServerSwapsTheDatabases(t *testing.T) {
	h, pw := realHarness(t)
	orig := pw.signatures()
	require.NoError(t, h.upgrade())
	pw.requireConverted(t, orig)
}

func TestAFailureInTheWindowReturnsTheOriginalsUnchanged(t *testing.T) {
	for _, call := range []string{"Converter.Convert:copy", "Settings.Translate", "Converter.Verify", "Check.Run", "DB.Swap"} {
		t.Run(call, func(t *testing.T) {
			h, pw := realHarness(t)
			orig := pw.signatures()
			if call == "DB.Swap" {
				// The swap itself fails before the first rename.
				c := pw.copier()
				h.mutate = func(d *upgrade.Deps) {
					d.DB = failingSwap{PgCopier: c}
					d.Databases = pw.databases()
					d.Converter = pgConverter{FakeConverter: upgradetest.FakeConverter{W: h.w}, pw: pw}
				}
			} else {
				h.w.FailOnce(call, errors.New("boom"))
			}
			err := h.upgrade()
			exitOf(t, err, upgrade.ExitReturned)
			pw.requireOriginal(t, orig)
			require.Equal(t, upgrade.StateReturned, h.latest().State)
		})
	}
}

// failingSwap is a PgCopier whose swap fails before a name moves.
type failingSwap struct{ *upgrade.PgCopier }

func (failingSwap) Swap(context.Context, upgrade.Env) error { return errors.New("the swap failed") }

// A kill at any point of the run, before or after any step, and the next
// instance finishes the upgrade. The originals end under their old names and
// the converted databases under the real ones, whatever the point was.
func TestAKillAtAnyPointIsFinishedByTheNextInstance(t *testing.T) {
	steps := []string{
		"maintenance", "fence-1", "settle", "fence-2", "copy",
		"work:migrate", "work:prepare", "work:stored-objects", "work:convert", "work:settings", "work:verify", "work:selfcheck",
		"swap", "swapped",
	}
	for _, step := range steps {
		for _, when := range []string{"before", "after"} {
			point := when + ":" + step
			t.Run(point, func(t *testing.T) {
				h, pw := realHarness(t)
				orig := pw.signatures()
				h.killAt(point)
				wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
				require.True(t, wasKilled, point)
				h.noKill()
				require.NoError(t, h.upgrade())
				pw.requireConverted(t, orig)
			})
		}
	}
}

// A kill between two renames of the swap on the real server, then the next
// instance finishes the swap (rename 1 to 4 of two databases).
func TestAKillBetweenTwoRenamesIsFinishedByTheNextInstance(t *testing.T) {
	for renames := 1; renames <= 4; renames++ {
		t.Run(fmt.Sprintf("after rename %d", renames), func(t *testing.T) {
			h, pw := realHarness(t)
			orig := pw.signatures()
			c := pw.copier()
			c.AfterRename = func(done int) {
				if done == renames {
					panic("kill in the swap")
				}
			}
			h.mutate = func(d *upgrade.Deps) {
				d.DB = c
				d.Databases = pw.databases()
				d.Converter = pgConverter{FakeConverter: upgradetest.FakeConverter{W: h.w}, pw: pw}
			}
			wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
			require.True(t, wasKilled)
			c.AfterRename = nil
			require.NoError(t, h.upgrade())
			pw.requireConverted(t, orig)
		})
	}
}

// A kill inside the return, at each of its parts, and the next instance finishes
// the return: the platform is the original, whatever part was cut.
func TestAKillInTheReturnOnARealServerLeavesTheOriginal(t *testing.T) {
	for _, part := range []string{"allow", "unfence", "maintenance", "counters", "drop-copies"} {
		for _, when := range []string{"before", "after"} {
			point := when + ":return:" + part
			t.Run(point, func(t *testing.T) {
				h, pw := realHarness(t)
				orig := pw.signatures()
				h.w.FailOnce("Check.Run", errors.New("selfcheck failed"))
				h.killAt(point)
				wasKilled, _ := h.try(func(o *upgrade.Orchestrator) error { return o.Upgrade(ctxT(t)) })
				require.True(t, wasKilled)
				h.noKill()
				exitOf(t, h.upgrade(), upgrade.ExitReturned)
				pw.requireOriginal(t, orig)
			})
		}
	}
}

// After a return, the retry is a new run on the same server and finishes.
func TestARetryAfterAReturnConvertsWhatTheFirstRunLeftNothingOf(t *testing.T) {
	h, pw := realHarness(t)
	orig := pw.signatures()
	h.w.FailOnce("Converter.Verify", errors.New("boom"))
	exitOf(t, h.upgrade(), upgrade.ExitReturned)
	pw.requireOriginal(t, orig)
	require.NoError(t, h.upgrade())
	pw.requireConverted(t, orig)
}
