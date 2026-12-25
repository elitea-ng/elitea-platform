package securitysignal

// The scheduled chain verifier's pass, slice and signal (E3.12, issue 2386),
// over fake checks: no database.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func quietChainLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// Every partition is in exactly one hourly slice, so 24 passes an hour
// apart verify every partition in full, whatever the hour of the first.
func TestTheRotatingSliceCoversEveryPartitionWithin24Passes(t *testing.T) {
	for _, chain := range []string{ChainSignalLedger, ChainSecurityAudit, ChainAuditTrail} {
		for p := range 500 {
			partition := strconv.Itoa(p)
			in := 0
			for hour := range ChainSliceCount {
				if InChainSlice(chain, partition, hour) {
					in++
				}
			}
			if in != 1 {
				t.Fatalf("%s partition %s is in %d slices, want exactly 1", chain, partition, in)
			}
		}
	}
	// 24 consecutive passes from any start hour, as the routine runs them.
	start := time.Date(2026, 12, 9, 7, 15, 0, 0, time.UTC)
	full := map[string]bool{}
	for pass := range ChainSliceCount {
		slice := ChainSlice(start.Add(time.Duration(pass) * time.Hour))
		for p := range 200 {
			if InChainSlice(ChainSecurityAudit, strconv.Itoa(p), slice) {
				full[strconv.Itoa(p)] = true
			}
		}
	}
	if len(full) != 200 {
		t.Fatalf("24 hourly passes verified %d of 200 partitions in full", len(full))
	}
	// The slice is the UTC hour, whatever the time zone of the clock.
	east := time.FixedZone("UTC+5", 5*3600)
	if got := ChainSlice(time.Date(2026, 12, 9, 2, 0, 0, 0, east)); got != 21 {
		t.Fatalf("ChainSlice(02:00 UTC+5) = %d, want 21", got)
	}
	// The slices are spread: no slice holds most partitions.
	counts := make([]int, ChainSliceCount)
	for p := range 2400 {
		counts[chainSliceOf(ChainSignalLedger, strconv.Itoa(p))]++
	}
	if slices.Max(counts) > 200 {
		t.Fatalf("one slice holds %d of 2400 partitions: %v", slices.Max(counts), counts)
	}
}

// fakeChecks are three chains with the given partitions, each verified by
// verify.
func fakeChecks(verify func(chain, partition string, full bool) (*ChainFault, error)) []ChainCheck {
	var out []ChainCheck
	for _, c := range []struct {
		chain      string
		partitions []string
	}{
		{ChainSignalLedger, []string{"0", "12", "40"}},
		{ChainSecurityAudit, []string{"0", "7"}},
		{ChainAuditTrail, []string{"0"}},
	} {
		out = append(out, ChainCheck{
			Chain:      c.chain,
			Partitions: func(context.Context) ([]string, error) { return c.partitions, nil },
			Verify: func(_ context.Context, partition string, full bool) (*ChainFault, error) {
				return verify(c.chain, partition, full)
			},
		})
	}
	return out
}

// An intact deployment: ten consecutive passes raise nothing, and every
// partition is checked on every pass.
func TestTenIntactPassesRaiseNoSignal(t *testing.T) {
	var raised []Input
	clock := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	v := &ChainVerifier{
		Checks: fakeChecks(func(string, string, bool) (*ChainFault, error) { return nil, nil }),
		Raise:  func(_ context.Context, in Input) error { raised = append(raised, in); return nil },
		Now:    func() time.Time { clock = clock.Add(15 * time.Minute); return clock },
		Logger: quietChainLogger(),
	}
	for pass := range 10 {
		got, err := v.Pass(context.Background())
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if got.Checked != 6 || got.Broken != 0 || got.Raised != 0 || got.Errors != 0 {
			t.Fatalf("pass %d: %s, want 6 checked and nothing else", pass, got)
		}
	}
	if len(raised) != 0 {
		t.Fatalf("an intact deployment raised %d signals", len(raised))
	}
}

// A database error is counted, logged and never a break: no signal, and the
// other checks of the pass still run.
func TestADatabaseErrorIsCountedAndRaisesNoBreak(t *testing.T) {
	var raised []Input
	down := errors.New("connection refused")
	v := &ChainVerifier{
		Checks: fakeChecks(func(chain, partition string, _ bool) (*ChainFault, error) {
			if chain == ChainSignalLedger && partition == "12" {
				return nil, down
			}
			return nil, nil
		}),
		Raise:  func(_ context.Context, in Input) error { raised = append(raised, in); return nil },
		Logger: quietChainLogger(),
	}
	// A chain whose partitions cannot be listed is counted once.
	v.Checks[1].Partitions = func(context.Context) ([]string, error) { return nil, down }
	got, err := v.Pass(context.Background())
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if got.Errors != 2 || got.Broken != 0 || got.Raised != 0 || got.Checked != 3 {
		t.Fatalf("pass: %s, want 2 errors, 3 checked, no break", got)
	}
	if len(raised) != 0 {
		t.Fatalf("a database error raised %d signals", len(raised))
	}
	// A context that ends stops the pass with its error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v.Checks = fakeChecks(func(string, string, bool) (*ChainFault, error) { return nil, ctx.Err() })
	if _, err := v.Pass(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pass on an ended context: %v", err)
	}
}

// A break raises one platform.chain_broken per chain and partition per
// pass: the platform partition, the labels chain, partition, sequence,
// epoch and reason, no row content, and a new event id each pass.
func TestABreakRaisesOneSignalPerChainAndPartitionPerPass(t *testing.T) {
	var raised []Input
	clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	v := &ChainVerifier{
		Checks: fakeChecks(func(chain, partition string, _ bool) (*ChainFault, error) {
			switch {
			case chain == ChainSignalLedger && partition == "40":
				return &ChainFault{Epoch: 3, Sequence: 17, Reason: ReasonChainVerifyFailed}, nil
			case chain == ChainAuditTrail:
				return &ChainFault{Sequence: 5, Reason: ReasonChainRowMissing}, nil
			}
			return nil, nil
		}),
		Raise:  func(_ context.Context, in Input) error { raised = append(raised, in); return nil },
		Now:    func() time.Time { clock = clock.Add(15 * time.Minute); return clock },
		Logger: quietChainLogger(),
	}
	for range 2 {
		got, err := v.Pass(context.Background())
		if err != nil || got.Broken != 2 || got.Raised != 2 || got.Errors != 0 {
			t.Fatalf("pass: %s, %v", got, err)
		}
	}
	if len(raised) != 4 {
		t.Fatalf("raised %d signals over two passes, want 4", len(raised))
	}
	ledger := raised[0]
	if ledger.Type != TypeChainBroken || ledger.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || ledger.Disposition != DispositionObserved {
		t.Fatalf("signal %+v", ledger)
	}
	want := []string{"chain:signal_ledger", "reason:verify_failed", "partition:40", "sequence:17", "epoch:3"}
	if !slices.Equal(ledger.Labels, want) {
		t.Fatalf("labels %v, want %v", ledger.Labels, want)
	}
	trail := raised[1]
	if want := []string{"chain:audit_trail", "reason:row_missing", "partition:0", "sequence:5"}; !slices.Equal(trail.Labels, want) {
		t.Fatalf("labels %v, want %v", trail.Labels, want)
	}
	if raised[0].EventID == raised[2].EventID || raised[1].EventID == raised[3].EventID {
		t.Fatal("two passes raised the same event id: the counter would stop counting")
	}
	if raised[0].EventID != VerifiedChainBreakEventID(ChainSignalLedger, "40",
		ChainFault{Epoch: 3, Sequence: 17, Reason: ReasonChainVerifyFailed}, raised[0].Time) {
		t.Fatal("the event id is not derived from the pass and the position")
	}
	for _, in := range raised {
		if in.Provenance != nil || in.Evidence != nil || in.Target != nil || in.Locator != nil || !in.TargetUserID.IsZero() {
			t.Fatalf("a chain break carries more than labels: %+v", in)
		}
	}
	// A signal that cannot be stored is counted as an error.
	v.Raise = func(context.Context, Input) error { return errors.New("ingest refused") }
	got, err := v.Pass(context.Background())
	if err != nil || got.Broken != 2 || got.Raised != 0 || got.Errors != 2 {
		t.Fatalf("pass with ingest refusing: %s, %v", got, err)
	}
}

// Each partition is checked in full in its own slice and by its newest rows
// in every other.
func TestAPassChecksItsSliceInFull(t *testing.T) {
	at := time.Date(2026, 12, 9, 13, 30, 0, 0, time.UTC)
	fullSeen := map[string]bool{}
	v := &ChainVerifier{
		Checks: fakeChecks(func(chain, partition string, full bool) (*ChainFault, error) {
			if full != InChainSlice(chain, partition, 13) {
				t.Errorf("%s/%s checked with full=%v at 13:30 UTC", chain, partition, full)
			}
			if full {
				fullSeen[chain+"/"+partition] = true
			}
			return nil, nil
		}),
		Now:    func() time.Time { return at },
		Logger: quietChainLogger(),
	}
	got, err := v.Pass(context.Background())
	if err != nil || got.Full != len(fullSeen) {
		t.Fatalf("pass: %s, %v (full %v)", got, err, fullSeen)
	}
}

// The verifiers' break texts map to the fixed reason codes.
func TestFaultReasonIsAFixedCode(t *testing.T) {
	for text, want := range map[string]string{
		"row missing: the row before from is not stored": ReasonChainRowMissing,
		"hash does not match":                            ReasonChainVerifyFailed,
		"severity does not match":                        ReasonChainVerifyFailed,
	} {
		if got := faultReason(text); got != want {
			t.Errorf("faultReason(%q) = %q, want %q", text, got, want)
		}
	}
	if strings.Contains(faultReason("hash does not match: secret"), "secret") {
		t.Fatal("the reason carries the verifier's text")
	}
}

// platform.chain_broken coalesces per hour: a broken chain adds one ledger
// row per hour while the counter sees every pass.
func TestTheChainBrokenWindowIsAnHour(t *testing.T) {
	window, key, err := Builtin().WindowFor(TypeChainBroken)
	if err != nil || window != time.Hour || key != KeyDedup {
		t.Fatalf("WindowFor(%s) = %s %s %v, want 1h dedup_key", TypeChainBroken, window, key, err)
	}
}

// The dedup key of platform.chain_broken holds the break's position: the
// chain (or the export stream), the partition, the epoch, the first broken
// sequence and the reason, so its one-hour window folds only repeats of the
// same break; every other type keeps the key it always had.
func TestTheChainBrokenDedupKeyHoldsTheChainAndThePartition(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	pass := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	key := func(chain, partition string, sequence int64, at time.Time) string {
		t.Helper()
		in := DeriveVerifiedChainBreak(chain, partition, ChainFault{Sequence: sequence, Reason: ReasonChainVerifyFailed}, at)
		k, err := DedupKey(testKeys(), DedupFields{Type: in.Type, Disposition: in.Disposition, Labels: ing.dedupLabels(in)})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	ledger := key(ChainSignalLedger, "9", 3, pass)
	if trail := key(ChainAuditTrail, "9", 3, pass); trail == ledger {
		t.Fatal("two chains share one dedup key: their breaks would fold into one ledger row")
	}
	if other := key(ChainSignalLedger, "12", 3, pass); other == ledger {
		t.Fatal("two partitions share one dedup key")
	}
	// The same break on the next pass is a repeat.
	if again := key(ChainSignalLedger, "9", 3, pass.Add(15*time.Minute)); again != ledger {
		t.Fatal("a repeat of the same break has another dedup key")
	}
	// A break found at another row is another break.
	if later := key(ChainSignalLedger, "9", 4, pass.Add(15*time.Minute)); later == ledger {
		t.Fatal("two breaks at different rows share one dedup key")
	}
	// The export relay's break keys on its position in the stream.
	relay := DeriveChainBreak(ChainBreak{Stream: "security_signal", Partition: "9", Sequence: 3, Reason: ReasonChainLinkMismatch})
	if got := ing.dedupLabels(relay); !slices.Equal(got, []string{"partition:9", "reason:" + ReasonChainLinkMismatch, "sequence:3", "stream:security_signal"}) {
		t.Fatalf("relay dedup labels %v", got)
	}
	// A type without dedup labels: none, so its key is unchanged.
	if got := ing.dedupLabels(Input{Type: "platform.sink_changed", Labels: []string{"partition:9"}}); got != nil {
		t.Fatalf("platform.sink_changed dedup labels %v", got)
	}
	plain := DedupFields{Type: "platform.sink_changed", Disposition: DispositionObserved}
	if got := plain.values(); len(got) != 9 {
		t.Fatalf("a type without dedup labels has %d key fields, want the 9 of decision 1", len(got))
	}
}

// The registry refuses dedup labels that are not label prefixes, or on a
// type whose window is not keyed by the dedup key.
func TestDedupLabelsAreValidated(t *testing.T) {
	base := one("platform.fixture_dedup", "Fixture", SeverityHigh, observed)
	for name, mutate := range map[string]func(*Type){
		"no colon":      func(t *Type) { t.DedupLabels = []string{"chain"} },
		"two colons":    func(t *Type) { t.DedupLabels = []string{"chain::"} },
		"twice":         func(t *Type) { t.DedupLabels = []string{"chain:", "chain:"} },
		"subject key":   func(t *Type) { t.DedupLabels = []string{"chain:"}; t.Key = KeySubject },
		"no coalescing": func(t *Type) { t.DedupLabels = []string{"chain:"}; t.NoCoalesce = true },
	} {
		typ := base
		mutate(&typ)
		if err := NewRegistry().Register(typ); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	ok := base
	ok.DedupLabels = []string{"chain:", "partition:"}
	if err := NewRegistry().Register(ok); err != nil {
		t.Fatalf("valid dedup labels refused: %v", err)
	}
}
