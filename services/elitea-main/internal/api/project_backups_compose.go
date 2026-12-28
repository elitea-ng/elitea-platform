package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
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
		SecretsPolicy: backupSecretsPolicy{pool: cfg.Pool, permissions: permissions},
		Chats:         v2core.NewBackupChatSource(core, newAttachmentStore(cfg.Pool)),
		ChatPolicy:    backupChatPolicy{pool: cfg.Pool},
		Installation:  installationMark(cfg.Pool),
		Sealer:        sealer, Audit: auditor, Version: buildinfo.Version, Owner: backupWorkerName(),
	}
	sink := v2core.NewBackupSink(core, lifecycle).WithAttachments(newAttachmentStore(cfg.Pool))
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

// installationMark answers a hash of the identifier of the database cluster. It
// is written to each archive; a restore compares it with its own. When it cannot
// be read the answer is empty, and an archive then counts as one of another
// installation.
func installationMark(pool *pgxpool.Pool) func(context.Context) string {
	return func(ctx context.Context) string {
		var id string
		if err := pool.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&id); err != nil || id == "" {
			return ""
		}
		sum := sha256.Sum256([]byte("elitea-installation-v1:" + id))
		return hex.EncodeToString(sum[:16])
	}
}

// backupChatPolicy reads the platform setting for the chats of other members. It
// is read on each call and an unreadable setting reads as off.
type backupChatPolicy struct{ pool *pgxpool.Pool }

func (p backupChatPolicy) AllowOthersChats(ctx context.Context) (bool, error) {
	policy, err := platformconfig.LoadProjectBackupPolicy(ctx, p.pool)
	if err != nil {
		return false, err
	}
	return policy.OthersChats, nil
}

// backupSecretsPolicy answers the two questions that stand before a backup or a
// restore of passwords and keys: the platform setting (read on each call, off
// when it cannot be read) and the person's existing rights on the project's
// secrets.
type backupSecretsPolicy struct {
	pool        *pgxpool.Pool
	permissions auth.PermissionResolver
}

func (p backupSecretsPolicy) AllowSecrets(ctx context.Context) (bool, error) {
	policy, err := platformconfig.LoadProjectBackupPolicy(ctx, p.pool)
	if err != nil {
		return false, err
	}
	return policy.Secrets, nil
}

func (p backupSecretsPolicy) MayManageSecrets(ctx context.Context, project objectids.ProjectID, person objectids.UserID) (bool, error) {
	if p.permissions == nil {
		return false, nil
	}
	id := person.String()
	resolution, err := p.permissions.ResolvePermissions(ctx, auth.User{ID: id, UserID: id}, auth.PermissionModeDefault, project.String())
	if errors.Is(err, auth.ErrPermissionDenied) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	held := map[string]bool{}
	for _, permission := range resolution.Permissions {
		held[permission] = true
	}
	for _, need := range []string{
		adminaccess.ConfigurationSecretsSecretView, adminaccess.ConfigurationSecretsSecretCreate, adminaccess.ConfigurationSecretsSecretEdit,
	} {
		if !held[need] {
			return false, nil
		}
	}
	return true, nil
}

func backupWorkerName() string {
	host, _ := os.Hostname()
	return "elitea-main/" + host
}
