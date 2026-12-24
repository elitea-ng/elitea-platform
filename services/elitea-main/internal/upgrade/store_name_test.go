package upgrade

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Two deployments on one PostgreSQL server must not share a run record, a run
// lock or the saved GUIDs of their projects.
func TestTheStateDatabaseIsNamedAfterTheMainDatabase(t *testing.T) {
	dev := StateDatabaseFor([]Database{{Role: RoleMain, Name: "elitea_dev"}, {Role: RoleAgentState, Name: "agent_dev"}})
	stage := StateDatabaseFor([]Database{{Role: RoleMain, Name: "elitea_stage"}})
	require.Equal(t, "elitea_upgrade_elitea_dev", dev)
	require.NotEqual(t, dev, stage)
}

func TestALongMainNameStillGivesALegalAndDistinctName(t *testing.T) {
	a := StateDatabaseFor([]Database{{Role: RoleMain, Name: strings.Repeat("a", 60) + "1"}})
	b := StateDatabaseFor([]Database{{Role: RoleMain, Name: strings.Repeat("a", 60) + "2"}})
	require.LessOrEqual(t, len(a), 63)
	require.LessOrEqual(t, len(b), 63)
	require.NotEqual(t, a, b)
	require.Equal(t, a, StateDatabaseFor([]Database{{Role: RoleMain, Name: strings.Repeat("a", 60) + "1"}}), "the name is stable")
}
