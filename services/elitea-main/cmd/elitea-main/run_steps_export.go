package main

import (
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
)

// runStepsExport is the run_steps export as the step retention pass reads it:
// the sinks whose cursors hold a run, and the grace after which the run goes
// though a sink has not received it. The project delete keeps the content of such
// a run the same way.
type runStepsExport struct {
	sinks []string
	grace time.Duration
}

func runStepsExportOf(lookup func(string) (string, bool)) (runStepsExport, error) {
	// The boot validated this configuration already, the allowlist with the
	// deployment HMAC key, which this reader does not hold.
	config, err := auditexport.ConfigFromEnvWith(lookup, auditexport.ConfigOptions{SkipAllowedTargets: true})
	if err != nil {
		return runStepsExport{}, err
	}
	return runStepsExport{sinks: config.RunStepsSinks(), grace: config.ExpiryGrace}, nil
}
