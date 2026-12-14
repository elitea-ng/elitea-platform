package rules

// Three rules of the ADR-0058 decision 5 rule table (story E5.13b, issue
// 2674) on the counters of E1.14a (#2355). Each groups by something that is
// never a person, counts distinct members of raw signals before coalescing,
// and can be tuned or switched off (Overrides, E5.13a #2415), never removed.
//
// derived.egress_probe: egress.host_refused of one run on 10 distinct
// refused hosts in 1 hour. The key is the run (ByRun); the member the
// refused destination (provenance.url_host, the host and port the proxy or
// the gateway refused). The same host refused many times is one member, so
// a run that retries one blocked call never fires. A refusal with no run
// (the proxy could not verify a run token) is in the platform partition and
// counts nowhere here. The ADR gives no window: this story decides 1 hour.
//
// derived.guardrail_fail_open: content.guardrail_unavailable with the
// disposition error_open (a detector failed and the request went on
// uninspected) of one detector in 5 distinct one-minute buckets inside 5
// minutes: a detector failing in each of 5 consecutive minutes. The key is
// the detector (ByDetector: the declared class and the detector type); the
// member the UTC minute the failure happened in. A fail-closed failure
// (error_closed) refused the request and is not counted.
//
// derived.secret_exposure: content.secret found on the OUTPUT stage (the
// gateway's label stage:output) in 3 distinct runs of one agent in 1 hour.
// The key is the agent (the application target, ByTarget); the member the
// run. The confidence floor is the default (medium): a credential the
// secrets detector validated (vendor prefix and checksum) is high and
// counts; an unvalidated pattern is low and does not. This story does not
// widen the floor.
//
// All three are high severity (the registry, taxonomy 1.14.0) and notify
// through the default route; none is notify-only.

import (
	"slices"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the three rules.
const (
	EgressProbeThreshold       = 10
	EgressProbeWindow          = time.Hour
	GuardrailFailOpenThreshold = 5
	GuardrailFailOpenWindow    = 5 * time.Minute
	SecretExposureThreshold    = 3
	SecretExposureWindow       = time.Hour
)

// outputStageLabel is the gateway's label of a verdict on the model output
// (gateway_wire.go: the stage becomes the label "stage:<stage>").
const outputStageLabel = "stage:output"

// EgressProbe is the rule as registered on Default.
func EgressProbe() Rule {
	return Rule{
		ID:            securitysignal.TypeEgressProbe,
		GroupBy:       GroupByRun,
		Title:         "One run refused on many distinct outbound hosts",
		Types:         []string{securitysignal.TypeEgressHostRefused},
		Groups:        egressProbeGroups,
		Member:        memberRefusedHost,
		Threshold:     EgressProbeThreshold,
		Window:        EgressProbeWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func egressProbeGroups(e securitysignal.Entry) []Group {
	run, ok := ByRun(e)
	if !ok {
		return nil
	}
	return []Group{{Key: run}}
}

// memberRefusedHost is the refused destination of an egress refusal; never
// from claimed provenance.
func memberRefusedHost(e securitysignal.Entry) (string, bool) {
	p := e.Signal.Provenance
	if p == nil || claimed(p) || p.URLHost == "" {
		return "", false
	}
	return p.URLHost, true
}

// GuardrailFailOpen is the rule as registered on Default.
func GuardrailFailOpen() Rule {
	return Rule{
		ID:            securitysignal.TypeGuardrailFailOpen,
		GroupBy:       GroupByDetector,
		Title:         "One guardrail detector failing open minute after minute",
		Types:         []string{securitysignal.TypeGuardrailUnavailable},
		Groups:        guardrailFailOpenGroups,
		Member:        memberMinute,
		Threshold:     GuardrailFailOpenThreshold,
		Window:        GuardrailFailOpenWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func guardrailFailOpenGroups(e securitysignal.Entry) []Group {
	if e.Signal.Disposition != securitysignal.DispositionErrorOpen {
		return nil
	}
	detector, ok := ByDetector(e)
	if !ok {
		return nil
	}
	return []Group{{Key: detector}}
}

// memberMinute is the UTC minute the signal happened in.
func memberMinute(e securitysignal.Entry) (string, bool) {
	if e.Time.IsZero() {
		return "", false
	}
	return e.Time.UTC().Truncate(time.Minute).Format("2006-01-02T15:04Z"), true
}

// SecretExposure is the rule as registered on Default.
func SecretExposure() Rule {
	return Rule{
		ID:            securitysignal.TypeSecretExposure,
		GroupBy:       GroupByAgent,
		Title:         "A credential in the output of several runs of one agent",
		Types:         []string{securitysignal.TypeContentSecret},
		Groups:        secretExposureGroups,
		Member:        MemberRun,
		Threshold:     SecretExposureThreshold,
		Window:        SecretExposureWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func secretExposureGroups(e securitysignal.Entry) []Group {
	if !slices.Contains(e.Signal.Labels, outputStageLabel) {
		return nil
	}
	t := e.Target
	if t == nil || t.Type != "application" {
		return nil
	}
	agent, ok := ByTarget(e)
	if !ok {
		return nil
	}
	return []Group{{Key: agent}}
}

func init() {
	for _, r := range []Rule{EgressProbe(), GuardrailFailOpen(), SecretExposure()} {
		if err := Register(r); err != nil {
			panic(err)
		}
	}
}
