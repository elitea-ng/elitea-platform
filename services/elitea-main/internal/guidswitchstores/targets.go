// Package guidswitchstores names the stores of sealed secrets that the switch
// to GUIDs (ADR-0068, story 18) seals again, and the form each store uses after
// the switch. The form is the store's own: each store package builds its
// additional data once, so the form before and the form after the switch are
// one layout with a number or a GUID in the place of a moving id, and they
// cannot drift.
package guidswitchstores

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/entra/delegationstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftlogin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

type store struct {
	table vaultseal.Table
	after func(column string, fields []any) ([]byte, error)
}

// stores are the stores whose additional data names a project or a toolkit.
// The other stores of vaultrotation.Tables() name only ids that stay (users,
// UUIDs, digests, names), so their secrets open after the switch as they are;
// a test pins both lists against the list of columns.
func stores() []store {
	return []store{
		{mcpoauth.ClientsTable(), mcpoauth.ClientsAADAfterSwitch},
		{mcpoauth.TokensTable(), mcpoauth.TokensAADAfterSwitch},
		{provideroauth.GrantsTable(), provideroauth.GrantsAADAfterSwitch},
		{provideroauth.ConsentStatesTable(), provideroauth.ConsentStatesAADAfterSwitch},
		{delegationstore.DelegationsTable(), delegationstore.DelegationsAADAfterSwitch},
		{microsoftlogin.StatesTable(), microsoftlogin.StatesAADAfterSwitch},
		{microsoftlogin.HandoffsTable(), microsoftlogin.HandoffsAADAfterSwitch},
	}
}

// Targets are the seal targets of the stores whose additional data names an id
// that the list moves. Which fields move is read from the list, not written
// here.
func Targets(entries []guidswitch.Entry) []guidswitch.SealTarget {
	var out []guidswitch.SealTarget
	for _, s := range stores() {
		moving := guidswitch.MovingFields(entries, s.table)
		if len(moving) == 0 {
			continue
		}
		out = append(out, guidswitch.SealTarget{Table: s.table, Moving: moving, New: s.after})
	}
	return out
}
