package profile

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeModeSource struct {
	state ModeState
	err   error
	reads int
}

func (f *fakeModeSource) ReadModeState(context.Context) (ModeState, error) {
	f.reads++
	return f.state, f.err
}

type countingModes struct {
	mode  Mode
	reads int
}

func (c *countingModes) Mode(context.Context) Mode {
	c.reads++
	return c.mode
}

func governedAdmission(t *testing.T) Admission {
	t.Helper()
	revision := revisionFrom(t, "r1", validPolicy)
	return GovernedAdmission(revision)
}

func TestParseMode(t *testing.T) {
	for _, mode := range []Mode{ModeOff, ModeAudit, ModeEnforce} {
		got, err := ParseMode(string(mode))
		if err != nil || got != mode {
			t.Fatalf("ParseMode(%q) = %q, %v", mode, got, err)
		}
	}
	for _, bad := range []string{"", "Enforce", "on", "audit_only", " off"} {
		if _, err := ParseMode(bad); err == nil {
			t.Fatalf("ParseMode(%q) must fail", bad)
		}
	}
}

func TestModeWeaker(t *testing.T) {
	cases := []struct {
		from, to Mode
		weaker   bool
	}{
		{ModeEnforce, ModeAudit, true}, {ModeEnforce, ModeOff, true}, {ModeAudit, ModeOff, true},
		{ModeOff, ModeAudit, false}, {ModeAudit, ModeEnforce, false}, {ModeOff, ModeEnforce, false},
		{ModeEnforce, ModeEnforce, false}, {ModeOff, ModeOff, false},
	}
	for _, tc := range cases {
		if got := tc.from.Weaker(tc.to); got != tc.weaker {
			t.Errorf("%s -> %s weaker = %v, want %v", tc.from, tc.to, got, tc.weaker)
		}
	}
}

// With the flag off no mode exists and nothing is read (flag-off contract).
func TestFlagOffReadsNoMode(t *testing.T) {
	reader := &countingModes{mode: ModeEnforce}
	admission := LegacyAdmission(false).WithModeReader(reader)
	if got := admission.Mode(context.Background()); got != ModeOff {
		t.Fatalf("flag-off mode = %q", got)
	}
	if got := admission.Effective(context.Background()); got != admission {
		t.Fatal("a flag-off admission must stay as it is")
	}
	if reader.reads != 0 {
		t.Fatalf("the flag-off admission read the mode %d times", reader.reads)
	}
}

// An upgrade with no mode wiring and no stored row is Enforce: today's
// governed profile, with the same pin.
func TestUpgradeChangesNothing(t *testing.T) {
	admission := governedAdmission(t)
	if got := admission.Mode(context.Background()); got != ModeEnforce {
		t.Fatalf("no reader: mode = %q, want enforce", got)
	}
	if got := admission.Effective(context.Background()); got != admission {
		t.Fatal("Enforce must leave the admission exactly as booted")
	}
	source := &fakeModeSource{err: ErrNoModeState}
	reader, err := NewCachedModeReader(source, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	with := admission.WithModeReader(reader)
	if got := with.Mode(context.Background()); got != ModeEnforce {
		t.Fatalf("no row: mode = %q, want enforce", got)
	}
	if with.Effective(context.Background()) != with || with.RevisionID() != admission.RevisionID() || with.Digest() != admission.Digest() {
		t.Fatal("a missing row must pin the boot revision as before")
	}
}

func TestFailClosedIsEnforce(t *testing.T) {
	cases := map[string]*fakeModeSource{
		"no row":        {err: ErrNoModeState},
		"unreadable":    {err: errors.New("connection refused")},
		"unknown value": {state: ModeState{Mode: Mode("weird")}},
		"empty value":   {state: ModeState{}},
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			faults := 0
			reader, err := NewCachedModeReader(source, time.Minute, nil, func(error) { faults++ })
			if err != nil {
				t.Fatal(err)
			}
			if got := reader.Mode(context.Background()); got != ModeEnforce {
				t.Fatalf("mode = %q, want enforce", got)
			}
			wantFaults := 1
			if name == "no row" {
				wantFaults = 0 // a missing row is the expected first state
			}
			if faults != wantFaults {
				t.Fatalf("faults = %d, want %d", faults, wantFaults)
			}
		})
	}
	var nilReader *CachedModeReader
	if got := nilReader.Mode(context.Background()); got != ModeEnforce {
		t.Fatalf("nil reader = %q", got)
	}
}

func TestCachedModeReaderCachesAndInvalidates(t *testing.T) {
	now := time.Unix(1000, 0)
	source := &fakeModeSource{state: ModeState{Mode: ModeAudit}}
	reader, err := NewCachedModeReader(source, 5*time.Second, func() time.Time { return now }, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	first, second := reader.Mode(ctx), reader.Mode(ctx)
	if first != ModeAudit || second != ModeAudit || source.reads != 1 {
		t.Fatalf("two reads inside the TTL = %q, %q with %d source reads, want audit twice from one read", first, second, source.reads)
	}
	source.state.Mode = ModeOff
	if reader.Mode(ctx) != ModeAudit {
		t.Fatal("the cache must hold the mode until the TTL ends")
	}
	reader.Invalidate()
	if reader.Mode(ctx) != ModeOff {
		t.Fatal("an invalidation must read the new mode at once")
	}
	source.state.Mode = ModeEnforce
	now = now.Add(5 * time.Second)
	if reader.Mode(ctx) != ModeEnforce {
		t.Fatal("the mode must be read again after the TTL")
	}
}

// A failed read is not kept: the next admission reads again.
func TestCachedModeReaderDoesNotKeepAFailure(t *testing.T) {
	source := &fakeModeSource{err: errors.New("down")}
	reader, _ := NewCachedModeReader(source, time.Minute, nil, nil)
	ctx := context.Background()
	if reader.Mode(ctx) != ModeEnforce {
		t.Fatal("a failed read is Enforce")
	}
	source.err, source.state = nil, ModeState{Mode: ModeOff}
	if reader.Mode(ctx) != ModeOff {
		t.Fatal("a recovered source must be read at the next admission")
	}
}

// A read that began before an invalidation must not store its answer.
func TestInvalidationDuringAReadDropsTheAnswer(t *testing.T) {
	var reader *CachedModeReader
	source := &invalidatingSource{}
	reader, _ = NewCachedModeReader(source, time.Minute, nil, nil)
	source.reader = reader
	source.state = ModeState{Mode: ModeAudit}
	if reader.Mode(context.Background()) != ModeAudit {
		t.Fatal("the in-flight read still answers")
	}
	source.reader, source.state = nil, ModeState{Mode: ModeOff}
	if reader.Mode(context.Background()) != ModeOff {
		t.Fatal("the answer of a read that an invalidation overtook must not be cached")
	}
}

type invalidatingSource struct {
	state  ModeState
	reader *CachedModeReader
}

func (s *invalidatingSource) ReadModeState(context.Context) (ModeState, error) {
	if s.reader != nil {
		s.reader.Invalidate()
	}
	return s.state, nil
}

func TestEffectiveFollowsTheResolutionOfTheAdmission(t *testing.T) {
	reader := &countingModes{mode: ModeEnforce}
	admission := governedAdmission(t).WithModeReader(reader)
	ctx := context.Background()

	for _, mode := range []Mode{ModeOff, ModeAudit} {
		got := admission.Effective(WithResolution(ctx, Resolution{Mode: mode}))
		if got.Governed() || !got.ContinuationGuard() || got.RevisionID() != "" {
			t.Fatalf("%s: effective admission = %+v, want legacy with the continuation guard", mode, got)
		}
	}
	if reader.reads != 0 {
		t.Fatal("a carried resolution must be used without reading the mode again")
	}
	if got := admission.Effective(WithResolution(ctx, Resolution{Mode: ModeEnforce})); got != admission {
		t.Fatal("Enforce must be the admission as booted")
	}
	// No carried resolution: the reader decides, once per call.
	reader.mode = ModeAudit
	if admission.Effective(ctx).Governed() {
		t.Fatal("Audit only must not pin governed")
	}
	if reader.reads != 1 {
		t.Fatalf("reads = %d, want 1", reader.reads)
	}
}

func TestResolutionPinsTheBootRevisionAndContinuationIsEnforce(t *testing.T) {
	reader := &countingModes{mode: ModeOff}
	admission := governedAdmission(t).WithModeReader(reader)
	resolution := admission.Resolve(context.Background())
	if resolution.Mode != ModeOff || resolution.RevisionID != "r1" {
		t.Fatalf("resolution = %+v", resolution)
	}
	continued := admission.ResolveContinuation()
	if !continued.Enforcing() || !continued.GovernedContinuation || continued.RevisionID != "r1" {
		t.Fatalf("continuation = %+v", continued)
	}
	if _, ok := ResolutionFrom(context.Background()); ok {
		t.Fatal("no resolution is carried by default")
	}
	if _, ok := ResolutionFrom(WithResolution(context.Background(), Resolution{Mode: Mode("bad")})); ok {
		t.Fatal("an invalid carried resolution must not be used")
	}
}

func TestModeVariablesAreReadOnlyWithTheFlagOn(t *testing.T) {
	off, err := ConfigFromEnv(envOf(map[string]string{EnvMode: "audit", EnvBootGeneration: "3", EnvModeLock: "true"}))
	if err != nil || off.BootMode != "" || off.BootGeneration != 0 || off.ModeLock {
		t.Fatalf("the flag is off: %+v err=%v", off, err)
	}
	// A malformed mode variable does not refuse a flag-off boot either.
	if _, err := ConfigFromEnv(envOf(map[string]string{EnvMode: "nonsense"})); err != nil {
		t.Fatalf("flag off must ignore the mode variables: %v", err)
	}
	on := map[string]string{EnvEnabled: "true", EnvPolicyRevision: "r1"}
	cfg, err := ConfigFromEnv(envOf(on))
	if err != nil || cfg.BootMode != "" || cfg.BootGenerationSet || cfg.ModeLock {
		t.Fatalf("unset variables: %+v err=%v", cfg, err)
	}
	on[EnvMode], on[EnvBootGeneration], on[EnvModeLock] = " audit ", " 4 ", "true"
	cfg, err = ConfigFromEnv(envOf(on))
	if err != nil || cfg.BootMode != ModeAudit || cfg.BootGeneration != 4 || !cfg.BootGenerationSet || !cfg.ModeLock {
		t.Fatalf("set variables: %+v err=%v", cfg, err)
	}
	for name, env := range map[string]map[string]string{
		"unknown mode":       {EnvMode: "Enforce"},
		"negative":           {EnvBootGeneration: "-1"},
		"not a number":       {EnvBootGeneration: "x"},
		"lock yes":           {EnvModeLock: "yes"},
		"lock upper":         {EnvModeLock: "TRUE"},
		"generation float":   {EnvBootGeneration: "1.5"},
		"generation too big": {EnvBootGeneration: "99999999999999999999"},
	} {
		merged := map[string]string{EnvEnabled: "true", EnvPolicyRevision: "r1"}
		for k, v := range env {
			merged[k] = v
		}
		if _, err := ConfigFromEnv(envOf(merged)); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: err = %v, want ErrInvalidConfig", name, err)
		}
	}
}
