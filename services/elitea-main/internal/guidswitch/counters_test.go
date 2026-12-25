package guidswitch

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	testGUID1 = "11111111-1111-4111-8111-111111111111"
	testGUID2 = "22222222-2222-4222-8222-222222222222"
	testUser1 = "33333333-3333-4333-8333-333333333333"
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
		{"gateway.budget.counter.user." + testGUID1 + ":" + testUser1 + ".1767225600", true, "user"},
	} {
		got, err := parseCounterSubject(tc.subject)
		require.NoError(t, err, tc.subject)
		require.Equal(t, tc.current, got.current, tc.subject)
		require.Equal(t, tc.scope, got.scope)
		require.Equal(t, tc.subject, got.subject(), "the subject is built the way the gateway builds it")
	}
	for _, bad := range []string{
		"gateway.budget.counter.team.42.1",                  // a scope the gateway does not write
		"gateway.budget.counter.project.abc.1",              // neither a number nor a GUID
		"gateway.budget.counter.project.42",                 // no period
		"gateway.budget.counter.user.42.1",                  // a member scope without the member
		"gateway.budget.counter.project.42.x",               // the period is not a number
		"gateway.budget.counter.project.42.1.extra",         // one part too many
		"gateway.ratelimit.counter.project.42.1",            // another stream
		"gateway.budget.counter.user." + testGUID1 + ".1",   // a GUID without the member
		"gateway.budget.counter.user." + testGUID1 + ":7.1", // the member is still a number: not a form of any release
	} {
		_, err := parseCounterSubject(bad)
		require.Error(t, err, bad)
	}
}

func TestTheScopeIdOfACounterFollowsTheProject(t *testing.T) {
	ids := map[int64]string{42: testGUID1}
	users := map[int64]string{7: testUser1}
	got, ok := guidScopeID("project", "42", ids, users)
	require.True(t, ok)
	require.Equal(t, testGUID1, got)
	got, ok = guidScopeID("user", "42:7", ids, users)
	require.True(t, ok)
	require.Equal(t, testGUID1+":"+testUser1, got, "the member scope holds the GUID of the project and of the user")
	_, ok = guidScopeID("project", "43", ids, users)
	require.False(t, ok, "a project that does not exist has no counter after the switch")
	_, ok = guidScopeID("user", "42:8", ids, users)
	require.False(t, ok, "a user that does not exist has no counter after the switch")
	require.Len(t, testGUID1+":"+testUser1, 73, "the ledger column must hold 73 characters")
}

func TestTheLedgerScopeIdOfAMemberIsRewritten(t *testing.T) {
	resolve := func(kind string, project, number int64) (string, bool, error) {
		switch {
		case kind == KindProject && project == 42 && number == 42:
			return testGUID1, true, nil
		case kind == KindUser && project == 0 && number == 7:
			return testUser1, true, nil
		}
		return "", false, nil
	}
	got, err := RewriteBudgetScopeID("42:7", resolve)
	require.NoError(t, err)
	require.Equal(t, testGUID1+":"+testUser1, got)
	_, err = RewriteBudgetScopeID("43:7", resolve)
	require.ErrorIs(t, err, ErrNoObject)
	_, err = RewriteBudgetScopeID("42:8", resolve)
	require.ErrorIs(t, err, ErrNoObject, "a member that is gone has no budget")
	for _, same := range []string{"42", testGUID1, testGUID1 + ":" + testUser1, "x:7", ""} {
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

// purgeCounters is the counter stream in memory, with the purge.
type purgeCounters struct {
	totals map[string]int64
	purged []string
	fail   string
}

func (p *purgeCounters) List(context.Context) ([]BudgetCounter, error) {
	var out []BudgetCounter
	for subject, total := range p.totals {
		out = append(out, BudgetCounter{Subject: subject, Total: total})
	}
	return out, nil
}
func (p *purgeCounters) Total(_ context.Context, s string) (int64, bool, error) {
	v, ok := p.totals[s]
	return v, ok, nil
}
func (p *purgeCounters) Add(context.Context, string, string, int64) error { return nil }
func (p *purgeCounters) Purge(_ context.Context, subject string) error {
	if subject == p.fail {
		return errors.New("the connection broke")
	}
	delete(p.totals, subject)
	p.purged = append(p.purged, subject)
	return nil
}

// A counter whose id segment is a GUID is made only by the switch, so every one of
// them goes, whoever made it and however many an earlier attempt left. The counters
// of the old form and a subject that is not a counter of this command stay.
func TestTheCountersOfTheNewFormAreRemovedByPattern(t *testing.T) {
	old := "gateway.budget.counter.project.42.100"
	oldMember := "gateway.budget.counter.user.42:7.100"
	stranger := "gateway.budget.counter.team.9.100"
	newProject := "gateway.budget.counter.project." + testGUID1 + ".100"
	newMember := "gateway.budget.counter.user." + testGUID2 + ":" + testUser1 + ".100"
	stream := &purgeCounters{totals: map[string]int64{old: 5, oldMember: 3, stranger: 1, newProject: 5, newMember: 3}}

	removed, err := PurgeNewFormCounters(context.Background(), stream)
	require.NoError(t, err)
	require.Equal(t, 2, removed)
	require.ElementsMatch(t, []string{newProject, newMember}, stream.purged)
	require.Equal(t, map[string]int64{old: 5, oldMember: 3, stranger: 1}, stream.totals)

	// Done twice, the second pass has nothing to do.
	removed, err = PurgeNewFormCounters(context.Background(), stream)
	require.NoError(t, err)
	require.Zero(t, removed)

	// No counter stream: nothing to do. A stream that cannot remove: an error, not a pass.
	removed, err = PurgeNewFormCounters(context.Background(), nil)
	require.NoError(t, err)
	require.Zero(t, removed)
	_, err = PurgeNewFormCounters(context.Background(), readOnlyCounters{})
	require.ErrorIs(t, err, ErrCountersNotPurgeable)

	// A failed removal stops and says so, so the attempt does not go on over a counter that stays.
	stream = &purgeCounters{totals: map[string]int64{newProject: 5}, fail: newProject}
	_, err = PurgeNewFormCounters(context.Background(), stream)
	require.Error(t, err)
}

type readOnlyCounters struct{}

func (readOnlyCounters) List(context.Context) ([]BudgetCounter, error)      { return nil, nil }
func (readOnlyCounters) Total(context.Context, string) (int64, bool, error) { return 0, false, nil }
func (readOnlyCounters) Add(context.Context, string, string, int64) error   { return nil }
