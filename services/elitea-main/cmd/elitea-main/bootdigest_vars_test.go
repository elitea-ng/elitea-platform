package main

// The start-up digest covers the variables that change what leaves, and no
// export tuning value (ADR-0058 E0.15b, issue 2641).

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

func TestBootDigestVariablesLeaveOutExportTuning(t *testing.T) {
	names := map[string]bool{}
	for _, v := range bootDigestVariables() {
		names[v.Name] = true
	}
	for _, tuning := range []string{auditexport.EnvBatchSize, auditexport.EnvInterval, auditexport.EnvMaxPermanent,
		auditexport.EnvMetricsAddr, auditexport.EnvExpiryGrace} {
		if names[tuning] {
			t.Errorf("%s is a tuning value and must not raise a floor signal", tuning)
		}
	}
	for _, leaves := range []string{auditexport.EnvOTLPEndpoint, auditexport.EnvWebhookURL, auditexport.EnvWebhookKeysFile,
		auditexport.EnvEgressAllowlist, auditexport.EnvSignalsEnabled, auditexport.EnvSecuritySignals} {
		if !names[leaves] {
			t.Errorf("%s changes what leaves and must be covered", leaves)
		}
	}
	// Every export variable is either covered or a listed tuning value, so a
	// new variable is classified on purpose.
	tuning := map[string]bool{auditexport.EnvBatchSize: true, auditexport.EnvInterval: true, auditexport.EnvMaxPermanent: true,
		auditexport.EnvMetricsAddr: true, auditexport.EnvExpiryGrace: true}
	for _, name := range auditexport.EnvNames {
		if !names[name] && !tuning[name] {
			t.Errorf("%s is neither covered by the start-up digest nor a listed tuning value", name)
		}
	}
}
