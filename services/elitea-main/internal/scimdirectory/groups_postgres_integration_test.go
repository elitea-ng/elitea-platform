package scimdirectory

// Group provisioning against a real PostgreSQL.
//
// Every table here is created from the statement the deployed migration
// carries: `auth_core__*` and `centry.project` in the shape
// internal/infra/db/migrations/001_initial.sql creates them, and the two SCIM
// tables from shared migration 0098's own file. A test that built its own
// convenient schema would prove a copy nobody deploys.
//
// What is asserted is the ROW STATE after each call — who holds which role on
// which project — and not the SQL that produced it. The takeover defect this
// repository already carries a note about survived every unit test because the
// test asserted a guard's SQL string rather than what the guard matched.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

/* ── the grant ─────────────────────────────────────────────────────────── */

// A push gives the members the AUTHORED role, and records that it was the push
// that gave it.
func TestAPushGrantsTheAuthoredRoleAndRecordsThatItGaveIt(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)

	group, err := store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)
	require.True(t, holdsRole(t, pool, project, alice, "editor"))
	require.Len(t, group.Members, 1)
	require.True(t, group.Members[0].Granted)
	require.Equal(t, "alice@corp.com", group.Members[0].UserName)
}

// A group with no binding is refused. This is the assertion behind `POST
// /Groups` answering 400 rather than provisioning a project: a push chooses the
// members and never the project.
func TestAGroupWithNoBindingIsRefused(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)

	_, err := store.LookupGroup(context.Background(), "grp-1", "Finance")
	require.ErrorIs(t, err, ErrNoBinding)
}

// The first push matches on the NAME, and remembers the external id; the second
// matches on the external id, so a rename at the identity provider lands on the
// binding it belongs to.
func TestABindingIsFoundByNameFirstAndByExternalIdAfterwards(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "viewer")
	require.NoError(t, err)

	found, err := store.LookupGroup(ctx, "grp-1", "Platform Team")
	require.NoError(t, err)
	require.Equal(t, binding.ID, found.ID)
	require.NoError(t, store.AdoptGroup(ctx, found.ID, "grp-1", "Platform Team"))

	renamed, err := store.LookupGroup(ctx, "grp-1", "Core Platform")
	require.NoError(t, err)
	require.Equal(t, binding.ID, renamed.ID)
}

/* ── the revoke, and what it must not touch ────────────────────────────── */

// The member the group gave the role to loses it.
func TestAMemberDroppedFromTheGroupLosesTheRoleTheGroupGaveThem(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	require.NoError(t, err)
	require.False(t, holdsRole(t, pool, project, alice, "editor"))
}

// THE ONE THAT MATTERS. A person an administrator added to the project keeps
// their access when the identity provider stops naming them — including when
// the group's push had listed them, which is how a real deployment looks after
// the first sync.
func TestAMemberAddedByHandSurvivesEveryGroupSync(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	bob := seedUser(t, pool, "bob@corp.com")
	grantRoleByHand(t, pool, project, alice, "editor")

	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	// The first push names both of them, so the group CLAIMS Alice without
	// having granted her.
	group, err := store.ReplaceGroupMembers(ctx, binding.ID, []int{alice, bob})
	require.NoError(t, err)
	require.False(t, memberOf(group, alice).Granted)
	require.True(t, memberOf(group, bob).Granted)

	// Both leave the group.
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	require.NoError(t, err)
	require.True(t, holdsRole(t, pool, project, alice, "editor"),
		"a membership the group did not create must survive the sync")
	require.False(t, holdsRole(t, pool, project, bob, "editor"))
}

// A re-push of a member the group already granted must not downgrade the ledger
// to "was already a member". If it did, the membership would become permanent:
// the revoke path leaves such rows alone.
func TestARepushDoesNotTurnAGrantIntoAMembershipTheGroupMerelyFound(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)

	for range 3 {
		_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
		require.NoError(t, err)
	}
	_, err = store.RemoveGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)
	require.False(t, holdsRole(t, pool, project, alice, "editor"))
}

// The project owner keeps their role. A project whose owner holds no role on it
// is one nobody can administer, and no identity provider push should be able to
// produce that.
func TestTheProjectOwnerKeepsTheirRoleWhenTheGroupDropsThem(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	owner := seedUser(t, pool, "owner@corp.com")
	project := seedProject(t, pool, "Platform", owner)
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "admin")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{owner})
	require.NoError(t, err)
	require.True(t, holdsRole(t, pool, project, owner, "admin"))

	group, err := store.ReplaceGroupMembers(ctx, binding.ID, nil)
	require.NoError(t, err)
	// The group no longer claims them…
	require.Empty(t, group.Members)
	// …and they still hold the role.
	require.True(t, holdsRole(t, pool, project, owner, "admin"))
}

// Two groups bound to the same project role hold their claims independently.
// One of them letting go must not take the other's member away.
func TestASecondGroupsClaimKeepsAMembershipAlive(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	first, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	second, err := store.CreateBinding(ctx, "Release Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)

	_, err = store.ReplaceGroupMembers(ctx, first.ID, []int{alice})
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, second.ID, []int{alice})
	require.NoError(t, err)

	_, err = store.ReplaceGroupMembers(ctx, first.ID, nil)
	require.NoError(t, err)
	require.True(t, holdsRole(t, pool, project, alice, "editor"),
		"the other binding still claims this membership")

	_, err = store.ReplaceGroupMembers(ctx, second.ID, nil)
	require.NoError(t, err)
	require.False(t, holdsRole(t, pool, project, alice, "editor"))
}

// A ledger row that only CLAIMS a membership must not keep it alive.
//
// The revoke asks whether another binding still GRANTS the membership, which is
// the same question the grant side asks. Asking merely whether another row
// mentions it strands the membership: nothing grants it, and no push can take
// it away.
func TestAClaimThatGrantedNothingDoesNotStrandAMembership(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	grantRoleByHand(t, pool, project, alice, "editor")

	first, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	// The first group finds the membership rather than granting it.
	group, err := store.ReplaceGroupMembers(ctx, first.ID, []int{alice})
	require.NoError(t, err)
	require.False(t, memberOf(group, alice).Granted)

	// An administrator then removes the membership by hand.
	_, err = pool.Exec(ctx,
		`DELETE FROM auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`,
		project, alice)
	require.NoError(t, err)

	// A second group pushes her, and this time the push CREATES it.
	second, err := store.CreateBinding(ctx, "Release Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	group, err = store.ReplaceGroupMembers(ctx, second.ID, []int{alice})
	require.NoError(t, err)
	require.True(t, memberOf(group, alice).Granted)

	// The group that granted it lets go. The first group's row claims her but
	// granted nothing, so it must not hold the membership open.
	_, err = store.ReplaceGroupMembers(ctx, second.ID, nil)
	require.NoError(t, err)
	require.False(t, holdsRole(t, pool, project, alice, "editor"),
		"a claim that granted nothing must not keep the membership alive")
}

/* ── one PATCH, one transaction ────────────────────────────────────────── */

// A PATCH is sent once. An operation that lands while a later one is refused is
// a change the client believes it did not make, and nothing will send it again.
func TestAPatchWhoseLaterOperationFailsLeavesNothingBehind(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	bob := seedUser(t, pool, "bob@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	// The role goes away between the grant and the patch, so the SECOND
	// operation below cannot be applied.
	_, err = pool.Exec(ctx,
		`DELETE FROM auth_core__project_role WHERE project_id = $1 AND name = 'editor'`, project)
	require.NoError(t, err)

	_, err = store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{
		{Kind: GroupRemoveMembers, Members: []int{alice}},
		{Kind: GroupAddMembers, Members: []int{bob}},
	})
	var missing RoleMissingError
	require.ErrorAs(t, err, &missing)

	// The removal in the first operation was rolled back with the failure.
	group, err := store.GetGroup(ctx, binding.ID)
	require.NoError(t, err)
	require.Len(t, group.Members, 1)
	require.Equal(t, alice, group.Members[0].UserID)
}

// The operations of one PATCH are applied IN ORDER, which is what makes the
// add/remove delta an identity provider sends mean what it says.
func TestThePatchOperationsAreAppliedInOrder(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	bob := seedUser(t, pool, "bob@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	group, err := store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{
		{Kind: GroupAddMembers, Members: []int{bob}},
		{Kind: GroupRemoveMembers, Members: []int{alice}},
		{Kind: GroupRename, DisplayName: "Core Platform"},
	})
	require.NoError(t, err)
	require.Equal(t, "Core Platform", group.DisplayName)
	require.Len(t, group.Members, 1)
	require.Equal(t, bob, group.Members[0].UserID)
	require.True(t, holdsRole(t, pool, project, bob, "editor"))
	require.False(t, holdsRole(t, pool, project, alice, "editor"))
}

/* ── the roles a project really has ────────────────────────────────────── */

// The binding editor's role control reads THIS, not the general role listing,
// which answers a hardcoded admin/editor/viewer for a project with no roles. A
// picker fed by that offers a role the save then refuses.
func TestProjectRoleNamesAnswersWhatTheProjectHas(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	roles, err := store.ProjectRoleNames(ctx, objectids.ProjectIDFromInt64(int64(project)))
	require.NoError(t, err)
	require.Equal(t, []string{"admin", "editor", "viewer", "system"}, roles)

	// A project with no roles answers an EMPTY list rather than a default set.
	_, err = pool.Exec(ctx, `DELETE FROM auth_core__project_role WHERE project_id = $1`, project)
	require.NoError(t, err)
	roles, err = store.ProjectRoleNames(ctx, objectids.ProjectIDFromInt64(int64(project)))
	require.NoError(t, err)
	require.Empty(t, roles)

	_, err = store.ProjectRoleNames(ctx, 4242)
	require.ErrorAs(t, err, &UnknownProjectError{})
}

/* ── deleting a group is not deleting a project ────────────────────────── */

func TestDeletingAGroupWithdrawsItsAccessAndLeavesTheProjectStanding(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	bob := seedUser(t, pool, "bob@corp.com")
	grantRoleByHand(t, pool, project, bob, "editor")

	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice, bob})
	require.NoError(t, err)

	require.NoError(t, store.DeleteGroup(ctx, binding.ID))

	require.True(t, projectExists(t, pool, project), "a group deletion must not delete the project")
	require.False(t, holdsRole(t, pool, project, alice, "editor"))
	require.True(t, holdsRole(t, pool, project, bob, "editor"),
		"the member added by hand keeps the access nobody took from them")
	_, err = store.GetGroup(ctx, binding.ID)
	require.ErrorIs(t, err, ErrNotFound)
	// The ledger went with the binding rather than outliving it.
	require.Equal(t, 0, ledgerRows(t, pool))
}

/* ── re-authoring a binding moves the access it granted ────────────────── */

func TestRebindingAGroupMovesTheAccessItGranted(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	other := seedProject(t, pool, "Research", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	// Same group, another project and another role.
	moved, err := store.UpdateBinding(ctx, binding.ID, "Platform Team", objectids.ProjectIDFromInt64(int64(other)), "viewer")
	require.NoError(t, err)
	require.Equal(t, int64(other), moved.ProjectID.Int64())
	require.False(t, holdsRole(t, pool, project, alice, "editor"),
		"the access the old binding granted is withdrawn")
	require.True(t, holdsRole(t, pool, other, alice, "viewer"),
		"and re-applied under the role the binding now names")
}

/* ── what a binding refuses to be ──────────────────────────────────────── */

func TestABindingIsRefusedWhenTheProjectOrTheRoleDoesNotExist(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)

	_, err := store.CreateBinding(ctx, "Ghost", 4242, "editor")
	require.ErrorAs(t, err, &UnknownProjectError{})

	_, err = store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "auditor")
	var missing RoleMissingError
	require.ErrorAs(t, err, &missing)
	require.Equal(t, "auditor", missing.RoleName)
	require.Equal(t, int64(project), missing.ProjectID.Int64())

	_, err = store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	// One binding per group name, case-insensitively: two would make the first
	// push resolve to a project chosen at random from the two.
	_, err = store.CreateBinding(ctx, "platform team", objectids.ProjectIDFromInt64(int64(project)), "viewer")
	require.ErrorIs(t, err, ErrConflict)
}

// A binding that names a role the project HAD when it was authored, and no
// longer has, refuses the push rather than granting something else.
func TestAPushIsRefusedWhenTheBoundRoleHasBeenRemovedFromTheProject(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)

	_, err = pool.Exec(ctx,
		`DELETE FROM auth_core__project_role WHERE project_id = $1 AND name = 'editor'`, project)
	require.NoError(t, err)

	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	var missing RoleMissingError
	require.ErrorAs(t, err, &missing)
	require.Equal(t, "editor", missing.RoleName)
}

/* ── resolving a member ────────────────────────────────────────────────── */

func TestAMemberIsResolvedByIdExternalIdOrAddressAndRefusedOtherwise(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	alice := seedUser(t, pool, "alice@corp.com")
	_, err := pool.Exec(ctx,
		`INSERT INTO elitea_auth.scim_users (user_id, external_id) VALUES ($1, '00u1abc')`, alice)
	require.NoError(t, err)

	for _, value := range []string{fmt.Sprint(alice), "00u1abc", "ALICE@CORP.COM"} {
		resolved, err := store.ResolveMember(ctx, value)
		require.NoError(t, err, "value %q", value)
		require.Equal(t, alice, resolved)
	}

	_, err = store.ResolveMember(ctx, "nobody@corp.com")
	require.ErrorAs(t, err, &UnknownMemberError{})

	// N3: a platform principal resolves WITH a refusal (by address or by id),
	// so a grant can refuse it and a removal can still name it.
	system := seedUser(t, pool, "system_user_5@centry.user")
	for _, value := range []string{"system_user_5@centry.user", fmt.Sprint(system)} {
		resolved, err := store.ResolveMember(ctx, value)
		require.ErrorIs(t, err, ErrProtected, value)
		require.Equal(t, system, resolved)
	}
}

// A numeric member value can name one account by id and another by external id.
// Choosing either would put somebody in a project they are not in.
func TestAMemberValueThatNamesTwoAccountsIsRefused(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	alice := seedUser(t, pool, "alice@corp.com")
	bob := seedUser(t, pool, "bob@corp.com")
	_, err := pool.Exec(ctx,
		`INSERT INTO elitea_auth.scim_users (user_id, external_id) VALUES ($1, $2)`,
		bob, fmt.Sprint(alice))
	require.NoError(t, err)

	_, err = store.ResolveMember(ctx, fmt.Sprint(alice))
	require.ErrorAs(t, err, &AmbiguousMemberError{})
}

/* ── the listing and its filter ────────────────────────────────────────── */

func TestAGroupListingAnswersTheFilterItWasGiven(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	_, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.CreateBinding(ctx, "Release Team", objectids.ProjectIDFromInt64(int64(project)), "viewer")
	require.NoError(t, err)

	filter, err := ParseGroupFilter(`displayName eq "platform team"`)
	require.NoError(t, err)
	groups, total, err := store.ListGroups(ctx, filter, 1, 10)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Equal(t, "Platform Team", groups[0].DisplayName)
	require.Equal(t, "Platform", groups[0].ProjectName)

	all, total, err := store.ListGroups(ctx, Filter{}, 1, 10)
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Len(t, all, 2)
}

/* ── helpers ───────────────────────────────────────────────────────────── */

func memberOf(group Group, userID int) GroupMember {
	for _, member := range group.Members {
		if member.UserID == userID {
			return member
		}
	}
	return GroupMember{}
}

func seedUser(t *testing.T, pool *pgxpool.Pool, email string) int {
	t.Helper()
	var id int
	require.NoError(t, pool.QueryRow(context.Background(),
		`INSERT INTO auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id))
	return id
}

// seedProject creates a project with the four roles projectprovisioning gives
// every project, so a binding here names the same roles a real deployment has.
func seedProject(t *testing.T, pool *pgxpool.Pool, name string, ownerID int) int {
	t.Helper()
	ctx := context.Background()
	var id int
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO centry.project (name, owner_id, keycloak_groups, create_success)
		 VALUES ($1, $2, '{}'::json, true) RETURNING id`, name, ownerID).Scan(&id))
	for _, role := range []string{"admin", "editor", "viewer", "system"} {
		_, err := pool.Exec(ctx,
			`INSERT INTO auth_core__project_role (project_id, name) VALUES ($1, $2)`, id, role)
		require.NoError(t, err)
	}
	return id
}

func grantRoleByHand(t *testing.T, pool *pgxpool.Pool, projectID, userID int, role string) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
		 SELECT $1, $2, id FROM auth_core__project_role WHERE project_id = $1 AND name = $3`,
		projectID, userID, role)
	require.NoError(t, err)
}

func holdsRole(t *testing.T, pool *pgxpool.Pool, projectID, userID int, role string) bool {
	t.Helper()
	var holds bool
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT EXISTS (
		     SELECT 1 FROM auth_core__project_user_role AS membership
		     JOIN auth_core__project_role AS role ON role.id = membership.role_id
		     WHERE membership.project_id = $1 AND membership.user_id = $2 AND role.name = $3
		 )`, projectID, userID, role).Scan(&holds))
	return holds
}

func projectExists(t *testing.T, pool *pgxpool.Pool, projectID int) bool {
	t.Helper()
	var exists bool
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, projectID).Scan(&exists))
	return exists
}

func ledgerRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_auth.scim_group_members`).Scan(&count))
	return count
}

/* ── database bootstrap ────────────────────────────────────────────────── */

func newGroupPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	require.NoError(t, err)
	require.NoError(t, adminPool.Ping(ctx))

	databaseName := fmt.Sprintf("elitea_scim_groups_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	_, err = adminPool.Exec(ctx, "CREATE DATABASE "+quoted)
	require.NoError(t, err)

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	require.NoError(t, err)

	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated database: %v", err)
		}
		adminPool.Close()
	})

	// The tables this package reads and writes, in the shape
	// internal/infra/db/migrations/001_initial.sql creates them. They are
	// restated rather than read from that file because it is a thousand
	// statements of unrelated schema; a drift in these columns fails every test
	// here rather than passing quietly.
	_, err = pool.Exec(ctx, `
		CREATE SCHEMA centry;
		CREATE TABLE auth_core__user (
			id SERIAL PRIMARY KEY,
			email TEXT UNIQUE,
			name TEXT,
			last_login TIMESTAMP,
			suspended BOOLEAN NOT NULL DEFAULT false
		);
		CREATE TABLE auth_core__project_role (
			id SERIAL PRIMARY KEY,
			project_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			UNIQUE (project_id, name)
		);
		CREATE TABLE auth_core__project_user_role (
			id SERIAL PRIMARY KEY,
			project_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL REFERENCES auth_core__user(id) ON DELETE CASCADE,
			role_id INTEGER NOT NULL REFERENCES auth_core__project_role(id) ON DELETE CASCADE,
			UNIQUE (project_id, user_id, role_id)
		);
		CREATE TABLE centry.project (
			id SERIAL PRIMARY KEY,
			name VARCHAR(256) NOT NULL,
			owner_id INTEGER NOT NULL,
			keycloak_groups JSON NOT NULL,
			create_success BOOLEAN NOT NULL DEFAULT false,
			suspended BOOLEAN NOT NULL DEFAULT false
		)`)
	require.NoError(t, err)

	for _, file := range []string{
		"../../migrations/shared/0096_scim_provisioning.sql",
		"../../migrations/shared/0098_scim_group_bindings.sql",
		"../../migrations/shared/0291_scim_administration_role_bindings.sql",
	} {
		migration, err := os.ReadFile(file)
		require.NoError(t, err, "the migration file must be readable: this test proves IT, not a copy of it")
		_, err = pool.Exec(ctx, string(migration))
		require.NoError(t, err)
		// Applying it twice must be a no-op, which is what a partially applied
		// deployment does on its next release.
		_, err = pool.Exec(ctx, string(migration))
		require.NoError(t, err, "%s must be idempotent", file)
	}

	return pool
}

func TestAPatchCanReplaceAGroupsExternalIDInTheSameTransactionAsMembers(t *testing.T) {
	pool := newGroupPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)

	group, err := store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{
		{Kind: GroupSetExternalID, ExternalID: "grp-9"},
		{Kind: GroupAddMembers, Members: []int{alice}},
	})
	require.NoError(t, err)
	require.Equal(t, "grp-9", group.ExternalID)
	require.Len(t, group.Members, 1)

	group, err = store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{
		{Kind: GroupSetExternalID, ExternalID: ""},
	})
	require.NoError(t, err)
	require.Equal(t, "", group.ExternalID)
}

/* ── personal-memory cleanup (worker unit M9) ──────────────────────────── */

type probeMemoryJournal struct{ rows *[][2]int64 }

func (p probeMemoryJournal) EnqueueMemoryUsers(_ context.Context, _ pgx.Tx, projectID objectids.ProjectID, userIDs ...int64) (string, error) {
	for _, id := range userIDs {
		*p.rows = append(*p.rows, [2]int64{projectID.Int64(), id})
	}
	return "memory_user", nil
}

// A person whose LAST role in the project a group withdraws has left it, and
// their personal memories there are journaled (one call for all of them); a
// person who keeps a role, or whom the group never granted, has not.
func TestAGroupWithdrawalThatEndsAMembershipJournalsTheMemoryCleanup(t *testing.T) {
	pool := newGroupPool(t)
	var rows [][2]int64
	store := NewStore(pool).WithMemoryUserJournal(probeMemoryJournal{rows: &rows})
	ctx := context.Background()

	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	bob := seedUser(t, pool, "bob@corp.com")
	carol := seedUser(t, pool, "carol@corp.com")
	grantRoleByHand(t, pool, project, carol, "editor")

	binding, err := store.CreateBinding(ctx, "Platform Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice, bob, carol})
	require.NoError(t, err)
	// Bob also holds a second role, which the group did not give.
	grantRoleByHand(t, pool, project, bob, "admin")

	_, err = store.RemoveGroupMembers(ctx, binding.ID, []int{alice, bob, carol})
	require.NoError(t, err)
	// Alice lost her only role; Bob keeps "admin"; Carol held "editor" before
	// the group claimed her, so the membership is hers.
	require.Equal(t, [][2]int64{{int64(project), int64(alice)}}, rows)

	// Deleting a group withdraws what it gave: the same rule.
	rows = nil
	dave := seedUser(t, pool, "dave@corp.com")
	second, err := store.CreateBinding(ctx, "Release Team", objectids.ProjectIDFromInt64(int64(project)), "editor")
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, second.ID, []int{dave})
	require.NoError(t, err)
	require.NoError(t, store.DeleteGroup(ctx, second.ID))
	require.Equal(t, [][2]int64{{int64(project), int64(dave)}}, rows)
}

/* ── administration bindings (ADR-0059 R4.4a, issue 2550) ──────────────── */

// The migration keeps every project binding as it was: its id, name, project,
// role, external id and members, and it reads as a project binding.
func TestTheAdministrationMigrationKeepsEveryProjectBindingUnchanged(t *testing.T) {
	pool := newGroupPool(t)
	ctx := context.Background()
	// Back to the shape before 0291: the column and the CHECK go, project_id
	// is NOT NULL again. Then the bindings of a deployment that ran 0098.
	_, err := pool.Exec(ctx, `
		ALTER TABLE elitea_auth.scim_group_bindings DROP CONSTRAINT scim_group_bindings_mode_shape;
		ALTER TABLE elitea_auth.scim_group_bindings DROP COLUMN mode;
		ALTER TABLE elitea_auth.scim_group_bindings ALTER COLUMN project_id SET NOT NULL`)
	require.NoError(t, err)
	project := seedProject(t, pool, "Platform", 0)
	alice := seedUser(t, pool, "alice@corp.com")
	var roleID int
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM auth_core__project_role
		WHERE project_id = $1 AND name = 'editor'`, project).Scan(&roleID))
	_, err = pool.Exec(ctx, `
		INSERT INTO elitea_auth.scim_group_bindings (id, display_name, external_id, project_id, role_name)
		VALUES (41, 'Platform Team', 'grp-41', $1, 'editor'), (42, 'Viewers', '', $1, 'viewer')`, project)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO elitea_auth.scim_group_members (binding_id, user_id, role_id, granted)
		VALUES (41, $1, $2, true)`, alice, roleID)
	require.NoError(t, err)
	snapshot := func() string {
		var rows string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT string_agg(concat_ws('|', binding.id, binding.display_name, binding.external_id,
			           binding.project_id, binding.role_name, binding.created_at, binding.updated_at,
			           member.user_id, member.role_id, member.granted), ';' ORDER BY binding.id)
			  FROM elitea_auth.scim_group_bindings AS binding
			  LEFT JOIN elitea_auth.scim_group_members AS member ON member.binding_id = binding.id`).Scan(&rows))
		return rows
	}
	before := snapshot()

	migration, err := os.ReadFile("../../migrations/shared/0291_scim_administration_role_bindings.sql")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, string(migration))
	require.NoError(t, err)

	require.Equal(t, before, snapshot())
	var modes []string
	rows, err := pool.Query(ctx, `SELECT mode FROM elitea_auth.scim_group_bindings ORDER BY id`)
	require.NoError(t, err)
	modes, err = pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.Equal(t, []string{BindingModeProject, BindingModeProject}, modes)
	group, err := NewStore(pool).GetGroup(ctx, 41)
	require.NoError(t, err)
	require.Equal(t, int64(project), group.ProjectID.Int64())
	require.Equal(t, "editor", group.RoleName)
	require.Len(t, group.Members, 1)
	// The CHECK refuses the mixed shapes.
	_, err = pool.Exec(ctx, `INSERT INTO elitea_auth.scim_group_bindings (display_name, mode, project_id, role_name)
		VALUES ('Mixed', 'administration', $1, 'llm_manager')`, project)
	require.Error(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO elitea_auth.scim_group_bindings (display_name, mode, role_name)
		VALUES ('No project', 'project', 'editor')`)
	require.Error(t, err)
}

// A group change adds and removes the administration role, and each change
// writes one history row with the source `scim` and the binding id, and one
// admin.access.changed event.
func TestAGroupChangeAddsAndRemovesTheAdministrationRoleWithHistory(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	alice := seedCorpusUser(t, pool, "r44-alice@corp.example")

	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM Managers", Mode: BindingModeAdministration, RoleName: "llm_manager",
	}, nil)
	require.NoError(t, err)
	require.Equal(t, BindingModeAdministration, binding.Mode)
	require.Zero(t, binding.ProjectID)

	group, err := store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{
		{Kind: GroupAddMembers, Members: []int{alice}},
	})
	require.NoError(t, err)
	require.True(t, holdsAdminRole(t, pool, alice, "llm_manager"))
	require.True(t, memberOf(group, alice).Granted)

	_, err = store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{
		{Kind: GroupRemoveMembers, Members: []int{alice}},
	})
	require.NoError(t, err)
	require.False(t, holdsAdminRole(t, pool, alice, "llm_manager"))

	history := grantHistory(t, pool, alice, "llm_manager")
	ref := fmt.Sprint(binding.ID)
	require.Equal(t, []string{"granted|scim|" + ref, "revoked|scim|" + ref}, history)
	require.Equal(t, 2, accessEvents(t, pool, alice))
	// llm_manager is built-in, so both events name it locked (the fact R1.6
	// rates the change by).
	var locked []string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT array_agg(COALESCE(event->'data'->'access'->>'locked_roles', 'none') ORDER BY seq)
		  FROM elitea_runtime.security_audit_outbox
		 WHERE event_type = 'ai.elitea.security.v1.admin.access.changed'
		   AND event->>'subject' = $1`, fmt.Sprintf("user/%d", alice)).Scan(&locked))
	require.Equal(t, []string{`["llm_manager"]`, `["llm_manager"]`}, locked)
}

// A person removed from the group keeps the role a console grant also gives,
// or a second binding still claims.
func TestARemovedMemberKeepsTheRoleAnotherSourceGives(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	byHand := seedCorpusUser(t, pool, "r44-console@corp.example")
	twice := seedCorpusUser(t, pool, "r44-twice@corp.example")
	_, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.admin_role_grants (user_id, role_name, role_mode, action, source, actor_user_id)
		VALUES ($1, 'llm_manager', 'administration', 'granted', 'console', $1)`, byHand)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO public.auth_core__user_role (user_id, role_id)
		SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'llm_manager'`, byHand)
	require.NoError(t, err)

	first, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM A", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	second, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM B", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, first.ID, []int{byHand, twice})
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, second.ID, []int{twice})
	require.NoError(t, err)

	_, err = store.ReplaceGroupMembers(ctx, first.ID, nil)
	require.NoError(t, err)
	require.True(t, holdsAdminRole(t, pool, byHand, "llm_manager"), "a console grant must survive the group")
	require.True(t, holdsAdminRole(t, pool, twice, "llm_manager"), "the second binding still claims the role")

	require.NoError(t, store.DeleteGroup(ctx, second.ID))
	require.False(t, holdsAdminRole(t, pool, twice, "llm_manager"))
	require.True(t, holdsAdminRole(t, pool, byHand, "llm_manager"))
}

// super_admin, admin, an unassignable or as-found role, and a custom role
// that uses a built-in name, are never bound.
func TestOnlyABuiltInDeclaredRoleIsBindable(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	// A custom role named like a built-in one: the seed row goes, as on a
	// database where the custom role existed before shared 0263.
	_, err := pool.Exec(ctx, `
		DELETE FROM elitea_auth.admin_role_seeds
		WHERE role_id = (SELECT id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'llm_manager')`)
	require.NoError(t, err)
	for _, role := range []string{"super_admin", "admin", "llm_manager", "editor", "no_such_role"} {
		_, err := store.CreateBindingChecked(ctx, BindingSpec{
			DisplayName: "Group " + role, Mode: BindingModeAdministration, RoleName: role}, nil)
		var notBindable RoleNotBindableError
		require.ErrorAs(t, err, &notBindable, role)
	}
	_, err = store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "Auditors", Mode: BindingModeAdministration, RoleName: "project_administrator"}, nil)
	require.NoError(t, err)
}

// A group change that would remove the last administrator is refused whole,
// under the rule of R0.11, and nothing changes.
func TestAGroupChangeThatRemovesTheLastAdministratorIsRefused(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	root := seedCorpusUser(t, pool, "r44-root@corp.example")
	// A built-in role that holds the super_admin permission: no shipped
	// bindable role does, so the test makes one, as a later migration could.
	_, err := pool.Exec(ctx, `
		INSERT INTO public.auth_core__role (name, mode) VALUES ('r44_root', 'administration');
		INSERT INTO public.auth_core__role_permission (role_id, permission)
		SELECT id, 'admin.auth.users.super_admin' FROM public.auth_core__role WHERE name = 'r44_root';
		INSERT INTO elitea_auth.admin_role_seeds (role_id, name, mode, marker, seeded_by)
		SELECT id, name, mode, 'declared', 'test' FROM public.auth_core__role WHERE name = 'r44_root'`)
	require.NoError(t, err)
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "Roots", Mode: BindingModeAdministration, RoleName: "r44_root"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{root})
	require.NoError(t, err)
	require.True(t, holdsAdminRole(t, pool, root, "r44_root"))

	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	var refusal *adminaccess.Refusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, adminaccess.CodeLastAdministrator, refusal.Code)
	require.True(t, holdsAdminRole(t, pool, root, "r44_root"))
	group, err := store.GetGroup(ctx, binding.ID)
	require.NoError(t, err)
	require.Len(t, group.Members, 1, "the refused change leaves the ledger as it was")

	err = store.DeleteGroup(ctx, binding.ID)
	require.ErrorAs(t, err, &refusal)
	require.True(t, holdsAdminRole(t, pool, root, "r44_root"))
}

// Moving a binding from an administration role to a project role takes the
// administration role and gives the project role.
func TestMovingABindingOffAnAdministrationRoleTakesTheRole(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	alice := seedCorpusUser(t, pool, "r44-move@corp.example")
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "Movers", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	moved, err := store.UpdateBindingChecked(ctx, binding.ID, BindingSpec{
		DisplayName: "Movers", Mode: BindingModeAdministration, RoleName: "project_administrator",
		ActorUserID: int64(alice)}, nil)
	require.NoError(t, err)
	require.Equal(t, "project_administrator", moved.RoleName)
	require.False(t, holdsAdminRole(t, pool, alice, "llm_manager"))
	require.True(t, holdsAdminRole(t, pool, alice, "project_administrator"))
	var actor *int
	require.NoError(t, pool.QueryRow(ctx, `SELECT actor_user_id FROM elitea_auth.admin_role_grants
		WHERE user_id = $1 AND role_name = 'project_administrator'`, alice).Scan(&actor))
	require.NotNil(t, actor)
	require.Equal(t, alice, *actor)
}

func newAdminCorpusPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_scim_admin_roles_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	_, err = adminPool.Exec(ctx, "CREATE DATABASE "+quoted)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated database: %v", err)
		}
		adminPool.Close()
	})
	require.NoError(t, db.RunMigrations(ctx, pool))
	require.NoError(t, migrate.New(pool, migrations.Files).ApplyShared(ctx))
	return pool
}

func seedCorpusUser(t *testing.T, pool *pgxpool.Pool, email string) int {
	t.Helper()
	var id int
	require.NoError(t, pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id))
	return id
}

func holdsAdminRole(t *testing.T, pool *pgxpool.Pool, userID int, role string) bool {
	t.Helper()
	var held bool
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT EXISTS (SELECT 1 FROM public.auth_core__user_role assignment
		  JOIN public.auth_core__role role ON role.id = assignment.role_id
		 WHERE assignment.user_id = $1 AND role.mode = 'administration' AND role.name = $2)`,
		userID, role).Scan(&held))
	return held
}

func grantHistory(t *testing.T, pool *pgxpool.Pool, userID int, role string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT action || '|' || source || '|' || COALESCE(source_ref, '')
		  FROM elitea_auth.admin_role_grants
		 WHERE user_id = $1 AND role_name = $2 AND role_mode = 'administration' ORDER BY id`, userID, role)
	require.NoError(t, err)
	history, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return history
}

func accessEvents(t *testing.T, pool *pgxpool.Pool, userID int) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT count(*) FROM elitea_runtime.security_audit_outbox
		 WHERE event_type = 'ai.elitea.security.v1.admin.access.changed'
		   AND event::text LIKE '%"source": "scim"%'
		   AND event::text LIKE '%' || $1 || '%'`, fmt.Sprintf(`"user/%d"`, userID)).Scan(&count))
	return count
}

// A grant from another source of a role the group already gave is recorded,
// and the role survives the group (review finding 1).
func TestASecondGrantOfAGroupRoleSurvivesTheGroup(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	alice := seedCorpusUser(t, pool, "r44-second@corp.example")
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	created, err := rolegrants.Grant(ctx, tx, int64(alice), adminaccess.ModeAdministration, "llm_manager",
		rolegrants.Origin{Source: rolegrants.SourceOperator, Reason: "kept by hand"})
	require.NoError(t, err)
	require.False(t, created)
	require.NoError(t, tx.Commit(ctx))

	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	require.NoError(t, err)
	require.True(t, holdsAdminRole(t, pool, alice, "llm_manager"))
	ref := fmt.Sprint(binding.ID)
	require.Equal(t, []string{"granted|scim|" + ref, "granted|operator|"},
		grantHistory(t, pool, alice, "llm_manager"))
}

// A push that takes access.breakglass.review from a reviewer of a pending
// review is refused whole; a global administrator's binding delete is
// allowed and listed in the review (review finding 3).
func TestAGroupChangeObeysThePendingReviewerRule(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	bob := seedCorpusUser(t, pool, "r44-reviewer@corp.example")
	holder := seedCorpusUser(t, pool, "r44-holder@corp.example")
	root := seedCorpusUser(t, pool, "r44-approver@corp.example")
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "Auditors", Mode: BindingModeAdministration, RoleName: "security_auditor"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{bob})
	require.NoError(t, err)
	now := time.Now().UTC()
	var elevation string
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO elitea_auth.admin_elevations
    (user_id, browser_session_ref, level, path, reason_code, reason, requester_user_id, approver_user_id,
     requested_at, decision, decided_at, started_at, expires_at, ended_at, end_reason, review_state)
VALUES ($1, 920101, 'admin', 'approved', 'incident', 'a pending review', $1, $2, $3, 'approved', $3, $3, $4, $5,
        'holder', 'review_pending')
RETURNING id::text`, holder, root, now.Add(-2*time.Hour), now.Add(-time.Hour), now.Add(-90*time.Minute)).
		Scan(&elevation))
	_, err = pool.Exec(ctx, `INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, user_id, created_at)
		VALUES ($1::uuid, 'reviewer', $2, $3)`, elevation, bob, now.Add(-90*time.Minute))
	require.NoError(t, err)

	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	var refusal *adminaccess.Refusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, adminaccess.CodeElevationPendingReviewer, refusal.Code)
	require.True(t, holdsAdminRole(t, pool, bob, "security_auditor"))

	require.NoError(t, store.DeleteBindingChecked(ctx, binding.ID, int64(root), nil))
	require.False(t, holdsAdminRole(t, pool, bob, "security_auditor"))
	var changes int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.admin_elevation_items
		WHERE elevation_id = $1::uuid AND kind = 'reviewer_change' AND user_id = $2 AND actor_user_id = $3`,
		elevation, bob, root).Scan(&changes))
	require.Equal(t, 1, changes)
}

// A push to a project binding does not wait on the role-writes lock; a push
// to an administration binding does (review finding 4).
func TestOnlyAnAdministrationPushTakesTheRoleWritesLock(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	alice := seedCorpusUser(t, pool, "r44-lock@corp.example")
	var project int
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM centry.project ORDER BY id LIMIT 1`).Scan(&project))
	projectBinding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "Viewers", ProjectID: objectids.ProjectIDFromInt64(int64(project)), RoleName: "viewer"}, nil)
	require.NoError(t, err)
	adminBinding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)

	hold, release, err := adminaccess.HoldRoleWrites(ctx, pool)
	require.NoError(t, err)
	_ = hold
	defer release()

	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = store.ReplaceGroupMembers(short, projectBinding.ID, []int{alice})
	require.NoError(t, err, "a project push must not wait on the role-writes lock")

	blocked, cancelBlocked := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancelBlocked()
	_, err = store.ReplaceGroupMembers(blocked, adminBinding.ID, []int{alice})
	require.Error(t, err, "an administration push waits on the role-writes lock")
	release()
	_, err = store.ReplaceGroupMembers(ctx, adminBinding.ID, []int{alice})
	require.NoError(t, err)
	require.True(t, holdsAdminRole(t, pool, alice, "llm_manager"))
}

// The directory deactivates a person whose every administration role a group
// gives; a role given in the console still protects the account (review
// finding 5).
func TestTheDirectoryDeactivatesAPersonWhoseAdministrationRolesAGroupGives(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	managed := seedCorpusUser(t, pool, "r44-managed@corp.example")
	console := seedCorpusUser(t, pool, "r44-console-admin@corp.example")
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{managed, console})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO public.auth_core__user_role (user_id, role_id)
		SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'project_administrator'`,
		console)
	require.NoError(t, err)

	user, err := store.SetActive(ctx, managed, false)
	require.NoError(t, err)
	require.False(t, user.Active)

	_, err = store.SetActive(ctx, console, false)
	var protected *ProtectedError
	require.ErrorAs(t, err, &protected)
	require.True(t, protected.Administrator)
}

// Moving a binding whose ledger names a deleted account drops that row and
// moves the rest (review finding 6).
func TestMovingABindingSkipsADeletedAccount(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	alice := seedCorpusUser(t, pool, "r44-stays@corp.example")
	gone := seedCorpusUser(t, pool, "r44-gone@corp.example")
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice, gone})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM public.auth_core__user_role WHERE user_id = $1`, gone)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, gone)
	require.NoError(t, err)

	moved, err := store.UpdateBindingChecked(ctx, binding.ID, BindingSpec{
		DisplayName: "LLM", Mode: BindingModeAdministration, RoleName: "project_administrator"}, nil)
	require.NoError(t, err)
	require.Len(t, moved.Members, 1)
	require.Equal(t, alice, moved.Members[0].UserID)
	require.True(t, holdsAdminRole(t, pool, alice, "project_administrator"))
}

// An administrator's binding write carries the request's credential reference
// on its admin.access.changed events; a push carries none (review finding 9).
func TestAnAdministratorsBindingEventCarriesTheCredential(t *testing.T) {
	pool := newAdminCorpusPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	root := seedCorpusUser(t, pool, "r44-actor@corp.example")
	alice := seedCorpusUser(t, pool, "r44-subject@corp.example")
	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM", Mode: BindingModeAdministration, RoleName: "llm_manager"}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{alice})
	require.NoError(t, err)

	id := fmt.Sprint(root)
	request := auth.ContextWithUser(ctx, auth.User{ID: id, UserID: id,
		CredentialKind: auth.CredentialKindSession, BrowserSessionRef: 4242})
	require.NoError(t, store.DeleteBindingChecked(request, binding.ID, int64(root), nil))

	var withRef, withoutRef int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE event::text LIKE '%session:4242%'),
		       count(*) FILTER (WHERE event::text NOT LIKE '%session:%')
		  FROM elitea_runtime.security_audit_outbox
		 WHERE event_type = 'ai.elitea.security.v1.admin.access.changed'`).Scan(&withRef, &withoutRef))
	require.Equal(t, 1, withRef, "the delete's event")
	require.Equal(t, 1, withoutRef, "the push's event")
}
