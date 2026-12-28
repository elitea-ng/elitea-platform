package api

import (
	"context"
	"net/http"
	"os"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2core "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	v2projectbackups "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectbackups"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/buildinfo"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// backupProjectMaker makes the project of a restore into a new project, and
// removes it when the restore cannot be queued or fails.
type backupProjectMaker struct {
	provisioner *projectprovisioning.Provisioner
}

func (m backupProjectMaker) Make(ctx context.Context, name, ownerEmail string, owner objectids.UserID) (objectids.ProjectID, error) {
	request := projectprovisioning.Request{Name: name, OwnerID: owner, AdminRoles: []string{"admin"}}
	if ownerEmail != "" {
		request.AdminEmails = []string{ownerEmail}
	}
	result, err := m.provisioner.Provision(ctx, request)
	return result.ProjectID, err
}

func (m backupProjectMaker) Remove(ctx context.Context, project objectids.ProjectID) error {
	_, err := m.provisioner.Deprovision(ctx, project, projectprovisioning.SkipActiveWorkCheck())
	return err
}

// composeProjectBackups builds the handler and the runner of project backup and
// restore. It answers nil when the composition has no pool or no object store:
// the routes are then not mounted and answer like any unknown path.
func composeProjectBackups(cfg RouterConfig, core *v2core.Handler, provisioner *projectprovisioning.Provisioner, provisionerOK bool, permissions auth.PermissionResolver) *v2projectbackups.Handler {
	if cfg.Pool == nil || cfg.ObjectStore == nil || core == nil {
		return nil
	}
	buckets, err := dbrepos.NewArtifactBucketsRepository(cfg.Pool)
	if err != nil {
		return nil
	}
	auditor, err := projectbackup.NewChainAuditor(cfg.Pool)
	if err != nil {
		return nil
	}
	var sealer projectbackup.KeySealer
	if ring, ringErr := v2secrets.RingFromEnv(os.LookupEnv); ringErr == nil {
		if sealed, sealErr := vaultseal.New(ring, "project-backup"); sealErr == nil {
			sealer = sealed
		}
	}
	var maker v2projectbackups.ProjectMaker
	var lifecycle v2core.ProjectLifecycle
	if provisionerOK && provisioner != nil {
		made := backupProjectMaker{provisioner: provisioner}
		maker, lifecycle = made, made
	}
	service := &projectbackup.Service{
		Store:  projectbackup.NewStore(cfg.Pool),
		Source: v2core.NewBackupSource(core),
		Blobs: projectbackup.ObjectBlobs{Store: cfg.ObjectStore, Ensure: func(ctx context.Context, project objectids.ProjectID) error {
			return dbrepos.RequireProjectBackupBucket(ctx, buckets, project)
		}},
		Sealer: sealer, Audit: auditor, Version: buildinfo.Version, Owner: backupWorkerName(),
	}
	sink := v2core.NewBackupSink(core, lifecycle)
	if cfg.OnProjectBackups != nil {
		cfg.OnProjectBackups(&projectbackup.Runner{Service: service, Sink: sink})
	}
	return &v2projectbackups.Handler{
		Service: service, Sink: sink, Maker: maker,
		CanCreateProject: func(r *http.Request) (bool, error) {
			return apimw.HoldsCentralPermission(r.Context(), permissions, adminaccess.ProjectsProjectCreate)
		},
	}
}

func backupWorkerName() string {
	host, _ := os.Hostname()
	return "elitea-main/" + host
}
