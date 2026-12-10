package run

// The clone destination refusal signal (ADR-0058 section 3, story E3.5c,
// issue 2375).
//
// CheckEgress refuses a clone destination the Git-host allowlist does not
// permit (an empty allowlist refuses every one). Each refusal is also one
// egress.host_refused (disposition blocked) offered to the host's refusal
// reporter (spi.RefusalAware: the server hands the runner the reporter of
// the listener's refusals, securitysignalclient.Aggregator over the report
// client on the callback hop to Main):
//
//   - the labels refusalsignal.CloneRefusalLabels builds (shared with the
//     no-content journey in elitea-main): the reason, the engine, the Git
//     host when it is a plain host, the run when the verified identity names
//     one;
//   - the invocation's project when it is a positive number (the verified
//     identity, or llm_settings.organization on a host with no identity
//     secret, TrustedProject), else none: the platform partition;
//   - the person of the verified identity when it is a positive number.
//
// Never the repository URL, its path, userinfo or token, and never the
// allowlist entries. The reporter never blocks (the aggregator folds equal
// signals of one second and only queues), so the refusal answers exactly
// as it did without it, as fast.
//
// The clone destination is the only Git host the runner checks: the
// engine's callbacks go to Main over the callback grant, which the
// allowlist does not decide (artifactsource.go).

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

const (
	cloneRefusalType        = "egress.host_refused"
	cloneRefusalDisposition = "blocked"
)

// AttachRefusalReporter implements spi.RefusalAware.
func (r *Runner) AttachRefusalReporter(reporter spi.RefusalReporter) { r.refusals = reporter }

// CheckEgressReporting is CheckEgress that also reports a refusal to
// reporter (nil reports nothing). The error and the host are CheckEgress's.
func CheckEgressReporting(policy spi.EgressPolicy, params map[string]any, reporter spi.RefusalReporter, identity spi.Identity, project string) (string, error) {
	host, err := CheckEgress(policy, params)
	if err != nil && reporter != nil {
		reporter.Offer(cloneRefusalSignal(host, identity, project))
	}
	return host, err
}

// cloneRefusalSignal is the report of one refused clone destination.
func cloneRefusalSignal(host string, identity spi.Identity, project string) securitysignalclient.Signal {
	return securitysignalclient.Signal{
		Type: cloneRefusalType, Disposition: cloneRefusalDisposition,
		ProjectID:   positiveID(project),
		ActorUserID: positiveID(identity.UserID),
		Labels: refusalsignal.CloneRefusalLabels(refusalsignal.CloneRefusal{
			Engine: EngineLabel, Host: host, ExecutionID: identity.ExecutionID,
		}),
	}
}

// positiveID is id as a positive number, else 0.
func positiveID(id string) int64 {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
