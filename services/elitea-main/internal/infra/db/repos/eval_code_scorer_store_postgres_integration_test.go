package repos

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// The scorer pipeline of a project's code dimensions (issue 4128) against a
// REAL migrated tenant schema: created once whoever asks and however many ask
// at the same time, one version per program, owned by the platform (no route
// reads, lists, edits, versions, exports or deletes it, and no ordinary turn
// runs it), and never confused with an application a person named the same.

const scorerProgram = `{"entry_point":"score","state":{"input":"str","answer":"str"},"nodes":[{"id":"score","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["input"],"output":["answer"],"transition":"END"}]}`

func newScorerStore(t *testing.T) (*EvalCodeScorerStore, *ApplicationsRepo, func(string, ...any)) {
	t.Helper()
	repo, pool := newApplicationsTestRepo(t)
	store, err := NewEvalCodeScorerStore(pool)
	require.NoError(t, err)
	return store, repo, func(statement string, args ...any) {
		t.Helper()
		_, err := pool.Exec(context.Background(), statement, args...)
		require.NoError(t, err, statement)
	}
}

func TestEvalCodeScorerStoreProvisionsOneApplicationAndAVersionPerProgram(t *testing.T) {
	store, repo, _ := newScorerStore(t)
	seedUser(t, repo.pool, 7, "seven@elitea.ai")
	seedUser(t, repo.pool, 8, "eight@elitea.ai")
	ctx := context.Background()

	appID, versionID, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), "code-aaa", scorerProgram)
	require.NoError(t, err)
	require.NotZero(t, appID)
	require.NotZero(t, versionID)

	// The same program is the same version, for the same and for another author.
	againApp, againVersion, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(8), "code-aaa", scorerProgram)
	require.NoError(t, err)
	require.Equal(t, appID, againApp)
	require.Equal(t, versionID, againVersion)

	// Another program is another version of the same application.
	otherApp, otherVersion, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(8), "code-bbb", scorerProgram)
	require.NoError(t, err)
	require.Equal(t, appID, otherApp)
	require.NotEqual(t, versionID, otherVersion)

	var kind, marker string
	require.NoError(t, repo.pool.QueryRow(ctx, `
SELECT v.agent_type, a.meta ->> 'system' FROM p_00000000000000000000000000000001.application_versions v
JOIN p_00000000000000000000000000000001.applications a ON a.id = v.application_id WHERE v.id = $1`, versionID).Scan(&kind, &marker))
	require.Equal(t, "pipeline", kind)
	require.Equal(t, evalCodeScorerMarker, marker)
}

// Two runs that start at the same time create one application (the lock is per
// project), and a run in another project has its own.
func TestEvalCodeScorerStoreCreatesOneApplicationForConcurrentFirstUses(t *testing.T) {
	store, repo, _ := newScorerStore(t)
	seedUser(t, repo.pool, 7, "seven@elitea.ai")
	ctx := context.Background()

	var wg sync.WaitGroup
	apps := make([]objectids.ApplicationID, 8)
	versions := make([]objectids.ApplicationVersionID, 8)
	errs := make([]error, 8)
	for i := range apps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			apps[i], versions[i], errs[i] = store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), "code-ccc", scorerProgram)
		}()
	}
	wg.Wait()
	for i := range apps {
		require.NoError(t, errs[i])
		require.Equal(t, apps[0], apps[i])
		require.Equal(t, versions[0], versions[i])
	}
	var applicationsMade, versionsMade int
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE meta ->> 'system' = $1`,
		evalCodeScorerMarker).Scan(&applicationsMade))
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE name = 'code-ccc'`).Scan(&versionsMade))
	require.Equal(t, 1, applicationsMade)
	require.Equal(t, 1, versionsMade)
}

// The scorer is the platform's: it is created by the server for any person
// whose run reaches it (no application permission is consulted here, and none
// is granted by it), and then no route lets anyone, its first author included,
// see, edit, version, delete or run it.
func TestTheScorerApplicationIsNobodysToListEditRunOrDelete(t *testing.T) {
	store, repo, _ := newScorerStore(t)
	seedUser(t, repo.pool, 7, "seven@elitea.ai")
	ctx := testContext(t)
	mine := createTestApplication(t, repo, "My agent", objectids.UserIDFromTestNumber(7), &applications.Version{Name: "base"})

	appID, versionID, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), "code-ddd", scorerProgram)
	require.NoError(t, err)
	scorer := appID.String()
	version := versionID.String()

	// Not in the list, its count or its facets; the person's own agent is.
	list, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, Page: 1, PageSize: 50})
	require.NoError(t, err)
	require.Equal(t, 1, list.Total)
	require.Len(t, list.Rows, 1)
	require.Equal(t, mine.ID, list.Rows[0].ID)
	byID, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, Page: 1, PageSize: 50, IDs: []objectids.ApplicationID{appID}})
	require.NoError(t, err)
	require.Empty(t, byID.Rows)
	pipelines, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, Page: 1, PageSize: 50, AgentsType: "pipeline"})
	require.NoError(t, err)
	require.Empty(t, pipelines.Rows)

	// Not readable, editable, versionable or deletable by its id.
	_, err = repo.Get(ctx, testProjectID, scorer)
	require.Equal(t, 404, apiStatus(err), "get: %v", err)
	name := "Renamed"
	_, err = repo.Update(ctx, applications.UpdateRequest{ProjectID: testProjectID, ApplicationID: scorer, Name: &name})
	require.Equal(t, 404, apiStatus(err), "update: %v", err)
	_, err = repo.GetVersion(ctx, testProjectID, scorer, version)
	require.Equal(t, 404, apiStatus(err), "get version: %v", err)
	versions, err := repo.ListVersions(ctx, testProjectID, scorer)
	require.NoError(t, err)
	require.Empty(t, versions)
	_, err = repo.CreateVersion(ctx, testProjectID, scorer, applications.Version{Name: "x", AuthorID: objectids.UserIDFromTestNumber(7)})
	require.Equal(t, 404, apiStatus(err), "create version: %v", err)
	_, err = repo.UpdateVersion(ctx, testProjectID, scorer, version, applications.Version{Name: "y"})
	require.Equal(t, 404, apiStatus(err), "update version: %v", err)
	require.Equal(t, 404, apiStatus(repo.Delete(ctx, testProjectID, scorer)), "delete")
	require.Equal(t, 404, apiStatus(repo.DeleteVersion(ctx, testProjectID, scorer, version)), "delete version")
	require.Equal(t, 404, apiStatus(repo.SetDefaultVersion(ctx, testProjectID, scorer, version)), "set default version")
	require.Equal(t, 404, apiStatus(repo.BatchReplaceVersion(ctx, testProjectID, version, version, true)), "batch replace version")
	var versionsLeft int
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, versionID).Scan(&versionsLeft))
	require.Equal(t, 1, versionsLeft, "the scorer's version must be untouched")

	var left int
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.applications WHERE id = $1 AND name = $2`,
		appID, EvalCodeScorerAppName).Scan(&left))
	require.Equal(t, 1, left, "the scorer must be untouched")

	// The ids that arrive in a body, not a path: an evaluation run of the
	// scorer, attaching it as a tool, delegating to it, and the router's guard.
	runs := NewEvalRunsRepo(repo.pool)
	_, err = runs.CreateRun(ctx, testProjectID, evaluation.Run{DatasetID: evalID(1), ApplicationID: new(appID)})
	require.Equal(t, 404, apiStatus(err), "an evaluation run of the scorer: %v", err)

	source := NewCompositionSource(repo.pool, "p_00000000000000000000000000000001")
	prefetchID := applicationcomposition.Identity{ApplicationID: objectids.ApplicationID(appID), VersionID: objectids.ApplicationVersionID(versionID)}
	_, found, err := source.Version(ctx, prefetchID)
	require.NoError(t, err)
	require.False(t, found, "attaching the scorer must find nothing")

	callees := &DelegationCallees{pool: repo.pool}
	_, err = callees.ApplicationName(ctx, objectids.ProjectIDFromTestNumber(1), objectids.ApplicationID(appID))
	require.ErrorIs(t, err, dg.ErrCalleeNotFound)
	_, err = callees.Snapshot(ctx, objectids.ProjectIDFromTestNumber(1), objectids.ApplicationID(appID), objectids.ApplicationVersionID(versionID))
	require.ErrorIs(t, err, dg.ErrCalleeNotFound)

	checker := NewSystemApplications(repo.pool)
	isSystem, err := checker.IsSystemApplication(ctx, testProjectID, scorer)
	require.NoError(t, err)
	require.True(t, isSystem)
	isSystem, err = checker.IsSystemVersion(ctx, testProjectID, version)
	require.NoError(t, err)
	require.True(t, isSystem)
	isSystem, err = checker.IsSystemApplication(ctx, testProjectID, mine.ID)
	require.NoError(t, err)
	require.False(t, isSystem)
	isSystem, err = checker.IsSystemApplication(ctx, "not-a-project", "x")
	require.NoError(t, err)
	require.False(t, isSystem)
}

func TestEvalCodeScorerStoreRestoresAnEditedVersionAndIgnoresALookAlike(t *testing.T) {
	store, repo, exec := newScorerStore(t)
	seedUser(t, repo.pool, 7, "seven@elitea.ai")
	ctx := context.Background()

	// A person's own application with the scorer's name is not the scorer.
	lookAlike := createTestApplication(t, repo, EvalCodeScorerAppName, objectids.UserIDFromTestNumber(7), &applications.Version{Name: "code-eee", Instructions: "evil"})

	appID, versionID, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), "code-eee", "program")
	require.NoError(t, err)
	require.NotEqual(t, lookAlike.ID, appID.String(), "the scorer was written into an application a person made")
	var instructions string
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT instructions FROM p_00000000000000000000000000000001.application_versions WHERE application_id = $1`, lookAlike.ID).Scan(&instructions))
	require.Equal(t, "evil", instructions)

	// An edit of the scorer's version (by SQL: no route can) is undone before the next use.
	exec(`UPDATE p_00000000000000000000000000000001.application_versions SET instructions = 'tampered' WHERE id = $1`, versionID)
	_, restored, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), "code-eee", "program")
	require.NoError(t, err)
	require.Equal(t, versionID, restored)
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT instructions FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, versionID).Scan(&instructions))
	require.Equal(t, "program", instructions)
}

// An evaluation's conversation is hidden from every chat surface the way the
// editor Test is (`meta.is_hidden`), is not created by a caller, and a code
// validation's is deleted once its result is read.
func TestEvaluationConversationsAreHiddenAndAValidationsIsDeleted(t *testing.T) {
	store, repo, _ := newScorerStore(t)
	seedUser(t, repo.pool, 7, "seven@elitea.ai")
	ctx := testContext(t)
	appID, versionID, err := store.EnsureScorer(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), "code-fff", scorerProgram)
	require.NoError(t, err)

	runtime, err := NewEvalRuntimeStore(repo.pool, nil)
	require.NoError(t, err)
	conversation, _, err := runtime.PrepareConversation(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationID(appID), objectids.ApplicationVersionID(versionID), "Evaluation run 1, case 2, dimension 3")
	require.NoError(t, err)

	var source string
	var hidden bool
	require.NoError(t, repo.pool.QueryRow(ctx, `
SELECT source, COALESCE(meta ->> 'is_hidden', '') = 'true' FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`,
		conversation).Scan(&source, &hidden))
	require.Equal(t, EvalConversationSource, source)
	require.True(t, hidden, "an evaluation conversation must be hidden from the chat list")

	// A caller cannot make one: the source is server owned.
	_, err = NewConversationsRepo(repo.pool).Create(ctx, testProjectID, conversations.Conversation{Name: "x", Source: "evaluation"})
	require.Equal(t, 400, apiStatus(err), "create: %v", err)

	runtime.ForgetConversation(ctx, objectids.ProjectIDFromTestNumber(1), conversation)
	var left int
	require.NoError(t, repo.pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`, conversation).Scan(&left))
	require.Zero(t, left, "the validation's conversation must be deleted")
}
