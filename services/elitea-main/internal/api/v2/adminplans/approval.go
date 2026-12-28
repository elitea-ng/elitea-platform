package adminplans

// The approval page of a critical plan (ADR-0064 section 5, "The approval page
// of a critical plan"; issue 3836).
//
//	GET  /plans/{planID}                    the plan, with its approval; approves nothing
//	POST /plans/{planID}/approval           the person asks to approve: names the target,
//	                                        gives a reason, and is sent to sign in again
//	POST /plans/{planID}/approval/complete  the person came back from the sign-in
//
// Opening the page, or the address the browser returns to, approves nothing: the
// approval is recorded by the second POST only, for the content the person saw,
// after the sign-in proved that they are present now. The sign-in is the fresh
// sign-in of Main (freshauth): it neither creates nor extends a browser session.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// FreshSignIn is what the page uses of freshauth.Service.
type FreshSignIn interface {
	Begin(ctx context.Context, in freshauth.BeginInput) (freshauth.Flow, error)
	Consume(ctx context.Context, in freshauth.ConsumeInput) (freshauth.Result, error)
}

// ApprovalStore is what the page uses of plans.Service for the approval.
type ApprovalStore interface {
	StartApproval(ctx context.Context, in plans.StartApprovalInput) (plans.Flow, error)
	CompleteApproval(ctx context.Context, in plans.CompleteApprovalInput) (plans.Plan, error)
}

// Approval wires the approval of critical plans to the page. Without it the
// routes answer 503 and the plan page offers no approval.
type Approval struct {
	Store ApprovalStore
	Fresh FreshSignIn
	// Sessions are the digests of the browser sessions the request presents.
	Sessions func(r *http.Request) []string
}

// WithApproval gives the handler the approval of critical plans.
func (h *Handler) WithApproval(a Approval) *Handler {
	h.approval = a
	return h
}

func (h *Handler) registerApproval(r chi.Router) {
	r.Post("/plans/{planID}/approval", h.StartApproval)
	r.Post("/plans/{planID}/approval/complete", h.CompleteApproval)
}

func (h *Handler) approvalReady() bool {
	return h.approval.Store != nil && h.approval.Fresh != nil && h.approval.Sessions != nil
}

// requestID is what the sign-in is bound to: this plan, nothing else.
func requestID(planID string) string { return "plan_approval:" + planID }

// session is the one browser session of the request.
func (h *Handler) session(r *http.Request) (string, bool) {
	presented := h.approval.Sessions(r)
	if len(presented) != 1 {
		return "", false
	}
	return presented[0], true
}

type startBody struct {
	URL       string    `json:"url"`
	Flow      string    `json:"flow"`
	ExpiresAt time.Time `json:"expires_at"`
}

// StartApproval records the request of the person and answers the address of the
// sign-in.
func (h *Handler) StartApproval(w http.ResponseWriter, r *http.Request) {
	person, id, ok := h.caller(w, r)
	if !ok {
		return
	}
	annotate(r, "Agent plan approval requested", id)
	if !h.approvalReady() {
		writeFault(w, http.StatusServiceUnavailable, faults.AdminMcpPlanPageUnavailable)
		return
	}
	digest, ok := h.session(r)
	if !ok {
		writeApproval(w, plans.ApprovalRefusal(plans.ReasonSignIn))
		return
	}
	body, reason, ok := h.decision(w, r)
	if !ok {
		return
	}
	flow, err := h.approval.Store.StartApproval(r.Context(), plans.StartApprovalInput{
		Person: person, PlanID: id, Digest: body.Digest, TypedName: body.TypedName, Reason: reason, SessionDigest: digest,
		Begin: h.begin(person, id, digest, apimw.ReauthenticationMethodOf(r)),
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, startBody{URL: flow.URL, Flow: flow.ID, ExpiresAt: flow.ExpiresAt})
}

// signInMethods are the sign-ins to try, in order: the one the browser session
// came in by (provider, as apimw.ReauthenticationMethodOf names it), and nothing
// else, so a person who signed in with SAML is never sent to OIDC and refused as
// another person. Only a session of an unknown plane tries the single sign-on
// planes in turn.
func signInMethods(person steprunner.Person, provider string) []freshauth.Method {
	switch {
	case person.Kind == auth.CredentialKindForm || provider == browsersession.ProviderForm:
		return []freshauth.Method{freshauth.MethodForm}
	case provider == browsersession.ProviderOIDC:
		return []freshauth.Method{freshauth.MethodOIDC}
	case provider == browsersession.ProviderSAML:
		return []freshauth.Method{freshauth.MethodSAML}
	}
	return []freshauth.Method{freshauth.MethodOIDC, freshauth.MethodSAML}
}

// begin starts the fresh sign-in of the plan's person, by the plane the browser
// session came in by: the Form password, or the single sign-on it used.
func (h *Handler) begin(person steprunner.Person, planID, session, provider string) func(context.Context, plans.Plan) (plans.Flow, error) {
	return func(ctx context.Context, plan plans.Plan) (plans.Flow, error) {
		methods := signInMethods(person, provider)
		var last error
		for _, method := range methods {
			flow, err := h.approval.Fresh.Begin(ctx, freshauth.BeginInput{
				UserID: person.UserID, SessionDigest: session, RequestID: requestID(planID), Method: method, ReturnTo: ConsolePath(planID),
			})
			if err == nil {
				return plans.Flow{ID: flow.ID.String(), ExpiresAt: flow.ExpiresAt, URL: flow.URL}, nil
			}
			if !errors.Is(err, freshauth.ErrNotOffered) {
				return plans.Flow{}, approvalRefusalOf(err)
			}
			last = err
		}
		return plans.Flow{}, approvalRefusalOf(last)
	}
}

type completeBody struct {
	Flow string `json:"flow"`
}

// CompleteApproval records the approval of the person who came back.
func (h *Handler) CompleteApproval(w http.ResponseWriter, r *http.Request) {
	person, id, ok := h.caller(w, r)
	if !ok {
		return
	}
	annotate(r, "Agent plan approved", id)
	if !h.approvalReady() {
		writeFault(w, http.StatusServiceUnavailable, faults.AdminMcpPlanPageUnavailable)
		return
	}
	digest, ok := h.session(r)
	if !ok {
		writeApproval(w, plans.ApprovalRefusal(plans.ReasonSignIn))
		return
	}
	var body completeBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeFault(w, http.StatusBadRequest, faults.AdminMcpPlanDecisionInvalid)
		return
	}
	flow, err := objectids.ParseObjectID(strings.TrimSpace(body.Flow))
	if err != nil || !flow.Valid() {
		writeFault(w, http.StatusBadRequest, faults.AdminMcpPlanDecisionInvalid)
		return
	}
	plan, err := h.approval.Store.CompleteApproval(r.Context(), plans.CompleteApprovalInput{
		Person: person, PlanID: id, SessionDigest: digest, Flow: flow.String(),
		Authenticated: func(ctx context.Context) (time.Time, error) {
			result, err := h.approval.Fresh.Consume(ctx, freshauth.ConsumeInput{
				ID: flow, UserID: person.UserID, RequestID: requestID(id), SessionDigest: digest,
			})
			if err != nil {
				return time.Time{}, approvalRefusalOf(err)
			}
			return result.AuthenticatedAt, nil
		},
	})
	h.answer(w, r, plan, err)
}

// approvalRefusalOf is the refusal of an error of the fresh sign-in: another
// person, the Form password while it is refused for administration, and every
// other sign-in that does not prove presence now. An error that is none of
// them is the store's and is answered as such.
func approvalRefusalOf(err error) error {
	var refused *freshauth.RefusedError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, freshauth.ErrFormRefused):
		return plans.ApprovalRefusal(plans.ReasonFormRefused)
	case errors.Is(err, freshauth.ErrWrongPerson), errors.As(err, &refused) && refused.Reason == freshauth.RefusedOtherPerson:
		return plans.ApprovalRefusal(plans.ReasonOtherPerson)
	case errors.Is(err, freshauth.ErrNotOffered), errors.Is(err, freshauth.ErrRefused), errors.Is(err, freshauth.ErrFlowUnknown),
		errors.Is(err, freshauth.ErrFlowExpired), errors.Is(err, freshauth.ErrNotCompleted), errors.Is(err, freshauth.ErrConsumed),
		errors.Is(err, freshauth.ErrNotRecent), errors.Is(err, freshauth.ErrUnbound), errors.Is(err, freshauth.ErrWrongSession),
		errors.Is(err, freshauth.ErrPersonUnavailable), errors.Is(err, freshauth.ErrTooManyFlows),
		errors.Is(err, freshauth.ErrTooManyAttempts), errors.Is(err, freshauth.ErrInvalid):
		return plans.ApprovalRefusal(plans.ReasonSignIn)
	}
	return err
}

// writeApproval answers the refusal of an approval.
func writeApproval(w http.ResponseWriter, refusal *plans.ApprovalError) {
	writeFault(w, refusal.Status, refusal.Code)
}

// approvalBody is what the plan page shows of the approval of a critical plan.
type approvalBody struct {
	// Available: the person can approve the plan on this page. False says that
	// the console applies it.
	Available bool `json:"available"`
	// Status is none, requested or approved.
	Status string `json:"status"`
	// Flow is the sign-in a requested approval waits for.
	Flow      string     `json:"flow"`
	ExpiresAt *time.Time `json:"expires_at"`
	// ClientName and GrantedAt name the client that made the plan, and when its
	// person granted it.
	ClientName string     `json:"client_name"`
	GrantedAt  *time.Time `json:"granted_at"`
}

func approvalOf(plan plans.Plan) *approvalBody {
	if plan.Approval == nil {
		return nil
	}
	a := plan.Approval
	return &approvalBody{
		Available: a.Available, Status: string(a.Status), Flow: a.Flow, ExpiresAt: a.ExpiresAt, ClientName: a.ClientName, GrantedAt: a.GrantedAt,
	}
}
