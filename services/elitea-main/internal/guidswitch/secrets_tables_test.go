package guidswitch_test

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// A store of sealed secrets whose additional data names an id that moves must
// be either a seal target or in the awaiting list. A new store that names a
// project and is in neither would be left sealed for a number that no longer
// exists, so this test names every store and what it does at the switch.
func TestEveryStoreOfSealedSecretsIsSettledAtTheSwitch(t *testing.T) {
	entries, err := guidswitch.LoadList(platformmigrations.IDColumns)
	require.NoError(t, err)
	moving := map[string]bool{}
	shortLived := map[string]bool{}
	for _, table := range vaultrotation.Tables() {
		if len(guidswitch.MovingFields(entries, table)) == 0 {
			continue
		}
		if guidswitch.IsShortLived(table.Relation) {
			// The switch deletes the rows of these (they live for minutes), so they need no form.
			shortLived[table.Name] = true
			continue
		}
		moving[table.Name] = true
	}
	require.Equal(t, map[string]bool{
		"admin_plan_slots": true, "microsoft_login_handoffs": true, "microsoft_login_states": true,
		"provider_oauth_consent_states": true, "entra_signin_assertions": true,
	}, shortLived)
	var awaiting []string
	for _, a := range guidswitch.AwaitingTables(entries, vaultrotation.Tables(), nil, "no form") {
		awaiting = append(awaiting, a.Table.Name)
	}
	sort.Strings(awaiting)
	// These stores name the project, the toolkit or the project of the actor in
	// their additional data. Their secrets are sealed again when each store gets
	// its form after the switch; until then the step stops on a secret in one.
	require.Equal(t, []string{
		"entra_delegations", "mcp_oauth_clients", "mcp_oauth_tokens", "provider_oauth_grants",
	}, awaiting)
	require.Len(t, moving, len(awaiting))

	// The others name only ids that stay (uuids, digests, names), so their
	// secrets open after the switch as they are.
	for _, table := range vaultrotation.Tables() {
		if !moving[table.Name] && !shortLived[table.Name] {
			require.Empty(t, guidswitch.MovingFields(entries, table), table.Name)
		}
	}
	// A target takes a table out of the awaiting list.
	covered := []guidswitch.SealTarget{{Table: vaultrotation.Tables()[1]}}
	for _, a := range guidswitch.AwaitingTables(entries, vaultrotation.Tables(), covered, "no form") {
		require.NotEqual(t, covered[0].Table.Name, a.Table.Name)
	}
}

func TestMovingFieldsReadsColumnsAsWholeWords(t *testing.T) {
	entries, err := guidswitch.LoadList([]byte(`[
 {"scope":"shared","table":"s.t","column":"project_id","type":"bigint","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"s.t","column":"user_id","type":"bigint","object":"user","decision":"stays","on_deleted":"none"}]`))
	require.NoError(t, err)
	table := vaultseal.Table{Relation: "s.t", Fields: []string{"id::text", "coalesce(project_id, 0)", "other_project_id", "user_id", "project_id_old"}}
	require.Equal(t, map[int]string{1: "project"}, guidswitch.MovingFields(entries, table))
}
