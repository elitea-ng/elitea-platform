package projectprovisioning_test

// #3853: a project delete removes the project's workspace rows and purges its
// workspace segments from the store the workspace writer uses, the dedicated
// bucket included, and touches nothing of any other project.
//
//   TestDeprovisionPurgesWorkspaceRowsAndDedicatedSegments
//       two projects with the same workspace rows and objects in a dedicated
//       store; one fails midway on the first run and finishes on the second;
//       the other project's rows and objects are all still there.
//   TestDeprovisionKeepsAnObjectAnotherProjectsRowStillNames
//       a segment another project's row still references is not removed.
//   TestDeprovisionWithoutAWorkspaceStoreKeepsSegmentRows
//       with no store to purge through, the rows (the only handle) stay and
//       the step stays pending.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/artifactbootstrap"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore/workspacestoretest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

const (
	defaultPhysical   = "elitea-artifacts"
	dedicatedPhysical = "elitea-workspace-dedicated"
	conversationA     = "11111111-1111-4111-8111-111111111111"
	conversationB     = "22222222-2222-4222-8222-222222222222"
)

// flakyStore fails the delete of one key while failing is set.
type flakyStore struct {
	*workspacestoretest.Store
	mu      sync.Mutex
	failKey string
	failing bool
}

func (s *flakyStore) Delete(ctx context.Context, ref storage.ObjectRef) error {
	s.mu.Lock()
	fail := s.failing && ref.Key() == s.failKey
	s.mu.Unlock()
	if fail {
		return errors.New("dedicated store unreachable")
	}
	return s.Store.Delete(ctx, ref)
}

func (s *flakyStore) setFailing(failing bool) {
	s.mu.Lock()
	s.failing = failing
	s.mu.Unlock()
}

type fixedLimits struct{}

func (fixedLimits) Limits(context.Context, int64) (workspacestore.Limits, error) {
	return workspacestore.Limits{}, nil
}

type silentAudit struct{}

func (silentAudit) StoreEvent(context.Context, workspacestore.AuditEvent) {}

type workspaceRig struct {
	pool      *pgxpool.Pool
	def       *workspacestoretest.Store
	dedicated *flakyStore
	service   *workspacestore.Service
}

func newWorkspaceRig(t *testing.T, pool *pgxpool.Pool) *workspaceRig {
	t.Helper()
	repo, err := repos.NewWorkspaceStoreRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	rig := &workspaceRig{pool: pool, def: workspacestoretest.New(false)}
	rig.dedicated = &flakyStore{Store: workspacestoretest.New(false)}
	rig.service, err = workspacestore.NewService(repo, workspacestore.Buckets{
		Default:   workspacestore.PhysicalStore{Name: defaultPhysical, Store: rig.def},
		Dedicated: &workspacestore.PhysicalStore{Name: dedicatedPhysical, Store: rig.dedicated},
	}, fixedLimits{}, silentAudit{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rig
}

func (r *workspaceRig) provisioner(t *testing.T, withWorkspace bool) *projectprovisioning.Provisioner {
	t.Helper()
	buckets, err := repos.NewArtifactBucketsRepository(r.pool)
	if err != nil {
		t.Fatal(err)
	}
	objects, err := repos.NewArtifactObjectsRepository(r.pool)
	if err != nil {
		t.Fatal(err)
	}
	options := []projectprovisioning.Option{
		projectprovisioning.WithProjectVault(v2secrets.NewHandler(r.pool)),
		projectprovisioning.WithArtifactBuckets(artifactbootstrap.NewBootstrapper(bucketRepos{buckets, objects}, r.def)),
	}
	if withWorkspace {
		options = append(options, projectprovisioning.WithWorkspaceStore(r.service))
	}
	return projectprovisioning.New(r.pool, migrate.New(r.pool, platformmigrations.Files), nil, options...)
}

func (r *workspaceRig) provision(ctx context.Context, t *testing.T, p *projectprovisioning.Provisioner, name string) int64 {
	t.Helper()
	created, err := p.Provision(ctx, projectprovisioning.Request{Name: name, OwnerID: 1, Limits: projectprovisioning.DefaultLimits()})
	if err != nil {
		t.Fatalf("provision %s: %v", name, err)
	}
	return created.ProjectID
}

func (r *workspaceRig) ref(t *testing.T, bucket string, projectID int64, key string) storage.ObjectRef {
	t.Helper()
	ref, err := storage.NewObjectRef(fmt.Sprint(projectID), bucket, key)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// seed gives the project a workspace bucket, the rows of every workspace table
// and one object per segment: two in the dedicated store, one in the default,
// plus an orphan upload with no row.
func (r *workspaceRig) seed(ctx context.Context, t *testing.T, projectID int64, conversation string) (keys []string) {
	t.Helper()
	repo, err := repos.NewWorkspaceStoreRepository(r.pool)
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := repo.EnsureWorkspaceBucket(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	for seq, physical := range []string{dedicatedPhysical, dedicatedPhysical, defaultPhysical} {
		key := fmt.Sprintf("t/%s/seg-%d-%d", conversation, projectID, seq+1)
		keys = append(keys, key)
		if _, err := r.pool.Exec(ctx, `
INSERT INTO elitea_runtime.workspace_segments
    (project_id, conversation_uuid, seq, epoch, kind, sha256, byte_length, writer, object_key, physical_bucket)
VALUES ($1, $2::uuid, $3, 1, 'PUSH', repeat('a', 64), 5, 'desktop', $4, $5)`,
			projectID, conversation, seq+1, key, physical); err != nil {
			t.Fatal(err)
		}
		store := r.dedicated.Store
		if physical == defaultPhysical {
			store = r.def
		}
		if _, err := store.Put(ctx, r.ref(t, bucket.Name, projectID, key), strings.NewReader("hello"), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// An upload that never published: an object with no segment row.
	orphan := fmt.Sprintf("t/%s/orphan.upload-x", conversation)
	if _, err := r.dedicated.Store.Put(ctx, r.ref(t, bucket.Name, projectID, orphan), strings.NewReader("tmp"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO elitea_runtime.workspace_refs (project_id, conversation_uuid, name, sha, seq)
		 VALUES ($1, $2::uuid, 'refs/elitea/base', repeat('b', 40), 1)`,
		`INSERT INTO elitea_runtime.workspace_handoffs (project_id, conversation_uuid, handoff_id, state, epoch, owner_user_id)
		 VALUES ($1, $2::uuid, gen_random_uuid(), 'LOCAL', 0, 1)`,
		`INSERT INTO elitea_runtime.workspace_turn_changes
		     (project_id, conversation_uuid, commit_sha, handoff_id, parent_sha, base_sha, seq, execution_id)
		 VALUES ($1, $2::uuid, repeat('c', 40), gen_random_uuid(), repeat('d', 40), repeat('b', 40), 1, 'exec')`,
		`INSERT INTO elitea_runtime.workspace_change_diffs (project_id, conversation_uuid, commit_sha, scope, path, diff)
		 VALUES ($1, $2::uuid, repeat('c', 40), 'turn', 'a.txt', '+x')`,
	} {
		if _, err := r.pool.Exec(ctx, statement, projectID, conversation); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

var workspaceTableNames = []string{
	"workspace_segments", "workspace_refs", "workspace_handoffs", "workspace_turn_changes", "workspace_change_diffs",
}

func (r *workspaceRig) rows(ctx context.Context, t *testing.T, projectID int64) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range workspaceTableNames {
		out[table] = countRows(ctx, t, r.pool, `SELECT count(*) FROM elitea_runtime.`+table+` WHERE project_id = $1`, projectID)
	}
	return out
}

func (r *workspaceRig) objects(projectID int64) int {
	// Count through the stores' own listing of the project's workspace bucket.
	total := 0
	for _, store := range []storage.ObjectStore{r.def, r.dedicated.Store} {
		bucket, err := storage.NewBucketRef(fmt.Sprint(projectID), storage.WorkspaceBucketName)
		if err != nil {
			return -1
		}
		page, err := store.List(context.Background(), storage.ListQuery{Bucket: bucket, KeyPrefix: "t/", MaxKeys: 1000})
		if err != nil {
			continue
		}
		total += len(page.Objects)
	}
	return total
}

func TestDeprovisionPurgesWorkspaceRowsAndDedicatedSegments(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	rig := newWorkspaceRig(t, pool)
	provisioner := rig.provisioner(t, true)
	doomed := rig.provision(ctx, t, provisioner, "Workspace Doomed")
	bystander := rig.provision(ctx, t, provisioner, "Workspace Bystander")
	doomedKeys := rig.seed(ctx, t, doomed, conversationA)
	rig.seed(ctx, t, bystander, conversationB)
	wantBystander := rig.rows(ctx, t, bystander)
	wantObjects := rig.objects(bystander)
	for table, rows := range rig.rows(ctx, t, doomed) {
		if rows == 0 {
			t.Fatalf("premise: the seed wrote no %s row for the doomed project", table)
		}
	}
	if rig.objects(doomed) != 4 {
		t.Fatalf("premise: %d objects of the doomed project, want 4", rig.objects(doomed))
	}

	// The failure in the middle: the second dedicated segment cannot be deleted.
	rig.dedicated.failKey = doomedKeys[1]
	rig.dedicated.setFailing(true)
	result, err := provisioner.Deprovision(ctx, doomed)
	if !errors.Is(err, projectprovisioning.ErrWorkspaceNotRemoved) {
		t.Fatalf("first run = %v, want ErrWorkspaceNotRemoved", err)
	}
	if !stepFailed(result.RollbackSteps, projectprovisioning.StepWorkspaceStore) {
		t.Fatalf("result = %+v, want the workspace step failed", result)
	}
	if projectRowCount(ctx, t, pool, doomed) != 0 {
		t.Fatal("the project row survived the decision")
	}
	// The segment rows are the only handle on the dedicated objects: they stay.
	if got := rig.rows(ctx, t, doomed)["workspace_segments"]; got == 0 {
		t.Fatal("the segment rows went while an object could not be deleted")
	}
	entry := readJournal(ctx, t, pool, doomed)
	if entry.Completed || entry.done(projectprovisioning.StepWorkspaceStore) {
		t.Fatalf("journal = %+v, want the workspace step undone", entry)
	}

	// The second run, after the store recovers, finishes the delete.
	rig.dedicated.setFailing(false)
	completed, err := provisioner.ResumeDeletion(ctx, doomed)
	if err != nil || !completed {
		t.Fatalf("second run = %v, %v; want completed", completed, err)
	}
	for table, rows := range rig.rows(ctx, t, doomed) {
		if rows != 0 {
			t.Errorf("%s kept %d row(s) of the deleted project", table, rows)
		}
	}
	if got := rig.objects(doomed); got != 0 {
		t.Errorf("%d workspace object(s) of the deleted project survived, in the default and the dedicated store", got)
	}

	// Nothing of the other project moved.
	for table, rows := range rig.rows(ctx, t, bystander) {
		if rows != wantBystander[table] {
			t.Errorf("%s: bystander rows = %d, want %d", table, rows, wantBystander[table])
		}
	}
	if got := rig.objects(bystander); got != wantObjects {
		t.Errorf("bystander objects = %d, want %d", got, wantObjects)
	}
}

func TestDeprovisionKeepsAnObjectAnotherProjectsRowStillNames(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	rig := newWorkspaceRig(t, pool)
	provisioner := rig.provisioner(t, true)
	doomed := rig.provision(ctx, t, provisioner, "Shared Key Doomed")
	other := rig.provision(ctx, t, provisioner, "Shared Key Other")
	keys := rig.seed(ctx, t, doomed, conversationA)
	rig.seed(ctx, t, other, conversationB)
	// The other project's row names the very physical object (bucket and key)
	// the doomed project's first segment names.
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.workspace_segments SET object_key = $2 WHERE project_id = $1 AND seq = 1`, other, keys[0]); err != nil {
		t.Fatal(err)
	}

	if _, err := provisioner.Deprovision(ctx, doomed); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	var surviving int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.workspace_segments WHERE project_id = $1 AND object_key = $2`,
		other, keys[0]).Scan(&surviving); err != nil || surviving != 1 {
		t.Fatalf("the other project's segment row = %d, %v; want it kept", surviving, err)
	}
	// The doomed project's own object under the shared key is kept too, rather
	// than guessed at: an object a foreign row names is never deleted.
	if !rig.dedicated.Store.Has(rig.ref(t, storage.WorkspaceBucketName, doomed, keys[0])) {
		t.Error("an object another project's row names was deleted")
	}
	// The rest of the doomed project went.
	if got := rig.rows(ctx, t, doomed)["workspace_segments"]; got != 0 {
		t.Errorf("the doomed project kept %d segment row(s)", got)
	}
}

func TestDeprovisionWithoutAWorkspaceStoreKeepsSegmentRows(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	rig := newWorkspaceRig(t, pool)
	provisioner := rig.provisioner(t, false)
	doomed := rig.provision(ctx, t, provisioner, "No Workspace Store")
	rig.seed(ctx, t, doomed, conversationA)

	result, err := provisioner.Deprovision(ctx, doomed)
	if !errors.Is(err, projectprovisioning.ErrWorkspaceNotRemoved) {
		t.Fatalf("deprovision = %v, want ErrWorkspaceNotRemoved", err)
	}
	if !stepFailed(result.RollbackSteps, projectprovisioning.StepWorkspaceStore) {
		t.Fatalf("result = %+v, want the workspace step failed", result)
	}
	if got := rig.rows(ctx, t, doomed)["workspace_segments"]; got != 3 {
		t.Fatalf("segment rows = %d, want the 3 handles kept", got)
	}
}
