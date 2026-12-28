// Package adminmcp is the administration MCP endpoint (ADR-0064, issues 3810
// and 3811): `POST /mcp/console`, a stateless MCP server through which an agent
// client acts for one administrator, within that person's own permissions.
//
// It is a security boundary, and it fails closed. A request passes these checks
// in this order, and the first that does not hold answers:
//
//  1. the surface is on (agenticadmin): 404, whatever the method or credential;
//  2. the method is POST: 405;
//  3. the Origin is absent, this deployment, or a hosted client's: 403;
//  4. the credential is a bearer token that was issued for this endpoint to an
//     enabled client of an active person: 401. No cookie and no X-API-Key is
//     ever read, so a browser's ambient credential opens nothing;
//  5. the person is not the reserved account and holds no elevation: 403 (an
//     elevated person may call whoami, which says why the rest is refused);
//  6. a client that states its own version is not below its minimum: 426, the
//     shared gate of the API;
//  7. the message is one well-formed request of a supported version: 400;
//  8. for a tool, the session holds its minimum scope: 403.
//
// The tools are the hand-written reads of tools_hand.go; each runs through the
// administration step runner, which decides the call again.
package adminmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/elicitation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcpwire"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// SignalPlane is the plane of an authentication refusal of this endpoint.
const SignalPlane = "mcp_admin"

// The reasons of a refused request: a closed set.
const (
	// Before the person is known (access.authn_failed).
	ReasonOriginRefused    = "origin_refused"
	ReasonTokenNotAccepted = "token_not_accepted"
	ReasonTokenRejected    = "token_rejected"
	ReasonDeviceRevoked    = "device_revoked"
	// Of an authenticated person and client (access.agent_admin_refused).
	ReasonElevationActive = "elevation_active"
	ReasonReservedAccount = "reserved_account"
	ReasonScopeMissing    = "scope_missing"
)

// SignalReasons is the closed reason set, for the tests and the docs.
var SignalReasons = []string{
	ReasonOriginRefused, ReasonTokenNotAccepted, ReasonTokenRejected, ReasonDeviceRevoked,
	ReasonElevationActive, ReasonReservedAccount, ReasonScopeMissing, ReasonCredentialsViaForm,
}

// Authenticator resolves the bearer token of a request. It answers
// nativeauth.ErrWrongAudience, auth.ErrDeviceRevoked, another error that wraps
// auth.ErrCredentialRejected, or a dependency fault.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (auth.User, error)
}

// Clients lists the registered native clients.
type Clients interface {
	Clients(ctx context.Context) ([]nativeauth.Client, error)
}

// Config wires a Handler. A nil Enabled, Authenticator, Admit or Clients
// refuses what it would have decided.
type Config struct {
	// PublicOrigin is this deployment's origin. Empty keeps the endpoint off:
	// its audience and its Origin rule must not follow the Host header.
	PublicOrigin string
	// Enabled is the first check. It may be a second old (CachedSwitch);
	// Admit reads the setting again for every person.
	Enabled       func(ctx context.Context) bool
	Authenticator Authenticator
	// Admit decides on the authenticated person (AdmitResource).
	Admit func(ctx context.Context, person nativeauth.ResourcePerson) error
	// ClientVersion is the shared minimum client version gate (426). It runs
	// after the person is admitted. Nil has no minimum: the gate is a
	// compatibility rule, not an access rule.
	ClientVersion func(http.Handler) http.Handler
	Clients       Clients
	Tools         *Tools
	// Reads is the read catalogue, which decides whether a resource backed by
	// one of its views is listed. Nil lists such a resource by its tool alone.
	Reads *reads.Catalogue
	// ProductName answers the product name of the deployment's brand, for the
	// text of a resource or a prompt. Nil, or empty, is DefaultProductName.
	ProductName func(ctx context.Context) string
	Audit       audit.Recorder
	// ToolAccess says whether a person may be offered any tool: false lists
	// none. Nil lists by scope alone. Each call is still decided by the step
	// runner, so this only keeps a client from offering the person tools that
	// would all be refused.
	ToolAccess func(ctx context.Context, user auth.User) bool
	// WritesEnabled says whether the deployment's writes are on now
	// (agenticadmin.Settings(ctx).WritesEnabled): the plan tools are listed only
	// then. Nil is off. Each plan tool is refused by its own step as well, so a
	// list that was cached is no way round the switch.
	WritesEnabled func(ctx context.Context) bool
	// The paths of the native authorization server, for its metadata.
	AuthorizePath, TokenPath, RevokePath string
}

// Handler serves the endpoint and its metadata.
type Handler struct{ cfg Config }

// New builds the handler.
func New(cfg Config) *Handler { return &Handler{cfg: cfg} }

func (h *Handler) writesEnabled(ctx context.Context) bool {
	return h.cfg.WritesEnabled != nil && h.cfg.WritesEnabled(ctx)
}

func (h *Handler) enabled(ctx context.Context) bool {
	return h.cfg.PublicOrigin != "" && h.cfg.Enabled != nil && h.cfg.Enabled(ctx)
}

func (h *Handler) challenge() string {
	return `Bearer resource_metadata="` + h.cfg.PublicOrigin + ProtectedResourceMetadataPath + `"`
}

// refuse answers a refusal that is not a JSON-RPC answer. The registered
// sentence goes to the client; cause goes to the log only.
func (h *Handler) refuse(w http.ResponseWriter, r *http.Request, status int, code faults.Code, cause error) {
	httperr.Write(w, r, slog.Default(), status, faults.New(code, cause))
}

// ServeHTTP serves every method of the endpoint.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(r.Context()) {
		h.refuse(w, r, http.StatusNotFound, faults.AdminMcpDisabled, nil)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		h.refuse(w, r, http.StatusMethodNotAllowed, faults.AdminMcpMethodNotAllowed, nil)
		return
	}
	if admitted, err := h.originAdmitted(r); err != nil {
		h.unavailable(w, r, err)
		return
	} else if !admitted {
		signalUnauthenticated(r, ReasonOriginRefused)
		h.refuse(w, r, http.StatusForbidden, faults.AdminMcpOriginRefused, nil)
		return
	}
	user, ok := h.authenticate(w, r)
	if !ok {
		return
	}
	if !h.admit(w, r, user) {
		return
	}
	ctx := auth.ContextWithAuthenticatedUser(r.Context(), user, auth.AuthenticationSourceToken)
	// Its digest stays: the state of an elicitation belongs to one access token.
	_, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	ctx = contextWithElicited(ctx, elicited{accessToken: elicitation.AccessTokenRef(strings.TrimSpace(token))})
	r = r.WithContext(apimw.ContinueClientTrace(ctx))
	// The token stops here: no tool can read or forward it.
	r.Header = r.Header.Clone()
	r.Header.Del("Authorization")
	r.Header.Del("Cookie")
	var next http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.serveMessage(w, r, user)
	})
	if h.cfg.ClientVersion != nil {
		next = h.cfg.ClientVersion(next)
	}
	next.ServeHTTP(w, r)
}

func (h *Handler) unavailable(w http.ResponseWriter, r *http.Request, err error) {
	w.Header().Set("Retry-After", "5")
	h.refuse(w, r, http.StatusServiceUnavailable, faults.McpAuthenticationUnavailable, err)
}

// originAdmitted holds the Origin header to the DNS rebinding rule of the
// transport: none (not a browser), this deployment, or the origin of an https
// redirect URI of an enabled `mcp` client. A loopback client is not a browser
// page, so a loopback origin is refused.
func (h *Handler) originAdmitted(r *http.Request) (bool, error) {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true, nil
	}
	if len(origins) > 1 || origins[0] == "" {
		return false, nil
	}
	if origins[0] == h.cfg.PublicOrigin {
		return true, nil
	}
	if h.cfg.Clients == nil || !strings.HasPrefix(origins[0], "https://") {
		return false, nil
	}
	clients, err := h.cfg.Clients.Clients(r.Context())
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(clients, func(client nativeauth.Client) bool {
		return client.Enabled && client.EffectiveKind() == nativeauth.KindMCP &&
			slices.ContainsFunc(client.RedirectURIs, func(uri string) bool {
				return nativeauth.HTTPSRedirectOrigin(uri) == origins[0]
			})
	}), nil
}

// authenticate reads the bearer token, and no other credential. ok is false
// when an answer was written.
func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	refuse := func(code faults.Code, reason string, cause error) (auth.User, bool) {
		challenge := h.challenge()
		if reason != "" {
			signalUnauthenticated(r, reason)
			challenge += `, error="invalid_token"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		h.refuse(w, r, http.StatusUnauthorized, code, cause)
		return auth.User{}, false
	}
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		// Every client's first request: not a refused credential, so no
		// signal (the owner's decision on issue 3259).
		return refuse(faults.AdminMcpCredentialRequired, "", nil)
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	if len(values) > 1 || !strings.EqualFold(scheme, "Bearer") {
		return refuse(faults.AdminMcpTokenNotAccepted, ReasonTokenNotAccepted, nil)
	}
	if h.cfg.Authenticator == nil {
		h.unavailable(w, r, errors.New("no authenticator is composed"))
		return auth.User{}, false
	}
	user, err := h.cfg.Authenticator.Authenticate(r.Context(), strings.TrimSpace(token))
	switch {
	case errors.Is(err, nativeauth.ErrWrongAudience):
		return refuse(faults.AdminMcpTokenNotAccepted, ReasonTokenNotAccepted, err)
	case errors.Is(err, auth.ErrDeviceRevoked):
		return refuse(faults.AdminMcpSessionEnded, ReasonDeviceRevoked, err)
	case errors.Is(err, auth.ErrCredentialRejected):
		return refuse(faults.AdminMcpTokenRejected, ReasonTokenRejected, err)
	case err != nil:
		h.unavailable(w, r, err)
		return auth.User{}, false
	case user.CredentialKind != auth.CredentialKindMCP || user.NativeClientID == "":
		// An authenticator that admits another credential is a composition
		// error; the endpoint does not serve it.
		return refuse(faults.AdminMcpTokenNotAccepted, ReasonTokenNotAccepted, nil)
	}
	return user, true
}

// admit refuses a person an agent may not act for. ok is false when an answer
// was written.
func (h *Handler) admit(w http.ResponseWriter, r *http.Request, user auth.User) bool {
	userID, resolved := user.OwningUserID()
	if h.cfg.Admit == nil || !resolved {
		h.unavailable(w, r, errors.New("the person of the token cannot be decided on"))
		return false
	}
	err := h.cfg.Admit(r.Context(), nativeauth.ResourcePerson{UserID: userID, Email: user.Email, At: time.Now().UTC()})
	switch {
	case err == nil:
		return true
	case errors.Is(err, nativeauth.ErrResourceDisabled):
		// Switched off between the first check and this one.
		h.refuse(w, r, http.StatusNotFound, faults.AdminMcpDisabled, nil)
	case errors.Is(err, nativeauth.ErrElevationActive) && h.isWhoamiCall(r):
		// The one call a person under an elevation may make: whoami says
		// why every other is refused. It still runs through the step
		// runner, which asks for the elevation again on this call.
		return true
	case errors.Is(err, nativeauth.ErrElevationActive):
		h.recordRefusal(r, user, ReasonElevationActive, "")
		h.refuse(w, r, http.StatusForbidden, faults.AdminMcpElevationActive, nil)
	case errors.Is(err, nativeauth.ErrReservedAccount):
		h.recordRefusal(r, user, ReasonReservedAccount, "")
		h.refuse(w, r, http.StatusForbidden, faults.AdminMcpReservedAccount, nil)
	default:
		h.unavailable(w, r, err)
	}
	return false
}

// isWhoamiCall reports whether the request is a single tools/call of whoami,
// and leaves the body to be read again. It decides nothing else: the call is
// still validated and run as any other.
func (h *Handler) isWhoamiCall(r *http.Request) bool {
	body, err := mcpwire.ReadBody(r)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	message, err := mcpwire.DecodeMessage(body)
	if err != nil || message.Method != "tools/call" || message.IsNotification() {
		return false
	}
	var params struct {
		Name string `json:"name"`
	}
	return json.Unmarshal(message.Params, &params) == nil && params.Name == ToolWhoami
}

/* ── signals and audit ──────────────────────────────────────────────────── */

func signalUnauthenticated(r *http.Request, reason string) {
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: reason, Plane: SignalPlane,
	}))
}

// recordRefusal writes the audit row and the signal of a refusal of an
// authenticated person and client. tool is a registered name, or "": never
// text the client sent.
func (h *Handler) recordRefusal(r *http.Request, user auth.User, reason, tool string) {
	userID, _ := user.OwningUserID()
	accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminRefused, Reason: reason, UserGUID: userID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: user.NativeClientID,
	}))
	if h.cfg.Audit == nil {
		return
	}
	if typed, ok := h.cfg.Audit.(*audit.PostgresRecorder); ok && typed == nil {
		return
	}
	status := int32(http.StatusForbidden)
	h.cfg.Audit.Record(r.Context(), audit.Event{
		Timestamp: time.Now().UTC(), UserGUID: audit.UserGUID(userID), EventType: audit.EventTypeAPI,
		Action:     "Administration MCP call refused: " + reason,
		HTTPMethod: r.Method, HTTPRoute: nativeauth.AdminMCPPath, StatusCode: &status, IsError: true,
		CredentialKind: audit.CredentialKindMCP, Via: audit.ViaMCP, MCPClient: user.NativeClientID, Tool: tool,
	})
}

/* ── messages ───────────────────────────────────────────────────────────── */

func writeRejection(w http.ResponseWriter, id json.RawMessage, rejected *rejection) {
	response := mcpwire.NewError(id, rejected.code, rejected.fault.Sentence())
	data := map[string]any{"code": string(rejected.fault)}
	for key, value := range rejected.data {
		data[key] = value
	}
	response.Error.Data = data
	mcpwire.Write(w, rejected.status, response)
}

func (h *Handler) serveMessage(w http.ResponseWriter, r *http.Request, user auth.User) {
	body, err := mcpwire.ReadBody(r)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, mcpwire.ErrBodyTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeRejection(w, nil, &rejection{status: status, code: mcpwire.CodeInvalidRequest, fault: faults.AdminMcpInvalidRequest})
		return
	}
	message, err := mcpwire.DecodeMessage(body)
	if err != nil {
		code := mcpwire.CodeParseError
		if errors.Is(err, mcpwire.ErrBatchUnsupported) {
			code = mcpwire.CodeInvalidRequest
		}
		writeRejection(w, nil, badRequest(code, faults.AdminMcpInvalidRequest))
		return
	}
	c, rejected := parseCall(r, message)
	if rejected != nil {
		writeRejection(w, message.ID, rejected)
		return
	}
	if message.IsNotification() {
		// Nothing here reacts to a notification, and none is ever run as
		// a call: a tool call without an id does nothing.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	h.dispatch(w, r, user, &c)
}

func (h *Handler) dispatch(w http.ResponseWriter, r *http.Request, user auth.User, c *call) {
	stateless := c.version == Version20260728
	switch method := c.message.Method; {
	case method == "server/discover" && stateless:
		mcpwire.Write(w, http.StatusOK, c.resultOfType("complete", map[string]any{
			"supportedVersions": SupportedVersions,
			"capabilities":      serverCapabilities(),
			"instructions":      instructions,
			"_meta":             map[string]any{metaServerInfo: h.serverInfo()},
			"cacheScope":        "private",
			"ttlMs":             listTTLMillis,
		}))
	case method == "initialize" && !stateless:
		mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
			"protocolVersion": c.version,
			"capabilities":    serverCapabilities(),
			"serverInfo":      h.serverInfo(),
			"instructions":    instructions,
		}))
	case method == "ping" && !stateless:
		mcpwire.Write(w, http.StatusOK, c.result(map[string]any{}))
	case method == "tools/list":
		mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
			"tools": h.cfg.Tools.listed(h.listScopes(r.Context(), user), h.writesEnabled(r.Context())), "cacheScope": "private", "ttlMs": listTTLMillis,
		}))
	case method == "resources/list":
		mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
			"resources": h.listResources(h.listScopes(r.Context(), user)), "cacheScope": "private", "ttlMs": listTTLMillis,
		}))
	case method == "resources/templates/list":
		mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
			"resourceTemplates": []any{}, "cacheScope": "private", "ttlMs": listTTLMillis,
		}))
	case method == "resources/read":
		h.readResource(w, r, user, c)
	case method == "prompts/list":
		mcpwire.Write(w, http.StatusOK, c.result(map[string]any{
			"prompts": h.listPrompts(h.listScopes(r.Context(), user)), "cacheScope": "private", "ttlMs": listTTLMillis,
		}))
	case method == "prompts/get":
		h.getPrompt(w, r, user, c)
	case method == "tools/call":
		h.callTool(w, r, user, c)
	default:
		status := http.StatusOK
		if stateless {
			status = http.StatusNotFound
		}
		writeRejection(w, c.message.ID, &rejection{
			status: status, code: mcpwire.CodeMethodNotFound, fault: faults.AdminMcpMethodUnknown,
		})
	}
}

// serverCapabilities are the features the endpoint serves: tools, resources
// and prompts. None of them lists changes by itself, so none declares it.
func serverCapabilities() map[string]any {
	return map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}}
}

// listTTLMillis is how long a client may keep the tool list: the scopes and the
// permissions of the person can change at any time, and each call is checked
// again.
const listTTLMillis = 60_000

const instructions = "Administration of this deployment, for the signed-in administrator and within that person's own permissions."

func (h *Handler) serverInfo() map[string]any {
	return map[string]any{"name": "administration-mcp", "title": "Administration MCP", "version": h.cfg.Tools.Version()}
}

func (h *Handler) callTool(w http.ResponseWriter, r *http.Request, user auth.User, c *call) {
	tool, known := h.cfg.Tools.lookup(c.params.Name)
	if !known {
		status := http.StatusOK
		if c.version == Version20260728 {
			status = http.StatusBadRequest
		}
		writeRejection(w, c.message.ID, &rejection{status: status, code: mcpwire.CodeInvalidParams, fault: faults.AdminMcpToolUnknown})
		return
	}
	if !tool.openTo(user.CredentialScopes) {
		h.recordRefusal(r, user, ReasonScopeMissing, tool.Name)
		challenge := h.challenge() + `, error="insufficient_scope"`
		if tool.Scope != "" {
			challenge += `, scope="` + tool.Scope + `"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		writeRejection(w, c.message.ID, &rejection{
			status: http.StatusForbidden, code: mcpwire.CodeInvalidRequest, fault: faults.AdminScopeMissing,
			data: map[string]any{"scope": tool.Scope},
		})
		return
	}
	if tool.Writes && carriesCredential(c.params.Arguments, c.params.InputResponses) {
		// Before the tool sees the call: nothing of it is planned, stored or hashed.
		h.recordRefusal(r, user, ReasonCredentialsViaForm, tool.Name)
		mcpwire.Write(w, http.StatusOK, c.result(structuredResult(map[string]any{
			"code": CodeCredentialsViaForm, "message": credentialsViaFormMessage, "reason": ReasonCredentialsViaForm,
		}, true)))
		return
	}
	request := elicitedRequest(r.Context())
	request.version, request.capabilities = c.version, c.capabilities
	request.state, request.responses = c.params.RequestState, c.params.InputResponses
	content, err := tool.Run(contextWithElicited(r.Context(), request), user, c.params.Arguments)
	var refused *steprunner.Refused
	if errors.As(err, &refused) && refused.Code == string(faults.AdminScopeMissing) && len(refused.Scopes) > 0 {
		// A plan tool found that the token lacks the write scope of a step's
		// area: 403 insufficient_scope naming the scopes, as for a tool that the
		// token's scopes do not open.
		w.Header().Set("WWW-Authenticate", h.challenge()+`, error="insufficient_scope", scope="`+strings.Join(refused.Scopes, " ")+`"`)
		writeRejection(w, c.message.ID, &rejection{
			status: http.StatusForbidden, code: mcpwire.CodeInvalidRequest, fault: faults.AdminScopeMissing,
			data: map[string]any{"scopes": refused.Scopes, "request_id": refused.RequestID},
		})
		return
	}
	var step *StepRequired
	if errors.As(err, &step) {
		mcpwire.Write(w, http.StatusOK, c.personStep(step.Step))
		return
	}
	if result, ok := toolFailure(err); ok {
		mcpwire.Write(w, http.StatusOK, c.result(result))
		return
	}
	encoded, encodeErr := json.Marshal(content)
	if err = errors.Join(err, encodeErr); err != nil {
		code := faults.AdminMcpToolFailed
		logToolFailure(r.Context(), tool.Name, code, err)
		mcpwire.Write(w, http.StatusOK, c.result(codedFailure(code)))
		return
	}
	mcpwire.Write(w, http.StatusOK, c.result(toolResult(string(encoded), encoded, false)))
}

// StepRequired is the error of a tool whose call waits for the person.
type StepRequired struct{ Step PersonStep }

func (*StepRequired) Error() string { return "adminmcp: the person must take a step first" }

// logToolFailure logs a failure of a tool or a resource. The client gets the
// registered code only.
func logToolFailure(ctx context.Context, name string, code faults.Code, err error) {
	slog.ErrorContext(ctx, "an administration MCP tool failed",
		"code", string(code), "tool", name, "err", err, "support_ref", faults.SupportRef(ctx))
}

// toolResult is the result of a tool. The text block is the same JSON as the
// structured content, never prose: user-controlled text reaches a model only as
// a string field of a named, bounded structure (ADR-0064 decision 5, "Prompt
// injection", layer 1). A result with no structured content is the link of a
// step that waits for the person.
func toolResult(text string, structured json.RawMessage, failed bool) map[string]any {
	result := map[string]any{
		"content": []any{map[string]any{"type": "text", "text": text}},
		"isError": failed,
	}
	if structured != nil {
		result["structuredContent"] = structured
	}
	return result
}

// result answers the request in the form of its version.
func (c *call) result(result map[string]any) mcpwire.Response {
	if c.version != Version20260728 {
		return mcpwire.NewResult(c.message.ID, result)
	}
	return c.resultOfType("complete", result)
}

func (c *call) resultOfType(resultType string, result map[string]any) mcpwire.Response {
	result["resultType"] = resultType
	return mcpwire.NewResult(c.message.ID, result)
}
