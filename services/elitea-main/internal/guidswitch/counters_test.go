package guidswitch

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	testGUID1 = "11111111-1111-4111-8111-111111111111"
	testGUID2 = "22222222-2222-4222-8222-222222222222"
)

func TestCounterSubjectsAreReadInTheOldAndTheNewForm(t *testing.T) {
	for _, tc := range []struct {
		subject string
		current bool
		scope   string
	}{
		{"gateway.budget.counter.project.42.1767225600", false, "project"},
		{"gateway.budget.counter.user.42:7.1767225600", false, "user"},
		{"gateway.budget.counter.project." + testGUID1 + ".1767225600", true, "project"},
		{"gateway.budget.counter.user." + testGUID1 + ":7.1767225600", true, "user"},
	} {
		got, err := parseCounterSubject(tc.subject)
		require.NoError(t, err, tc.subject)
		require.Equal(t, tc.current, got.current, tc.subject)
		require.Equal(t, tc.scope, got.scope)
		require.Equal(t, tc.subject, got.subject(), "the subject is built the way the gateway builds it")
	}
	for _, bad := range []string{
		"gateway.budget.counter.team.42.1",                // a scope the gateway does not write
		"gateway.budget.counter.project.abc.1",            // neither a number nor a GUID
		"gateway.budget.counter.project.42",               // no period
		"gateway.budget.counter.user.42.1",                // a member scope without the member
		"gateway.budget.counter.project.42.x",             // the period is not a number
		"gateway.budget.counter.project.42.1.extra",       // one part too many
		"gateway.ratelimit.counter.project.42.1",          // another stream
		"gateway.budget.counter.user." + testGUID1 + ".1", // a GUID without the member
	} {
		_, err := parseCounterSubject(bad)
		require.Error(t, err, bad)
	}
}

func TestTheScopeIdOfACounterFollowsTheProject(t *testing.T) {
	ids := map[int64]string{42: testGUID1}
	got, ok := guidScopeID("project", "42", ids)
	require.True(t, ok)
	require.Equal(t, testGUID1, got)
	got, ok = guidScopeID("user", "42:7", ids)
	require.True(t, ok)
	require.Equal(t, testGUID1+":7", got, "the member number stays")
	_, ok = guidScopeID("project", "43", ids)
	require.False(t, ok, "a project that does not exist has no counter after the switch")
}

func TestTheLedgerScopeIdOfAMemberIsRewritten(t *testing.T) {
	resolve := func(kind string, project, number int64) (string, bool, error) {
		if kind == KindProject && project == 42 && number == 42 {
			return testGUID1, true, nil
		}
		return "", false, nil
	}
	got, err := RewriteBudgetScopeID("42:7", resolve)
	require.NoError(t, err)
	require.Equal(t, testGUID1+":7", got)
	_, err = RewriteBudgetScopeID("43:7", resolve)
	require.ErrorIs(t, err, ErrNoObject)
	for _, same := range []string{"42", testGUID1, testGUID1 + ":7", "x:7", ""} {
		got, err = RewriteBudgetScopeID(same, resolve)
		require.NoError(t, err)
		require.Equal(t, same, got, "only a number pair is a member scope")
	}
}

func TestCountersAreComparedWithTheLedgerWithATolerance(t *testing.T) {
	subject := func(id string) string { return "gateway.budget.counter.project." + id + ".100" }
	counters := []BudgetCounter{
		{subject("1"), 5 * nanoPerUSD},     // equal
		{subject("2"), 5*nanoPerUSD + 100}, // inside the tolerance
		{subject("3"), 9 * nanoPerUSD},     // above the ledger
		{subject("4"), 1 * nanoPerUSD},     // below the ledger
		{subject("5"), 2 * nanoPerUSD},     // no ledger row at all
	}
	ledger := []ledgerRow{
		{"project", "1", 100, 5 * nanoPerUSD},
		{"project", "2", 100, 5 * nanoPerUSD},
		{"project", "3", 100, 5 * nanoPerUSD},
		{"project", "4", 100, 4 * nanoPerUSD},
		{"project", "6", 100, 3 * nanoPerUSD}, // a ledger row without a counter
	}
	got := compareCounters(counters, ledger, DefaultBudgetTolerance)
	require.Equal(t, 2, got.Agree)
	require.Equal(t, []string{subject("3"), subject("5")}, got.Ahead)
	require.Equal(t, 2, got.Behind)
}
