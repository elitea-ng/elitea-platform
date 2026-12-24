package guidswitch_test

// These tests run the step that seals stored secrets again for the GUIDs, on
// two small tables of sealed values. The old form names the project by its
// number and the new form by its GUID, as the stores do.

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	osexec "os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

const sealLabel = "elitea/test/guidswitch/v1"

const sealList = `[
 {"scope":"shared","table":"centry.project","column":"id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.vault_a","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"public.vault_b","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"}
]`

const sealDDL = `
CREATE SCHEMA centry;
CREATE TABLE centry.project (id bigserial PRIMARY KEY, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE public.vault_a (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), project_id bigint NOT NULL, label text NOT NULL, secret bytea, spare bytea);
CREATE TABLE public.vault_b (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), project_id bigint NOT NULL, label text NOT NULL, secret bytea, spare bytea);
INSERT INTO centry.project DEFAULT VALUES;
INSERT INTO centry.project DEFAULT VALUES;`

var legacyRaw = vaultsealtest.Raw(0x11)

func oldAAD(table string, project int64, label string) []byte {
	return []byte(fmt.Sprintf("%s|%d|%s", table, project, label))
}

func newAAD(table, project, label string) []byte {
	return []byte(fmt.Sprintf("%s|%s|%s", table, project, label))
}

func target(table string) guidswitch.SealTarget {
	return guidswitch.SealTarget{
		Table: vaultseal.Table{
			Name: table, Label: sealLabel, Relation: "public." + table, Key: "id", KeyType: vaultseal.KeyUUID,
			Columns: []string{"secret", "spare"}, Fields: []string{"project_id", "label"},
			AAD: func(_ string, f []any) ([]byte, error) {
				project, err1 := vaultseal.Int64(f, 0)
				label, err2 := vaultseal.String(f, 1)
				if err1 != nil || err2 != nil {
					return nil, vaultseal.ErrField
				}
				return oldAAD(table, project, label), nil
			},
		},
		Moving: map[int]string{0: guidswitch.KindProject},
		New: func(_ string, f []any) ([]byte, error) {
			project, err1 := vaultseal.String(f, 0)
			label, err2 := vaultseal.String(f, 1)
			if err1 != nil || err2 != nil {
				return nil, vaultseal.ErrField
			}
			return newAAD(table, project, label), nil
		},
	}
}

func activeRing() *vaultkey.Ring {
	return vaultsealtest.Keys("k2", map[string][]byte{vaultkey.LegacyKeyID: legacyRaw, "k2": vaultsealtest.Raw(0x22)})
}

func sealersFor(ring *vaultkey.Ring) guidswitch.SealerSource {
	return func(label string) (*vaultseal.Sealer, error) { return vaultseal.New(ring, label) }
}

func plain(table string, n int) string { return fmt.Sprintf("plain-secret-%s-%d", table, n) }

// seedSecrets seals two rows for each project and table the way the old release
// did: under the legacy key, with the number in the additional data.
func seedSecrets(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, table := range []string{"vault_a", "vault_b"} {
		for project := int64(1); project <= 2; project++ {
			label := fmt.Sprintf("row-%d", project)
			secret := vaultsealtest.LegacyEnvelope(legacyRaw, sealLabel, []byte(plain(table, int(project))), oldAAD(table, project, label))
			// The second column of the first project stays empty.
			var spare []byte
			if project == 2 {
				spare = vaultsealtest.LegacyEnvelope(legacyRaw, sealLabel, []byte("spare-"+plain(table, 2)), oldAAD(table, project, label))
			}
			exec(t, pool, fmt.Sprintf(`INSERT INTO public.%s (project_id, label, secret, spare) VALUES ($1, $2, $3, $4)`, table), project, label, secret, spare)
		}
	}
}

type sealedRow struct {
	project, label string
	secret, spare  []byte
}

func readSealed(t *testing.T, pool *pgxpool.Pool, table string) []sealedRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), fmt.Sprintf(`SELECT project_id::text, label, secret, spare FROM public.%s ORDER BY label`, table))
	require.NoError(t, err)
	defer rows.Close()
	var out []sealedRow
	for rows.Next() {
		var r sealedRow
		require.NoError(t, rows.Scan(&r.project, &r.label, &r.secret, &r.spare))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// envelopes are the sealed bytes of the table. The project column is not part of
// them: the conversion changes it before the step runs.
func envelopes(rows []sealedRow) [][]byte {
	var out [][]byte
	for _, r := range rows {
		out = append(out, r.secret, r.spare)
	}
	return out
}

func sealerOf(t *testing.T) *vaultseal.Sealer {
	t.Helper()
	sealer, err := vaultseal.New(activeRing(), sealLabel)
	require.NoError(t, err)
	return sealer
}

// requireNewForm: every secret of the table opens with the form of the GUID,
// under the active key id, and with no other.
func requireNewForm(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	sealer := sealerOf(t)
	rows := readSealed(t, pool, table)
	require.Len(t, rows, 2)
	for i, r := range rows {
		opened, err := sealer.Open(r.secret, newAAD(table, r.project, r.label))
		require.NoError(t, err, "%s %s", table, r.label)
		require.Equal(t, plain(table, i+1), string(opened))
		require.Equal(t, "k2", vaultseal.KeyID(r.secret), "sealed under the active key id")
		_, err = sealer.Open(r.secret, oldAAD(table, int64(i+1), r.label))
		require.Error(t, err, "the old form does not open any more")
	}
	require.Nil(t, rows[0].spare)
	opened, err := sealer.Open(rows[1].spare, newAAD(table, rows[1].project, rows[1].label))
	require.NoError(t, err)
	require.Equal(t, "spare-"+plain(table, 2), string(opened))
}

// requireOldForm: every secret of the table still opens as it did before the
// step. The project is a GUID already (the conversion ran), and the number is
// the one the map holds.
func requireOldForm(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	sealer := sealerOf(t)
	for i, r := range readSealed(t, pool, table) {
		opened, err := sealer.Open(r.secret, oldAAD(table, int64(i+1), r.label))
		require.NoError(t, err, "%s %s", table, r.label)
		require.Equal(t, plain(table, i+1), string(opened))
	}
}

func sealOptions(log *slog.Logger, steps ...guidswitch.Step) guidswitch.Options {
	return guidswitch.Options{Confirm: true, Parallel: 1, LockWait: 20 * time.Second, NoMappingFile: true, After: steps, Log: log}
}

func sealDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := newEmptyDatabase(t)
	exec(t, pool, sealDDL)
	seedSecrets(t, pool)
	return pool
}

func TestSecretsAreSealedAgainForTheGUIDsAndNothingIsLogged(t *testing.T) {
	pool := sealDatabase(t)
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}

	// One secret was sealed for the GUID already, as a server of the new
	// release would have written it before a rerun.
	guid := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	done := sealerOf(t).Seal([]byte("already-new"), newAAD("vault_a", guid, "extra"))
	exec(t, pool, `INSERT INTO public.vault_a (project_id, label, secret) VALUES (1, 'extra', $1)`, done)

	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(log, step)))
	for _, table := range []string{"vault_a", "vault_b"} {
		rows := readSealed(t, pool, table)
		for _, r := range rows {
			if r.label == "extra" {
				require.Equal(t, done, r.secret, "a secret that opens in the new form is left as it is")
			}
		}
	}
	// Drop the extra row from the table reading of the helper, then check the rest.
	exec(t, pool, `DELETE FROM public.vault_a WHERE label = 'extra'`)
	requireNewForm(t, pool, "vault_a")
	requireNewForm(t, pool, "vault_b")

	for _, secret := range []string{plain("vault_a", 1), "spare-", "already-new", string(vaultsealtest.Raw(0x22)), string(legacyRaw)} {
		require.NotContains(t, logs.String(), secret)
	}
	progress, err := guidswitch.ReadProgress(context.Background(), pool)
	require.NoError(t, err)
	for _, p := range progress {
		require.NotContains(t, fmt.Sprint(p.Detail), "plain-secret")
	}

	// A finished switch does not seal them again.
	before := readSealed(t, pool, "vault_a")
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(log, step)))
	require.Equal(t, before, readSealed(t, pool, "vault_a"))
}

func TestASecretThatOpensWithNeitherFormStopsTheSwitchAndChangesNoRowOfItsTable(t *testing.T) {
	pool := sealDatabase(t)
	// A row of the second table was damaged.
	exec(t, pool, `UPDATE public.vault_b SET secret = '\x00112233445566778899aabbccddeeff00112233' WHERE label = 'row-2'`)
	before := envelopes(readSealed(t, pool, "vault_b"))
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}

	err := guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step))
	require.ErrorIs(t, err, guidswitch.ErrSecretDoesNotOpen)
	require.Contains(t, err.Error(), "vault_b")
	require.Contains(t, err.Error(), "secret")
	require.NotContains(t, err.Error(), "plain-secret")
	require.Equal(t, before, envelopes(readSealed(t, pool, "vault_b")), "no row of the table changed, also the good one")

	// The table before it was done and is recorded.
	requireNewForm(t, pool, "vault_a")
	finished, err := guidswitch.Finished(context.Background(), pool)
	require.NoError(t, err)
	require.False(t, finished)

	// Put the row back and go on: only the second table is left.
	good := vaultsealtest.LegacyEnvelope(legacyRaw, sealLabel, []byte(plain("vault_b", 2)), oldAAD("vault_b", 2, "row-2"))
	exec(t, pool, `UPDATE public.vault_b SET secret = $1 WHERE label = 'row-2'`, good)
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step)))
	requireNewForm(t, pool, "vault_b")
}

func TestATableWithoutAFormStopsTheSwitchOnlyWhenItHoldsASecret(t *testing.T) {
	pool := sealDatabase(t)
	awaiting := guidswitch.AwaitingForm{Table: target("vault_b").Table, Reason: "the form is not written"}
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a")}, Awaiting: []guidswitch.AwaitingForm{awaiting}}
	before := envelopes(readSealed(t, pool, "vault_b"))

	err := guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step))
	require.ErrorIs(t, err, guidswitch.ErrSealFormMissing)
	require.Contains(t, err.Error(), "vault_b")
	require.Equal(t, before, envelopes(readSealed(t, pool, "vault_b")))

	// The same table, empty: nothing is lost, so the switch goes on.
	exec(t, pool, `DELETE FROM public.vault_b`)
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step)))
	requireNewForm(t, pool, "vault_a")
}

func TestARingThatLacksTheKeyOfASecretStopsTheSwitch(t *testing.T) {
	pool := sealDatabase(t)
	foreign := vaultsealtest.Keys("k9", map[string][]byte{"k9": vaultsealtest.Raw(0x99)})
	step := guidswitch.SecretsStep{Sealers: sealersFor(foreign), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}
	err := guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step))
	require.ErrorIs(t, err, guidswitch.ErrSecretDoesNotOpen)
	for _, table := range []string{"vault_a", "vault_b"} {
		for _, r := range readSealed(t, pool, table) {
			require.Equal(t, "legacy", vaultseal.KeyID(r.secret), "nothing was sealed again")
		}
	}
}

/* ── a kill in the middle ──────────────────────────────────────────────── */

const (
	sealChildEnv  = "GUIDSWITCH_SEAL_CHILD_DATABASE_URL"
	sealKillAtEnv = "GUIDSWITCH_SEAL_CHILD_KILL_AT"
)

// TestSealChild is the command that the next test kills: it stops inside the
// unit that the next test names, after the rows were written and before the
// commit.
func TestSealChild(t *testing.T) {
	dsn := testpg.DSN(os.Getenv(sealChildEnv))
	if dsn == "" {
		t.Skip("started by TestSecretsSurviveAKillInTheMiddle")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	require.NoError(t, err)
	o := sealOptions(nil, guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}})
	killAt := os.Getenv(sealKillAtEnv)
	o.BeforeCommit = func(step, unit string) {
		if step+" "+unit == killAt {
			fmt.Println("STALLED")
			_ = os.Stdout.Sync()
			time.Sleep(time.Hour)
		}
	}
	t.Fatal(guidswitch.Run(context.Background(), pool, []byte(sealList), o))
}

func TestSecretsSurviveAKillInTheMiddle(t *testing.T) {
	for _, tc := range []struct {
		killAt      string
		first, rest string // the table that is new before the restart, and the one that is old
	}{
		// The first table is open, with all its rows written: nothing is new.
		{killAt: "seal seal:vault_a", first: "", rest: "vault_a"},
		// The first table is committed and the second one is open.
		{killAt: "seal seal:vault_b", first: "vault_a", rest: "vault_b"},
	} {
		t.Run(tc.killAt, func(t *testing.T) {
			pool := sealDatabase(t)
			var name string
			require.NoError(t, pool.QueryRow(context.Background(), `SELECT current_database()`).Scan(&name))
			parsed, err := url.Parse(adminURL(t))
			require.NoError(t, err)
			parsed.Path = "/" + name

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			child := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestSealChild$", "-test.count=1")
			child.Env = append(os.Environ(), sealChildEnv+"="+parsed.String(), sealKillAtEnv+"="+tc.killAt)
			stdout, err := child.StdoutPipe()
			require.NoError(t, err)
			var childErr strings.Builder
			child.Stderr = &childErr
			require.NoError(t, child.Start())
			stalled := false
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				if scanner.Text() == "STALLED" {
					stalled = true
					break
				}
			}
			require.True(t, stalled, "the command did not reach %s: %s", tc.killAt, childErr.String())
			require.NoError(t, child.Process.Kill())
			_ = child.Wait()

			// Every secret opens, each with the form that matches its table: no row
			// is half done, because a table is one transaction.
			if tc.first != "" {
				requireNewForm(t, pool, tc.first)
			}
			requireOldForm(t, pool, tc.rest)

			// The same command goes on and ends with every secret in the new form.
			step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}
			require.NoError(t, guidswitch.Run(ctx, pool, []byte(sealList), sealOptions(nil, step)))
			requireNewForm(t, pool, "vault_a")
			requireNewForm(t, pool, "vault_b")
		})
	}
}
