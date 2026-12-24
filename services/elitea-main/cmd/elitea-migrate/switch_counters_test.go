package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCounterTotalReadsBothFormsOfTheStream(t *testing.T) {
	for data, want := range map[string]int64{`{"val":"1500000000"}`: 1500000000, `42`: 42, `{"val":"-5"}`: -5, ``: 0} {
		got, err := counterTotal([]byte(data))
		require.NoError(t, err, data)
		require.Equal(t, want, got, data)
	}
	for _, bad := range []string{`{"val":"x"}`, `abc`, `{}`} {
		_, err := counterTotal([]byte(bad))
		require.Error(t, err, bad)
	}
}

func TestTheCommandRefusesToStartWithoutTheBudgetCounters(t *testing.T) {
	t.Setenv(switchGatewayNATSURLEnv, "")
	_, closeCounters, err := switchBudgetCounters(false)
	defer closeCounters()
	require.ErrorIs(t, err, errCountersUnchecked)
	require.Contains(t, err.Error(), "-no-budget-counters")

	counters, closeNone, err := switchBudgetCounters(true)
	defer closeNone()
	require.NoError(t, err)
	require.Nil(t, counters, "the operator says that none exist")
}
