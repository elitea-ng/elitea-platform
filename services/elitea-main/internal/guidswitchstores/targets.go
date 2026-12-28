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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

type store struct {
	table vaultseal.Table
	after func(column string, fields []any) ([]byte, error)
}

// stores are the stores of long-lived sealed secrets whose additional data names
// a project, a toolkit or a person: the MCP OAuth clients and tokens and the
// grants of the providers. The other stores of vaultrotation.Tables() either name
// no id that moves (UUIDs, digests, names, Microsoft ids), so their secrets open
// after the switch as they are, or live for minutes and are deleted by the switch
// (guidswitch.ShortLivedTables: consent states, sign-in states and handoffs,
// sign-in assertions, staged entries of admin plans). A test pins the lists
// against the list of columns.
func stores() []store {
	return []store{
		{mcpoauth.ClientsTable(), mcpoauth.ClientsAADAfterSwitch},
		{mcpoauth.TokensTable(), mcpoauth.TokensAADAfterSwitch},
		{provideroauth.GrantsTable(), provideroauth.GrantsAADAfterSwitch},
		{delegationstore.DelegationsTable(), delegationstore.DelegationsAADAfterSwitch},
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
