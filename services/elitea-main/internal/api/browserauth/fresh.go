package browserauth

// The Form password prompt of the fresh sign-in primitive (ADR-0064 §4, issue
// 3835).
//
//	GET  /auth/form/fresh?flow=<flow>   the prompt: login and password
//	POST /auth/form/fresh               the answer
//
// It is the Form plane's half of freshauth: the person types the login and
// password again, nothing is read from a browser session, and none is created,
// extended or replaced. No cookie is set at all.
//
// The password is checked by the Form provider's own verifier, after the
// sign-in's own credential limiter admitted the attempt (the same stage and
// the same login digest as the ordinary sign-in and the re-entry, so all of
// them share one budget per login), and a failure is recorded as the ordinary
// sign-in failure. The account the login belongs to is then read without
// writing anything (identityrepo.LinkedFormUser) and handed, with the time of
// the entry, to freshauth, which holds it to the flow: the same person as the
// one who started it. A flow is refused while break_glass.refuse_form_admin
// applies (freshauth.WithFormRefusal), on the prompt and again on the answer.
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
	Error  bool
	Style  template.CSS
	Script template.JS
	Brand  loginBrand
}

// FreshUsers answers which account a Form login belongs to, without creating
// or linking anything. ErrNoAccount is a login with none that can sign in.
type FreshUsers interface {
	LinkedUser(ctx context.Context, login string) (objectids.UserID, error)
}

// ErrNoAccount is the answer of FreshUsers for a login with no account that
// can sign in.
var ErrNoAccount = identityrepo.ErrNoLinkedAccount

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
	pending, err := h.fresh.Open(request.Context(), id, freshauth.MethodForm)
	switch {
	case err == nil:
		return pending, true
	case errors.Is(err, freshauth.ErrFlowUnknown), errors.Is(err, freshauth.ErrFlowExpired):
		writeProblem(writer, http.StatusBadRequest)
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
	brand := h.loginBrand(request.Context())
	var body bytes.Buffer
	if err := h.freshTemplate.Execute(&body, freshPage{
		Flow:   pending.ID.String(),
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
	if len(request.PostForm) != 3 {
		writeProblem(writer, http.StatusBadRequest)
		return
	}
	rawFlow, flowOK := singleValue(request.PostForm, "flow")
	login, loginOK := singleValue(request.PostForm, "login")
	password, passwordOK := singleValue(request.PostForm, "password")
	if !flowOK || !loginOK || !passwordOK ||
		!validFormText(login, browserflow.MaxProviderReferenceBytes) || !validFormText(password, maxPasswordBytes) {
		writeProblem(writer, http.StatusBadRequest)
		return
	}
	pending, ok := h.openFresh(writer, request, rawFlow)
	if !ok {
		return
	}
	ctx := request.Context()
	// The sign-in's own limiter, BEFORE the password is verified, so a wrong
	// one is counted: the same stage and login digest as the sign-in.
	if !h.admit(writer, request, BrowserAttempt{
		Stage:       BrowserAttemptFormCredential,
		LoginDigest: sha256.Sum256([]byte(login)),
	}) {
		return
	}
	verifier := h.form.AssertionVerifier(browserapp.FormSubmission{Login: login, Password: password})
	assertion, err := verifier.Verify(ctx, browserflow.VerificationContext{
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
	userID, err := h.freshUsers.LinkedUser(ctx, assertion.ProviderReference)
	if err != nil {
		if !errors.Is(err, ErrNoAccount) {
			slog.ErrorContext(ctx, "Form fresh sign-in: could not read the account of a login", "err", err)
			writeProblem(writer, http.StatusServiceUnavailable)
			return
		}
		h.closeFresh(request, pending.ID, freshauth.RefusedOtherPerson)
		browserapp.RecordSignInFailure(request, browserapp.SignInPlaneForm,
			browserapp.SignInFailure{Reason: browserapp.SignInIdentityConflict})
		http.Redirect(writer, request, back, http.StatusFound)
		return
	}
	err = h.fresh.Complete(ctx, freshauth.CompleteInput{
		ID: pending.ID, Method: freshauth.MethodForm, UserID: userID, At: h.fresh.Now(),
	})
	switch {
	case err == nil:
	case errors.Is(err, freshauth.ErrWrongPerson):
		browserapp.RecordSignInFailure(request, browserapp.SignInPlaneForm,
			browserapp.SignInFailure{Reason: browserapp.SignInIdentityConflict, UserID: userID})
	case errors.Is(err, freshauth.ErrNotRecent):
		browserapp.RecordSignInFailure(request, browserapp.SignInPlaneForm,
			browserapp.SignInFailure{Reason: browserapp.SignInAuthenticationNotRecent, UserID: userID})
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

// closeFresh closes a flow that cannot complete. A failure to write it is
// logged; the flow then ends by its own time.
func (h *Handler) closeFresh(request *http.Request, id objectids.ObjectID, reason freshauth.Refusal) {
	if err := h.fresh.Refuse(request.Context(), id, reason); err != nil {
		slog.ErrorContext(request.Context(), "Form fresh sign-in: could not close a refused flow", "err", err)
	}
}
