// Package adminplans serves the page of a plan an agent made (ADR-0064 section
// 5, "Confirmation"; story M1.2, issue 3821): what the plan does, the person's
// confirmation, the apply of a plan that only the console applies, and the
// discard.
//
// The address of a plan is a link, not a capability. Every route takes a browser
// session only and answers the caller's own plans only: the plan of another
// person is not found. Reading a plan applies nothing. The rules of the
// confirmation and of the apply are the plan store's and the step runner's; this
// package only reads the request and words the answer.
package adminplans

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// ConsolePath is the path of a plan's page in the admin console.
func ConsolePath(planID string) string { return consoleaddr.UIPath("/plans/" + planID) }

const (
	maxBodyBytes = 16 << 10
	// applyTimeout bounds an apply whose person left.
	applyTimeout = 10 * time.Minute
)

var planIDPattern = regexp.MustCompile(`^pl_[0-9a-f]{32}$`)

// Store is what the page uses of plans.Service.
type Store interface {
	Show(ctx context.Context, person steprunner.Person, id string) (plans.Plan, error)
	Confirm(ctx context.Context, in plans.ConfirmInput) (plans.Plan, error)
	ApplyInConsole(ctx context.Context, in plans.ConsoleApplyInput) (plans.Plan, error)
	Decline(ctx context.Context, person steprunner.Person, id string) (plans.Plan, error)
	SlotStore
}

// Handler serves the routes of the plan page and of the slot page.
type Handler struct {
	store    Store
	resolver auth.PermissionResolver
	// recent is the zero value in production: the deployment's own limit.
	recent apimw.RecentAuthentication
	// approval is the approval of critical plans from a client (approval.go).
	approval Approval
}

// New builds the handler. A nil store answers 503: the routes exist, and say
// that they cannot serve.
func New(store Store, resolver auth.PermissionResolver) *Handler {
	return &Handler{store: store, resolver: resolver}
}

// Register mounts the routes under /admin.
func (h *Handler) Register(r chi.Router) {
	gated := r.With(apimw.NoStore, RequireBrowserSession, h.requireAdministrator)
	gated.Get("/plans/{planID}", h.Get)
	gated.Post("/plans/{planID}/confirm", h.Confirm)
	gated.Post("/plans/{planID}/apply", h.Apply)
	gated.Post("/plans/{planID}/discard", h.Discard)
	gated.Get("/plans/{planID}/slots/{step}", h.GetSlot)
	gated.Put("/plans/{planID}/slots/{step}", h.PutSlot)
	gated.Delete("/plans/{planID}/slots/{step}", h.DeleteSlot)
	h.registerApproval(gated)
}

// RequireBrowserSession refuses every credential but a server-side browser
// session. A token, a native session and a run token could be the agent itself;
// the sealed session is for the repair of the sign-in and confirms nothing.
func RequireBrowserSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.UserFromContext(r.Context())
		if !ok {
			writeFault(w, http.StatusUnauthorized, faults.AdminMcpPlanBrowserOnly)
			return
		}
		credential := principal.Credential()
		switch credential.Kind {
		case auth.CredentialKindSession, auth.CredentialKindForm:
			if credential.BrowserSessionRef > 0 {
				next.ServeHTTP(w, r)
				return
			}
		}
		writeFault(w, http.StatusForbidden, faults.AdminMcpPlanBrowserOnly)
	})
}

// requireAdministrator admits a caller who holds any administration permission.
func (h *Handler) requireAdministrator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := auth.UserFromContext(r.Context())
		if h.resolver == nil {
			writeFault(w, http.StatusServiceUnavailable, faults.AdminMcpPlanPageUnavailable)
			return
		}
		resolution, err := h.resolver.ResolvePermissions(r.Context(), principal, auth.PermissionModeAdministration, "")
		switch {
		case errors.Is(err, auth.ErrPermissionDenied), err == nil && len(resolution.Permissions) == 0:
			writeFault(w, http.StatusForbidden, faults.AdminPermissionNotHeld)
		case err != nil:
			slog.ErrorContext(r.Context(), "plan page: the permissions of the caller could not be read", "error", err)
			writeFault(w, http.StatusServiceUnavailable, faults.AdminMcpPlanPageUnavailable)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// caller is the person and the plan of a request. ok is false when the request
// was answered. A malformed id is not found, as one of nobody is.
func (h *Handler) caller(w http.ResponseWriter, r *http.Request) (steprunner.Person, string, bool) {
	if h.store == nil {
		writeFault(w, http.StatusServiceUnavailable, faults.AdminMcpPlanPageUnavailable)
		return steprunner.Person{}, "", false
	}
	principal, _ := auth.UserFromContext(r.Context())
	person, err := steprunner.PersonOf(principal)
	if err != nil {
		writeFault(w, http.StatusForbidden, faults.AdminMcpPlanBrowserOnly)
		return steprunner.Person{}, "", false
	}
	// A browser session has no registered client: the rows get the plan's.
	person.ClientID = ""
	id := chi.URLParam(r, "planID")
	if !planIDPattern.MatchString(id) {
		writeFault(w, http.StatusNotFound, faults.AdminMcpPlanNotFound)
		return steprunner.Person{}, "", false
	}
	return person, id, true
}

// Get answers the plan. It applies nothing.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	person, id, ok := h.caller(w, r)
	if !ok {
		return
	}
	plan, err := h.store.Show(r.Context(), person, id)
	h.answer(w, r, plan, err)
}

type decisionBody struct {
	// Digest is the content the person saw (AgentPlan.digest).
	Digest string `json:"digest"`
	// TypedName is what the person typed for the target of the plan.
	TypedName string `json:"typed_name"`
	// Reason is the text; the reason check of the router took `reason_code`,
	// checked both and put the code on the context.
	Reason string `json:"reason"`
}

func (h *Handler) decision(w http.ResponseWriter, r *http.Request) (decisionBody, adminaccess.ReasonInput, bool) {
	var body decisionBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeFault(w, http.StatusBadRequest, faults.AdminMcpPlanDecisionInvalid)
		return body, adminaccess.ReasonInput{}, false
	}
	reason := adminaccess.ReasonInput{Code: audit.ReasonCodeFromContext(r.Context()), Text: reasonText(r, body.Reason)}
	if reason.Code == adminaccess.ReasonOther && reason.Text == "" {
		writeCoded(w, http.StatusBadRequest, adminaccess.CodeReasonInvalid, "a reason with the code other needs a reason text")
		return body, reason, false
	}
	return body, reason, true
}

// reasonText is the text of the body, or of the header when the body has none, as
// the reason check of the router reads it. The check refused a header that does
// not decode.
func reasonText(r *http.Request, body string) string {
	if text := strings.TrimSpace(body); text != "" {
		return text
	}
	text, err := url.PathUnescape(r.Header.Get(adminaccess.ReasonHeader))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(text)
}

// Confirm records the person's confirmation. The agent applies the plan.
func (h *Handler) Confirm(w http.ResponseWriter, r *http.Request) {
	person, id, ok := h.caller(w, r)
	if !ok {
		return
	}
	annotate(r, "Agent plan confirmed", id)
	body, reason, ok := h.decision(w, r)
	if !ok {
		return
	}
	plan, err := h.store.Confirm(r.Context(), plans.ConfirmInput{
		Person: person, PlanID: id, Method: plans.ConfirmedOnPage, Digest: body.Digest, TypedName: body.TypedName, Reason: reason,
	})
	h.answer(w, r, plan, err)
}

// Apply applies a plan that only the console applies, as the person.
func (h *Handler) Apply(w http.ResponseWriter, r *http.Request) {
	person, id, ok := h.caller(w, r)
	if !ok {
		return
	}
	annotate(r, "Agent plan applied in the console", id)
	body, reason, ok := h.decision(w, r)
	if !ok {
		return
	}
	_, recent := h.recent.Check(r)
	// The apply does not stop halfway because the person closed the tab: each
	// step is decided and recorded on its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), applyTimeout)
	defer cancel()
	plan, err := h.store.ApplyInConsole(ctx, plans.ConsoleApplyInput{
		Person: person, PlanID: id, Digest: body.Digest, TypedName: body.TypedName, Reason: reason, SignedInRecently: recent,
	})
	h.answer(w, r, plan, err)
}

// Discard ends the plan: the person says no.
func (h *Handler) Discard(w http.ResponseWriter, r *http.Request) {
	person, id, ok := h.caller(w, r)
	if !ok {
		return
	}
	annotate(r, "Agent plan discarded", id)
	plan, err := h.store.Decline(r.Context(), person, id)
	h.answer(w, r, plan, err)
}

// annotate says on the audit row of the request which plan it was about.
func annotate(r *http.Request, action, id string) {
	audit.Annotate(r.Context(), audit.Annotation{Action: action, EntityType: steprunner.EntityTypePlan, EntityName: id})
}

/* ── the answers ────────────────────────────────────────────────────────── */

// The decisions the page offers.
const (
	DecisionNone    = "none"
	DecisionConfirm = "confirm"
	DecisionApply   = "apply"
	// DecisionFill: a step waits for a secret; its slot page takes it.
	DecisionFill = "fill"
)

type planBody struct {
	ID          string     `json:"id"`
	State       string     `json:"state"`
	Decision    string     `json:"decision"`
	Tool        string     `json:"tool"`
	Client      string     `json:"client"`
	Via         string     `json:"via"`
	Level       string     `json:"level"`
	ConsoleOnly bool       `json:"console_only"`
	Summary     string     `json:"summary"`
	Target      string     `json:"target"`
	People      *int       `json:"people"`
	Projects    *int       `json:"projects"`
	Steps       []stepBody `json:"steps"`
	// Slots are the credential slots of an open plan.
	Slots []slotBody `json:"slots"`
	// Diff is the server's own comparison of now and after, never the model's.
	Diff         json.RawMessage   `json:"diff"`
	Digest       string            `json:"digest"`
	Confirmation *confirmationBody `json:"confirmation"`
	// Approval is where the approval of a critical plan that a client made is.
	Approval    *approvalBody `json:"approval"`
	OutcomeCode string        `json:"outcome_code"`
	CreatedAt   time.Time     `json:"created_at"`
	ExpiresAt   time.Time     `json:"expires_at"`
	ClosedAt    *time.Time    `json:"closed_at"`
}

type stepBody struct {
	Index        int    `json:"index"`
	Kind         string `json:"kind"`
	Summary      string `json:"summary"`
	Danger       string `json:"danger"`
	ConsoleOnly  bool   `json:"console_only"`
	GrantsAccess bool   `json:"grants_access"`
	Status       string `json:"status"`
	ErrorCode    string `json:"error_code"`
	CreatedID    string `json:"created_id"`
}

type confirmationBody struct {
	Method string    `json:"method"`
	At     time.Time `json:"at"`
}

func bodyOf(plan plans.Plan) planBody {
	body := planBody{
		ID: plan.ID, State: string(plan.State), Decision: decisionOf(plan), Tool: plan.Tool, Client: plan.ClientID, Via: plan.Via(),
		Level: string(plan.Level), ConsoleOnly: plan.ConsoleOnly, Summary: plan.Summary, Target: plan.Target.Name,
		People: plan.Target.People, Projects: plan.Target.Projects, Steps: make([]stepBody, 0, len(plan.Steps)), Slots: slotBodies(plan),
		Diff: plan.Diff, Digest: plan.Digest, OutcomeCode: plan.OutcomeCode,
		CreatedAt: plan.CreatedAt, ExpiresAt: plan.ExpiresAt, ClosedAt: plan.ClosedAt,
	}
	if len(body.Diff) == 0 {
		body.Diff = json.RawMessage(`[]`)
	}
	body.Approval = approvalOf(plan)
	if plan.Confirmation != nil {
		body.Confirmation = &confirmationBody{Method: string(plan.Confirmation.Method), At: plan.Confirmation.At}
	}
	receipts := map[int]plans.Receipt{}
	for _, receipt := range plan.Receipts {
		receipts[receipt.Step] = receipt
	}
	for _, step := range plan.Steps {
		item := stepBody{
			Index: step.Index, Kind: step.Kind, Summary: step.Summary, Danger: string(step.Danger),
			ConsoleOnly: step.ConsoleOnly, GrantsAccess: step.GrantsAccess, Status: plans.StepNotRun,
		}
		if receipt, ran := receipts[step.Index]; ran {
			item.CreatedID, item.ErrorCode, item.Status = receipt.ID, receipt.ErrorCode, plans.StepStatus(receipt.Status)
		}
		body.Steps = append(body.Steps, item)
	}
	return body
}

// decisionOf is what the page asks of the person now.
func decisionOf(plan plans.Plan) string {
	switch {
	case plan.State == plans.StatePendingSlots:
		return DecisionFill
	case plan.State != plans.StateReady:
		return DecisionNone
	case plan.ConsoleApply():
		return DecisionApply
	case plan.NeedsConfirmation() && plan.Confirmation == nil:
		return DecisionConfirm
	}
	return DecisionNone
}

func (h *Handler) answer(w http.ResponseWriter, r *http.Request, plan plans.Plan, err error) {
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bodyOf(plan))
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	var refused *steprunner.Refused
	if errors.As(err, &refused) {
		if refused.Code == adminaccess.CodeReauthenticationRequired {
			h.recent.Refuse(w, r)
			return
		}
		writeCoded(w, refused.Status, refused.Code, refused.Message)
		return
	}
	var approval *plans.ApprovalError
	if errors.As(err, &approval) {
		writeApproval(w, approval)
		return
	}
	var rate *plans.RateError
	if errors.As(err, &rate) {
		w.Header().Set("Retry-After", strconv.Itoa(max(int(rate.RetryAfter.Round(time.Second).Seconds()), 1)))
		writeFault(w, http.StatusTooManyRequests, faults.AdminMcpPlanRateLimited)
		return
	}
	for _, known := range failures {
		if errors.Is(err, known.err) {
			writeFault(w, known.status, known.code)
			return
		}
	}
	slog.ErrorContext(r.Context(), "plan page failed", "error", err)
	writeFault(w, http.StatusInternalServerError, faults.AdminMcpPlanPageUnavailable)
}

var failures = []struct {
	err    error
	status int
	code   faults.Code
}{
	{plans.ErrNotFound, http.StatusNotFound, faults.AdminMcpPlanNotFound},
	{plans.ErrStale, http.StatusConflict, faults.AdminMcpPlanStale},
	{plans.ErrTerminal, http.StatusConflict, faults.AdminMcpPlanTerminal},
	{plans.ErrApplying, http.StatusConflict, faults.AdminMcpPlanApplying},
	{plans.ErrNotReady, http.StatusConflict, faults.AdminMcpPlanNotReady},
	{plans.ErrWritesDisabled, http.StatusForbidden, faults.AdminMcpWritesDisabled},
	{plans.ErrNameMismatch, http.StatusUnprocessableEntity, faults.AdminMcpPlanNameMismatch},
	{plans.ErrChanged, http.StatusConflict, faults.AdminMcpPlanChanged},
	{plans.ErrNotConfirmable, http.StatusConflict, faults.AdminMcpPlanNotConfirmable},
	{plans.ErrOtherClient, http.StatusForbidden, faults.AdminMcpPlanOtherClient},
	{plans.ErrSlotsUnavailable, http.StatusServiceUnavailable, faults.AdminMcpSlotsUnavailable},
	{plans.ErrSlotValue, http.StatusBadRequest, faults.AdminMcpSlotValueInvalid},
	{plans.ErrSlotReference, http.StatusForbidden, faults.AdminMcpSlotReferenceRefused},
	{plans.ErrNoAccess, http.StatusForbidden, faults.AdminPermissionNotHeld},
}

func writeFault(w http.ResponseWriter, status int, code faults.Code) {
	writeCoded(w, status, string(code), code.Sentence())
}

func writeCoded(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
