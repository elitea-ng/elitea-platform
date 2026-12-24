package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	skillBlobGCRoutineID      = "main.skill_blob_gc"
	skillBlobGCGracePeriod    = 15 * time.Minute
	skillBlobGCMaxBatchesProj = 16
	skillBlobGCMaxTotalPerRun = 2048
)

type skillBlobSweeper interface {
	SkillFileTenantProjects(ctx context.Context) ([]objectids.ProjectID, error)
	SweepOrphanSkillFiles(ctx context.Context, projectID string, minAge time.Duration, dryRun bool) (v2skills.SweepResult, error)
}

// startSkillBlobGC starts the bounded background garbage collector for orphan
// skill package blobs via routines.Loop (one replica at a time, hourly by default).
func startSkillBlobGC(ctx context.Context, pool *pgxpool.Pool, objectStore storage.ObjectStore, logger *slog.Logger) {
	if pool == nil {
		return
	}
	sweeper := dbrepos.NewSkillsRepo(pool).WithObjectStore(objectStore)
	gate := func(ctx context.Context) (bool, error) {
		state, err := platformconfig.LoadMaintenance(ctx, pool)
		if err != nil {
			return false, err
		}
		return state.Enabled, nil
	}
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              skillBlobGCRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Reclaims unreferenced skill package blobs older than the orphan grace period across tenant schemas in bounded per-project transactions.",
			DefaultSchedule: "1h",
			MinInterval:     5 * time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		return runSkillBlobGCPass(ctx, sweeper, gate, skillBlobGCGracePeriod, logger)
	})
}

func runSkillBlobGCPass(
	ctx context.Context,
	sweeper skillBlobSweeper,
	maintenanceGate func(context.Context) (bool, error),
	minAge time.Duration,
	logger *slog.Logger,
) (string, error) {
	if maintenanceGate != nil {
		paused, err := maintenanceGate(ctx)
		if err != nil {
			return routines.OutcomeError, fmt.Errorf("skill blob gc maintenance check: %w", err)
		}
		if paused {
			return routines.OutcomeMaintenance, nil
		}
	}
	projects, err := sweeper.SkillFileTenantProjects(ctx)
	if err != nil {
		return routines.OutcomeError, fmt.Errorf("skill blob gc list projects: %w", err)
	}
	totalDeleted := 0
	var firstErr error
	for _, projectID := range projects {
		if totalDeleted >= skillBlobGCMaxTotalPerRun {
			break
		}
		if err := ctx.Err(); err != nil {
			return routines.OutcomeError, err
		}
		pid := projectID.String()
		for batch := 0; batch < skillBlobGCMaxBatchesProj && totalDeleted < skillBlobGCMaxTotalPerRun; batch++ {
			res, sweepErr := sweeper.SweepOrphanSkillFiles(ctx, pid, minAge, false)
			if sweepErr != nil {
				var statusErr *apierr.APIError
				if errors.As(sweepErr, &statusErr) && statusErr.Status == http.StatusConflict {
					if logger != nil {
						logger.Info("skill blob gc skipped busy project", "project_id", pid)
					}
					break
				}
				if logger != nil {
					logger.Warn("skill blob gc project sweep failed", "project_id", pid, "err", sweepErr)
				}
				if firstErr == nil {
					firstErr = sweepErr
				}
				break
			}
			totalDeleted += len(res.Deleted)
			if len(res.Deleted) < dbrepos.DefaultSkillSweepBatchLimit {
				break
			}
		}
	}
	if firstErr != nil {
		return routines.OutcomeError, firstErr
	}
	return routines.OutcomeOK, nil
}
