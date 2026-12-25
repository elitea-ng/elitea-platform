package securitysignal

// The device signals of a desktop local turn commit (ADR-0058 §3,
// decision 3, story E9.8b #2700).
//
// A desktop at the signal contract (client contract 1.79, `signal_contract`
// 1) reports what each computer, browser and refused local tool step ended
// in (`outcome_kind`). Main derives, in the commit's transaction and after
// the step records, one signal per refused step:
//
//   - refused_secure_field on a computer or browser step:
//     device.secure_field_refused (medium);
//   - refused_policy, refused_scheme or refused_egress:
//     device.computer_use_denied on a computer step,
//     device.browser_action_rejected on a browser step,
//     device.local_tool_rejected on a local step (any of the refused kinds,
//     a secure field included: a local tool has no field of its own).
//
// ok, failed, declined (the person's answer to a hand-over) and rejected
// (the person's or a rule's answer to an approval, which is
// tool.approval_rejected from the approval ledger) give no device signal.
//
// Every signal has origin client whatever the desktop claims (Main reads
// only its own enumerated record of a client's report), the committing
// person as actor (role subject), disposition blocked, the run, and the
// labels tool, toolkit and outcome_kind, plus bundle when the computer
// step's bundle id has the bundle id shape (BundleID). The event id is
// derived from the execution id, the step key and the type, so a second
// pass over the same commit stores one row. A commit holds at most
// localturn.MaxToolCalls steps, so the signals of one turn have a ceiling,
// and a turn that never commits sends nothing.
//
// Never typed text, a window title, an element name or role, a URL host or
// path, or a screenshot field: the hook's DeviceStep does not carry them.

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
)

// The device signal types this file derives (the registry holds them since
// taxonomy 1.0.0; device.csp_violation is E9.9a's).
const (
	TypeDeviceComputerUseDenied     = "device.computer_use_denied"
	TypeDeviceSecureFieldRefused    = "device.secure_field_refused"
	TypeDeviceBrowserActionRejected = "device.browser_action_rejected"
	TypeDeviceLocalToolRejected     = "device.local_tool_rejected"
)

// Labels of the device signals (LabelTool and LabelToolkit are shared).
const (
	// LabelOutcomeKind is the step record's outcome kind.
	LabelOutcomeKind = "outcome_kind:"
	// LabelBundle is the app's bundle id of a computer step.
	LabelBundle = "bundle:"
)

// The outcome kinds a device signal reads (the closed enumeration of the
// step records, client contract 1.79).
const (
	outcomeRefusedSecureField = "refused_secure_field"
	outcomeRefusedPolicy      = "refused_policy"
	outcomeRefusedScheme      = "refused_scheme"
	outcomeRefusedEgress      = "refused_egress"
)

// deviceSignalNamespace makes a device signal's event id from the commit's
// execution, the step key and the type (UUIDv5).
var deviceSignalNamespace = uuid.MustParse("9d2b6e41-7a3c-5f08-b1e4-2700c8a5d913")

func deviceEventID(executionID, stepKey, signalType string) string {
	return uuid.NewSHA1(deviceSignalNamespace, []byte(executionID+"\x00"+stepKey+"\x00"+signalType)).String()
}

// DeviceSignalType answers the device signal type of a step's toolkit kind
// and outcome kind, and false when the step gives none.
func DeviceSignalType(toolkit, outcomeKind string) (string, bool) {
	refused := outcomeKind == outcomeRefusedPolicy || outcomeKind == outcomeRefusedScheme ||
		outcomeKind == outcomeRefusedEgress
	switch toolkit {
	case localturn.DeviceToolkitComputer:
		if outcomeKind == outcomeRefusedSecureField {
			return TypeDeviceSecureFieldRefused, true
		}
		if refused {
			return TypeDeviceComputerUseDenied, true
		}
	case localturn.DeviceToolkitBrowser:
		if outcomeKind == outcomeRefusedSecureField {
			return TypeDeviceSecureFieldRefused, true
		}
		if refused {
			return TypeDeviceBrowserActionRejected, true
		}
	case localturn.DeviceToolkitLocal:
		if refused || outcomeKind == outcomeRefusedSecureField {
			return TypeDeviceLocalToolRejected, true
		}
	}
	return "", false
}

// DeriveDeviceSignals answers the device signals of one commit at the
// signal contract: one per refused step, in step order. None for a commit
// below the contract, with no person, no project or no run.
func DeriveDeviceSignals(commit localturn.DeviceCommit) []Input {
	if commit.SignalContract < localturn.SignalContractOutcomeKinds || !commit.ProjectID.Valid() ||
		!commit.ActorUserID.Valid() || commit.ExecutionID == "" {
		return nil
	}
	at := eventTime(commit.At)
	var out []Input
	for _, step := range commit.Steps {
		signalType, ok := DeviceSignalType(step.Toolkit, step.OutcomeKind)
		if !ok || step.StepKey == "" {
			continue
		}
		labels := []string{LabelTool + step.Tool, LabelToolkit + step.Toolkit, LabelOutcomeKind + step.OutcomeKind}
		if id, ok := BundleID(step.BundleID); ok && step.Toolkit == localturn.DeviceToolkitComputer {
			labels = append(labels, LabelBundle+id)
		}
		out = append(out, Input{
			EventID:     deviceEventID(commit.ExecutionID, step.StepKey, signalType),
			Time:        at,
			ProjectID:   commit.ProjectID,
			Actor:       InputActor{Type: "user", UserID: commit.ActorUserID, Role: "subject"},
			ExecutionID: commit.ExecutionID,
			Type:        signalType,
			Disposition: DispositionBlocked,
			Labels:      grammarLabels(labels),
			Origin:      OriginClient,
		})
	}
	return out
}

// DeviceSignals is the device signal hook (localturn.InstallDeviceSignalHook)
// that ingests the device signals of a commit through ingester in the
// commit's transaction. A refused signal (ErrRejected: nothing of it is
// written and the transaction stays usable) is counted by ingest, logged and
// dropped alone, so the commit's other signals are still stored. A database
// failure is counted here and returned: the hook runner rolls its savepoint
// back and the turn still commits.
func DeviceSignals(ingester *Ingester) localturn.DeviceSignalHook {
	if ingester == nil {
		return nil
	}
	return func(ctx context.Context, tx pgx.Tx, commit localturn.DeviceCommit) error {
		for _, in := range DeriveDeviceSignals(commit) {
			_, err := ingester.Ingest(ctx, tx, in)
			if err == nil {
				continue
			}
			ingester.logDropped(ctx, in, "local_turn_commit", err)
			if errors.Is(err, ErrRejected) {
				continue
			}
			ingester.countDerivedFailure(err)
			return err
		}
		return nil
	}
}
