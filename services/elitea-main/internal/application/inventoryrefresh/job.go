package inventoryrefresh

import (
	"context"
	"errors"

	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
)

// Job is the handler the platform scheduler registers: one pass a minute.
// The mode is durable admission: what the pass decided is in the shared
// table, and a pass that stopped early is not a failure, because the sources
// it did not reach stay due.
type Job struct{ service *Service }

// NewJob wraps the service.
func NewJob(service *Service) (*Job, error) {
	if service == nil {
		return nil, errors.New("inventory refresh: a service is required for the job")
	}
	return &Job{service: service}, nil
}

// Name reports the registered job id.
func (*Job) Name() string { return JobID }

// Execute runs one pass for an occurrence of this registration.
func (job *Job) Execute(ctx context.Context, occurrence schedulingapp.Occurrence) (schedulingapp.Outcome, error) {
	if job == nil || job.service == nil || ctx == nil || occurrence.InvocationID == "" ||
		occurrence.JobID != JobID || occurrence.ScheduleRevision != JobRevision ||
		occurrence.DueAt.IsZero() || occurrence.LeaseEpoch <= 0 || occurrence.ClaimFence == "" {
		return "", errors.New("inventory refresh: invalid scheduled occurrence")
	}
	if _, err := job.service.Pass(ctx); err != nil && ctx.Err() == nil {
		return "", err
	}
	return schedulingapp.OutcomeDurablyAdmitted, nil
}

var _ schedulingapp.Handler = (*Job)(nil)
