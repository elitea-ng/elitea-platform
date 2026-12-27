package eliteacore

// POST /elitea_core/agent_file_plan/prompt_lib/{project_id} and
// POST /elitea_core/agent_file_apply/prompt_lib/{project_id}
// (ADR-0070, issues 4563 and 4565).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type agentFileBody struct {
	File struct {
		Name          string `json:"name"`
		ContentBase64 string `json:"content_base64"`
	} `json:"file"`
	Adopt            bool `json:"adopt"`
	AllowLive        bool `json:"allow_live"`
	Force            bool `json:"force"`
	ExpectedRevision *int `json:"expected_revision"`
}

func refuseAgentFile(w http.ResponseWriter, problems ...agentProblem) {
	refusal := newAgentRefusal(problems)
	writeJSON(w, refusal.status(), refusal)
}

// PlanAgentFile says what an apply of the file would do. It writes nothing.
func (h *Handler) PlanAgentFile(w http.ResponseWriter, r *http.Request) {
	h.agentFileRoute(w, r, false)
}

// ApplyAgentFile writes the file as a draft.
func (h *Handler) ApplyAgentFile(w http.ResponseWriter, r *http.Request) {
	h.agentFileRoute(w, r, true)
}

func (h *Handler) agentFileRoute(w http.ResponseWriter, r *http.Request, apply bool) {
	ctx := r.Context()
	projectID := chi.URLParam(r, "projectID")
	schema, ok := tenantSchema(w, projectID)
	if !ok {
		return
	}
	project, _ := objectids.Param[objectids.ProjectID](projectID)

	// A personal token belongs to one project. The route middleware checks the
	// permission in the path's project; it does not compare the two.
	if user, known := auth.UserFromContext(ctx); !known {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	} else if user.TokenProjectID != nil && *user.TokenProjectID != project {
		refuseAgentFile2(w, http.StatusForbidden, agentProblem{
			Code: problemTokenProjectMismatch, Path: "project",
			Message: "This token belongs to another project.",
		})
		return
	}

	// What the plan answers is read from the project's agents, so the caller
	// needs what the editor needs to read an agent and a version.
	perms := h.callerPermissions(ctx, projectID)
	if missing := missingOf(perms, permissionAppDetails, permissionVersionDetails); len(missing) > 0 {
		refuseAgentFile2(w, http.StatusForbidden, agentProblem{
			Code: problemPermissionMissing, Path: "permissions", Names: missing,
			Message: "The caller lacks the permissions to read agents and versions: " + strings.Join(missing, ", ") + ".",
		})
		return
	}

	var body agentFileBody
	r.Body = http.MaxBytesReader(w, r.Body, agentFileMaxBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			refuseAgentFile(w, (&agentFileError{code: problemFileTooLarge, path: "file", message: fileLimitMessage("The request", agentFileMaxBytes>>20)}).problem())
			return
		}
		refuseAgentFile(w, agentProblem{Code: problemInvalidRequest, Path: "body", Message: "The request body is not valid JSON."})
		return
	}
	if body.File.ContentBase64 == "" {
		refuseAgentFile(w, agentProblem{Code: problemInvalidRequest, Path: "file.content_base64", Message: "The file is empty."})
		return
	}
	if body.ExpectedRevision != nil && *body.ExpectedRevision < 0 {
		refuseAgentFile(w, agentProblem{Code: problemInvalidRequest, Path: "expected_revision", Message: "expected_revision cannot be negative."})
		return
	}
	content, err := base64.StdEncoding.DecodeString(body.File.ContentBase64)
	if err != nil {
		refuseAgentFile(w, agentProblem{Code: problemInvalidRequest, Path: "file.content_base64", Message: "The file is not valid base64."})
		return
	}
	file, failure := parseAgentFile(content)
	if failure != nil {
		refuseAgentFile(w, failure.problem())
		return
	}
	if h.pool == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "the database is not available"})
		return
	}
	access, err := foldervisibility.Resolve(ctx, h.pool, schema)
	if err != nil {
		slog.ErrorContext(ctx, "agent file: the folder access could not be read", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "the request could not be checked"})
		return
	}
	in := agentInput{
		schema: schema, projectID: projectID, project: project, file: file, access: access, lock: apply, perms: perms,
		request: agentRequest{Adopt: body.Adopt, AllowLive: body.AllowLive, Force: body.Force, ExpectedRevision: body.ExpectedRevision, Apply: apply},
	}
	if apply {
		h.applyAgentFile(w, r, in)
		return
	}
	h.planAgentFile(w, r, in)
}

// missingOf lists the permissions of the wanted ones that are not held.
func missingOf(held map[string]bool, wanted ...string) []string {
	var missing []string
	for _, permission := range wanted {
		if !held[permission] {
			missing = append(missing, permission)
		}
	}
	return missing
}

// refuseAgentFile2 answers a refusal with a given status.
func refuseAgentFile2(w http.ResponseWriter, status int, problems ...agentProblem) {
	writeJSON(w, status, newAgentRefusal(problems))
}

func (h *Handler) planAgentFile(w http.ResponseWriter, r *http.Request, in agentInput) {
	ctx := r.Context()
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		h.agentFileFailed(ctx, w, "begin the plan", err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ev, err := h.evaluateAgentFile(ctx, tx, in)
	if err != nil {
		h.agentFileFailed(ctx, w, "evaluate the plan", err)
		return
	}
	ev.plan.AllowLive.Requested = in.request.AllowLive
	writeJSON(w, http.StatusOK, ev.plan)
}

func (h *Handler) applyAgentFile(w http.ResponseWriter, r *http.Request, in agentInput) {
	ctx := r.Context()
	userID, ok := importPrincipalUserID(ctx)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "this token has no owner"})
		return
	}
	owner, err := tenantOwnerID(in.projectID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "project not found"})
		return
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		h.agentFileFailed(ctx, w, "begin the apply", err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A request that waits for a lock longer than this is told so.
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		h.agentFileFailed(ctx, w, "set the lock timeout", err)
		return
	}
	ev, err := h.evaluateAgentFile(ctx, tx, in)
	if err != nil {
		if busy(err) {
			refuseAgentFile(w, agentProblem{Code: problemDrift, Path: "version", Message: "The version is busy. Try again."})
			return
		}
		if errors.Is(err, errAgentGone) {
			refuseAgentFile(w, agentProblem{Code: problemDrift, Path: "key", Message: "The agent was deleted since the plan. Plan again."})
			return
		}
		h.agentFileFailed(ctx, w, "evaluate the apply", err)
		return
	}
	if len(ev.plan.Problems) > 0 {
		refuseAgentFile(w, ev.plan.Problems...)
		return
	}
	if ev.noop {
		revision := ev.head.Revision
		writeJSON(w, http.StatusOK, agentApplied{
			Action: appliedNoop, Key: in.file.Key, ApplicationID: ev.appID.String(), VersionID: ev.versionID.String(),
			Version: in.file.Version, Revision: revision, FileDigest: in.file.Digest,
			Changes: []agentChange{}, Warnings: ev.plan.Warnings,
		})
		return
	}
	applied, err := h.writeAgentFile(ctx, tx, in, ev, userID, owner)
	switch {
	case errors.Is(err, errAgentKeyTaken):
		refuseAgentFile(w, agentProblem{Code: problemKeyConflict, Path: "key", Message: "Another agent holds this key."})
		return
	case errors.Is(err, errToolkitTargetsRequired), errors.Is(err, errToolkitTargetScopeUnreadable):
		refuseAgentFile(w, agentProblem{Code: problemImportInvalid, Path: "toolkits", Message: err.Error() + "."})
		return
	case errors.Is(err, errAgentVersionTaken):
		refuseAgentFile(w, agentProblem{Code: problemDrift, Path: "version", Message: "The version was made by another request. Plan again."})
		return
	case err != nil:
		if busy(err) {
			refuseAgentFile(w, agentProblem{Code: problemDrift, Path: "version", Message: "The version is busy. Try again."})
			return
		}
		h.agentFileFailed(ctx, w, "write the agent file", err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		h.agentFileFailed(ctx, w, "commit the apply", err)
		return
	}
	slog.InfoContext(ctx, "agent file applied", "project_id", in.projectID, "application_id", applied.ApplicationID,
		"version_id", applied.VersionID, "action", applied.Action, "revision", applied.Revision,
		"force", in.request.Force, "allow_live", in.request.AllowLive)
	writeJSON(w, http.StatusOK, applied)
}

// busy is a lock that was not given in time, or a deadlock the database broke.
func busy(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "40P01")
}

func (h *Handler) agentFileFailed(ctx context.Context, w http.ResponseWriter, what string, err error) {
	slog.ErrorContext(ctx, "agent file: "+what, "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "the agent file could not be processed"})
}
