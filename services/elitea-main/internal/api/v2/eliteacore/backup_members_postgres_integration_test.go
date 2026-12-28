package eliteacore_test

// The members category of a project backup (issue 3920, step E). A restore adds
// people who already have an account here and nobody else: it makes no account,
// it does not touch a member that is already in the project or one that the
// identity provider manages, and it gives no role above what the person who
// restores holds. Each test names the check whose removal makes it fail.

import (
	"context"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

type fixedPermissions struct{ list []string }

func (f fixedPermissions) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{Permissions: f.list}, nil
}

const (
	memberSourceAlice = "00000000-0000-0000-0000-0000000a0001"
	memberSourceBob   = "00000000-0000-0000-0000-0000000a0002"
	memberSourceCarol = "00000000-0000-0000-0000-0000000a0003"
	memberSourceDave  = "00000000-0000-0000-0000-0000000a0004"
	memberSourceErin  = "00000000-0000-0000-0000-0000000a0005"
	memberSourceOther = "00000000-0000-0000-0000-0000000a0009"
)

type recordingAppender struct{ events []securityaudit.SecurityEvent }

func (r *recordingAppender) Append(_ context.Context, _ pgx.Tx, e securityaudit.SecurityEvent) error {
	r.events = append(r.events, e)
	return nil
}

type recordingNotifier struct {
	rows []notifications.UserAddedToProject
}

func (r *recordingNotifier) NotifyUsersAddedToProject(_ context.Context, rows []notifications.UserAddedToProject) error {
	r.rows = append(r.rows, rows...)
	return nil
}

func (r *recordingNotifier) NotifyChatUsersAdded(context.Context, []notifications.ChatUserAdded) error {
	return nil
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("seed %q: %v", sql, err)
	}
}

// seedMembersFixture makes four accounts, three roles with grants in both
// projects, and the members of project 1.
func seedMembersFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, row := range [][2]string{
		{memberSourceAlice, "alice-members@autotest.local"}, {memberSourceBob, "bob-members@autotest.local"},
		{memberSourceCarol, "carol-members@autotest.local"}, {memberSourceDave, "dave-members@autotest.local"},
		{memberSourceErin, "erin-members@autotest.local"},
	} {
		mustExec(t, pool, `INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, $2, '')`, row[0], row[1])
	}
	// Alice, Bob and Dave signed in with an identity provider; Carol came from the
	// directory; Erin was only typed into an invitation, so her address is a claim.
	for _, id := range []string{memberSourceAlice, memberSourceBob, memberSourceDave} {
		mustExec(t, pool, `INSERT INTO public.auth_core__user_provider (user_id, provider_ref) VALUES ($1::uuid, 'oidc:members-test:' || $1)`, id)
	}
	mustExec(t, pool, `INSERT INTO elitea_auth.scim_users (user_id, external_id) VALUES ($1::uuid, 'carol-ext')`, memberSourceCarol)
	for _, project := range []objectids.ProjectID{projectOf(1), projectOf(2)} {
		for _, role := range []string{"mb_editor", "mb_admin", "mb_viewer", "system"} {
			mustExec(t, pool, `INSERT INTO public.auth_core__project_role (project_id, name)
				SELECT $1, $2::varchar WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__project_role WHERE project_id = $1 AND name = $2::varchar)`, project, role)
		}
		mustExec(t, pool, `INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
			SELECT role.project_id, role.id, grant_row.permission
			FROM public.auth_core__project_role role
			JOIN (VALUES ('mb_editor', 'models.applications.view'), ('mb_admin', 'models.applications.view'),
			             ('mb_admin', 'models.secrets.view')) AS grant_row(role_name, permission) ON grant_row.role_name = role.name
			WHERE role.project_id = $1`, project)
	}
	give := func(user, role string, project objectids.ProjectID) {
		mustExec(t, pool, `INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
			SELECT $1, $2::uuid, id FROM public.auth_core__project_role WHERE project_id = $1 AND name = $3`, project, user, role)
	}
	source := projectOf(1)
	give(memberSourceAlice, "mb_editor", source)
	give(memberSourceAlice, "system", source)
	give(memberSourceBob, "mb_admin", source)
	give(memberSourceCarol, "mb_viewer", source)
	give(memberSourceDave, "mb_editor", source)
	// Carol's role comes from the identity provider.
	mustExec(t, pool, `INSERT INTO elitea_auth.scim_group_bindings (display_name, project_id, role_name)
		VALUES ('members-test-group', $1, 'mb_viewer')`, source)
	mustExec(t, pool, `INSERT INTO elitea_auth.scim_group_members (binding_id, user_id, role_id, granted)
		SELECT binding.id, $2::uuid, role.id, true FROM elitea_auth.scim_group_bindings binding
		JOIN public.auth_core__project_role role ON role.project_id = $1 AND role.name = 'mb_viewer'
		WHERE binding.display_name = 'members-test-group'`, source, memberSourceCarol)
}

func rolesIn(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, email string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT role.name FROM public.auth_core__project_user_role assignment
		JOIN public.auth_core__project_role role ON role.id = assignment.role_id
		JOIN public.auth_core__user member ON member.id = assignment.user_id
		WHERE assignment.project_id = $1 AND member.email = $2`, project, email)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func skippedCount(outcome projectbackup.MembersOutcome, reason string) int {
	for _, item := range outcome.Skipped {
		if item.Reason == reason {
			return item.Count
		}
	}
	return 0
}

// Without the unassignable-role filter the internal `system` role of a member
// would be written into the archive; without the directory flag a member that the
// identity provider manages would be restored as a plain member.
func TestMembersAreReadWithoutInternalRolesAndWithTheDirectoryFlag(t *testing.T) {
	pool := newImportLinkPool(t)
	seedMembersFixture(t, pool)
	access := eliteacore.NewBackupMembers(eliteacore.NewHandler(pool))
	members, err := access.Read(context.Background(), projectOf(1))
	if err != nil {
		t.Fatal(err)
	}
	byEmail := map[string]projectbackup.MemberRecord{}
	for _, member := range members {
		byEmail[member.Email] = member
	}
	alice := byEmail["alice-members@autotest.local"]
	if len(alice.Roles) != 1 || alice.Roles[0] != "mb_editor" {
		t.Fatalf("alice has the roles %v, want only mb_editor (the system role is internal)", alice.Roles)
	}
	if !byEmail["carol-members@autotest.local"].DirectoryManaged || byEmail["bob-members@autotest.local"].DirectoryManaged {
		t.Fatal("the directory flag is wrong")
	}
}

// Removing the match by address makes every row of the other installation a
// stranger; removing the "same id AND same address" rule lets an id that another
// account holds here pick the wrong person; removing the role check gives bob an
// admin role that the person who restores does not hold; removing the account
// check would create the accounts. The accounts are counted before and after.
func TestMembersRestoreAddsOnlyWhatThePersonMayAdd(t *testing.T) {
	pool := newImportLinkPool(t)
	seedMembersFixture(t, pool)
	ctx := context.Background()
	person := objectids.UserIDFromTestNumber(1)
	// The person who restores holds the editor grant only.
	audit, notifier := &recordingAppender{}, &recordingNotifier{}
	access := eliteacore.NewBackupMembers(eliteacore.NewHandler(pool,
		eliteacore.WithPermissionResolver(fixedPermissions{list: []string{"models.applications.view"}}),
		eliteacore.WithAccessAuditAppender(audit), eliteacore.WithMembershipNotifier(notifier)))
	var accountsBefore int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__user`).Scan(&accountsBefore); err != nil {
		t.Fatal(err)
	}
	records := []projectbackup.MemberRecord{
		{User: memberSourceAlice, Email: "alice-members@autotest.local", Roles: []string{"mb_editor"}},
		{User: memberSourceBob, Email: "bob-members@autotest.local", Roles: []string{"mb_admin"}},
		{User: memberSourceCarol, Email: "carol-members@autotest.local", Roles: []string{"mb_viewer"}, DirectoryManaged: true},
		// The id of dave here, the address of somebody who has no account: no match by id alone.
		{User: memberSourceDave, Email: "stranger-members@autotest.local", Roles: []string{"mb_editor"}},
		// An id that is not known here, an address that is: matched by the address.
		{User: memberSourceOther, Email: "DAVE-members@autotest.local", Roles: []string{"mb_editor", "no_such_role"}},
		{User: memberSourceOther, Email: "", Roles: []string{"mb_editor"}},
		{User: memberSourceOther, Email: adminaccess.ReservedBreakGlassEmail, Roles: []string{"mb_editor"}},
		// An account that an invitation made: its address is not confirmed.
		{User: memberSourceErin, Email: "erin-members@autotest.local", Roles: []string{"mb_editor"}},
	}
	target := projectOf(2)

	preview, err := access.Restore(ctx, target, person, records, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := rolesIn(t, pool, target, "alice-members@autotest.local"); len(got) != 0 {
		t.Fatalf("a preview wrote: %v", got)
	}
	written, err := access.Restore(ctx, target, person, records, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.People) != len(records) || preview.People[0].Action != "add" || preview.People[1].Action != projectbackup.ReasonRoleAboveOwn {
		t.Fatalf("the preview does not show each person with what happens: %+v", preview.People)
	}
	if len(audit.events) != 0 || len(notifier.rows) != 0 {
		t.Fatal("a preview wrote an audit event or a notification")
	}
	if preview.Added != written.Added || written.Added != 2 {
		t.Fatalf("preview adds %d, restore adds %d, want 2 (alice, and dave by address)", preview.Added, written.Added)
	}
	if got := rolesIn(t, pool, target, "alice-members@autotest.local"); len(got) != 1 || got[0] != "mb_editor" {
		t.Fatalf("alice: %v", got)
	}
	if got := rolesIn(t, pool, target, "dave-members@autotest.local"); len(got) != 1 || got[0] != "mb_editor" {
		t.Fatalf("dave (matched by address, the unknown role left out): %v", got)
	}
	for _, email := range []string{"bob-members@autotest.local", "carol-members@autotest.local"} {
		if got := rolesIn(t, pool, target, email); len(got) != 0 {
			t.Fatalf("%s must not be added: %v", email, got)
		}
	}
	for reason, want := range map[string]int{
		projectbackup.ReasonRoleAboveOwn: 1, projectbackup.ReasonDirectoryManaged: 1, projectbackup.ReasonPersonNotFound: 2,
		projectbackup.ReasonPersonErased: 1, projectbackup.ReasonRoleNotFound: 1, projectbackup.ReasonPersonNotConfirmed: 1,
	} {
		if got := skippedCount(written, reason); got != want {
			t.Errorf("skipped for %s: %d, want %d (%+v)", reason, got, want, written.Skipped)
		}
	}
	if got := rolesIn(t, pool, target, "erin-members@autotest.local"); len(got) != 0 {
		t.Fatalf("an account with an unconfirmed address was added: %v", got)
	}
	// Adding a member by hand writes a membership audit event and a notification;
	// a restore writes the same, one for each person added.
	if len(audit.events) != 2 || len(notifier.rows) != 2 {
		t.Fatalf("%d audit events and %d notifications for 2 members added", len(audit.events), len(notifier.rows))
	}
	var accountsAfter int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__user`).Scan(&accountsAfter); err != nil {
		t.Fatal(err)
	}
	if accountsAfter != accountsBefore {
		t.Fatalf("a restore made %d accounts", accountsAfter-accountsBefore)
	}
	// A second restore changes nobody: they are members now.
	again, err := access.Restore(ctx, target, person, records, true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Added != 0 || skippedCount(again, projectbackup.ReasonAlreadyMember) != 2 {
		t.Fatalf("a second restore: %+v", again)
	}
}

// The people who restore need the right to read and add members. Without the
// check in May a project administrator without the user rights would carry the
// addresses of the members out in a file.
func TestMembersNeedTheUserRights(t *testing.T) {
	pool := newImportLinkPool(t)
	person := objectids.UserIDFromTestNumber(1)
	none := eliteacore.NewBackupMembers(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(fixedPermissions{})))
	if may, err := none.May(context.Background(), projectOf(1), person); err != nil || may {
		t.Fatalf("no rights: may=%v err=%v", may, err)
	}
	all := eliteacore.NewBackupMembers(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(fixedPermissions{list: []string{
		adminaccess.ConfigurationUsersUsersView, adminaccess.ConfigurationUsersUsersCreate, adminaccess.ConfigurationUsersUsersEdit,
	}})))
	if may, err := all.May(context.Background(), projectOf(1), person); err != nil || !may {
		t.Fatalf("all rights: may=%v err=%v", may, err)
	}
}

type fakeMembersAccess struct {
	may      bool
	read     []projectbackup.MemberRecord
	restored []projectbackup.MemberRecord
}

func (f *fakeMembersAccess) May(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) {
	return f.may, nil
}

func (f *fakeMembersAccess) Read(context.Context, objectids.ProjectID) ([]projectbackup.MemberRecord, error) {
	return f.read, nil
}

func (f *fakeMembersAccess) Restore(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, members []projectbackup.MemberRecord, write bool) (projectbackup.MembersOutcome, error) {
	if write {
		f.restored = members
	}
	return projectbackup.MembersOutcome{Added: len(members)}, nil
}

// Removing the check of May at the start of the job lets a person without the
// user rights carry the members out; the backup then holds members.json.
func TestBackupOfMembersIsRefusedWithoutTheUserRights(t *testing.T) {
	h := newHostileHarness(t)
	access := &fakeMembersAccess{may: false, read: []projectbackup.MemberRecord{{User: memberSourceAlice, Email: "alice-members@autotest.local", Roles: []string{"mb_editor"}}}}
	h.service.Members = access
	job, err := queueSecretsBackup(t, h, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategoryMembers}, "")
	if err == nil || job.State != projectbackup.StateFailed || job.ErrorReason != "members_not_allowed" {
		t.Fatalf("state %s reason %q err %v", job.State, job.ErrorReason, err)
	}
	access.may = true
	job, err = queueSecretsBackup(t, h, []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategoryMembers}, "")
	if err != nil || job.State != projectbackup.StateSucceeded || job.ArchiveID == nil {
		t.Fatalf("state %s reason %q err %v", job.State, job.ErrorReason, err)
	}
	archive, err := h.service.Store.Archive(context.Background(), h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := h.service.OpenArchive(context.Background(), h.source, archive, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if !opened.Manifest.Included(projectbackup.CategoryMembers) || opened.Manifest.Count(projectbackup.CategoryMembers) != 1 {
		t.Fatalf("the manifest does not say that one member is in the archive: %+v", opened.Manifest.Categories)
	}
	if _, present := opened.Manifest.Entry(projectbackup.MembersName); !present {
		t.Fatal("members.json is missing")
	}
}
