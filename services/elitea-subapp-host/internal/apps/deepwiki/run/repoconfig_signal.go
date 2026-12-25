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
//   - the project of the VERIFIED identity when it is a positive number,
//     else none (the platform partition). Not TrustedProject's fallback to
//     llm_settings.organization on a host with no identity secret: that
//     value is only as trustworthy as the hop, and a signal must not land
//     in a partition the caller chose;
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
	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
func CheckEgressReporting(policy spi.EgressPolicy, params map[string]any, reporter spi.RefusalReporter, identity spi.Identity) (string, error) {
	host, err := CheckEgress(policy, params)
	if err != nil && reporter != nil {
		reporter.Offer(cloneRefusalSignal(host, identity))
	}
	return host, err
}

// cloneRefusalSignal is the report of one refused clone destination.
func cloneRefusalSignal(host string, identity spi.Identity) securitysignalclient.Signal {
	return securitysignalclient.Signal{
		Type: cloneRefusalType, Disposition: cloneRefusalDisposition,
		ProjectID:   signalProject(identity.ProjectID),
		ActorUserID: signalUser(identity.UserID),
		Labels: refusalsignal.CloneRefusalLabels(refusalsignal.CloneRefusal{
			Engine: EngineLabel, Host: host, ExecutionID: identity.ExecutionID,
		}),
	}
}

// signalUser is the person a report names: the GUID text of the user, the
// zero value for none. A report only describes a refusal and decides nothing,
// so text that is not a GUID names no person.
func signalUser(id string) objectids.UserID {
	user, err := objectids.ParseUserID(id)
	if err != nil {
		return objectids.UserID{}
	}
	return user
}

// signalProject is the project of a signal: the identity's GUID, or the zero
// value (the platform partition) when it names none.
func signalProject(id string) objectids.ProjectID {
	project, err := objectids.ParseProjectID(id)
	if err != nil || !project.Valid() {
		return objectids.ProjectID{}
	}
	return project
}
