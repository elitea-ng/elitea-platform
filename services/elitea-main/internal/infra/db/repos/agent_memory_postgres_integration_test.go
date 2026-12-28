package repos

// The agent memory list against the real ledgered schema (#1608).
//
// The list's WHERE text carries ILIKE wildcards ('%'). It was once spliced
// through fmt.Sprintf, which read them as verbs and sent SQL that did not
// parse, so every list answered 500 while the handler tests, on a fake
// store, passed. This runs the real query. It SKIPS without
// ELITEA_TEST_DATABASE_URL, and a skip prints the same `ok`, so it asserts
// rows a skip could not have produced.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

func TestListMemory_RunsTheRealQueryWithEveryFilter(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project, application := objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(990161)
	_, err := pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.agent_memory_entries WHERE application_id = $1`, application)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.agent_memory_entries (application_id, kind, content, subject_user_id, status, written_by_kind)
VALUES ($1, 'preference', 'Prefers 100% short answers', '00000000-0000-0000-0000-000000000007', 'active', 'agent'),
       ($1, 'fact', 'Uses Go', NULL, 'pending', 'person')`, application)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.agent_memory_entries WHERE application_id = $1`, application)
	})

	store := &AgentMemory{pool: pool}
	manager := AgentMemoryViewer{UserID: objectids.UserIDFromTestNumber(1), Manager: true}

	rows, total, err := store.ListMemory(ctx, project, application, manager, AgentMemoryFilter{})
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Len(t, rows, 2)

	// The search escapes its own wildcard: "100%" matches the text, not everything.
	rows, total, err = store.ListMemory(ctx, project, application, manager, AgentMemoryFilter{Query: "100%"})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Equal(t, "Prefers 100% short answers", rows[0].Content)

	rows, _, err = store.ListMemory(ctx, project, application, manager, AgentMemoryFilter{
		Source: "person", Status: "pending", Kind: "fact",
		CreatedAfter: time.Now().Add(-time.Hour), CreatedBefore: time.Now().Add(time.Hour), Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "Uses Go", rows[0].Content)

	// A person who is not a manager does not see a note about someone else.
	_, total, err = store.ListMemory(ctx, project, application, AgentMemoryViewer{UserID: objectids.UserIDFromTestNumber(3)}, AgentMemoryFilter{})
	require.NoError(t, err)
	require.Equal(t, 1, total)
}

// Issue 1660: the auto limit holds at run time. A version that reached the
// store with write auto (import, fork, publish, a later tier raise) runs as
// auto_attended once the agent's tier is above the limit.
func TestCapAutoWriteDowngradesAboveTheLimitAtRunTime(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(1)
	application := objectids.ApplicationIDFromTestNumber(990185)
	store := &AgentMemory{pool: pool}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM elitea_lifecycle.agent_registry WHERE tenant_project_id = '00000000-0000-0000-0000-000000000001' AND application_id = $1`, application)
		_, _ = pool.Exec(context.Background(), `DELETE FROM centry.platform_config WHERE section = 'agent_lifecycle' AND key = 'memory_auto_max_tier'`)
	})
	auto := agentmemory.Settings{Enabled: true, Write: agentmemory.WriteAuto}
	setTier := func(tier string) {
		_, err := pool.Exec(ctx, `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier)
VALUES ('00000000-0000-0000-0000-000000000001', $1, $2)
ON CONFLICT (tenant_project_id, application_id) DO UPDATE SET risk_tier = $2`, application, tier)
		require.NoError(t, err)
	}

	// No registry row is low: auto stays (the default limit is medium).
	require.Equal(t, agentmemory.WriteAuto, store.capAutoWrite(ctx, project, application, auto).Write)
	setTier("medium")
	require.Equal(t, agentmemory.WriteAuto, store.capAutoWrite(ctx, project, application, auto).Write)
	// A later tier raise above the limit: the run downgrades.
	setTier("high")
	got := store.capAutoWrite(ctx, project, application, auto)
	require.Equal(t, agentmemory.WriteAutoAttended, got.Write)
	require.True(t, got.Enabled, "only the write mode changes")
	// A mode that is not auto is never touched.
	review := agentmemory.Settings{Enabled: true, Write: agentmemory.WriteReview}
	require.Equal(t, agentmemory.WriteReview, store.capAutoWrite(ctx, project, application, review).Write)
	// Raising the limit lifts it again.
	_, err := pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('agent_lifecycle', 'memory_auto_max_tier', '"critical"', now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = '"critical"'`)
	require.NoError(t, err)
	require.Equal(t, agentmemory.WriteAuto, store.capAutoWrite(ctx, project, application, auto).Write)
}

func TestPostgresCapAutoWriteForAgentsUsesMaxRiskTier(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(1)
	rootApp, nestedApp := objectids.ApplicationIDFromTestNumber(990186), objectids.ApplicationIDFromTestNumber(990187)
	store := &AgentMemory{pool: pool}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM elitea_lifecycle.agent_registry WHERE tenant_project_id = '00000000-0000-0000-0000-000000000001' AND application_id IN ($1, $2)`, rootApp, nestedApp)
		_, _ = pool.Exec(context.Background(), `DELETE FROM centry.platform_config WHERE section = 'agent_lifecycle' AND key = 'memory_auto_max_tier'`)
	})
	auto := agentmemory.Settings{Enabled: true, Write: agentmemory.WriteAuto}
	setTier := func(appID objectids.ApplicationID, tier string) {
		_, err := pool.Exec(ctx, `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier)
VALUES ('00000000-0000-0000-0000-000000000001', $1, $2)
ON CONFLICT (tenant_project_id, application_id) DO UPDATE SET risk_tier = $2`, appID, tier)
		require.NoError(t, err)
	}
	// Low root + low nested -> stays auto (default limit is medium).
	setTier(rootApp, "low")
	setTier(nestedApp, "low")
	require.Equal(t, agentmemory.WriteAuto, store.capAutoWriteForAgents(ctx, project, []objectids.ApplicationID{rootApp, nestedApp}, auto).Write)

	// High root + low nested -> downgraded to auto_attended (no laundering through low child).
	setTier(rootApp, "high")
	require.Equal(t, agentmemory.WriteAutoAttended, store.capAutoWriteForAgents(ctx, project, []objectids.ApplicationID{rootApp, nestedApp}, auto).Write)

	// Low root + high nested -> downgraded to auto_attended.
	setTier(rootApp, "low")
	setTier(nestedApp, "high")
	require.Equal(t, agentmemory.WriteAutoAttended, store.capAutoWriteForAgents(ctx, project, []objectids.ApplicationID{rootApp, nestedApp}, auto).Write)

	// FU353-02: low root -> high intermediate hop -> low nested -> downgraded to auto_attended.
	midApp := objectids.ApplicationIDFromTestNumber(990191)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM elitea_lifecycle.agent_registry WHERE tenant_project_id = '00000000-0000-0000-0000-000000000001' AND application_id = $1`, midApp)
	})
	setTier(rootApp, "low")
	setTier(midApp, "high")
	setTier(nestedApp, "low")
	require.Equal(t, agentmemory.WriteAutoAttended, store.capAutoWriteForAgents(ctx, project, []objectids.ApplicationID{rootApp, midApp, nestedApp}, auto).Write)
}

func TestPostgresNestedAgentMemoryIsolationAndOptOut(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project, rootApp, nestedApp, siblingApp := objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(990188), objectids.ApplicationIDFromTestNumber(990189), objectids.ApplicationIDFromTestNumber(990190)
	store, err := ComposeAgentMemory(pool)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.agent_memory_entries WHERE application_id IN ($1, $2, $3)`, rootApp, nestedApp, siblingApp)
		_, _ = pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.agent_memory_subject_optouts WHERE application_id IN ($1, $2, $3)`, rootApp, nestedApp, siblingApp)
	})
	run := storage.AgentMemoryRun{
		ProjectID:                  project,
		ApplicationID:              nestedApp,
		DelegatedFromApplicationID: rootApp,
		ActorID:                    objectids.UserIDFromTestNumber(7),
		ConversationUUID:           "11111111-1111-4111-8111-111111111111",
		ExecutionID:                "exec-fu353-iso",
		Settings:                   agentmemory.DefaultNew,
		Attended:                   false,
		Present:                    map[objectids.UserID]string{objectids.UserIDFromTestNumber(7): "Dana"},
	}
	id, err := store.InsertAgentMemory(ctx, run, storage.AgentMemoryWrite{
		Kind: agentmemory.KindFact, Content: "nested only fact", Status: agentmemory.StatusActive,
	})
	require.NoError(t, err)
	require.True(t, id.Valid())

	// Only nestedApp sees the entry; rootApp and siblingApp see none.
	nestedEntries, err := store.ActiveAgentMemory(ctx, project, nestedApp)
	require.NoError(t, err)
	require.Len(t, nestedEntries, 1)
	rootEntries, err := store.ActiveAgentMemory(ctx, project, rootApp)
	require.NoError(t, err)
	require.Empty(t, rootEntries)
	siblingEntries, err := store.ActiveAgentMemory(ctx, project, siblingApp)
	require.NoError(t, err)
	require.Empty(t, siblingEntries)

	// Root cannot forget nestedApp's entry.
	rootRun := run
	rootRun.ApplicationID = rootApp
	forgotten, err := store.ForgetAgentMemory(ctx, rootRun, id)
	require.NoError(t, err)
	require.False(t, forgotten)

	// Opt-out on nestedApp blocks about_user writes to nestedApp.
	_, err = pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.agent_memory_subject_optouts (application_id, user_id) VALUES ($1, $2)`, nestedApp, objectids.UserIDFromTestNumber(7))
	require.NoError(t, err)
	_, err = store.InsertAgentMemory(ctx, run, storage.AgentMemoryWrite{
		Kind: agentmemory.KindPreference, Content: "prefers yaml", SubjectUserID: objectids.UserIDFromTestNumber(7), Status: agentmemory.StatusPending,
	})
	require.ErrorIs(t, err, storage.ErrAgentMemorySubjectOptedOut)

	// Nested target itself can forget its own entry.
	forgotten, err = store.ForgetAgentMemory(ctx, run, id)
	require.NoError(t, err)
	require.True(t, forgotten)
}

// Issue 3920: approve-all moves the pending entries of one agent in one
// transaction, each with a new version and the audit event of a single
// approval; a call is capped and says whether more are left. Without the
// pending filter an active entry would get a new version too; without the cap
// one call would move every entry.
func TestApproveAllMemoryMovesPendingEntriesCappedAndAudited(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project, application := objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(990391)
	store, err := ComposeAgentMemory(pool)
	require.NoError(t, err)
	clean := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.agent_memory_entries WHERE application_id = $1`, application)
	}
	clean()
	t.Cleanup(clean)
	other := objectids.UserIDFromTestNumber(8)
	_, err = pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.agent_memory_entries (application_id, kind, content, subject_user_id, status, written_by_kind)
SELECT $1, 'fact', 'pending ' || g, NULL, 'pending', 'person' FROM generate_series(1, $2) g`, application, MaxApproveAll+3)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.agent_memory_entries (application_id, kind, content, subject_user_id, status, written_by_kind)
VALUES ($1, 'fact', 'about someone else', $2, 'pending', 'person'), ($1, 'fact', 'already active', NULL, 'active', 'person')`, application, other)
	require.NoError(t, err)

	// A person who is not a manager does not move an entry about someone else.
	viewer := AgentMemoryViewer{UserID: objectids.UserIDFromTestNumber(1)}
	first, err := store.ApproveAllMemory(ctx, project, application, viewer, "")
	require.NoError(t, err)
	require.Equal(t, MaxApproveAll, first.Approved)
	require.True(t, first.More)
	second, err := store.ApproveAllMemory(ctx, project, application, viewer, "")
	require.NoError(t, err)
	require.Equal(t, 3, second.Approved)
	require.False(t, second.More)

	var pending, versions int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.agent_memory_entries
		WHERE application_id = $1 AND status = 'pending'`, application).Scan(&pending))
	require.Equal(t, 1, pending, "the entry about someone else stays pending")
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.agent_memory_entry_versions v
		JOIN p_00000000000000000000000000000001.agent_memory_entries e ON e.id = v.entry_id
		WHERE e.application_id = $1 AND e.content = 'already active'`, application).Scan(&versions))
	require.Zero(t, versions, "an active entry is not touched")

	// A manager moves the one about someone else.
	manager := AgentMemoryViewer{UserID: objectids.UserIDFromTestNumber(1), Manager: true}
	third, err := store.ApproveAllMemory(ctx, project, application, manager, "")
	require.NoError(t, err)
	require.Equal(t, 1, third.Approved)
}

// Without the restore filter every pending entry of the project is listed; without
// the permission rule an agent that the person may not approve for is listed;
// without the live count the number does not go down after an approval.
func TestPendingMemoryAgentsListsRestoredAgentsWithTheLiveCount(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(1)
	person, stranger := objectids.UserIDFromTestNumber(990211), objectids.UserIDFromTestNumber(990212)
	store, err := ComposeAgentMemory(pool)
	require.NoError(t, err)
	var application objectids.ApplicationID
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.applications (name, description, owner_id, created_at, updated_at)
VALUES ('waiting memory agent', '', $1, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, project).Scan(&application))
	clean := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.agent_memory_entries WHERE application_id = $1`, application)
		_, _ = pool.Exec(context.Background(), `DELETE FROM centry.project_backup_jobs WHERE created_by = $1`, person)
		_, _ = pool.Exec(context.Background(), `DELETE FROM p_00000000000000000000000000000001.applications WHERE id = $1`, application)
	}
	t.Cleanup(clean)
	_, err = pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.agent_memory_entries (application_id, kind, content, subject_user_id, status, written_by_kind, written_by_user_id)
VALUES ($1, 'fact', 'restored one', NULL, 'pending', 'person', $2), ($1, 'fact', 'restored two', NULL, 'pending', 'person', $2),
       ($1, 'fact', 'written by somebody else', NULL, 'pending', 'person', $3),
       ($1, 'fact', 'already active', NULL, 'active', 'person', $2)`, application, person, stranger)
	require.NoError(t, err)
	var restoreID string
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO centry.project_backup_jobs (project_guid, kind, state, created_by, target_mode, target_project_guid, started_at, finished_at)
VALUES ($1, 'restore', 'succeeded', $2, 'this_project', $1, now() - interval '1 hour', now() + interval '1 hour') RETURNING id::text`,
		project, person).Scan(&restoreID))

	listed, err := store.PendingMemoryAgents(ctx, project, restoreID, person, true)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, application, listed[0].ID)
	require.Equal(t, "waiting memory agent", listed[0].Name)
	require.Equal(t, 2, listed[0].Count, "only the entries that the restore wrote")

	none, err := store.PendingMemoryAgents(ctx, project, restoreID, person, false)
	require.NoError(t, err)
	require.Empty(t, none, "a person who neither owns the agent nor holds the approve permission sees none")

	_, err = store.ApproveAllMemory(ctx, project, application, AgentMemoryViewer{UserID: person}, restoreID)
	require.NoError(t, err)
	after, err := store.PendingMemoryAgents(ctx, project, restoreID, person, true)
	require.NoError(t, err)
	require.Empty(t, after, "the agent leaves the list when nothing waits")
}
