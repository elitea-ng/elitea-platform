package guidswitch_test

// Edges of the seal step: the number 0 that a column turned into the nil GUID,
// rows that are not live, the key ring that is read only when a table holds a
// secret, and the refusal before the first change.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

const nilGUIDText = "00000000-0000-0000-0000-000000000000"

func TestASecretOfTheProjectNumberZeroOpensWithTheNilGUID(t *testing.T) {
	pool := sealDatabase(t)
	// The old form named the number 0 (no project: the platform). The column
	// cannot hold NULL, so the conversion writes the nil GUID.
	exec(t, pool, `INSERT INTO public.vault_a (project_id, label, secret) VALUES (0, 'zero', $1)`,
		vaultsealtest.LegacyEnvelope(legacyRaw, sealLabel, []byte("zero-secret"), oldAAD("vault_a", 0, "zero")))
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")}}
	list := `[
 {"scope":"shared","table":"centry.project","column":"id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"public.vault_a","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"set-empty"},
 {"scope":"shared","table":"public.vault_b","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"set-empty"}
]`
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(list), sealOptions(nil, step)))

	require.Equal(t, nilGUIDText, scalar[string](t, pool, `SELECT project_id::text FROM public.vault_a WHERE label = 'zero'`))
	secret := scalar[[]byte](t, pool, `SELECT secret FROM public.vault_a WHERE label = 'zero'`)
	opened, err := sealerOf(t).Open(secret, newAAD("vault_a", nilGUIDText, "zero"))
	require.NoError(t, err)
	require.Equal(t, "zero-secret", string(opened))
}

func TestARowThatIsNotLiveIsSealedAgainWhenItOpensAndLeftWhenItDoesNot(t *testing.T) {
	pool := sealDatabase(t)
	exec(t, pool, `INSERT INTO public.vault_a (project_id, label, secret) VALUES (1, 'dead-good', $1), (1, 'dead-bad', '\x00112233445566778899aabbccddeeff00112233')`,
		vaultsealtest.LegacyEnvelope(legacyRaw, sealLabel, []byte("dead-secret"), oldAAD("vault_a", 1, "dead-good")))
	a := target("vault_a")
	a.Table.Live = "label NOT LIKE 'dead-%'"
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: []guidswitch.SealTarget{a, target("vault_b")}}

	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step)),
		"a row that is not live and does not open never stops the switch")

	good := scalar[[]byte](t, pool, `SELECT secret FROM public.vault_a WHERE label = 'dead-good'`)
	guid := scalar[string](t, pool, `SELECT project_id::text FROM public.vault_a WHERE label = 'dead-good'`)
	opened, err := sealerOf(t).Open(good, newAAD("vault_a", guid, "dead-good"))
	require.NoError(t, err, "a row that is not live is sealed again too, so a restore reads it")
	require.Equal(t, "dead-secret", string(opened))
	require.Equal(t, "00112233445566778899aabbccddeeff00112233", scalar[string](t, pool, `SELECT encode(secret, 'hex') FROM public.vault_a WHERE label = 'dead-bad'`), "left as it was")
}

func TestNoKeyRingIsNeededWhileNoTableHoldsASecret(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	exec(t, pool, sealDDL)
	asked := 0
	step := guidswitch.SecretsStep{
		Sealers: func(string) (*vaultseal.Sealer, error) { asked++; return nil, errors.New("no ring") },
		Targets: []guidswitch.SealTarget{target("vault_a"), target("vault_b")},
	}
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), sealOptions(nil, step)))
	require.Zero(t, asked, "an empty table does not ask for a key")
}

func TestAStoreWithoutAFormIsRefusedBeforeTheFirstChange(t *testing.T) {
	pool := sealDatabase(t)
	awaiting := []guidswitch.AwaitingForm{{Table: target("vault_b").Table, Reason: "the form is not written"}}
	err := guidswitch.CheckAwaiting(context.Background(), pool, awaiting)
	require.ErrorIs(t, err, guidswitch.ErrSealFormMissing)
	require.Contains(t, err.Error(), "vault_b")
	require.NotContains(t, err.Error(), "plain-secret")
	// Nothing was changed by the check: the project column is still a number.
	require.Equal(t, "bigint", scalar[string](t, pool, `SELECT data_type FROM information_schema.columns WHERE table_name = 'vault_b' AND column_name = 'project_id'`))

	exec(t, pool, `DELETE FROM public.vault_b`)
	require.NoError(t, guidswitch.CheckAwaiting(context.Background(), pool, awaiting))
}

func TestTheSwitchIsRefusedWhileDefinitionDigestsExistThatNothingSettles(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	exec(t, pool, `
CREATE SCHEMA elitea_identity; CREATE SCHEMA elitea_lifecycle;
CREATE TABLE elitea_identity.agent_identity_bindings (id uuid PRIMARY KEY);
CREATE TABLE elitea_lifecycle.agent_releases (id uuid PRIMARY KEY);`)
	require.NoError(t, guidswitch.CheckDigests(context.Background(), pool), "no digest, nothing to settle")

	exec(t, pool, `INSERT INTO elitea_identity.agent_identity_bindings VALUES (gen_random_uuid())`)
	err := guidswitch.CheckDigests(context.Background(), pool)
	require.ErrorIs(t, err, guidswitch.ErrDigestsNotSettled)
	require.Contains(t, err.Error(), "agent_identity_bindings")
	require.NotContains(t, err.Error(), "agent_releases")

	exec(t, pool, `INSERT INTO elitea_lifecycle.agent_releases VALUES (gen_random_uuid())`)
	require.Contains(t, guidswitch.CheckDigests(context.Background(), pool).Error(), "agent_releases")
}
