package eliteacore

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"reflect"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ReleaseRecorder records agent releases (ADR-0040 decision 2) inside the
// caller's transaction. Publish records one release for the version it
// created, in the publish transaction; Unpublish withdraws the releases of
// the versions it reverted, in the unpublish transaction. Either both
// commit or neither does, so a publish never answers 200 without its
// release and an unpublish never leaves a reverted version's release
// published. *repos.AgentReleases satisfies it.
type ReleaseRecorder interface {
	RecordPublishedTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID, sourceVersionID objectids.ApplicationVersionID, name string, actorID objectids.UserID) (objectids.ReleaseID, error)
	WithdrawVersionsTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, versionIDs []objectids.ApplicationVersionID, actorID objectids.UserID) error
}

// WithReleases wires the release recorder. Unwired, Publish and Unpublish
// record no release.
func WithReleases(recorder ReleaseRecorder) Option {
	return func(handler *Handler) {
		// A typed nil boxed into the interface is absent.
		if recorder == nil {
			return
		}
		if value := reflect.ValueOf(recorder); value.Kind() == reflect.Pointer && value.IsNil() {
			return
		}
		handler.releases = recorder
	}
}

// releaseActorID is the numeric id of the caller, zero when none.
func releaseActorID(r *http.Request) objectids.UserID {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return objectids.UserID{}
	}
	id, ok := user.OwningUserID()
	if !ok || !id.Valid() {
		return objectids.UserID{}
	}
	return id
}

// recordPublishedRelease records the release of the version a publish
// created, in the publish transaction. It answers the zero id when the
// deployment records no releases.
func (h *Handler) recordPublishedRelease(ctx context.Context, tx pgx.Tx, actorID objectids.UserID, projectID string, applicationID objectids.ApplicationID, versionID, sourceVersionID objectids.ApplicationVersionID, name string) (objectids.ReleaseID, error) {
	if h.releases == nil {
		return objectids.ReleaseID{}, nil
	}
	project, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return objectids.ReleaseID{}, fmt.Errorf("project id %q is not a project GUID", projectID)
	}
	return h.releases.RecordPublishedTx(ctx, tx, project, applicationID, versionID, sourceVersionID, name, actorID)
}

// withdrawReleases withdraws the releases of the versions an unpublish
// reverted, in the unpublish transaction.
func (h *Handler) withdrawReleases(ctx context.Context, tx pgx.Tx, r *http.Request, projectID string, versionIDs []objectids.ApplicationVersionID) error {
	if h.releases == nil || len(versionIDs) == 0 {
		return nil
	}
	project, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return fmt.Errorf("project id %q is not a project GUID", projectID)
	}
	return h.releases.WithdrawVersionsTx(ctx, tx, project, versionIDs, releaseActorID(r))
}
