package localturn

// The device signal hook of a desktop local turn commit (ADR-0058 §3,
// decision 3, story E9.8b #2700). A desktop that refuses a secure field,
// denies an app, refuses a scheme or a host, or refuses a local tool call
// has produced a security fact that Main sees only in the commit's step
// records. The commit's store (internal/infra/db/repos) is reachable from
// the internal listeners and must not import the signal package, so the
// composition root installs the signal producer here and the store runs it
// in the commit's transaction, after the step records.
//
// The hook is best-effort by contract: it runs under a savepoint of the
// commit's transaction, and an error or a panic rolls back to that savepoint
// and is dropped (the producer counts its own failures), so the turn commits
// whatever the hook does. With no hook installed nothing runs.
//
// A commit below the signal contract (no `signal_contract`: a desktop from
// before) is never handed to the hook: it moves
// elitea_local_turn_signals_skipped_total{reason="old_contract"} once.
//
// A DeviceStep holds the tool name, the toolkit kind, the outcome kind and
// the app's bundle id only: never typed text, a window title, an element
// name or role, a URL host or path, or a screenshot field.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The toolkit kinds of a step record (the run step's toolkit id).
const (
	DeviceToolkitComputer = "computer"
	DeviceToolkitBrowser  = "browser"
	DeviceToolkitLocal    = "local"
)

// The step record keys a device step is read from (the repos package keeps
// the same keys; a test holds them equal).
const (
	DeviceComputerStepKey = "computer_step"
	DeviceBrowserStepKey  = "browser_step"
	DeviceLocalStepKey    = "local_step"
)

// SignalsSkippedOldContract is the only reason of the skipped counter: a
// commit with no signal contract (a desktop from before).
const SignalsSkippedOldContract = "old_contract"

// DeviceStep is one tool step of a commit as a device signal reads it.
type DeviceStep struct {
	// StepKey is the tool call's key in the commit (its run id): with the
	// execution id and the signal type it makes the signal's event id.
	StepKey string
	// Toolkit is one of DeviceToolkit*.
	Toolkit string
	// Tool is the tool name the step record (or the tool call) names.
	Tool string
	// OutcomeKind is the record's `outcome_kind`, one of the closed
	// enumeration, or "" when the record has none.
	OutcomeKind string
	// BundleID is the app's bundle id of a computer step, as the desktop
	// sent it; the producer keeps it only when it has the bundle id shape.
	BundleID string
}

// DeviceCommit is one committed local turn as the device signal hook sees
// it.
type DeviceCommit struct {
	ProjectID   objectids.ProjectID
	ActorUserID objectids.UserID
	ExecutionID string
	// SignalContract is the commit's signal contract (at least
	// SignalContractOutcomeKinds: a commit below it never reaches the hook).
	SignalContract int64
	// Steps are the commit's tool steps that carry a step record, in tool
	// call order.
	Steps []DeviceStep
	// At is when Main committed the turn.
	At time.Time
}

// DeviceSignalHook sees one commit in a savepoint of the commit's
// transaction. Its error is dropped (after the savepoint is rolled back).
type DeviceSignalHook func(ctx context.Context, tx pgx.Tx, commit DeviceCommit) error

var deviceSignalHook atomic.Pointer[DeviceSignalHook]

// InstallDeviceSignalHook makes hook the process's device signal hook and
// returns the function that puts the previous one back. nil removes it.
// cmd/elitea-main installs it once at start-up; tests use t.Cleanup and do
// not run in parallel with another test that installs one.
func InstallDeviceSignalHook(hook DeviceSignalHook) (uninstall func()) {
	var next *DeviceSignalHook
	if hook != nil {
		next = &hook
	}
	previous := deviceSignalHook.Swap(next)
	return func() { deviceSignalHook.Store(previous) }
}

// signalsSkipped counts the commits that yielded no device signal because
// of their contract. The OTel counter is what operators read; the atomic is
// for tests.
var (
	signalsSkipped        atomic.Int64
	signalsSkippedCounter metric.Int64Counter
)

func init() {
	signalsSkippedCounter, _ = otel.Meter("elitea-main").Int64Counter("elitea.local_turn.signals.skipped",
		metric.WithDescription("Desktop local turn commits that yielded no device signal and no "+
			"tool.approval_rejected, by reason (old_contract: a desktop from before the signal contract)."))
}

// SignalsSkipped answers how many commits this process skipped.
func SignalsSkipped() int64 { return signalsSkipped.Load() }

// CountSignalsSkipped counts one commit skipped for its contract. The
// caller counts once the commit's transaction committed (RunDeviceSignalHook
// says whether to), so a commit that rolls back and is retried counts once.
func CountSignalsSkipped(ctx context.Context) {
	signalsSkipped.Add(1)
	if signalsSkippedCounter != nil {
		signalsSkippedCounter.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", SignalsSkippedOldContract)))
	}
}

// errDeviceSignalHookPanicked marks a panic of the hook.
var errDeviceSignalHookPanicked = errors.New("device signal hook panicked")

// RunDeviceSignalHook hands commit to the installed hook under a savepoint
// of tx, once per first commit (a replayed commit never calls it). A commit
// below the signal contract is not handed over: skipped is then true, and
// the caller calls CountSignalsSkipped after tx commits. With no hook
// installed (a process without the security signal ingester) nothing is
// skipped or counted. It never fails: an error, a panic or a failure of the
// savepoint leaves tx as it was before the call.
func RunDeviceSignalHook(ctx context.Context, tx pgx.Tx, commit DeviceCommit) (skipped bool) {
	hook := deviceSignalHook.Load()
	if hook == nil || tx == nil {
		return false
	}
	if commit.SignalContract < SignalContractOutcomeKinds {
		return true
	}
	if len(commit.Steps) == 0 {
		return false
	}
	if commit.At.IsZero() {
		commit.At = time.Now()
	}
	if err := runDeviceSignalHook(ctx, tx, commit, *hook); err != nil {
		slog.ErrorContext(ctx, "device signal hook failed; the commit is unaffected",
			"execution_id", commit.ExecutionID, "error", err)
	}
	return false
}

func runDeviceSignalHook(ctx context.Context, tx pgx.Tx, commit DeviceCommit, hook DeviceSignalHook) (err error) {
	defer func() {
		if p := recover(); p != nil {
			// pgx.BeginFunc rolled the savepoint back before the panic
			// reached here.
			err = fmt.Errorf("%w: %v", errDeviceSignalHookPanicked, p)
		}
	}()
	var hooked error
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		hooked = hook(ctx, savepoint, commit)
		return hooked
	})
	if err != nil && hooked != nil && errors.Is(err, hooked) {
		// The hook counted and logged its own error.
		return nil
	}
	return err
}

// deviceStepKinds maps a step record key to its toolkit kind, in the order
// the store reads a tool call's record.
var deviceStepKinds = []struct{ key, toolkit string }{
	{DeviceComputerStepKey, DeviceToolkitComputer},
	{DeviceBrowserStepKey, DeviceToolkitBrowser},
	{DeviceLocalStepKey, DeviceToolkitLocal},
}

// DeviceStepOf reads the device step of one committed tool call: entry is
// the call's decoded object, key its run id. It reads the record's `tool`
// (else the call's `tool_name`), `outcome_kind` and, for a computer step,
// `bundle_id`, and nothing else: no other field of the record or the call
// is looked at. False for a call with no step record object.
func DeviceStepOf(key string, entry map[string]any) (DeviceStep, bool) {
	for _, kind := range deviceStepKinds {
		raw, present := entry[kind.key]
		if !present || raw == nil {
			continue
		}
		record, ok := raw.(map[string]any)
		if !ok {
			return DeviceStep{}, false
		}
		step := DeviceStep{StepKey: key, Toolkit: kind.toolkit}
		step.Tool, _ = record["tool"].(string)
		if step.Tool == "" {
			step.Tool, _ = entry["tool_name"].(string)
		}
		step.OutcomeKind, _ = record["outcome_kind"].(string)
		if kind.toolkit == DeviceToolkitComputer {
			step.BundleID, _ = record["bundle_id"].(string)
		}
		return step, true
	}
	return DeviceStep{}, false
}
