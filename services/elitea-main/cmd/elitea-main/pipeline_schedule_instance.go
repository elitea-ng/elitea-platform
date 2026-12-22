package main

import (
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
)

// pipelineScheduleInstanceID gives the pipeline schedule and heartbeat runners
// a replica name that the scheduler will accept.
//
// The configured value is empty when index scheduling is off
// (internal/runtimecomposition/config.go refuses the variable then), and an
// empty name makes schedulingapp.NewRunner refuse, which once stopped
// elitea-main at boot in every stack. The features are unrelated: unattended
// pipelines must run on a deployment that indexes nothing on a schedule.
func pipelineScheduleInstanceID(configured string) string {
	return schedulingapp.InstanceID(configured)
}
