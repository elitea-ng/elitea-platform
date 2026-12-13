package securitysignal

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/metric/noop"
)

func envOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestConfigFromAnEmptyEnvironmentIsTheDefaults(t *testing.T) {
	for name, lookup := range map[string]func(string) (string, bool){
		"nil lookup": nil,
		"unset":      envOf(nil),
		"blank": envOf(func() map[string]string {
			m := map[string]string{}
			for _, n := range ConfigEnvNames() {
				m[n] = "  "
			}
			return m
		}()),
	} {
		got, err := ConfigFromEnv(lookup)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := DefaultConfig()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %+v, want %+v", name, got, want)
		}
	}
	d := DefaultConfig()
	if !d.Enabled || d.DefaultIdentityMode != IdentityModeIdentified || d.AddressTruncation != AddressTruncated ||
		d.AuthenticatedBudget != 4096 || d.PreAuthBudget != 1024 || d.PreAuthAggregation.Size != 1024 ||
		d.PreAuthAggregation.PrefixKeys != 16 || d.RowCaps.PerKey != 10 || d.RowCaps.PerPrefix != 100 ||
		d.RowCaps.Keys != 16384 || d.AddressLedgerDelay != 0 || d.CoalescingWindow != time.Minute ||
		d.ProjectSinksEnabled || d.ProjectSinkIdentityCeiling != IdentityModePseudonymous || d.ProjectSinkContentCeiling != ContentLevelMetadata {
		t.Fatalf("defaults moved: %+v", d)
	}
}

func TestConfigReadsEveryVariable(t *testing.T) {
	got, err := ConfigFromEnv(envOf(map[string]string{
		EnabledEnv:                    "false",
		EnabledCategoriesEnv:          "content, platform,access",
		NoticeShowControlNameEnv:      "true",
		CoalescingWindowEnv:           "120",
		ContentLevelCeilingEnv:        "reference",
		DefaultIdentityModeEnv:        "pseudonymous",
		AddressTruncationEnv:          "full",
		AddressLedgerDelayEnv:         "48h",
		AddressSweepIntervalEnv:       "10m",
		AddressSweepBatchEnv:          "250",
		AuthenticatedBudgetEnv:        "8192",
		PreAuthBudgetEnv:              "2048",
		PreAuthTableSizeEnv:           "4096",
		PreAuthPrefixKeysEnv:          "32",
		RowCapPerKeyEnv:               "20",
		RowCapPerPrefixEnv:            "200",
		RowCapKeysEnv:                 "32768",
		WindowSweepIntervalEnv:        "2s",
		WindowSweepGraceEnv:           "0s",
		ProjectSinksEnabledEnv:        "true",
		ProjectSinkIdentityCeilingEnv: "identified",
		ProjectSinkContentCeilingEnv:  "reference",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Enabled: false, EnabledCategories: []string{"access", "content", "platform"},
		CoalescingWindow: 2 * time.Minute, ContentLevelCeiling: "reference", DefaultIdentityMode: "pseudonymous",
		AddressTruncation: "full", NoticeShowControlName: true, AddressLedgerDelay: 48 * time.Hour, AddressSweepInterval: 10 * time.Minute,
		AddressSweepBatch: 250, AuthenticatedBudget: 8192, PreAuthBudget: 2048,
		PreAuthAggregation:  PreAuthAggregation{Size: 4096, PrefixKeys: 32},
		RowCaps:             RowCaps{PerKey: 20, PerPrefix: 200, Keys: 32768},
		WindowSweepInterval: 2 * time.Second, WindowSweepGrace: 0,
		ProjectSinksEnabled: true, ProjectSinkIdentityCeiling: "identified", ProjectSinkContentCeiling: "reference",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// Every integer and duration variable accepts both ends of its range and
// refuses one step past each, naming the variable and the chart key.
func TestConfigBoundsAreEnforcedAtBothEnds(t *testing.T) {
	ints := []struct {
		name   string
		lo, hi int
	}{
		{CoalescingWindowEnv, MinCoalescingWindowSeconds, MaxCoalescingWindowSeconds},
		{AddressSweepBatchEnv, MinAddressSweepBatch, MaxAddressSweepBatch},
		{AuthenticatedBudgetEnv, MinBufferBudget, MaxBufferBudget},
		{PreAuthBudgetEnv, MinBufferBudget, MaxBufferBudget},
		{PreAuthTableSizeEnv, MinPreAuthTableSize, MaxPreAuthTableSize},
		{PreAuthPrefixKeysEnv, 1, MaxPreAuthPrefixKeys},
		{RowCapPerKeyEnv, 1, MaxRowCapPerKey},
		{RowCapPerPrefixEnv, 1, MaxRowCapPerPrefix},
		{RowCapKeysEnv, MinRowCapKeys, MaxRowCapKeys},
	}
	for _, c := range ints {
		for _, ok := range []int{c.lo, c.hi} {
			if _, err := ConfigFromEnv(envOf(map[string]string{c.name: strconv.Itoa(ok)})); err != nil {
				t.Errorf("%s=%d refused: %v", c.name, ok, err)
			}
		}
		for _, bad := range []string{strconv.Itoa(c.lo - 1), strconv.Itoa(c.hi + 1), "-1", "1.5", "ten"} {
			assertRefused(t, map[string]string{c.name: bad}, c.name)
		}
	}
	durations := []struct {
		name   string
		lo, hi time.Duration
	}{
		{AddressLedgerDelayEnv, MinAddressLedgerDelay, MaxAddressLedgerDelay},
		{AddressSweepIntervalEnv, MinAddressSweepInterval, MaxAddressSweepInterval},
		{WindowSweepIntervalEnv, MinSweepInterval, MaxWindowSweepInterval},
		{WindowSweepGraceEnv, 0, MaxWindowSweepGrace},
	}
	for _, c := range durations {
		for _, ok := range []time.Duration{c.lo, c.hi} {
			if _, err := ConfigFromEnv(envOf(map[string]string{c.name: ok.String()})); err != nil {
				t.Errorf("%s=%s refused: %v", c.name, ok, err)
			}
		}
		for _, bad := range []string{(c.lo - time.Nanosecond).String(), (c.hi + time.Second).String(), "-1s", "soon"} {
			assertRefused(t, map[string]string{c.name: bad}, c.name)
		}
	}
}

func TestConfigRefusesAnUnknownEnumOrSwitchOrCategory(t *testing.T) {
	for name, value := range map[string]string{
		DefaultIdentityModeEnv:        "anonymous",
		ContentLevelCeilingEnv:        "full",
		AddressTruncationEnv:          "none",
		EnabledEnv:                    "yes",
		NoticeShowControlNameEnv:      "1",
		EnabledCategoriesEnv:          "access,content", // without platform
		CoalescingWindowEnv:           "-60",            // a negative window
		AddressLedgerDelayEnv:         "-24h",           // a negative delay
		WindowSweepGraceEnv:           "-1s",            // a negative grace
		ProjectSinksEnabledEnv:        "on",
		ProjectSinkIdentityCeilingEnv: "anonymous",
		ProjectSinkContentCeilingEnv:  "full",
	} {
		assertRefused(t, map[string]string{name: value}, name)
	}
	assertRefused(t, map[string]string{EnabledCategoriesEnv: "platform,nonsense"}, EnabledCategoriesEnv)
	assertRefused(t, map[string]string{EnabledCategoriesEnv: "platform,platform"}, EnabledCategoriesEnv)
}

func assertRefused(t *testing.T, env map[string]string, name string) {
	t.Helper()
	_, err := ConfigFromEnv(envOf(env))
	if !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("%v: err = %v, want ErrInvalidConfig", env, err)
		return
	}
	if !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), ChartKey(name)) {
		t.Errorf("%v: %q does not name %s and %s", env, err, name, ChartKey(name))
	}
}

func TestEveryVariableHasAChartKey(t *testing.T) {
	names := ConfigEnvNames()
	if len(names) != 19 {
		t.Fatalf("%d variables; a new one needs a chart key, a schema entry and a render test line", len(names))
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "ELITEA_SECURITY_SIGNALS_") || !strings.HasPrefix(ChartKey(n), "main.securitySignals.") {
			t.Errorf("%s -> %q", n, ChartKey(n))
		}
	}
}

// The ledger address delay is refused below the longest rule window and
// accepted at it; zero means the default and is never refused.
func TestAddressLedgerDelayIsNeverShorterThanTheLongestRuleWindow(t *testing.T) {
	if err := ValidateAddressLedgerDelay(48*time.Hour, 48*time.Hour); err != nil {
		t.Fatalf("equal: %v", err)
	}
	err := ValidateAddressLedgerDelay(48*time.Hour, 48*time.Hour+time.Second)
	if !errors.Is(err, ErrAddressLedgerDelay) || !strings.Contains(err.Error(), AddressLedgerDelayEnv) ||
		!strings.Contains(err.Error(), "main.securitySignals.addressTruncation.ledgerDelayHours") {
		t.Fatalf("shorter: %v", err)
	}
	if err := ValidateAddressLedgerDelay(0, MaxWindow); err != nil {
		t.Fatalf("zero: %v", err)
	}
}

// Review finding: an install that sets no delay must still start when a
// rule window is longer than a day; the automatic delay then follows the
// rule window, and an empty variable reads as automatic.
func TestUnsetAddressLedgerDelayFollowsALongerRuleWindow(t *testing.T) {
	cfg, err := ConfigFromEnv(func(name string) (string, bool) {
		if name == AddressLedgerDelayEnv {
			return "", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	week := 7 * 24 * time.Hour
	if err := ValidateAddressLedgerDelay(cfg.AddressLedgerDelay, week); err != nil {
		t.Fatalf("the default delay is refused under a week-long rule window: %v", err)
	}
	s, err := NewAddressSweeper(AddressSweeperConfig{
		DB: nopSweeperDB{}, Delay: cfg.AddressLedgerDelay,
		LongestRuleWindow: func() time.Duration { return week },
		Meter:             noop.NewMeterProvider().Meter("test"),
	})
	if err != nil {
		t.Fatalf("NewAddressSweeper: %v", err)
	}
	if s.Delay() != week {
		t.Fatalf("automatic delay %s, want the rule window %s", s.Delay(), week)
	}
	s, _ = NewAddressSweeper(AddressSweeperConfig{DB: nopSweeperDB{}, Meter: noop.NewMeterProvider().Meter("test")})
	if s.Delay() != MinAddressLedgerDelay {
		t.Fatalf("automatic delay with no rules %s, want %s", s.Delay(), MinAddressLedgerDelay)
	}
	// A delay the operator set is still refused below the rule window.
	if _, err := NewAddressSweeper(AddressSweeperConfig{
		DB: nopSweeperDB{}, Delay: 48 * time.Hour,
		LongestRuleWindow: func() time.Duration { return week },
		Meter:             noop.NewMeterProvider().Meter("test"),
	}); !errors.Is(err, ErrAddressLedgerDelay) {
		t.Fatalf("a set delay under the rule window: %v", err)
	}
}

// nopSweeperDB is a database the address sweeper is built with but never
// calls in these tests.
type nopSweeperDB struct{}

func (nopSweeperDB) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("unused") }
func (nopSweeperDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unused")
}
func (nopSweeperDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unused")
}
