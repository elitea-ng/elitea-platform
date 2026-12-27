package assistantgrant_test

// CI-only: skipped without ELITEA_TEST_DATABASE_URL. It runs on the real
// schema (001_initial.sql and the shared corpus, migration 0448 included).

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/projectaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

type world struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return &world{t: t, pool: dbtest.New(t).Pool}
}

func (w *world) person(role string) objectids.UserID {
	w.t.Helper()
	var id objectids.UserID
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'assistant') RETURNING id`,
		"assistant-"+uuid.NewString()+"@autotest.local").Scan(&id))
	if role != "" {
		tag, err := w.pool.Exec(w.t.Context(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, id, role)
		require.NoError(w.t, err)
		require.EqualValues(w.t, 1, tag.RowsAffected())
	}
	return id
}

func (w *world) session(person objectids.UserID) int64 {
	w.t.Helper()
	var ref int64
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`,
		strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", ""), person).Scan(&ref))
	return ref
}

// grant issues a grant for a fresh turn of a person on a session.
func (w *world) grant(person objectids.UserID, session int64) (string, assistantgrant.Grant) {
	w.t.Helper()
	credential, g, err := assistantgrant.Issue(w.t.Context(), w.pool, assistantgrant.Request{
		TurnID: uuid.NewString(), Person: person, SessionRef: session,
	})
	require.NoError(w.t, err)
	return credential, g
}

func (w *world) live(credential string) bool {
	w.t.Helper()
	_, err := assistantgrant.Resolve(w.t.Context(), w.pool, credential, time.Time{})
	if errors.Is(err, assistantgrant.ErrInvalid) {
		return false
	}
	require.NoError(w.t, err)
	return true
}

func (w *world) reason(turn string) string {
	w.t.Helper()
	var reason *string
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(),
		`SELECT revoked_reason FROM elitea_auth.admin_assistant_grants WHERE turn_id = $1::uuid`, turn).Scan(&reason))
	if reason == nil {
		return ""
	}
	return *reason
}

// A grant is stored by its digest, lives at most fifteen minutes, and a
// credential that was never issued, was revoked or ended is the same refusal.
func TestAGrantIsStoredByDigestAndEndsAtItsEnd(t *testing.T) {
	w := newWorld(t)
	person := w.person(adminaccess.RoleAdmin)
	session := w.session(person)
	credential, g := w.grant(person, session)

	var stored int
	require.NoError(t, w.pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_auth.admin_assistant_grants
WHERE digest = $1 AND digest <> $2`, assistantgrant.Digest(credential), credential).Scan(&stored))
	require.Equal(t, 1, stored)
	require.Zero(t, w.count(`SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE digest LIKE 'eag1.%'`),
		"the credential itself is never stored")
	require.LessOrEqual(t, g.ExpiresAt.Sub(g.CreatedAt), assistantgrant.MaxLifetime)
	require.True(t, w.live(credential))

	_, err := assistantgrant.Resolve(t.Context(), w.pool, "eag1.never-issued", time.Time{})
	require.ErrorIs(t, err, assistantgrant.ErrInvalid)
	_, err = assistantgrant.Resolve(t.Context(), w.pool, credential, g.ExpiresAt.Add(time.Second))
	require.ErrorIs(t, err, assistantgrant.ErrInvalid, "an ended grant is refused")

	_, _, err = assistantgrant.Issue(t.Context(), w.pool, assistantgrant.Request{
		TurnID: uuid.NewString(), Person: person, SessionRef: session, Lifetime: 16 * time.Minute,
	})
	require.ErrorIs(t, err, assistantgrant.ErrLifetime)
	// The table refuses what the code would not write.
	_, err = w.pool.Exec(t.Context(), `
INSERT INTO elitea_auth.admin_assistant_grants (id, turn_id, person_id, browser_session_ref, digest, created_at, expires_at)
VALUES (gen_random_uuid(), gen_random_uuid(), $1, $2, $3, now(), now() + interval '16 minutes')`,
		person, session, assistantgrant.Digest("long"))
	require.Error(t, err, "a grant of sixteen minutes is refused by the table")
}

func (w *world) newProject() objectids.ProjectID {
	w.t.Helper()
	id, err := objectids.ParseProjectID(uuid.NewString())
	require.NoError(w.t, err)
	return id
}

// member adds a person to a project with a viewer role, answering the error.
func (w *world) member(project objectids.ProjectID, person objectids.UserID, must bool) error {
	w.t.Helper()
	_, err := w.pool.Exec(w.t.Context(), `
INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'viewer')
ON CONFLICT (project_id, name) DO NOTHING`, project)
	require.NoError(w.t, err)
	_, err = w.pool.Exec(w.t.Context(), `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT $1, $2, role.id FROM public.auth_core__project_role AS role WHERE role.project_id = $1 AND role.name = 'viewer'`,
		project, person)
	if must {
		require.NoError(w.t, err)
	}
	return err
}

func (w *world) count(sql string, args ...any) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(), sql, args...).Scan(&n))
	return n
}

// Each event that ends a grant revokes it in the transaction of the event, and
// only the grants the event names.
func TestEachRevocationTriggerRevokesTheGrantItNames(t *testing.T) {
	w := newWorld(t)
	person := w.person(adminaccess.RoleAdmin)
	bystander := w.person(adminaccess.RoleAdmin)
	bystanderSession := w.session(bystander)
	ctx := t.Context()

	cases := []struct {
		name   string
		reason assistantgrant.Reason
		fire   func(own int64)
	}{
		{"panel close", assistantgrant.PanelClose, nil},
		{"session revoked", assistantgrant.SessionEnd, func(own int64) {
			_, err := w.pool.Exec(ctx, `UPDATE elitea_auth.browser_sessions SET revoked_at = now() WHERE ref = $1`, own)
			require.NoError(t, err)
		}},
		{"session removed", assistantgrant.SessionEnd, func(own int64) {
			_, err := w.pool.Exec(ctx, `DELETE FROM elitea_auth.browser_sessions WHERE ref = $1`, own)
			require.NoError(t, err)
		}},
		{"elevation started", assistantgrant.ElevationStart, func(own int64) { w.elevate(person, own) }},
		{"central role added", assistantgrant.RoleChange, func(own int64) {
			_, err := w.pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, person, adminaccess.RoleSecurityAuditor)
			require.NoError(t, err)
		}},
		{"central role removed", assistantgrant.RoleChange, func(own int64) {
			_, err := w.pool.Exec(ctx, `DELETE FROM public.auth_core__user_role WHERE user_id = $1`, person)
			require.NoError(t, err)
		}},
		{"account suspended", assistantgrant.RoleChange, func(own int64) {
			_, err := w.pool.Exec(ctx, `UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, person)
			require.NoError(t, err)
		}},
		{"project membership changed", assistantgrant.RoleChange, func(own int64) { w.joinAProject(person) }},
		{"assistant switch off", assistantgrant.SwitchOff, func(int64) { w.setting("assistant_enabled", "false") }},
		{"agentic administration off", assistantgrant.SwitchOff, func(int64) { w.setting("enabled", "false") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A fresh session for the case, because earlier cases ended or removed one.
			own := w.session(person)
			credential, g := w.grant(person, own)
			other, otherGrant := w.grant(bystander, bystanderSession)
			if tc.fire == nil {
				ended, err := assistantgrant.Revoke(ctx, w.pool, g.TurnID, assistantgrant.PanelClose)
				require.NoError(t, err)
				require.True(t, ended)
			} else {
				tc.fire(own)
			}
			require.False(t, w.live(credential), "the grant outlived %s", tc.name)
			require.Equal(t, string(tc.reason), w.reason(g.TurnID))
			if tc.reason == assistantgrant.SwitchOff {
				require.False(t, w.live(other), "a switch ends every grant")
			} else {
				require.True(t, w.live(other), "%s ended the grant of somebody else", tc.name)
				require.Empty(t, w.reason(otherGrant.TurnID))
			}
			// The bystander's grant is cleaned so each case starts from one live grant.
			_, err := assistantgrant.Revoke(ctx, w.pool, otherGrant.TurnID, assistantgrant.Ended)
			require.NoError(t, err)
		})
	}
}

// A setting that is not one of the two switches does not end a turn.
func TestAnotherSettingDoesNotRevoke(t *testing.T) {
	w := newWorld(t)
	person := w.person(adminaccess.RoleAdmin)
	credential, _ := w.grant(person, w.session(person))
	w.setting("rate_limit_reads_per_hour", "100")
	require.True(t, w.live(credential))
}

func (w *world) setting(key, value string) {
	w.t.Helper()
	_, err := w.pool.Exec(w.t.Context(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('agentic_administration', $1, $2::jsonb, now() AT TIME ZONE 'utc')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = now() AT TIME ZONE 'utc'`, key, value)
	require.NoError(w.t, err)
}

func (w *world) elevate(person objectids.UserID, session int64) {
	w.t.Helper()
	approver := w.person(adminaccess.RoleSuperAdmin)
	appender, err := securityaudit.NewPostgresAppender("elitea-main/assistantgrant-test")
	require.NoError(w.t, err)
	require.NoError(w.t, pgx.BeginFunc(w.t.Context(), w.pool, func(tx pgx.Tx) error {
		_, err := adminaccess.StartElevation(w.t.Context(), tx, appender, adminaccess.ElevationStart{
			UserID: person, BrowserSessionRef: session, Level: adminaccess.ElevationLevelAdmin,
			Path: adminaccess.ElevationPathApproved, ReasonCode: adminaccess.ElevationReasonIncident,
			Reason: "the assistant grant test", ApproverUserID: approver, At: time.Now().Add(-time.Minute), Duration: time.Hour,
		})
		return err
	}))
}

// joinAProject gives the person a role in an ordinary project.
func (w *world) joinAProject(person objectids.UserID) {
	w.t.Helper()
	project := w.newProject()
	dbtest.On(w.pool).CreateProject(w.t, project, "ordinary "+project.String())
	require.NoError(w.t, w.member(project, person, true))
}

// The hidden project has no member by any path, is opened by nobody (the
// super_admin included), and is in no enumeration the guards cover.
func TestTheHiddenProjectHasNoMemberAndIsOpenedByNobody(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	hidden := w.newProject()
	dbtest.On(w.pool).CreateProject(t, hidden, assistantproject.Name)
	_, err := w.pool.Exec(ctx, `INSERT INTO `+assistantproject.Table+` (singleton, project_guid) VALUES (true, $1)`, hidden)
	require.NoError(t, err)
	// A second project cannot take the place of the first.
	other := w.newProject()
	dbtest.On(w.pool).CreateProject(t, other, "another")
	_, err = w.pool.Exec(ctx, `INSERT INTO `+assistantproject.Table+` (singleton, project_guid) VALUES (true, $1)`, other)
	require.Error(t, err, "the project is written once")

	super := w.person(adminaccess.RoleSuperAdmin)
	member := w.person(adminaccess.RoleAdmin)
	var passes bool
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT `+projectaccess.Membership(1, 2), hidden, super).Scan(&passes))
	require.False(t, passes, "a super_admin opened the hidden project")
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT `+projectaccess.Membership(1, 2), other, super).Scan(&passes))
	require.True(t, passes, "the control: the super_admin opens an ordinary project")

	// A member cannot be added to it, and the control joins an ordinary project.
	require.ErrorContains(t, w.member(hidden, member, false), "no members")
	require.Zero(t, w.count(`SELECT count(*) FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`, hidden, member))

	// Every enumeration the fragment guards leaves it out; the control keeps the other.
	require.Zero(t, w.count(`SELECT count(*) FROM centry.project p WHERE p.id = $1 AND `+assistantproject.NotHidden("p.id"), hidden))
	require.Equal(t, 1, w.count(`SELECT count(*) FROM centry.project p WHERE p.id = $1 AND `+assistantproject.NotHidden("p.id"), other))
	isHidden, err := assistantproject.IsHidden(ctx, w.pool, hidden)
	require.NoError(t, err)
	require.True(t, isHidden)
}

// The trigger functions run with a fixed search path, and compare the grants'
// columns in their own type, so that the partial indexes on them are used.
func TestTheTriggerFunctionsFixTheirSearchPathAndLeaveTheIndexedColumnsUncast(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"admin_assistant_revoke", "admin_assistant_refuse_member"} {
		var config []string
		var source string
		require.NoError(t, w.pool.QueryRow(t.Context(), `
SELECT COALESCE(proconfig, ARRAY[]::text[]), prosrc FROM pg_proc
 WHERE pronamespace = 'elitea_auth'::regnamespace AND proname = $1`, name).Scan(&config, &source))
		require.Contains(t, config, "search_path=pg_catalog", name)
		require.NotRegexp(t, `(person_id|browser_session_ref)::text`, source, name)
	}
}

// The one account that may be a member of the hidden project is the one the
// marker row names by id. An account with the same address that the marker does
// not name is refused, and so is every other account, before and after.
func TestTheOneAccountThatMayJoinTheHiddenProjectIsNamedByItsId(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	hidden := w.newProject()
	dbtest.On(w.pool).CreateProject(t, hidden, assistantproject.Name)
	_, err := w.pool.Exec(ctx, `INSERT INTO `+assistantproject.Table+` (singleton, project_guid) VALUES (true, $1)`, hidden)
	require.NoError(t, err)

	var named, lookalike objectids.UserID
	require.NoError(t, w.pool.QueryRow(ctx,
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'system') RETURNING id`,
		"system_user_"+hidden.String()+"@centry.user").Scan(&named))
	require.NoError(t, w.pool.QueryRow(ctx,
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'system') RETURNING id`,
		"SYSTEM_USER_"+hidden.String()+"@centry.user").Scan(&lookalike))

	require.ErrorContains(t, w.member(hidden, named, false), "no members",
		"no account is named yet, so none may join")
	_, err = w.pool.Exec(ctx, `UPDATE `+assistantproject.Table+` SET system_user_id = $2 WHERE project_guid = $1`, hidden, named)
	require.NoError(t, err)
	require.ErrorContains(t, w.member(hidden, lookalike, false), "no members",
		"an account that has the address and is not the one named joined")
	require.ErrorContains(t, w.member(hidden, w.person(adminaccess.RoleAdmin), false), "no members")
	require.NoError(t, w.member(hidden, named, false), "the named account is the one member")
}

// A role row that moves from one person to another ends the grants of both:
// the person it is taken from keeps nothing.
func TestMovingARoleRowRevokesThePreviousPersonToo(t *testing.T) {
	w := newWorld(t)
	from := w.person(adminaccess.RoleAdmin)
	to := w.person("")
	fromCredential, fromGrant := w.grant(from, w.session(from))
	toCredential, toGrant := w.grant(to, w.session(to))
	_, err := w.pool.Exec(t.Context(),
		`UPDATE public.auth_core__user_role SET user_id = $2 WHERE user_id = $1`, from, to)
	require.NoError(t, err)
	require.False(t, w.live(fromCredential), "the person the row was taken from kept the grant")
	require.False(t, w.live(toCredential))
	require.Equal(t, string(assistantgrant.RoleChange), w.reason(fromGrant.TurnID))
	require.Equal(t, string(assistantgrant.RoleChange), w.reason(toGrant.TurnID))
}
