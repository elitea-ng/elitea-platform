package guidswitch_test

// A very large table of sealed secrets is read in pages, and every live secret
// is opened with its old form before the first change.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// manyRows is more than two pages of the step (a page is 500 rows).
const manyRows = 1230

func TestATableOfMoreThanOnePageIsSealedAgainInFull(t *testing.T) {
	pool := sealDatabase(t)
	exec(t, pool, `DELETE FROM public.vault_a`)
	exec(t, pool, `DELETE FROM public.vault_b`)
	for n := 0; n < manyRows; n++ {
		label := fmt.Sprintf("many-%04d", n)
		project := int64(1 + n%2)
		exec(t, pool, `INSERT INTO public.vault_a (project_id, label, secret) VALUES ($1, $2, $3)`, project, label,
			vaultsealtest.LegacyEnvelope(legacyRaw, sealLabel, []byte("secret-"+label), oldAAD("vault_a", project, label)))
	}
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step)))

	sealer := sealerOf(t)
	rows := readSealed(t, pool, "vault_a")
	require.Len(t, rows, manyRows)
	for _, r := range rows {
		opened, err := sealer.Open(r.secret, newAAD("vault_a", r.project, r.label))
		require.NoError(t, err, r.label)
		require.Equal(t, "secret-"+r.label, string(opened))
	}
	progress, err := guidswitch.ReadProgress(context.Background(), pool)
	require.NoError(t, err)
	for _, p := range progress {
		if p.Step == "seal" && p.Unit == "seal:vault_a" {
			require.EqualValues(t, manyRows, p.Detail["sealed again"], "no row was skipped between two pages")
		}
	}
}

func TestEveryLiveSecretOpensBeforeTheFirstChangeOrTheSwitchIsRefused(t *testing.T) {
	pool := sealDatabase(t)
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}
	require.NoError(t, step.CheckOpen(context.Background(), pool), "all of them open with the old form")

	// One live secret that does not open with the form it has now.
	exec(t, pool, `UPDATE public.vault_b SET secret = '\x00112233445566778899aabbccddeeff00112233' WHERE label = 'row-2'`)
	err := step.CheckOpen(context.Background(), pool)
	require.ErrorIs(t, err, guidswitch.ErrSecretDoesNotOpen)
	require.Contains(t, err.Error(), "vault_b")
	require.Contains(t, err.Error(), scalar[string](t, pool, `SELECT id::text FROM public.vault_b WHERE label = 'row-2'`), "the key of the row is named")
	require.NotContains(t, err.Error(), "vault_a", "the table that opens is not named")

	// The check changed nothing: the column is still a number, and the row is as it was.
	require.Equal(t, "bigint", scalar[string](t, pool, `SELECT data_type FROM information_schema.columns WHERE table_name = 'vault_b' AND column_name = 'project_id'`))
	require.Equal(t, "00112233445566778899aabbccddeeff00112233", scalar[string](t, pool, `SELECT encode(secret, 'hex') FROM public.vault_b WHERE label = 'row-2'`))

	// The same row, once it is not live, does not stop the switch.
	b := target("vault_b")
	b.Table.Live = "label <> 'row-2'"
	step.Targets = []guidswitch.SealTarget{target("vault_a"), b}
	require.NoError(t, step.CheckOpen(context.Background(), pool))
}

func TestTheCheckAsksForNoKeyWhenNoTableHoldsASecret(t *testing.T) {
	pool := sealDatabase(t)
	exec(t, pool, `DELETE FROM public.vault_a; DELETE FROM public.vault_b`)
	asked := false
	step := guidswitch.SecretsStep{Sealers: func(label string) (*vaultseal.Sealer, error) {
		asked = true
		return vaultseal.New(activeRing(), label)
	}, Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}
	require.NoError(t, step.CheckOpen(context.Background(), pool))
	require.False(t, asked, "an empty table needs no key")

	failing := guidswitch.SecretsStep{Sealers: func(string) (*vaultseal.Sealer, error) { return nil, errors.New("no ring") }, Targets: []guidswitch.SealTarget{target("vault_a")}}
	seedSecrets(t, pool)
	require.Error(t, failing.CheckOpen(context.Background(), pool), "a table with a live secret needs the ring")
}
