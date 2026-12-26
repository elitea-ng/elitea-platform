package middleware

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// rowQuerier is the minimal subset of *pgxpool.Pool the resolver needs. It lets
// tests substitute a fake without a live database.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DBPersonalProjectResolver resolves a user's personal project id from Postgres,
// mirroring the legacy projects_get_personal_project_id RPC:
//
//	project = SELECT id FROM centry.project WHERE name = 'project_user_<uid>'
//	if project exists AND user is a member of it → return project.id
//	if project missing → fall back to the system-user email pattern
//	                     'system_user_<GUID>@centry.user' → return <GUID>
type DBPersonalProjectResolver struct {
	pool rowQuerier
	// ensurer is optional; a nil one makes this resolver read-only, which is
	// what it always was.
	//
	// It is here as well as on `/social/author` because the two are the only
	// readers of "the caller's personal project", and only one of them is on
	// the SPA's path. A PAT-only caller — the SDK, a scheduled job, a scripted
	// client — never requests `/social/author`, so hooking that endpoint alone
	// left those callers with no personal project and `/llm` answering
	// `project_not_resolved` forever. The legacy runtime triggers the same
	// work for every authenticated request.
	ensurer personalproject.AsyncEnsurer
	// wait overrides defaultPersonalProjectWait for a test. Zero means the
	// default.
	wait time.Duration
}

// startedEnsurer is the completion-aware half of *personalproject.Ensurer,
// declared at the consumer. The field above stays the fire-and-forget
// interface because the composition root hands every reader of "the caller's
// personal project" the same value, and a composition that supplies something
// narrower keeps working: it just never waits.
type startedEnsurer interface {
	EnsureStarted(userID objectids.UserID) <-chan struct{}
}

// defaultPersonalProjectWait bounds how long a request that REFUSES without a
// personal project waits for the one it just asked for.
//
// Ten seconds, and a bound rather than an estimate of the work: creation
// applies the tenant migration corpus, which on a loaded database can take far
// longer, and a request must not hold its connection for that. The wait is
// longer than the three and five seconds `/social/author` and sign-in use
// because their caller is a browser that polls again, while this caller is a
// model client that has no second try: a refusal ends its run. A creation that
// outlasts the bound is not cancelled (EnsureStarted keeps its own detached
// deadline); the request is refused as before and the next one finds the
// project.
const defaultPersonalProjectWait = 10 * time.Second

// NewDBPersonalProjectResolver builds a resolver backed by the given pool.
func NewDBPersonalProjectResolver(pool *pgxpool.Pool) *DBPersonalProjectResolver {
	return &DBPersonalProjectResolver{pool: pool}
}

// WithPersonalProjectEnsurer returns a resolver that also ASKS for the personal
// project it could not find. See PersonalProjectEnsurer for why this reader
// needs it and not only `/social/author`.
func (r *DBPersonalProjectResolver) WithPersonalProjectEnsurer(
	ensurer personalproject.AsyncEnsurer,
) *DBPersonalProjectResolver {
	if r == nil {
		return nil
	}
	resolved := *r
	resolved.ensurer = ensurer
	return &resolved
}

// ensure asks for the caller's personal project in the background. It never
// blocks and never changes this call's answer: provisioning applies a tenant
// migration corpus, so PersonalProjectID tells the caller that triggered it "no
// personal project" and a later call gets the id.
//
// It returns the channel that is closed when the creation for this caller ends
// (the one it started, or the one already running or queued, which every
// concurrent caller of one user shares), or nil when there is nothing to wait
// for: no ensurer, a caller that cannot have a personal project, an ensurer
// that cannot report completion, or a full queue. PersonalProjectIDAwaiting is
// the one reader that waits on it; the channel holds no database connection.
//
// THE ID COMES FROM `auth.User.OwningUserID`, not from a parse of the string
// this resolver was handed. That accessor is this repository's answer to "which
// auth_core__user owns this principal": it prefers the validated `UserID` field
// and refuses a principal whose id is a TOKEN id. `/social/author` applies it
// before asking for the same work, and the two readers must not judge the same
// principal by different rules — `project_user_<token id>` would name a
// project belonging to whichever account happened to share that number.
//
// The resolver is asked about a plain string, so the two are reconciled rather
// than assumed equal: nothing is provisioned unless the id under resolution IS
// the caller's owning user.
func (r *DBPersonalProjectResolver) ensure(ctx context.Context, userID string) <-chan struct{} {
	if r.ensurer == nil {
		return nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil
	}
	owning, ok := user.OwningUserID()
	if !ok || !owning.Valid() {
		return nil
	}
	if owning.String() != strings.TrimSpace(userID) {
		return nil
	}
	if awaitable, canWait := r.ensurer.(startedEnsurer); canWait {
		return awaitable.EnsureStarted(owning)
	}
	r.ensurer.EnsureAsync(owning)
	return nil
}

// PersonalProjectID implements PersonalProjectResolver. A caller without a
// personal project is asked for in the background and answered "none" now.
func (r *DBPersonalProjectResolver) PersonalProjectID(ctx context.Context, userID string) (objectids.ProjectID, error) {
	id, _, err := r.resolve(ctx, userID, true)
	return id, err
}

// PersonalProjectIDAwaiting is PersonalProjectID for a reader that REFUSES the
// caller when there is no personal project. It starts the creation the same
// way, then waits for it, up to defaultPersonalProjectWait and no longer than
// ctx, and resolves once more.
//
// The second return value reports that this call waited, so the refusal that
// follows an unsuccessful wait can say so. An answer that is still "none"
// after a wait means the creation failed or outlasted the bound; it keeps
// running either way.
//
// Nothing here holds a database connection while it waits: the queries of the
// first resolution have returned, and the wait is a channel receive. Parallel
// first requests of one user share one creation (the ensurer's in-flight
// entry), so they cost one queue entry between them. A caller that cannot have
// a personal project gets no channel and does not wait.
func (r *DBPersonalProjectResolver) PersonalProjectIDAwaiting(
	ctx context.Context, userID string,
) (objectids.ProjectID, bool, error) {
	id, done, err := r.resolve(ctx, userID, true)
	if err != nil || id.Valid() || done == nil {
		return id, false, err
	}
	wait := r.wait
	if wait <= 0 {
		wait = defaultPersonalProjectWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		return objectids.ProjectID{}, true, nil
	case <-ctx.Done():
		return objectids.ProjectID{}, true, nil
	}
	// Read again without asking again: a creation that failed must not be
	// restarted by the request that saw it fail, or a broken account would
	// make every request wait the whole bound.
	id, _, err = r.resolve(ctx, userID, false)
	return id, true, err
}

// resolve is the shared read. ask says whether a missing personal project is
// asked for; the channel it returns is the one ensure returned, or nil.
func (r *DBPersonalProjectResolver) resolve(
	ctx context.Context, userID string, ask bool,
) (objectids.ProjectID, <-chan struct{}, error) {
	if userID == "" {
		return objectids.ProjectID{}, nil, nil
	}
	if r.pool == nil {
		return objectids.ProjectID{}, nil, errors.New("project resolver: nil pool")
	}

	// Built from the prefix the package that WRITES this name exports, not from
	// a `project_user_` literal repeated here: writer and readers have to
	// agree, and a rename that updated one of them would make resolution answer
	// "" for every account with no test failing.
	person, parsed := objectids.Param[objectids.UserID](strings.TrimSpace(userID))
	if !parsed {
		return objectids.ProjectID{}, nil, nil
	}
	projectName := personalproject.Name(person)

	var projectID objectids.ProjectID
	err := r.pool.QueryRow(ctx,
		`SELECT id FROM centry.project WHERE name = $1 LIMIT 1`, projectName,
	).Scan(&projectID)

	switch {
	case err == nil:
		// The named personal project exists; confirm the caller is a member of
		// it before trusting it (mirrors admin_check_user_in_project).
		member, mErr := r.userInProject(ctx, projectID, person)
		if mErr != nil {
			return objectids.ProjectID{}, nil, mErr
		}
		if member {
			return projectID, nil, nil
		}
		// Named project exists but the user is not a member: fall through to the
		// email-pattern fallback below.
		return r.resolveWithoutNamedProject(ctx, person, ask)
	case errors.Is(err, pgx.ErrNoRows):
		return r.resolveWithoutNamedProject(ctx, person, ask)
	default:
		return objectids.ProjectID{}, nil, err
	}
}

// resolveWithoutNamedProject is the answer when no personal project this caller
// is a member of exists — and the point at which one is asked for.
//
// The system-user fallback runs FIRST and unchanged: an identity that resolves
// through it already has a project and must not be given a second one, which is
// the same exclusion the ensurer applies by email.
func (r *DBPersonalProjectResolver) resolveWithoutNamedProject(
	ctx context.Context, userID objectids.UserID, ask bool,
) (objectids.ProjectID, <-chan struct{}, error) {
	projectID, err := r.projectIDFromSystemEmail(ctx, userID)
	if err != nil || projectID.Valid() {
		return projectID, nil, err
	}
	if !ask {
		return objectids.ProjectID{}, nil, nil
	}
	return objectids.ProjectID{}, r.ensure(ctx, userID.String()), nil
}

// userInProject reports whether userID has any role in projectID.
func (r *DBPersonalProjectResolver) userInProject(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM auth_core__project_user_role
			WHERE project_id = $1 AND user_id = $2
		)`, projectID, userID).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// projectIDFromSystemEmail implements the legacy fallback: when there is no
// named personal project, a system user whose email matches
// 'system_user_<GUID>@centry.user' resolves to the project with that GUID.
func (r *DBPersonalProjectResolver) projectIDFromSystemEmail(ctx context.Context, userID objectids.UserID) (objectids.ProjectID, error) {
	var email string
	err := r.pool.QueryRow(ctx,
		`SELECT COALESCE(email, '') FROM auth_core__user WHERE id = $1`, userID,
	).Scan(&email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return objectids.ProjectID{}, nil
		}
		return objectids.ProjectID{}, err
	}
	if m := systemUserEmailRe.FindStringSubmatch(email); m != nil {
		if id, ok := objectids.Param[objectids.ProjectID](m[1]); ok {
			return id, nil
		}
	}
	return objectids.ProjectID{}, nil
}
