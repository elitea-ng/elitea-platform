package repos

// The facts the runtime safety signal producer (internal/securitysignal,
// which cannot import this package) reads from the audit events and the
// suspension rows are this package's and the safety package's own values.

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestRuntimeSafetySignalFactsMatchTheirSources(t *testing.T) {
	for name, pair := range map[string][2]string{
		"rejected approval action": {"agent.approval." + ApprovalOutcomeRejected, securitysignal.ApprovalRejectedAction},
		"breaker trip action":      {ActionBreakerTripped, securitysignal.BreakerTrippedAction},
		"desktop approval path":    {approvalPathDesktop, securitysignal.ApprovalPathDesktop},
		"signal contract reason":   {approvalSignalContractReason, securitysignal.ApprovalSignalContractReason},
		"computer step key":        {LocalTurnStepRecordKey, localturn.DeviceComputerStepKey},
		"browser step key":         {LocalTurnBrowserStepKey, localturn.DeviceBrowserStepKey},
		"local step key":           {LocalTurnLocalStepKey, localturn.DeviceLocalStepKey},
		"tool streak rule":         {string(breaker.RuleToolFailureStreak), securitysignal.BreakerRuleToolStreak},
		"manual source":            {string(safety.SourceManual), securitysignal.SuspensionSourceManual},
		"breaker source":           {string(safety.SourceBreaker), securitysignal.SuspensionSourceBreaker},
		"certification source":     {string(safety.SourceCertification), securitysignal.SuspensionSourceCertification},
		"self-test source":         {string(safety.SourceSelfTest), securitysignal.SuspensionSourceSelfTest},
		"dismissal source":         {string(safety.SourceDismissal), securitysignal.SuspensionSourceDismissal},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: %q here, %q in the producer", name, pair[0], pair[1])
		}
	}
}
