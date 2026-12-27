package browserauth

// The Form password prompt of the fresh sign-in primitive (ADR-0064 §4, issue
// 3835).
//
//	GET  /auth/form/fresh?flow=<flow>   the prompt: whose password, and the password
//	POST /auth/form/fresh               the answer: the flow and the password
//
// It is the Form plane's half of freshauth: the person types the password
// again. The person is the one the flow was started for, never one the
// browser names: the prompt shows whose password it asks, and a login in the
// answer is ignored, so a flow cannot be used to test the password of any other
// account. The request must come from the browser session that began the flow.
// No session is created, extended or replaced, and no cookie is set at all.
//
// Every entry counts against the flow (freshauth.MaxPasswordAttempts, after
// which the flow is closed) and passes the sign-in's own credential limiter
// before the password is verified (the same stage and login digest as the
// ordinary sign-in, so all of them share one budget per login). The password
// is checked by the Form provider's own verifier, and a failure is recorded as
// the ordinary sign-in failure. The entry is handed, with its time, to
// freshauth. A flow is refused while break_glass.refuse_form_admin applies
// (freshauth.WithFormRefusal), on the prompt and again on the answer.
//
// The answer redirects to the return path of the flow whatever the outcome
// but a wrong password; the caller learns the outcome from Consume.

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"html/template"
	"log/slog"
	"mime"
	"net/http"
	"net/url"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browserflow"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// FormFreshPath is the prompt, relative to BasePath.
const FormFreshPath = "/form/fresh"

//go:embed templates/fresh.html
var freshTemplateSource string

// freshPage is the prompt template's data.
type freshPage struct {
	Flow   string
	Login  string
	Error  bool
	Style  template.CSS
	Script template.JS
	Brand  loginBrand
}

// FreshUsers answers the Form login of a person, without creating or linking
// anything. ErrNoAccount is a person with none that can sign in.
type FreshUsers interface {
	FormLogin(ctx context.Context, user objectids.UserID) (string, error)
}

// ErrNoAccount is the answer of FreshUsers for a person with no login that can
// sign in.
var ErrNoAccount = identityrepo.ErrNoLinkedAccount

// freshSessionCookies are the session cookies a request to the prompt can
// present: the Form session's and the single sign-on session's.
func (h *Handler) freshSessions(request *http.Request) []string {
	return freshauth.PresentedSessions(request, h.cookies.name, browsersession.CookieName)
}

// WithFreshSignIn gives the Form plane the fresh sign-in primitive. Without it
// the prompt answers 503.
func (h *Handler) WithFreshSignIn(service *freshauth.Service, users FreshUsers) *Handler {
	if h == nil || service == nil || users == nil {
		return h
	}
	h.fresh, h.freshUsers = service, users
	return h
}

// openFresh reads the flow of the request, or answers it.
func (h *Handler) openFresh(
	writer http.ResponseWriter, request *http.Request, raw string,
) (freshauth.Pending, bool) {
	if h.fresh == nil || h.freshUsers == nil {
		writeProblem(writer, http.StatusServiceUnavailable)
		return freshauth.Pending{}, false
	}
	id, err := objectids.ParseObjectID(raw)
	if err != nil || !id.Valid() {
		writeProblem(writer, http.StatusBadRequest)
		return freshauth.Pending{}, false
	}
	pending, err := h.fresh.Open(request.Context(), id, freshauth.MethodForm, h.freshSessions(request))
	switch {
	case err == nil:
		return pending, true
	case errors.Is(err, freshauth.ErrFlowUnknown), errors.Is(err, freshauth.ErrFlowExpired):
		writeProblem(writer, http.StatusBadRequest)
	case errors.Is(err, freshauth.ErrWrongSession):
		writeProblem(writer, http.StatusForbidden)
	default:
		writeProblem(writer, http.StatusServiceUnavailable)
	}
	return freshauth.Pending{}, false
}

// renderFresh answers GET /auth/form/fresh.
func (h *Handler) renderFresh(writer http.ResponseWriter, request *http.Request) {
	securityHeaders(writer)
	query := request.URL.Query()
	raw, ok := singleValue(query, freshauth.FlowParam)
	if !ok {
		writeProblem(writer, http.StatusBadRequest)
		return
	}
	pending, ok := h.openFresh(writer, request, raw)
	if !ok {
		return
	}
	login, ok := h.freshLogin(writer, request, pending)
	if !ok {
		return
	}
	brand := h.loginBrand(request.Context())
	var body bytes.Buffer
	if err := h.freshTemplate.Execute(&body, freshPage{
		Flow:   pending.ID.String(),
		Login:  login,
		Error:  hasQueryKey(query, "error"),
		Style:  authPageStyle(),
		Script: authPageScript(),
		Brand:  brand,
	}); err != nil {
		writeProblem(writer, http.StatusServiceUnavailable)
		return
	}
	setAuthPagePolicy(writer.Header(), authPageCSP("'self'", brand.StyleSource))
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(body.Bytes())
}

// freshLogin reads the login the flow asks the password of: the person's own.
func (h *Handler) freshLogin(
	writer http.ResponseWriter, request *http.Request, pending freshauth.Pending,
) (string, bool) {
	login, err := h.freshUsers.FormLogin(request.Context(), pending.UserID)
	switch {
	case err == nil:
		return login, true
	case errors.Is(err, ErrNoAccount):
		writeProblem(writer, http.StatusForbidden)
	default:
		slog.ErrorContext(request.Context(), "Form fresh sign-in: could not read the login of a person", "err", err)
		writeProblem(writer, http.StatusServiceUnavailable)
	}
	return "", false
}

// submitFresh answers POST /auth/form/fresh.
func (h *Handler) submitFresh(writer http.ResponseWriter, request *http.Request) {
	securityHeaders(writer)
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeProblem(writer, http.StatusUnsupportedMediaType)
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, h.maxFormBodyBytes)
	if err := request.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeProblem(writer, http.StatusRequestEntityTooLarge)
			return
		}
		writeProblem(writer, http.StatusBadRequest)
		return
	}
	// The fields are the flow and the password. A login is ignored: the person
	// is the flow's. Nothing else is read.
	for key := range request.PostForm {
		if key != "flow" && key != "password" && key != "login" {
			writeProblem(writer, http.StatusBadRequest)
			return
		}
	}
	rawFlow, flowOK := singleValue(request.PostForm, "flow")
	password, passwordOK := singleValue(request.PostForm, "password")
	if !flowOK || !passwordOK || !validFormText(password, maxPasswordBytes) {
		writeProblem(writer, http.StatusBadRequest)
		return
	}
	pending, ok := h.openFresh(writer, request, rawFlow)
	if !ok {
		return
	}
	ctx := request.Context()
	login, ok := h.freshLogin(writer, request, pending)
	if !ok {
		return
	}
	// The entry counts before the password is looked at, so a wrong one and a
	// right one both use up the flow's allowance.
	switch err := h.fresh.CountAttempt(ctx, pending.ID); {
	case err == nil:
	case errors.Is(err, freshauth.ErrTooManyAttempts):
		http.Redirect(writer, request, freshauth.ReturnURL(pending.ReturnTo, pending.ID), http.StatusFound)
		return
	case errors.Is(err, freshauth.ErrFlowUnknown), errors.Is(err, freshauth.ErrFlowExpired):
		writeProblem(writer, http.StatusBadRequest)
		return
	default:
		slog.ErrorContext(ctx, "Form fresh sign-in: could not count a password entry", "err", err)
		writeProblem(writer, http.StatusServiceUnavailable)
		return
	}
	// The sign-in's own limiter, BEFORE the password is verified, so a wrong
	// one is counted: the same stage and login digest as the sign-in.
	if !h.admit(writer, request, BrowserAttempt{
		Stage:       BrowserAttemptFormCredential,
		LoginDigest: sha256.Sum256([]byte(login)),
	}) {
		return
	}
	verifier := h.form.AssertionVerifier(browserapp.FormSubmission{Login: login, Password: password})
	_, err = verifier.Verify(ctx, browserflow.VerificationContext{
		Provider: browserapp.FormProviderName,
		// Not a session: the shape the verifier asks for. It lands in the
		// attributes of an assertion that is never stored.
		OriginatingSessionID: pending.ID.String(),
	})
	if err != nil {
		switch {
		case errors.Is(err, browserapp.ErrAssertionVerifierUnavailable):
			writeProblem(writer, http.StatusServiceUnavailable)
		default:
			// A wrong password keeps the flow open: the prompt is shown again.
			failure := verifier.VerifyFailure()
			if !failure.Reason.Valid() {
				failure = browserapp.SignInFailure{Reason: browserapp.SignInBadCredentials}
			}
			http.Redirect(writer, request, BasePath+FormFreshPath+"?"+url.Values{
				freshauth.FlowParam: {pending.ID.String()}, "error": {"true"},
			}.Encode(), http.StatusFound)
			browserapp.RecordSignInFailure(request, browserapp.SignInPlaneForm, failure)
		}
		return
	}

	back := freshauth.ReturnURL(pending.ReturnTo, pending.ID)
	// The verified login is the flow's person's own, so the person is the
	// flow's.
	err = h.fresh.Complete(ctx, freshauth.CompleteInput{
		ID: pending.ID, Method: freshauth.MethodForm, UserID: pending.UserID,
		SessionDigest: pending.SessionDigest, At: h.fresh.Now(),
	})
	switch {
	case err == nil:
	case errors.Is(err, freshauth.ErrNotRecent):
		browserapp.RecordSignInFailure(request, browserapp.SignInPlaneForm,
			browserapp.SignInFailure{Reason: browserapp.SignInAuthenticationNotRecent, UserID: pending.UserID})
	case errors.Is(err, freshauth.ErrFlowUnknown), errors.Is(err, freshauth.ErrFlowExpired):
		writeProblem(writer, http.StatusBadRequest)
		return
	default:
		slog.ErrorContext(ctx, "Form fresh sign-in: could not record the sign-in", "err", err)
		writeProblem(writer, http.StatusServiceUnavailable)
		return
	}
	http.Redirect(writer, request, back, http.StatusFound)
}
