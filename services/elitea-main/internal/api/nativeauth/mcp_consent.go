package nativeauth

// The sign-in of an `mcp` client (ADR-0064 decision 4, story M0.3, issue 3812).
// It is the native sign-in with an audience and scopes, and with stricter rules
// for the browser session that approves it. An `app` request does not reach
// this file, except to be refused when it asks for an audience or a scope.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// consentSignInMaxAge is how old the browser sign-in that approves an MCP
// client of the administration endpoint can be. It is a rule of the consent,
// not the deployment's setting. The two coding resources have their own, longer
// window (consentMaxAgeFor).
const consentSignInMaxAge = 15 * time.Minute

// consentMaxAgeFor is how old the browser sign-in that approves a client of
// this resource can be (ADR-0064 A2.4): 15 minutes for the administration
// endpoint, the deployment's consent_max_age for the project MCP server and
// the model endpoint. The deployment's value is held to the range the
// amendment allows, whatever was composed.
func (h *Handler) consentMaxAgeFor(ctx context.Context, kind domain.ResourceKind) time.Duration {
	if kind == domain.ResourceAdminMCP {
		return consentSignInMaxAge
	}
	var maxAge time.Duration
	if h.cfg.CodingConsentMaxAge != nil {
		maxAge = h.cfg.CodingConsentMaxAge(ctx)
	}
	if maxAge <= 0 {
		return domain.DefaultCodingConsentMaxAge
	}
	return min(max(maxAge, domain.MinCodingConsentMaxAge), domain.MaxCodingConsentMaxAge)
}

// codingKind says whether an authorization asks for one of the two coding
// resources, which hold the consent POST to the stricter rules of A2.4.
func (h *Handler) codingKind(authorization domain.Authorization) bool {
	resource, known := h.cfg.Store.Config().Resources.Lookup(authorization.Resource)
	return known && resource.Kind != domain.ResourceAdminMCP
}

// maxRequestedScopes bounds the scopes of a request and of an answer
// (native_authorizations_audience_check).
const maxRequestedScopes = 64

const maxDeviceNameBytes = 64

// The reasons of a refused consent: a closed set (access.agent_admin_refused).
const (
	ConsentReasonElevationActive = "elevation_active"
	ConsentReasonReservedAccount = "reserved_account"
	ConsentReasonSessionKind     = "browser_session_refused"
	ConsentReasonFormRefused     = "form_session_refused"
	ConsentReasonScopeNotHeld    = "scope_not_held"
	ConsentReasonProjectNotHeld  = "project_not_held"
)

// requestedTarget reads `resource` and `scope` of an authorization request.
// oauth is "" when the request is accepted, or the error of the redirect.
func (h *Handler) requestedTarget(client domain.Client, query url.Values) (resource string, scopes []string, oauth string, code faults.Code) {
	requested := strings.Fields(query.Get("scope"))
	if client.EffectiveKind() != domain.KindMCP {
		if query.Has("resource") {
			return "", nil, "invalid_target", faults.NativeAuthInvalidTarget
		}
		// Any other scope of an app is ignored, as it always was.
		if h.cfg.Consent != nil && slices.ContainsFunc(requested, h.cfg.Consent.KnownScope) {
			return "", nil, "invalid_scope", faults.NativeAuthScopeRefused
		}
		return "", nil, "", ""
	}
	target, ok := h.cfg.Store.Config().Resources.Lookup(query.Get("resource"))
	if !ok {
		return "", nil, "invalid_target", faults.NativeAuthInvalidTarget
	}
	for _, scope := range requested {
		if !h.cfg.Consent.KnownScope(scope) {
			return "", nil, "invalid_scope", faults.NativeAuthScopeRefused
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if len(scopes) > maxRequestedScopes {
		return "", nil, "invalid_scope", faults.NativeAuthScopeRefused
	}
	return target.URI, scopes, "", ""
}

// describedRedirect holds a client that presented its metadata document's URL
// to the document. It reports false when a page was written.
func (h *Handler) describedRedirect(w http.ResponseWriter, r *http.Request, client domain.Client, presented, redirectURI string) bool {
	if presented == client.ClientID {
		return true
	}
	document, err := h.cfg.MetadataDocuments.Read(r.Context(), client.MetadataDocumentURL)
	if err == nil && document.AdmitsRedirect(redirectURI, client.AllowLocalhostRedirect) {
		return true
	}
	slog.WarnContext(r.Context(), "native authorization refused: client ID metadata document",
		"client_id", client.ClientID, "document_read", err == nil, "err", err)
	h.faultPage(w, r, http.StatusBadRequest, faults.NativeAuthMetadataDocumentRefused)
	return false
}

// defaultSessionName is "client on platform", from the registered name and the
// browser: an MCP client sends neither.
func defaultSessionName(client domain.Client, platform string) string {
	name := client.DisplayName
	if name == "" {
		name = client.ClientID
	}
	suffix := ""
	if label := platformNames[platform]; label != "" {
		suffix = " on " + label
	}
	for len(name)+len(suffix) > maxDeviceNameBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return strings.TrimSpace(name) + suffix
}

var platformNames = map[string]string{
	"ios": "iOS", "android": "Android", "macos": "macOS", "windows": "Windows", "linux": "Linux",
}

// browserPlatform guesses the platform from the browser. It only fills a name
// that the person can change.
func browserPlatform(r *http.Request) string {
	agent := r.UserAgent()
	for _, known := range []struct{ mark, platform string }{
		{"iPhone", "ios"}, {"iPad", "ios"}, {"Android", "android"}, {"Macintosh", "macos"},
		{"Windows", "windows"}, {"Linux", "linux"},
	} {
		if strings.Contains(agent, known.mark) {
			return known.platform
		}
	}
	return "other"
}

/* ── the consent rules ──────────────────────────────────────────────────── */

func (h *Handler) faultPage(w http.ResponseWriter, r *http.Request, status int, code faults.Code) {
	h.errorPage(w, r, status, code.Sentence()+" ("+string(code)+")")
}

// refuseConsent answers a person who may not approve an MCP client, with the
// audit row and the signal.
func (h *Handler) refuseConsent(
	w http.ResponseWriter, r *http.Request, authorization domain.Authorization, userID objectids.UserID, reason string, code faults.Code,
) {
	signalAgentAdminRefused(r, reason, authorization.ClientID, userID)
	h.record(r.Context(), audit.Event{
		UserGUID: userPtr(userID), Action: h.refusedAction(authorization.Resource, reason),
		HTTPMethod: r.Method, HTTPRoute: accesssignal.RouteOf(r), StatusCode: int32Ptr(http.StatusForbidden), IsError: true,
		EntityName: authorization.DeviceName, Via: audit.ViaMCP, MCPClient: authorization.ClientID,
	})
	h.faultPage(w, r, http.StatusForbidden, code)
}

// resourceConsent applies every rule of an MCP consent, in the same way when
// the page is shown and when it is answered. ok is false when an answer was
// written.
func (h *Handler) resourceConsent(
	w http.ResponseWriter, r *http.Request, authorization domain.Authorization, handle string, user auth.User, userID objectids.UserID,
) (client domain.Client, offer domain.ResourceOffer, ok bool) {
	unavailable := func(err error) (domain.Client, domain.ResourceOffer, bool) {
		slog.ErrorContext(r.Context(), "native authorization: consent of an MCP client not decided", "err", err)
		h.errorPage(w, r, http.StatusServiceUnavailable, "The sign-in service is temporarily unavailable.")
		return domain.Client{}, domain.ResourceOffer{}, false
	}
	stop := domain.ResourceOffer{}
	if h.cfg.Consent == nil {
		h.refuseMCPSignIn(w, r)
		return client, stop, false
	}
	client, active, err := h.cfg.Registry.Active(r.Context(), authorization.ClientID)
	if err != nil {
		return unavailable(err)
	}
	if !active || client.EffectiveKind() != domain.KindMCP {
		h.errorPage(w, r, http.StatusBadRequest, "This app is not registered with this server.")
		return client, stop, false
	}
	resource, known := h.cfg.Store.Config().Resources.Lookup(authorization.Resource)
	if !known {
		h.faultPage(w, r, http.StatusBadRequest, faults.NativeAuthInvalidTarget)
		return client, stop, false
	}

	// The person, before the session: an elevated person is told about the
	// elevation and not about the sealed session that may carry it.
	err = h.cfg.Store.AdmitResource(r.Context(), resource, domain.ResourcePerson{UserID: userID, Email: user.Email})
	switch {
	case errors.Is(err, domain.ErrResourceDisabled):
		h.faultPage(w, r, http.StatusForbidden, faults.NativeAuthResourceDisabled)
		return client, stop, false
	case errors.Is(err, domain.ErrResourceNotAllowed):
		h.faultPage(w, r, http.StatusForbidden, faults.NativeAuthResourceNotAllowed)
		return client, stop, false
	case errors.Is(err, domain.ErrInvalidTarget):
		// A project the person does not belong to reads as one that does not
		// exist (ADR-0064 A2.1).
		h.faultPage(w, r, http.StatusBadRequest, faults.NativeAuthInvalidTarget)
		return client, stop, false
	case errors.Is(err, domain.ErrElevationActive):
		h.refuseConsent(w, r, authorization, userID, ConsentReasonElevationActive, faults.AdminMcpElevationActive)
		return client, stop, false
	case errors.Is(err, domain.ErrReservedAccount):
		h.refuseConsent(w, r, authorization, userID, ConsentReasonReservedAccount, faults.AdminMcpReservedAccount)
		return client, stop, false
	case err != nil:
		return unavailable(err)
	}

	switch user.Credential().Kind {
	case auth.CredentialKindSession:
	case auth.CredentialKindForm:
		if h.cfg.FormApprovalRefused != nil {
			refused, err := h.cfg.FormApprovalRefused(r.Context())
			if err != nil {
				return unavailable(err)
			}
			if refused {
				h.refuseConsent(w, r, authorization, userID, ConsentReasonFormRefused, faults.NativeAuthFormSessionRefused)
				return client, stop, false
			}
		}
	default:
		h.refuseConsent(w, r, authorization, userID, ConsentReasonSessionKind, faults.NativeAuthBrowserSessionRefused)
		return client, stop, false
	}
	maxAge := h.consentMaxAgeFor(r.Context(), resource.Kind)
	recent := apimw.RecentAuthentication{MaxAge: maxAge, Now: h.now}
	if _, ok := recent.Check(r); !ok {
		// Not a refusal of the person: they sign in again and come back.
		h.recentSignInPage(w, r, handle, maxAge)
		return client, stop, false
	}

	offer, err = h.cfg.Consent.Offer(r.Context(), resource, user)
	if err != nil {
		return unavailable(err)
	}
	return client, offer, true
}

// recentSignInPage asks for a new sign-in on the plane of the session, with
// the way back to this request.
func (h *Handler) recentSignInPage(w http.ResponseWriter, r *http.Request, handle string, maxAge time.Duration) {
	code := faults.NativeAuthRecentSignInRequired
	back := url.Values{"target_to": {ContinuePath + "?" + url.Values{"request": {handle}}.Encode()}}
	limited := url.Values{"max_age": {strconv.Itoa(int(maxAge.Seconds()))}, "target_to": back["target_to"]}
	again := ""
	switch apimw.ReauthenticationMethodOf(r) {
	case browsersession.ProviderOIDC:
		again = "/auth/oidc/login?" + limited.Encode()
	case browsersession.ProviderSAML:
		again = "/auth/saml/login?" + limited.Encode()
	case browsersession.ProviderForm:
		again = browserauth.BasePath + browserauth.FormReauthenticatePath + "?" + back.Encode()
	}
	if again == "" || h.cfg.Pages == nil {
		h.faultPage(w, r, http.StatusForbidden, code)
		return
	}
	h.cfg.Pages.RenderErrorWithLink(w, r, http.StatusForbidden, code.Sentence()+" ("+string(code)+")", "Sign in again", again)
}

/* ── the page and its answer ────────────────────────────────────────────── */

// consentChoice is what the page shows as chosen. The zero value is the page
// as it opens.
type consentChoice struct {
	answered   bool
	scopes     []string
	deviceName string
	notice     string
	// project is the project the page shows as chosen after an answer that was
	// not accepted, the zero id for the default.
	project objectids.ProjectID
}

func (h *Handler) renderResourceConsent(
	w http.ResponseWriter, r *http.Request, page browserauth.NativeConsent, authorization domain.Authorization,
	offer domain.ResourceOffer, choice consentChoice,
) {
	resource := &browserauth.NativeResourceConsent{
		Title: offer.Title, URI: authorization.Resource, Notes: offer.Notes, Notice: choice.notice,
		Paragraph: offer.Paragraph, Lifetime: offer.Lifetime, Nothing: offer.Nothing,
	}
	if h.codingKind(authorization) {
		user, _ := auth.UserFromContext(r.Context())
		resource.CSRF = h.consentCSRF(r, authorization.Resource, page.Request, user)
	}
	if projects := offer.Projects; projects != nil {
		selected := projects.Default()
		if choice.answered && projects.Has(choice.project) {
			selected = choice.project
		}
		resource.ProjectLabel = projects.Label
		for _, option := range projects.Options {
			resource.Projects = append(resource.Projects, browserauth.NativeProject{
				ID: option.ID.String(), Name: option.Name, Selected: option.ID == selected,
			})
		}
	}
	for _, scope := range offer.Scopes {
		checked := scope.Preselected
		if choice.answered {
			checked = slices.Contains(choice.scopes, scope.Name)
		}
		if last := len(resource.Groups) - 1; last < 0 || resource.Groups[last].Title != scope.Group {
			resource.Groups = append(resource.Groups, browserauth.NativeScopeGroup{Title: scope.Group})
		}
		group := &resource.Groups[len(resource.Groups)-1]
		group.Scopes = append(group.Scopes, browserauth.NativeScope{
			Name: scope.Name, Label: scope.Label, Checked: checked,
			Requested: slices.Contains(authorization.Scopes, scope.Name),
		})
	}
	if choice.answered {
		page.DeviceName = choice.deviceName
	}
	page.Resource = resource
	h.cfg.Pages.RenderConsent(w, r, page)
}

// approveResource records the approval of an MCP client. ok is false when an
// answer was written.
func (h *Handler) approveResource(
	w http.ResponseWriter, r *http.Request, authorization domain.Authorization, handle string, user auth.User, userID objectids.UserID,
) (decision domain.Decision, name string, ok bool) {
	client, offer, ok := h.resourceConsent(w, r, authorization, handle, user, userID)
	if !ok {
		return domain.Decision{}, "", false
	}
	form := r.PostForm
	var defaultProject objectids.ProjectID
	if offer.Projects != nil {
		// The page offered a choice, so an answer names exactly one project of
		// it. What was posted is held to what the person belongs to NOW: a
		// project of another person, a deleted one or a made-up one is refused,
		// and nothing is issued.
		posted, valid := objectids.Param[objectids.ProjectID](form.Get("project_id"))
		if len(form["project_id"]) != 1 || !valid || !offer.Projects.Has(posted) {
			h.refuseConsent(w, r, authorization, userID, ConsentReasonProjectNotHeld, faults.NativeAuthInvalidTarget)
			return domain.Decision{}, "", false
		}
		defaultProject = posted
	} else if form.Has("project_id") {
		h.refuseConsent(w, r, authorization, userID, ConsentReasonProjectNotHeld, faults.NativeAuthInvalidTarget)
		return domain.Decision{}, "", false
	}
	var scopes []string
	for _, scope := range form["scope"] {
		if !offer.Holds(scope) {
			// The page never offers it, or the person lost it since.
			h.refuseConsent(w, r, authorization, userID, ConsentReasonScopeNotHeld, faults.NativeAuthScopeRefused)
			return domain.Decision{}, "", false
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	name = strings.TrimSpace(form.Get("device_name"))
	notice := ""
	switch {
	case len(form["device_name"]) != 1 || !validDeviceName(name):
		notice = "Enter a session name of at most 64 characters. Letters outside the Latin alphabet count as two or more."
	case len(scopes) == 0:
		notice = "Choose at least one permission, or cancel."
	}
	if notice != "" {
		h.renderResourceConsent(w, r, h.consentPage(client, authorization, handle, user, userID), authorization, offer,
			consentChoice{answered: true, scopes: scopes, deviceName: name, notice: notice, project: defaultProject})
		return domain.Decision{}, "", false
	}
	decision, err := h.cfg.Store.DecideResource(r.Context(), authorization.ID, domain.Consent{
		UserID: userID, Allow: true, Scopes: scopes, DeviceName: name, DefaultProjectID: defaultProject,
	})
	if err != nil {
		h.decisionFailed(w, r, err)
		return domain.Decision{}, "", false
	}
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminClientAuthorized, Reason: h.cfg.Consent.Class(scopes), Scopes: scopes,
		UserGUID: userID, EntityKind: accesssignal.EntityMCPClient, EntityID: authorization.ClientID,
	}))
	return decision, name, true
}

/* ── the answer is the page's ───────────────────────────────────────────── */

// consentCSRF is the token a coding resource's consent page carries and its
// answer must return (ADR-0064 A2.4). It is bound to what the answer is for: the
// request, the resource, the person and the browser session that was shown the
// page, and keyed with the binder cookie of this browser, which a page of
// another site can neither read nor set. A token of another page, person,
// session or browser does not verify.
func (h *Handler) consentCSRF(r *http.Request, resource, handle string, user auth.User) string {
	mac := hmac.New(sha256.New, []byte(h.binder(r)))
	for _, part := range []string{"elitea native consent v1", resource, handle, user.UserID, strconv.FormatInt(user.BrowserSessionRef, 10)} {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// consentAnswerIsThePages holds the answer to a coding resource to the page it
// was shown on: the Origin must be present and this server's, and the token must
// be the one the page carried. It writes the refusal and reports false
// otherwise. The administration endpoint is held to the rules it always had.
func (h *Handler) consentAnswerIsThePages(w http.ResponseWriter, r *http.Request, authorization domain.Authorization, handle string, user auth.User) bool {
	if !h.codingKind(authorization) {
		return true
	}
	origin, present := r.Header["Origin"]
	if !present || len(origin) != 1 || origin[0] != h.cfg.PublicOrigin {
		h.errorPage(w, r, http.StatusForbidden, "The answer did not come from this server's page. No sign-in was approved.")
		return false
	}
	posted := r.PostForm["csrf"]
	expected := h.consentCSRF(r, authorization.Resource, handle, user)
	if len(posted) != 1 || subtle.ConstantTimeCompare([]byte(posted[0]), []byte(expected)) != 1 {
		slog.WarnContext(r.Context(), "native authorization refused: the consent answer carries no valid token",
			"client_id", authorization.ClientID, "token_posted", len(posted) == 1)
		h.errorPage(w, r, http.StatusForbidden, "The answer did not come from this server's page. Start the sign-in again from the client. No sign-in was approved.")
		return false
	}
	return true
}

// refusedAction is the audit text of a refused sign-in. It names the resource
// that was asked for: the administration endpoint keeps its original wording.
func (h *Handler) refusedAction(resourceURI, reason string) string {
	name := "MCP"
	if resource, known := h.cfg.Store.Config().Resources.Lookup(resourceURI); known {
		switch resource.Kind {
		case domain.ResourceAdminMCP:
			name = "Administration MCP"
		case domain.ResourceProjectMCP:
			name = "Project MCP server"
		case domain.ResourceModel:
			name = "Model endpoint"
		}
	}
	return name + " sign-in refused: " + reason
}
