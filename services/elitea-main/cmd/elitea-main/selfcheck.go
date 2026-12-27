package main

// selfcheck: the check of the upgrade to GUIDs (ADR-0068, amendment 2). The
// upgrade job runs it against the converted COPY of the database, before the
// names are swapped. It starts the real composition root of this build, the
// same run() as the service, up to the moment the router exists, and calls a
// fixed list of routes through that router, in process. It never listens on a
// port. Nothing outside the copy is changed: the job gives it the copy's DSN and
// no address of any other service.
//
// It exists because a unit suite does not build the composition root. A server
// that cannot start on the converted database, or that answers a route wrongly
// on it, must stop the upgrade while the old database is still the live one.
//
// The test identity is a personal access token of an existing active account. It
// has a random secret that only this process holds, it expires after ten
// minutes, and its row is deleted when the check ends. A token that a killed
// check leaves behind names no secret that anybody holds, and the next check
// removes it. No request carries an identity in any other way: the middleware
// has no bypass, and this file adds none.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const (
	selfCheckCommand = "selfcheck"
	// selfCheckTokenName names the token of the check. The name is how the next
	// check finds a token that a killed one left.
	selfCheckTokenName = "upgrade self-check"
	selfCheckTokenTTL  = 10 * time.Minute
	selfCheckTimeout   = 2 * time.Minute
)

// selfCheckTarget is what run() hands to the check once the router exists.
type selfCheckTarget struct {
	Handler         http.Handler
	Pool            *pgxpool.Pool
	Log             *slog.Logger
	PublicProjectID objectids.ProjectID
}

// selfCheckHook is set by the selfcheck command and by nothing else. When it is
// set, run() calls it where the service would start to listen, and returns its
// answer instead of serving.
var selfCheckHook func(ctx context.Context, target selfCheckTarget) error

// backgroundWorkMayStart says whether run() may start work that writes to the
// database on its own: the cleanup reconcilers and the hidden project of the
// admin assistant. It is false in the self-check, which composes the root on the
// copy that becomes the live database after the swap and must leave it as it
// found it.
func backgroundWorkMayStart() bool { return selfCheckHook == nil }

// selfCheckMaintenanceState is the maintenance window that the router of the
// check reads, and nil in the service. The upgrade copies the database while the
// window is open, so the copy says "maintenance" and the gate would answer 503 to
// every call. The row stays as it is: the platform must come up closed after the
// swap. Only the router of the check, which never listens, reads the window as
// closed.
func selfCheckMaintenanceState() func(context.Context) (platformconfig.Maintenance, error) {
	if selfCheckHook == nil {
		return nil
	}
	return func(context.Context) (platformconfig.Maintenance, error) {
		return platformconfig.Maintenance{}, nil
	}
}

// runSelfCheckCommand is "elitea-main selfcheck". The log goes to the error
// output and one JSON line for each check to the standard output. It ends 0
// when every check passed and 1 when one failed or the service could not be
// composed.
func runSelfCheckCommand(ctx context.Context, stdout, stderr io.Writer) int {
	logger := newLogger(stderr)
	slog.SetDefault(logger)
	ctx, cancel := context.WithTimeout(ctx, selfCheckTimeout)
	defer cancel()

	selfCheckHook = func(ctx context.Context, target selfCheckTarget) error {
		return runSelfCheck(ctx, target, stdout)
	}
	defer func() { selfCheckHook = nil }()

	if err := run(ctx, logger); err != nil {
		_ = writeSelfCheckLine(stdout, selfCheckLine{Check: "composition", OK: false, Detail: err.Error()})
		logger.Error("the self-check failed", "err", err)
		return 1
	}
	return 0
}

// selfCheckLine is one line of the output.
type selfCheckLine struct {
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

func writeSelfCheckLine(w io.Writer, line selfCheckLine) error {
	return json.NewEncoder(w).Encode(line)
}

// selfCheckCall is one request of the fixed list.
type selfCheckCall struct {
	name string
	path func(target selfCheckTarget) string
	// loopback marks a probe that only a caller inside the container may make.
	loopback bool
	// token is whether the request carries the test identity.
	token bool
	want  int
	// array is whether the body must be a JSON array.
	array bool
}

// selfCheckCalls is the fixed list. It is the same for every deployment. It
// grows with the routes that matter for a converted database: a call that
// names the public project reads it in the form this build uses.
var selfCheckCalls = []selfCheckCall{
	{name: "liveness", path: constPath("/healthz"), want: http.StatusOK},
	{name: "readiness reads the database", path: constPath("/readyz"), loopback: true, want: http.StatusOK},
	{name: "a route that needs a credential refuses a request without one", path: projectListPath, want: http.StatusUnauthorized},
	{name: "the test identity lists its projects", path: projectListPath, token: true, want: http.StatusOK, array: true},
}

func constPath(p string) func(selfCheckTarget) string {
	return func(selfCheckTarget) string { return p }
}

// projectListPath is the route that lists the projects a caller can reach
// (listProjects in v2.yaml).
func projectListPath(selfCheckTarget) string {
	return "/api/v2/projects/project/default"
}

// runSelfCheck makes the test identity, calls the list and removes the identity.
func runSelfCheck(ctx context.Context, target selfCheckTarget, out io.Writer) (err error) {
	if target.Handler == nil || target.Pool == nil {
		return errors.New("the self-check was given no router or no database")
	}
	var bearer string
	if needsIdentity() {
		userID, found, err := selfCheckUser(ctx, target.Pool)
		if err != nil {
			return err
		}
		if found {
			token, cleanup, err := mintSelfCheckToken(ctx, target, userID)
			if err != nil {
				return err
			}
			defer cleanup()
			bearer = token
		}
	}
	var failed []string
	for _, call := range selfCheckCalls {
		if call.token && bearer == "" {
			// A deployment that nobody has signed in to yet: there is no account
			// whose answer could be checked, and that is no reason to refuse it.
			target.Log.Info("self-check call left out: no active account may view a project of its own", "check", call.name)
			if werr := writeSelfCheckLine(out, selfCheckLine{Check: call.name, OK: true, Detail: "left out: no active account may view a project of its own"}); werr != nil {
				return werr
			}
			continue
		}
		detail := runSelfCheckCall(target, call, bearer)
		line := selfCheckLine{Check: call.name, OK: detail == "", Detail: detail}
		if werr := writeSelfCheckLine(out, line); werr != nil {
			return werr
		}
		if detail != "" {
			target.Log.Error("self-check call failed", "check", call.name, "detail", detail)
			failed = append(failed, call.name)
		}
	}
	vaultLine := checkVaultsOpen(ctx, target)
	if werr := writeSelfCheckLine(out, vaultLine); werr != nil {
		return werr
	}
	if !vaultLine.OK {
		target.Log.Error("self-check call failed", "check", vaultLine.Check, "detail", vaultLine.Detail)
		failed = append(failed, vaultLine.Check)
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d checks failed: %s", len(failed), len(selfCheckCalls)+1, strings.Join(failed, "; "))
	}
	return nil
}

// selfCheckVaultsName is the name of the check that every stored vault opens.
const selfCheckVaultsName = "every stored vault opens with the keys that are set"

// checkVaultsOpen opens every vault with the keys of this process. A start that
// cannot open a vault would serve with projects that have no X-SECRET value and
// no way to read their secrets, and logs only a warning: the upgrade must not
// call that a success. The line holds counts and classes, never a vault id.
func checkVaultsOpen(ctx context.Context, target selfCheckTarget) selfCheckLine {
	report, err := v2secrets.NewHandler(target.Pool).CheckVaultsOpen(ctx)
	switch {
	case err != nil:
		return selfCheckLine{Check: selfCheckVaultsName, OK: false, Detail: "the vaults could not be read: " + err.Error()}
	case !report.OK():
		return selfCheckLine{Check: selfCheckVaultsName, OK: false, Detail: report.String()}
	}
	return selfCheckLine{Check: selfCheckVaultsName, OK: true, Detail: report.String()}
}

func needsIdentity() bool {
	for _, c := range selfCheckCalls {
		if c.token {
			return true
		}
	}
	return false
}

// runSelfCheckCall makes one request through the router. It answers "" when the
// call is as it should be, and the reason when it is not.
func runSelfCheckCall(target selfCheckTarget, call selfCheckCall, bearer string) string {
	req := httptest.NewRequest(http.MethodGet, call.path(target), nil)
	if call.loopback {
		req.RemoteAddr = "127.0.0.1:1"
	}
	if call.token {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	target.Handler.ServeHTTP(rec, req)
	if rec.Code != call.want {
		return fmt.Sprintf("answered %d, want %d%s", rec.Code, call.want, bodyHint(rec.Body.Bytes()))
	}
	if call.array {
		var items []json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
			return "the body is not a JSON array"
		}
	}
	return ""
}

// bodyHint is the start of an error body, without anything that looks like a
// credential. The body of a refusal is a short JSON error.
func bodyHint(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > 120 {
		text = text[:120] + "..."
	}
	if text == "" || strings.Contains(strings.ToLower(text), "elitea_pat_") {
		return ""
	}
	return ": " + text
}

// selfCheckUserSQL picks the test identity's owner: the oldest active
// account that is a person (not the reserved break-glass or system accounts)
// and may view a project it belongs to. The project list is gated on exactly
// that (legacyrbac membershipPermissions): an account without a membership is
// refused with 403 on a healthy server, so it cannot be the test identity. The
// roles of a project decide by the project's own grants, and by the central
// grants of the same role name when the project has none.
const selfCheckUserSQL = `
SELECT account.id
  FROM public.auth_core__user AS account
 WHERE account.suspended = false
   AND lower(account.email) NOT IN ('break-glass@centry.user', 'system@centry.user')
   AND lower(account.email) !~ '^system_user_[0-9a-f-]+@centry[.]user$'
   AND EXISTS (
       SELECT 1
         FROM public.auth_core__project_user_role AS assignment
         JOIN public.auth_core__project_role AS project_role
           ON project_role.id = assignment.role_id
          AND project_role.project_id = assignment.project_id
         JOIN centry.project AS project
           ON project.id = assignment.project_id
          AND project.suspended = false
        WHERE assignment.user_id = account.id
          AND (
              EXISTS (
                  SELECT 1 FROM public.auth_core__project_role_permission AS own
                   WHERE own.project_id = project_role.project_id
                     AND own.role_id = project_role.id
                     AND own.permission = $1)
              OR (
                  NOT EXISTS (
                      SELECT 1
                        FROM public.auth_core__project_user_role AS held
                        JOIN public.auth_core__project_role_permission AS any_grant
                          ON any_grant.project_id = held.project_id
                         AND any_grant.role_id = held.role_id
                       WHERE held.user_id = account.id
                         AND held.project_id = project_role.project_id)
                  AND EXISTS (
                      SELECT 1
                        FROM public.auth_core__role AS central_role
                        JOIN public.auth_core__role_permission AS central_grant
                          ON central_grant.role_id = central_role.id
                       WHERE central_role.name = project_role.name
                         AND central_role.mode = 'default'
                         AND central_grant.permission = $1)
              )
          )
   )
 ORDER BY account.seq
 LIMIT 1`

// selfCheckUser finds the test identity's owner. It answers false when no
// account qualifies.
func selfCheckUser(ctx context.Context, pool *pgxpool.Pool) (objectids.UserID, bool, error) {
	var userID objectids.UserID
	err := pool.QueryRow(ctx, selfCheckUserSQL, v2projects.CurrentProjectListPermission).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, false, nil
	}
	if err != nil {
		return objectids.UserID{}, false, fmt.Errorf("find an account for the self-check: %w", err)
	}
	return userID, true, nil
}

// mintSelfCheckToken makes the test identity and returns the bearer value and a
// function that removes the row. The secret is never logged.
func mintSelfCheckToken(ctx context.Context, target selfCheckTarget, userID objectids.UserID) (string, func(), error) {
	// A token that an earlier check left behind has a secret that nobody holds.
	// It is removed all the same.
	if _, err := target.Pool.Exec(ctx, `DELETE FROM public.auth_core__token WHERE name = $1`, selfCheckTokenName); err != nil {
		return "", nil, fmt.Errorf("remove an earlier self-check token: %w", err)
	}
	secret, err := authsvc.NewPATv2Secret()
	if err != nil {
		return "", nil, err
	}
	name := selfCheckTokenName
	row, err := sqlcgen.New(target.Pool).CreatePATForActiveUser(ctx, sqlcgen.CreatePATForActiveUserParams{
		ID:         objectids.PG(objectids.New[objectids.TokenID]()),
		Expires:    pgtype.Timestamp{Time: time.Now().UTC().Add(selfCheckTokenTTL), Valid: true},
		Name:       &name,
		SecretHash: secret.Hash(),
		UserID:     userID,
	})
	if err != nil {
		return "", nil, fmt.Errorf("make the self-check token: %w", err)
	}
	cleanup := func() {
		// The context of the check may be over: the row is removed anyway.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := target.Pool.Exec(cctx, `DELETE FROM public.auth_core__token WHERE id = $1`, row.ID); err != nil {
			target.Log.Error("the self-check token could not be removed; it expires by itself and its secret is not kept", "err", err)
		}
	}
	return secret.Bearer(row.LookupNo), cleanup, nil
}

// runSelfCheckMain is the entry from main(): it runs the command and exits.
func runSelfCheckMain() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := runSelfCheckCommand(ctx, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
