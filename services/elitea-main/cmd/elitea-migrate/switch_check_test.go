package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAStartedUnfinishedSwitchIsNotReady(t *testing.T) {
	require.NotEmpty(t, startedBlocking(false))
	require.Empty(t, startedBlocking(true))
}

func TestTheAgentStateHintAppearsOnlyWithoutTheDatabase(t *testing.T) {
	require.Contains(t, agentStateHint(true, false), "AGENTSTATE_DATABASE_URL")
	require.Empty(t, agentStateHint(true, true))
	require.Empty(t, agentStateHint(false, false))
}
