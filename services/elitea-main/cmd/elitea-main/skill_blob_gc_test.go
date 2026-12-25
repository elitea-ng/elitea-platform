package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type fakeSkillBlobSweeper struct {
	projects []objectids.ProjectID
	listErr  error
	calls    []string
	results  map[string][]v2skills.SweepResult
	errs     map[string]error
}

func (f *fakeSkillBlobSweeper) SkillFileTenantProjects(_ context.Context) ([]objectids.ProjectID, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.projects, nil
}

func (f *fakeSkillBlobSweeper) SweepOrphanSkillFiles(_ context.Context, projectID string, _ time.Duration, _ bool) (v2skills.SweepResult, error) {
	f.calls = append(f.calls, projectID)
	if err, ok := f.errs[projectID]; ok {
		return v2skills.SweepResult{}, err
	}
	queue := f.results[projectID]
	if len(queue) == 0 {
		return v2skills.SweepResult{ProjectID: projectID}, nil
	}
	head := queue[0]
	f.results[projectID] = queue[1:]
	return head, nil
}

func TestRunSkillBlobGCPassMaintenanceAndBoundedSweeps(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	sweeper := &fakeSkillBlobSweeper{projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2)}}
	outcome, err := runSkillBlobGCPass(context.Background(), sweeper, func(context.Context) (bool, error) {
		return true, nil
	}, skillBlobGCGracePeriod, logger)
	if err != nil || outcome != routines.OutcomeMaintenance || len(sweeper.calls) != 0 {
		t.Fatalf("maintenance outcome=%q err=%v calls=%v", outcome, err, sweeper.calls)
	}

	// Fail closed on maintenance unreadable.
	outcome, err = runSkillBlobGCPass(context.Background(), sweeper, func(context.Context) (bool, error) {
		return false, errors.New("db unavailable")
	}, skillBlobGCGracePeriod, logger)
	if err == nil || outcome != routines.OutcomeError {
		t.Fatalf("expected error on unreadable maintenance, got outcome=%q err=%v", outcome, err)
	}

	// Conflict on project 1 is skipped cleanly while project 2 is swept in bounded batches.
	fullBatch := make([]string, dbrepos.DefaultSkillSweepBatchLimit)
	for i := range fullBatch {
		fullBatch[i] = "a"
	}
	sweeper = &fakeSkillBlobSweeper{
		projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2)},
		errs: map[string]error{
			objectids.ProjectIDFromTestNumber(1).String(): apierr.Conflict("busy"),
		},
		results: map[string][]v2skills.SweepResult{
			objectids.ProjectIDFromTestNumber(2).String(): {
				{ProjectID: objectids.ProjectIDFromTestNumber(2).String(), Deleted: fullBatch},
				{ProjectID: objectids.ProjectIDFromTestNumber(2).String(), Deleted: []string{"b"}},
			},
		},
	}
	outcome, err = runSkillBlobGCPass(context.Background(), sweeper, func(context.Context) (bool, error) {
		return false, nil
	}, skillBlobGCGracePeriod, logger)
	if err != nil || outcome != routines.OutcomeOK {
		t.Fatalf("expected OutcomeOK despite project 1 conflict, got outcome=%q err=%v", outcome, err)
	}
	wantCalls := []string{objectids.ProjectIDFromTestNumber(1).String(), objectids.ProjectIDFromTestNumber(2).String(), objectids.ProjectIDFromTestNumber(2).String()}
	if len(sweeper.calls) != len(wantCalls) {
		t.Fatalf("calls = %v, want %v", sweeper.calls, wantCalls)
	}
	for i := range wantCalls {
		if sweeper.calls[i] != wantCalls[i] {
			t.Fatalf("calls[%d] = %q, want %q", i, sweeper.calls[i], wantCalls[i])
		}
	}

	// Verify Conflict status matches http.StatusConflict check even when wrapped.
	var apiErr *apierr.APIError
	if !errors.As(apierr.Conflict("busy"), &apiErr) || apiErr.Status != http.StatusConflict {
		t.Fatalf("unexpected conflict error: %v", apiErr)
	}
}
