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
	v2agentmemory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmemory"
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
func composeProjectBackups(cfg RouterConfig, core *v2core.Handler, provisioner *projectprovisioning.Provisioner, provisionerOK bool, permissions auth.PermissionResolver, credentials v2core.CredentialRoutes) *v2projectbackups.Handler {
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
	// Passwords and keys need the vault and the key ring that wraps its keys. With
	// either missing, the category is not offered at all.
	var vault projectbackup.SecretsVault
	if ring, ringErr := v2secrets.RingFromEnv(os.LookupEnv); ringErr == nil {
		if repo, repoErr := dbrepos.NewCurrentSecretVaultRepository(cfg.Pool, ring); repoErr == nil && repo != nil {
			vault = backupVault{vault: repo}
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
		Secrets:       vault,
		Credentials:   v2core.NewBackupCredentials(core, credentials),
		PlatformOwned: v2secrets.IsAdminHiddenName,
		SecretsPolicy: backupSecretsPolicy{pool: cfg.Pool, permissions: permissions},
		Chats:         v2core.NewBackupChatSource(core, newAttachmentStore(cfg.Pool)),
		ChatPolicy:    backupChatPolicy{pool: cfg.Pool},
		Installation:  installationMark(cfg.Pool),
		Members:       v2core.NewBackupMembers(core),
		History:       v2core.NewBackupSource(core),
		Authority:     backupAuthority{pool: cfg.Pool, permissions: permissions},
		Sealer:        sealer, Audit: auditor, Version: buildinfo.Version, Owner: backupWorkerName(),
	}
	sink := v2core.NewBackupSink(core, lifecycle).WithAttachments(newAttachmentStore(cfg.Pool))
	if cfg.OnProjectBackups != nil {
		cfg.OnProjectBackups(&projectbackup.Runner{Service: service, Sink: sink})
	}
	var waiting v2projectbackups.MemoryWaiting
	if memory, memoryErr := dbrepos.ComposeAgentMemory(cfg.Pool); memoryErr == nil && memory != nil {
		waiting = backupMemoryWaiting{store: memory, permissions: permissions}
	}
	return &v2projectbackups.Handler{
		Service: service, Sink: sink, Maker: maker, Waiting: waiting,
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

func (p backupSecretsPolicy) MayManageSecrets(ctx context.Context, project objectids.ProjectID, person objectids.UserID, use projectbackup.SecretsUse) (bool, error) {
	needs := append([]string(nil), backupSecretPermissions...)
	if use == projectbackup.SecretsRestore {
		needs = append(needs, backupCredentialWritePermissions...)
	} else {
		needs = append(needs, backupCredentialReadPermissions...)
	}
	return personHolds(ctx, p.permissions, project, person, needs...)
}

// personHolds says whether the person holds every one of the permissions in the
// project (the default mode). A project that denies the person holds none.
func personHolds(ctx context.Context, permissions auth.PermissionResolver, project objectids.ProjectID, person objectids.UserID, needs ...string) (bool, error) {
	if permissions == nil {
		return false, nil
	}
	id := person.String()
	resolution, err := permissions.ResolvePermissions(ctx, auth.User{ID: id, UserID: id}, auth.PermissionModeDefault, project.String())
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
	for _, need := range needs {
		if !held[need] {
			return false, nil
		}
	}
	return true, nil
}

// backupMemoryWaiting lists the restored agents whose memory waits for approval,
// for the agents that the person may approve for: all of them with the approve
// permission, otherwise the ones the person owns.
type backupMemoryWaiting struct {
	store       *dbrepos.AgentMemory
	permissions auth.PermissionResolver
}

func (w backupMemoryWaiting) Waiting(ctx context.Context, target objectids.ProjectID, restoreID string, person objectids.UserID) ([]v2projectbackups.WaitingAgent, error) {
	approveAny, err := personHolds(ctx, w.permissions, target, person, v2agentmemory.ApprovePermission)
	if err != nil {
		return nil, err
	}
	found, err := w.store.PendingMemoryAgents(ctx, target, restoreID, person, approveAny)
	if err != nil {
		return nil, err
	}
	out := make([]v2projectbackups.WaitingAgent, 0, len(found))
	for _, item := range found {
		out = append(out, v2projectbackups.WaitingAgent{ID: item.ID, Name: item.Name, Count: item.Count})
	}
	return out, nil
}

func backupWorkerName() string {
	host, _ := os.Hostname()
	return "elitea-main/" + host
}

// backupAuthority is asked when a worker takes a job. The person must still hold
// the right the request needed, in the project of the job, and their account
// must not be suspended; rights and accounts change between a request and the
// moment a worker takes it.
type backupAuthority struct {
	pool        *pgxpool.Pool
	permissions auth.PermissionResolver
}

func (a backupAuthority) StillMay(ctx context.Context, job projectbackup.Job) error {
	person, ok := objectids.Param[objectids.UserID](job.CreatedBy)
	project, projectOK := objectids.Param[objectids.ProjectID](job.Project)
	if !ok || !projectOK {
		return projectbackup.ErrNoLongerAllowed
	}
	need := v2projectbackups.PermissionCreate
	if job.Kind == projectbackup.KindRestore {
		need = v2projectbackups.PermissionRestore
	}
	held, err := personHolds(ctx, a.permissions, project, person, need)
	if err != nil || !held {
		return projectbackup.ErrNoLongerAllowed
	}
	var suspended bool
	if err := a.pool.QueryRow(ctx, `SELECT suspended FROM public.auth_core__user WHERE id = $1`, person).Scan(&suspended); err != nil || suspended {
		return projectbackup.ErrNoLongerAllowed
	}
	// A suspended project takes no backup and no restore (the source of a job is
	// job.Project).
	if err := a.pool.QueryRow(ctx, `SELECT COALESCE(suspended, false) FROM centry.project WHERE id = $1`, project).Scan(&suspended); err != nil || suspended {
		return projectbackup.ErrNoLongerAllowed
	}
	return nil
}

// backupSecretPermissions are the permissions of the PROJECT secrets routes (the
// default mode): list the names, read the values (unsecret), create and edit.
// The central `admin` and `editor` roles hold them after the migrations alone
// (shared 0075). `configuration.secrets.secret.view` is an administration-mode
// permission of the global vault, and a project role never holds it.
var backupSecretPermissions = []string{
	"configuration.secrets.secret.list", "configuration.secrets.secret.unsecret",
	"configuration.secrets.secret.create", "configuration.secrets.secret.edit",
}

// A backup reads the saved credentials of the source project: it needs the right
// to list them and to see one. A restore creates them in the target: it needs
// the right to create one. Each right is asked in the project it is used in.
var (
	backupCredentialReadPermissions  = []string{"configurations.configurations.list", "configurations.configuration.details"}
	backupCredentialWritePermissions = []string{"configurations.configuration.create"}
)
