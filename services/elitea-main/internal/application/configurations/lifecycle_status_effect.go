package configurations

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// CurrentConfigurationLifecycleStatusTarget is the exact row fence for an
// internal status mutation. ProjectID is trusted tenant identity. An id is a
// GUID and is never used again, so a delayed lifecycle event cannot change a
// replacement row.
type CurrentConfigurationLifecycleStatusTarget struct {
	ProjectID       objectids.ProjectID
	ConfigurationID objectids.ConfigurationID
	StatusOK        bool
}

// CurrentConfigurationLifecycleStatusRepository changes only configuration.status_ok.
// It must use the exact project and id, return false when that row no
// longer exists, and must not append a lifecycle/outbox event. A false result is
// an idempotent stale-event success, not an error.
type CurrentConfigurationLifecycleStatusRepository interface {
	SetCurrentConfigurationLifecycleStatus(
		context.Context,
		CurrentConfigurationLifecycleStatusTarget,
	) (bool, error)
}

// CurrentConfigurationLifecycleStatusEffect adapts the internal repository to
// CurrentConfigurationLifecycleStatusWriter.
type CurrentConfigurationLifecycleStatusEffect struct {
	repository CurrentConfigurationLifecycleStatusRepository
}

func NewCurrentConfigurationLifecycleStatusEffect(
	repository CurrentConfigurationLifecycleStatusRepository,
) (*CurrentConfigurationLifecycleStatusEffect, error) {
	if repository == nil {
		return nil, ErrInvalidCurrentConfigurationLifecycleInternalEffect
	}
	return &CurrentConfigurationLifecycleStatusEffect{repository: repository}, nil
}

func (e *CurrentConfigurationLifecycleStatusEffect) SetCurrentConfigurationLifecycleStatus(
	ctx context.Context,
	update CurrentConfigurationLifecycleStatusUpdate,
) error {
	if ctx == nil || e == nil || e.repository == nil ||
		!validCurrentConfigurationLifecycleIdentity(update.EffectID) ||
		!validCurrentConfigurationLifecycleIdentity(update.EventID) ||
		update.Revision <= 0 || !update.ProjectID.Valid() || !update.ConfigurationID.Valid() ||
		!validCurrentConfigurationLifecycleErrorCode(update.SafeCode) {
		return ErrInvalidCurrentConfigurationLifecycleInternalEffect
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	_, err := e.repository.SetCurrentConfigurationLifecycleStatus(ctx, CurrentConfigurationLifecycleStatusTarget{
		ProjectID:       update.ProjectID,
		ConfigurationID: update.ConfigurationID,
		StatusOK:        update.StatusOK,
	})
	if err != nil {
		return currentConfigurationLifecycleInternalDependencyError(ctx, err)
	}
	return nil
}

var _ CurrentConfigurationLifecycleStatusWriter = (*CurrentConfigurationLifecycleStatusEffect)(nil)
