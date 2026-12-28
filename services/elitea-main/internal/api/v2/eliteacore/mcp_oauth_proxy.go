package eliteacore

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

const (
	mcpOAuthProxyMaxRequestBytes  = 64 * 1024
	mcpOAuthProxyMaxResponseBytes = 512 * 1024
	mcpOAuthProxyTimeout          = 30 * time.Second
	mcpOAuthDiscoveryBudget       = 20 * time.Second
	mcpOAuthExchangeBudget        = 10 * time.Second
	mcpOAuthProxyMaxListItems     = 32
)

var errMCPProxyInvalidRequest = errors.New("invalid MCP proxy request")

type mcpOAuthProxyRequest struct {
	AuthorizationReferenceOnly bool            `json:"authorization_reference_only,omitempty"`
	Resource                   string          `json:"resource,omitempty"`
	TokenEndpoint              string          `json:"token_endpoint"`
	Code                       string          `json:"code,omitempty"`
	RedirectURI                string          `json:"redirect_uri,omitempty"`
	ClientID                   string          `json:"client_id,omitempty"`
	ClientSecret               string          `json:"client_secret,omitempty"`
	ClientReference            string          `json:"client_reference,omitempty"`
	CodeVerifier               string          `json:"code_verifier,omitempty"`
	GrantType                  string          `json:"grant_type,omitempty"`
	RefreshToken               string          `json:"refresh_token,omitempty"`
	Scope                      string          `json:"scope,omitempty"`
	ToolkitID                  json.RawMessage `json:"toolkit_id,omitempty"`
	ToolkitType                string          `json:"toolkit_type,omitempty"`
	ConfigurationID            string          `json:"configuration_uuid,omitempty"`
	// ResourceMetadataURL is the protected-resource metadata URL the challenge
	// advertised. It is a hint: Main uses it only when it is same-origin as the
	// toolkit's own URL, and otherwise falls back to the well-known locations.
	ResourceMetadataURL string `json:"resource_metadata_url,omitempty"`
	UsedDCR             bool   `json:"used_dcr,omitempty"`
}

type mcpDCRProxyRequest struct {
	TokenEndpoint           string   `json:"token_endpoint,omitempty"`
	Resource                string   `json:"resource,omitempty"`
	RegistrationEndpoint    string   `json:"registration_endpoint"`
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	ApplicationType         string   `json:"application_type,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
	SoftwareID              string   `json:"software_id,omitempty"`
	SoftwareVersion         string   `json:"software_version,omitempty"`
}

type mcpOAuthCredentials struct {
	clientID     string
	clientSecret string
	scope        string
}

type mcpOAuthResolutionError struct {
	status int
	code   string
}

// mcpOAuthResolutionDescriptions are sentences safe to show the user for the
// codes whose remedy is theirs or their operator's to apply.
var mcpOAuthResolutionDescriptions = map[string]string{
	"catalogue_token_endpoint_not_pinned": "This MCP server's client secret cannot be used yet: the operator " +
		"must pin its OAuth token endpoint (token_url) in the MCP server catalogue.",
}

func (e *mcpOAuthResolutionError) Error() string { return e.code }

func (h *Handler) mcpOAuthProxy(w http.ResponseWriter, r *http.Request) {
	preventMCPCredentialCaching(w)
	if !h.requireMCPEnabled(w, r) {
		return
	}

	var body mcpOAuthProxyRequest
	if !decodeMCPProxyRequest(w, r, &body) {
		return
	}
	tokenEndpoint, err := validateMCPProxyURL(body.TokenEndpoint)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_token_endpoint"})
		return
	}
	if !h.mcpAuthorizationDestinationAllowed(w, r, tokenEndpoint, "invalid_token_endpoint") {
		return
	}
	grantType := body.GrantType
	if grantType == "" {
		grantType = "authorization_code"
	}
	if !validateMCPGrantRequest(w, body, grantType) {
		return
	}

	// Two windows, so neither can starve the other: credential resolution
	// (including discovery) is bounded to its own share, and the exchange gets
	// a window of its own that discovery cannot consume.
	discoveryBudget := mcpOAuthDiscoveryBudget
	if h.mcpDiscoveryBudget > 0 {
		discoveryBudget = h.mcpDiscoveryBudget
	}
	resolveCtx, cancelResolve := context.WithTimeout(r.Context(), discoveryBudget)
	defer cancelResolve()
	credentials, err := h.resolveMCPOAuthCredentials(resolveCtx, chi.URLParam(r, "projectID"), tokenEndpoint, body)
	if err != nil {
		var resolutionError *mcpOAuthResolutionError
		if errors.As(err, &resolutionError) {
			response := map[string]any{"error": resolutionError.code}
			if description, ok := mcpOAuthResolutionDescriptions[resolutionError.code]; ok {
				response["error_description"] = description
			}
			writeJSON(w, resolutionError.status, response)
			return
		}
		var refusal *secrethosts.Refusal
		if errors.As(err, &refusal) {
			// The person reads which secret and which host.
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": string(refusal.Code()), "error_description": refusal.Error()})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "oauth_credentials_unavailable"})
		return
	}

	form := url.Values{"grant_type": {grantType}}
	if body.Resource != "" {
		form.Set("resource", body.Resource)
	}
	if credentials.clientID != "" {
		form.Set("client_id", credentials.clientID)
	}
	if credentials.clientSecret != "" {
		form.Set("client_secret", credentials.clientSecret)
	}
	if scope := normalizeOAuthScope(credentials.scope); scope != "" {
		form.Set("scope", scope)
	}
	if grantType == "refresh_token" {
		form.Set("refresh_token", body.RefreshToken)
	} else {
		form.Set("code", body.Code)
		form.Set("redirect_uri", body.RedirectURI)
		if body.CodeVerifier != "" {
			form.Set("code_verifier", body.CodeVerifier)
		}
	}

	exchangeBudget := mcpOAuthExchangeBudget
	if h.mcpExchangeBudget > 0 {
		exchangeBudget = h.mcpExchangeBudget
	}
	ctx, cancel := context.WithTimeout(r.Context(), exchangeBudget)
	defer cancel()
	httpRequest, err := http.NewRequestWithContext(
		ctx, http.MethodPost, tokenEndpoint.String(), strings.NewReader(form.Encode()),
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_token_endpoint"})
		return
	}
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpRequest.Header.Set("Accept", "application/json")

	response, err := h.doMCPAuthorizationRequest(httpRequest)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "token_exchange_failed"})
		return
	}
	defer func() { _ = response.Body.Close() }()

	providerBody, err := decodeOAuthProviderResponse(response.Body)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_token_response"})
		return
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		writeJSON(w, http.StatusBadRequest, safeOAuthProviderError(
			"token_exchange_failed", providerBody,
			credentials.clientSecret, body.Code, body.RefreshToken, body.CodeVerifier,
		))
		return
	}
	if !validMCPCredentialResponse(providerBody, "access_token", "token_type", "refresh_token", "id_token", "scope") {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_token_response"})
		return
	}
	h.writeMCPTokenResponse(w, r, body, providerBody)
}

func (h *Handler) mcpDCRProxy(w http.ResponseWriter, r *http.Request) {
	preventMCPCredentialCaching(w)
	if !h.requireMCPEnabled(w, r) {
		return
	}

	var body mcpDCRProxyRequest
	if !decodeMCPProxyRequest(w, r, &body) {
		return
	}
	registrationEndpoint, err := validateMCPProxyURL(body.RegistrationEndpoint)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_registration_endpoint"})
		return
	}
	if !h.mcpAuthorizationDestinationAllowed(w, r, registrationEndpoint, "invalid_registration_endpoint") {
		return
	}
	if !validMCPProxyStringList(body.RedirectURIs, true) ||
		!validMCPProxyStringList(body.GrantTypes, false) ||
		!validMCPProxyStringList(body.ResponseTypes, false) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_dcr_request"})
		return
	}
	if body.TokenEndpoint != "" {
		if _, err := validateMCPProxyURL(body.TokenEndpoint); err != nil || len(body.TokenEndpoint) > 4096 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_token_endpoint"})
			return
		}
	}
	if body.Resource != "" {
		if _, err := validateMCPProxyURL(body.Resource); err != nil || len(body.Resource) > 4096 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_resource"})
			return
		}
	}

	grantTypes := body.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	responseTypes := body.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	authMethod := body.TokenEndpointAuthMethod
	if authMethod == "" {
		authMethod = "none"
	}
	applicationType := body.ApplicationType
	if applicationType == "" {
		applicationType = "web"
	}

	registration := map[string]any{
		"redirect_uris":              body.RedirectURIs,
		"grant_types":                grantTypes,
		"response_types":             responseTypes,
		"token_endpoint_auth_method": authMethod,
		"application_type":           applicationType,
	}
	setOptionalMCPDCRField(registration, "client_name", body.ClientName)
	setOptionalMCPDCRField(registration, "scope", normalizeOAuthScope(body.Scope))
	setOptionalMCPDCRField(registration, "software_id", body.SoftwareID)
	setOptionalMCPDCRField(registration, "software_version", body.SoftwareVersion)
	requestBody, err := json.Marshal(registration)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_dcr_request"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), mcpOAuthProxyTimeout)
	defer cancel()
	httpRequest, err := http.NewRequestWithContext(
		ctx, http.MethodPost, registrationEndpoint.String(), bytes.NewReader(requestBody),
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_registration_endpoint"})
		return
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "application/json")

	response, err := h.doMCPAuthorizationRequest(httpRequest)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "dcr_failed"})
		return
	}
	defer func() { _ = response.Body.Close() }()

	providerBody, err := decodeOAuthJSONObject(response.Body)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_dcr_response"})
		return
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		writeJSON(w, http.StatusBadRequest, safeOAuthProviderError("registration_failed", providerBody))
		return
	}
	if !validMCPCredentialResponse(providerBody, "client_id", "client_secret") {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_dcr_response"})
		return
	}
	h.writeMCPDCRClient(w, r, body, providerBody)
}

func preventMCPCredentialCaching(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

// Keep optional legacy fields, including omitted token_type and string expiry.
// Reject a malformed credential before it crosses the browser boundary.
func validMCPCredentialResponse(provider map[string]any, required string, optional ...string) bool {
	if _, failed := provider["error"]; failed {
		return false
	}
	value, ok := provider[required].(string)
	if !ok || strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\x00\r\n") {
		return false
	}
	for _, field := range optional {
		if value, present := provider[field]; present {
			text, ok := value.(string)
			if !ok || strings.ContainsAny(text, "\x00\r\n") {
				return false
			}
		}
	}
	return true
}

func decodeMCPProxyRequest(w http.ResponseWriter, r *http.Request, destination any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, mcpOAuthProxyMaxRequestBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return false
	}
	if len(raw) > mcpOAuthProxyMaxRequestBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request_too_large"})
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(destination); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return false
	}
	return true
}

func validateMCPGrantRequest(w http.ResponseWriter, body mcpOAuthProxyRequest, grantType string) bool {
	if body.Resource != "" {
		if _, err := validateMCPProxyURL(body.Resource); err != nil || len(body.Resource) > 4096 || strings.Contains(body.Resource, "#") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_resource"})
			return false
		}
	}
	switch grantType {
	case "authorization_code":
		if body.Code == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_code"})
			return false
		}
		if body.RedirectURI == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_redirect_uri"})
			return false
		}
	case "refresh_token":
		if body.RefreshToken == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing_refresh_token"})
			return false
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
		return false
	}
	return true
}

func (h *Handler) resolveMCPOAuthCredentials(
	ctx context.Context,
	projectIDText string,
	tokenEndpoint *url.URL,
	body mcpOAuthProxyRequest,
) (mcpOAuthCredentials, error) {
	if body.ClientReference != "" {
		return h.loadMCPDCRCredentials(ctx, projectIDText, tokenEndpoint, body)
	}
	credentials := mcpOAuthCredentials{
		clientID: body.ClientID,
		scope:    normalizeOAuthScope(body.Scope),
	}
	secret, placeholder, err := normalizeMCPClientSecret(body.ClientSecret)
	if err != nil {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusBadRequest, "invalid_client_secret"}
	}
	credentials.clientSecret = secret

	toolkitID, present, err := decodeOptionalToolkitID(body.ToolkitID)
	if err != nil {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusBadRequest, "invalid_toolkit_id"}
	}
	if placeholder && !present {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusBadRequest, "toolkit_required"}
	}
	needsStoredCredentials := !body.UsedDCR &&
		(credentials.clientID == "" || credentials.clientSecret == "" || placeholder)
	// RFC 6749 section 6: an omitted refresh scope means the original grant.
	// Toolkit defaults may be broader than what the user actually authorized.
	needsStoredScope := body.GrantType != "refresh_token" && credentials.scope == "" && h.delegatedAuth != nil
	if !present || (!needsStoredCredentials && !needsStoredScope) {
		return credentials, nil
	}
	projectID, actorID, err := delegatedAuthIdentity(ctx, projectIDText)
	if err != nil {
		return mcpOAuthCredentials{}, err
	}
	if h.delegatedAuth == nil {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusServiceUnavailable, "oauth_credentials_unavailable"}
	}
	// The token endpoint receives the client secret and nothing else the
	// settings hold, so it is the destination of that field alone: a client
	// secret with a list of allowed hosts is redeemed only when this host is on
	// it, and a header secret is checked against the toolkit's own address.
	resolved, found, err := h.delegatedAuth.ResolveDelegatedAuthToolkitSettings(
		secrethosts.WithFieldDestinations(ctx, "client_secret", tokenEndpoint.String()), projectID, actorID, toolkitID,
	)
	if err != nil {
		return mcpOAuthCredentials{}, err
	}
	if !found {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusNotFound, "toolkit_not_found"}
	}

	effectiveType, err := effectiveOAuthToolkitType(resolved.ToolkitType, body.ToolkitType, resolved.Settings)
	if err != nil {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusBadRequest, "toolkit_type_mismatch"}
	}
	settings, prebuilt, err := h.resolvePrebuiltSettingsReport(ctx, resolved.Settings, effectiveType)
	if err != nil {
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusServiceUnavailable, "prebuilt_catalogue_unavailable"}
	}
	layers := oauthSettingsLayers(settings)
	storedSecret := ""
	if !body.UsedDCR {
		if credentials.clientID == "" {
			credentials.clientID = firstOAuthText(layers, "client_id")
		}
		if credentials.clientSecret == "" {
			if prebuilt.filled.ClientSecret {
				// The catalogue's own value, exactly: not whichever layer of
				// the toolkit's settings happens to hold a secret first.
				storedSecret, _ = settings["client_secret"].(string)
			} else {
				storedSecret = firstOAuthText(layers, "client_secret")
			}
			credentials.clientSecret = storedSecret
		}
	}
	if needsStoredScope {
		credentials.scope = firstOAuthScope(layers)
	}
	if storedSecret == "" {
		return credentials, nil
	}
	// THE RELEASE RULE. A client secret is released only to a token endpoint
	// its OWNER controls. Ownership is what mcpregistry.ResolveReport says: a
	// secret the catalogue filled belongs to the operator, and nothing else
	// decides it. The operator's secret goes only to (1) the token_url pinned
	// on the catalogue entry, or (2) the token endpoint discovered from the
	// entry's EXACT url when that url has no placeholder. A url template, or an
	// entry with neither, refuses the release and tells the operator to pin a
	// token_url. Nothing a toolkit editor can write (its url, token_endpoint,
	// token_url, oauth_discovery_endpoint, a metadata hint) is consulted for it.
	// A secret the toolkit's own settings supplied may follow those settings:
	// its saved token settings, or discovery from its saved url.
	if prebuilt.filled.ClientSecret {
		if failure := h.releaseCatalogueSecret(ctx, prebuilt.entry, projectID, toolkitID, tokenEndpoint); failure != nil {
			return mcpOAuthCredentials{}, failure
		}
		return credentials, nil
	}
	// A secret the toolkit's settings supplied is the toolkit's OWN only when
	// it was built from literals, the project's vault and the project's own
	// configurations (#1286). A global secret ({{secret.NAME}} that only the
	// admin vault holds) or a configuration another project owns (a shared
	// public-project one, or the caller's personal one) belongs to someone the
	// toolkit's editor is not. Such a secret goes only to a token endpoint
	// written by that same owner: the endpoint fields of the configuration it
	// came from. Never to the toolkit's own token settings, and never to
	// discovery from the toolkit's url, both of which the editor writes.
	if !oauthSecretIsProjectOwned(projectID, storedSecret, resolved.Settings, resolved.ProjectOwnedSettings) {
		if owner := oauthForeignConfigurationLayer(projectID, resolved.Settings); owner != nil &&
			oauthTokenEndpointIsBound(tokenEndpoint, []map[string]any{owner}) {
			return credentials, nil
		}
		return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusBadRequest, "untrusted_token_endpoint"}
	}
	if oauthTokenEndpointIsBound(tokenEndpoint, layers) {
		return credentials, nil
	}
	saved, _ := settings["url"].(string)
	if effectiveType == "mcp" || mcpregistry.IsPrebuiltToolkitType(effectiveType) {
		failure := h.bindingFailure(h.mcpDiscoveryBindsTokenEndpoint(ctx, mcpBindingRequest{
			projectID: projectID, toolkitID: toolkitID, startURL: saved,
			tokenEndpoint: tokenEndpoint, advertised: body.ResourceMetadataURL,
			confidential: true,
		}))
		if failure != nil {
			return mcpOAuthCredentials{}, failure
		}
		return credentials, nil
	}
	return mcpOAuthCredentials{}, &mcpOAuthResolutionError{http.StatusBadRequest, "untrusted_token_endpoint"}
}

func delegatedAuthIdentity(ctx context.Context, projectIDText string) (objectids.ProjectID, objectids.UserID, error) {
	// An id that is not a GUID names no project: the zero id is what no project
	// has, so the request ends exactly as it does for a GUID nobody holds
	// (ADR-0068, decision 4). The project of these routes is an address
	// segment, never a body field.
	projectID, _ := objectids.Param[objectids.ProjectID](projectIDText)
	principal, ok := auth.UserFromContext(ctx)
	if !ok {
		return objectids.ProjectID{}, objectids.UserID{}, &mcpOAuthResolutionError{http.StatusUnauthorized, "authentication_required"}
	}
	actorID, ok := principal.OwningUserID()
	if !ok || !actorID.Valid() {
		return objectids.ProjectID{}, objectids.UserID{}, &mcpOAuthResolutionError{http.StatusUnauthorized, "authentication_required"}
	}
	return projectID, actorID, nil
}

// decodeOptionalToolkitID reads the optional toolkit id of a request body: a
// JSON string holding the GUID. A number, other text or the nil GUID is an
// invalid request.
func decodeOptionalToolkitID(raw json.RawMessage) (objectids.ToolkitID, bool, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return objectids.ToolkitID{}, false, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return objectids.ToolkitID{}, false, errMCPProxyInvalidRequest
	}
	id, ok := objectids.Param[objectids.ToolkitID](text)
	if !ok {
		return objectids.ToolkitID{}, false, errMCPProxyInvalidRequest
	}
	return id, true, nil
}

func normalizeMCPClientSecret(value string) (string, bool, error) {
	if value == "" {
		return "", false, nil
	}
	if strings.HasPrefix(value, "*") {
		return "", true, nil
	}
	if strings.Contains(value, "{{") || strings.Contains(value, "}}") {
		if strings.HasPrefix(value, "{{secret.") && strings.HasSuffix(value, "}}") &&
			len(strings.TrimSuffix(strings.TrimPrefix(value, "{{secret."), "}}")) > 0 {
			return "", true, nil
		}
		return "", false, errMCPProxyInvalidRequest
	}
	return value, false, nil
}

func effectiveOAuthToolkitType(storedType, requestedType string, settings map[string]any) (string, error) {
	if storedType == "" || settings == nil {
		return "", errMCPProxyInvalidRequest
	}
	if requestedType == "" || requestedType == storedType {
		if storedType == "mcp_config" {
			if serverName, _ := settings["server_name"].(string); serverName != "" {
				return mcpregistry.PrebuiltToolkitTypePrefix + mcpregistry.NormalizeCatalogueKey(serverName), nil
			}
		}
		return storedType, nil
	}
	if storedType == "mcp_config" {
		serverName, _ := settings["server_name"].(string)
		if mcpregistry.IsPrebuiltToolkitType(requestedType) &&
			mcpregistry.NormalizeCatalogueKey(requestedType) == mcpregistry.NormalizeCatalogueKey(serverName) {
			return requestedType, nil
		}
	}
	return "", errMCPProxyInvalidRequest
}

// oauthNestedLayerKeys are the configuration fields oauthSettingsLayers reads
// after the toolkit's own settings, in order.
var oauthNestedLayerKeys = []string{"sharepoint_configuration", "openapi_configuration"}

func oauthSettingsLayers(settings map[string]any) []map[string]any {
	layers := []map[string]any{settings}
	for _, key := range oauthNestedLayerKeys {
		if nested, ok := settings[key].(map[string]any); ok && nested != nil {
			layers = append(layers, nested)
		}
	}
	return layers
}

// oauthSecretSource returns the client_secret firstOAuthText picks from these
// settings and the layer that held it ("" for the toolkit's own settings).
func oauthSecretSource(settings map[string]any) (secret string, layerKey string, layer map[string]any) {
	if settings == nil {
		return "", "", nil
	}
	if value, ok := settings["client_secret"].(string); ok && value != "" {
		return value, "", settings
	}
	for _, key := range oauthNestedLayerKeys {
		nested, ok := settings[key].(map[string]any)
		if !ok || nested == nil {
			continue
		}
		if value, ok := nested["client_secret"].(string); ok && value != "" {
			return value, key, nested
		}
	}
	return "", "", nil
}

// oauthSecretIsProjectOwned reports whether the released client secret was
// built only from material the toolkit's project owns (#1286).
//
// Three facts must all hold, and anything that cannot be established reads as
// NOT owned:
//
//  1. The secret being released is the one the claim-mode settings hold. A
//     value something else substituted has no provenance here.
//  2. When it came from an expanded configuration, that configuration belongs
//     to this project. configuration_project_id is written by the expansion
//     AFTER the configuration's data is merged and a reference object must be
//     exactly {elitea_title, private}, so the editor cannot forge it on a layer
//     that carries a redeemed value.
//  3. The project-owned resolution (no admin-vault fallback) produced the SAME
//     value from the SAME layer. A difference means a {{secret.NAME}} the
//     project vault does not hold was redeemed from the admin vault — at any
//     nesting, and whether the reference is the whole value or embedded in it.
func oauthSecretIsProjectOwned(
	projectID objectids.ProjectID,
	released string,
	settings map[string]any,
	projectOwned map[string]any,
) bool {
	if released == "" || projectOwned == nil {
		return false
	}
	secret, layerKey, layer := oauthSecretSource(settings)
	if secret == "" || secret != released {
		return false
	}
	if layerKey != "" {
		if owner, expanded := oauthConfigurationProjectID(layer); expanded && owner != projectID {
			return false
		}
	}
	ownedSecret, ownedLayerKey, _ := oauthSecretSource(projectOwned)
	return ownedLayerKey == layerKey && ownedSecret == secret
}

// oauthForeignConfigurationLayer returns the configuration layer the client
// secret came from when another project owns that configuration. Its own
// endpoint fields were written by the same owner as its secret, so they are
// the only endpoints such a secret may follow. nil for every other source.
func oauthForeignConfigurationLayer(projectID objectids.ProjectID, settings map[string]any) map[string]any {
	_, layerKey, layer := oauthSecretSource(settings)
	if layerKey == "" {
		return nil
	}
	owner, expanded := oauthConfigurationProjectID(layer)
	if !expanded || owner == projectID {
		return nil
	}
	return layer
}

// oauthConfigurationProjectID reads the owner the configuration expansion
// stamped on a layer. The second answer says that the layer carries a stamp at
// all: a stamp that cannot be read as a project GUID (an old number, a wrong
// type) is a stamp naming no project of the caller, so it reads as foreign and
// never as "no stamp".
func oauthConfigurationProjectID(layer map[string]any) (objectids.ProjectID, bool) {
	value, present := layer["configuration_project_id"]
	if !present {
		return objectids.ProjectID{}, false
	}
	switch value := value.(type) {
	case objectids.ProjectID:
		return value, true
	case string:
		if id, ok := objectids.Param[objectids.ProjectID](value); ok {
			return id, true
		}
	}
	return objectids.ProjectID{}, true
}

func firstOAuthText(layers []map[string]any, keys ...string) string {
	for _, layer := range layers {
		for _, key := range keys {
			if value, ok := layer[key].(string); ok && value != "" {
				return value
			}
		}
	}
	return ""
}

// normalizeOAuthScope turns a scope string into the space-separated list RFC
// 6749 section 3.3 defines. Toolkit credentials ship their scopes as
// "User.Read, Chat.Read" (and the browser flow splits on commas for the
// authorization request), so a stored string reaches the token request with
// commas still on it; Entra reads `User.Read,` as a scope of that name and
// answers AADSTS650053 (#2147).
func normalizeOAuthScope(scope string) string {
	return strings.Join(strings.FieldsFunc(scope, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	}), " ")
}

func firstOAuthScope(layers []map[string]any) string {
	for _, layer := range layers {
		for _, key := range []string{"scopes", "scope"} {
			switch value := layer[key].(type) {
			case string:
				if value != "" {
					return value
				}
			case []string:
				if len(value) > 0 {
					return strings.Join(value, " ")
				}
			case []any:
				parts := make([]string, 0, len(value))
				for _, item := range value {
					text, ok := item.(string)
					if !ok || text == "" {
						parts = nil
						break
					}
					parts = append(parts, text)
				}
				if len(parts) > 0 {
					return strings.Join(parts, " ")
				}
			}
		}
	}
	return ""
}

func oauthTokenEndpointIsBound(endpoint *url.URL, layers []map[string]any) bool {
	for _, layer := range layers {
		for _, key := range []string{"token_endpoint", "token_url", "oauth_token_endpoint"} {
			candidate, _ := layer[key].(string)
			trusted, err := validateMCPProxyURL(candidate)
			if err == nil && sameMCPProxyEndpoint(endpoint, trusted) {
				return true
			}
		}
		candidate, _ := layer["oauth_discovery_endpoint"].(string)
		trusted, err := validateMCPProxyURL(candidate)
		if err == nil && sameMCPProxyOrigin(endpoint, trusted) && urlPathContains(trusted.Path, endpoint.Path) {
			return true
		}
	}
	return false
}

func sameMCPProxyEndpoint(first, second *url.URL) bool {
	return sameMCPProxyOrigin(first, second) &&
		strings.TrimSuffix(first.EscapedPath(), "/") == strings.TrimSuffix(second.EscapedPath(), "/") &&
		first.RawQuery == second.RawQuery
}

func urlPathContains(basePath, endpointPath string) bool {
	basePath = strings.TrimSuffix(basePath, "/")
	endpointPath = strings.TrimSuffix(endpointPath, "/")
	if basePath == "" {
		return true
	}
	return endpointPath == basePath || strings.HasPrefix(endpointPath, basePath+"/")
}

func validMCPProxyStringList(values []string, required bool) bool {
	if required && len(values) == 0 || len(values) > mcpOAuthProxyMaxListItems {
		return false
	}
	for _, value := range values {
		if value == "" || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return true
}

func setOptionalMCPDCRField(target map[string]any, name, value string) {
	if value != "" {
		target[name] = value
	}
}

func decodeOAuthProviderResponse(body io.Reader) (map[string]any, error) {
	raw, err := readBoundedMCPProxyResponse(body)
	if err != nil {
		return nil, err
	}
	if object, err := decodeJSONBytesObject(raw); err == nil {
		return object, nil
	}
	if !bytes.Contains(raw, []byte("=")) {
		return nil, errMCPProxyInvalidRequest
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil || len(values) == 0 {
		return nil, errMCPProxyInvalidRequest
	}
	object := make(map[string]any, len(values))
	for key, items := range values {
		if len(items) == 1 {
			object[key] = items[0]
		} else {
			object[key] = items
		}
	}
	return object, nil
}

func decodeOAuthJSONObject(body io.Reader) (map[string]any, error) {
	raw, err := readBoundedMCPProxyResponse(body)
	if err != nil {
		return nil, err
	}
	return decodeJSONBytesObject(raw)
}

func readBoundedMCPProxyResponse(body io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, mcpOAuthProxyMaxResponseBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > mcpOAuthProxyMaxResponseBytes {
		return nil, errMCPProxyInvalidRequest
	}
	return raw, nil
}

func decodeJSONBytesObject(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return nil, errMCPProxyInvalidRequest
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errMCPProxyInvalidRequest
	}
	return object, nil
}

func oauthTokenResponse(provider map[string]any) map[string]any {
	response := make(map[string]any, 9)
	for _, key := range []string{
		"access_token", "token_type", "expires_in", "refresh_token", "id_token",
		"session_id", "scope", "issued_token_type", "expires_at",
	} {
		if value, ok := provider[key]; ok {
			response[key] = value
		}
	}
	return response
}

func safeOAuthProviderError(code string, provider map[string]any, sensitive ...string) map[string]any {
	response := map[string]any{"error": code}
	description := ""
	for _, key := range []string{"error_description", "error"} {
		if value, ok := provider[key].(string); ok && value != "" {
			description = value
			break
		}
	}
	// Match longer credentials first. Do not scan replacement text again.
	slices.SortFunc(sensitive, func(first, second string) int { return len(second) - len(first) })
	replacements := make([]string, 0, 2*len(sensitive))
	for _, value := range sensitive {
		if value != "" {
			replacements = append(replacements, value, "[redacted]")
		}
	}
	description = strings.NewReplacer(replacements...).Replace(description)
	if len(description) > 1024 {
		description = description[:1024]
	}
	if description != "" {
		response["error_description"] = description
	}
	return response
}

const (
	mcpBindingCacheTTL  = time.Hour
	mcpBindingCacheSize = 1024
)

type bindingOutcome int

const (
	bindingUntrusted bindingOutcome = iota
	bindingBound
	bindingTimedOut
)

func (h *Handler) bindingFailure(outcome bindingOutcome) *mcpOAuthResolutionError {
	switch outcome {
	case bindingBound:
		return nil
	case bindingTimedOut:
		return &mcpOAuthResolutionError{http.StatusGatewayTimeout, "oauth_discovery_timeout"}
	default:
		return &mcpOAuthResolutionError{http.StatusBadRequest, "untrusted_token_endpoint"}
	}
}

// releaseCatalogueSecret applies the release rule to an operator-owned secret.
func (h *Handler) releaseCatalogueSecret(
	ctx context.Context, entry mcpregistry.PrebuiltServer, projectID objectids.ProjectID, toolkitID objectids.ToolkitID, tokenEndpoint *url.URL,
) *mcpOAuthResolutionError {
	if pin := strings.TrimSpace(entry.TokenURL); pin != "" {
		trusted, err := validateMCPProxyURL(pin)
		if err == nil && sameMCPProxyEndpoint(tokenEndpoint, trusted) {
			return nil
		}
		return &mcpOAuthResolutionError{http.StatusBadRequest, "untrusted_token_endpoint"}
	}
	server := strings.TrimSpace(entry.ServerURL)
	if server == "" || strings.ContainsAny(server, "{}") {
		return &mcpOAuthResolutionError{http.StatusBadRequest, "catalogue_token_endpoint_not_pinned"}
	}
	return h.bindingFailure(h.mcpDiscoveryBindsTokenEndpoint(ctx, mcpBindingRequest{
		startURL: server, catalogue: true, catalogueKey: entry.Key, confidential: true,
		tokenEndpoint: tokenEndpoint,
	}))
}

// mcpBindingRequest is everything the binding decision depends on. For a
// catalogue secret startURL is the catalogue entry's own URL and advertised is
// always empty; only an own secret may carry a hint, and only a same-origin one.
type mcpBindingRequest struct {
	projectID     objectids.ProjectID
	toolkitID     objectids.ToolkitID
	startURL      string
	catalogue     bool
	catalogueKey  string
	tokenEndpoint *url.URL
	advertised    string
	// confidential is true when a client secret will be sent. A hint never
	// steers a released secret: it is ignored, and only the well-known
	// locations derived from the start URL are read.
	confidential bool
}

// mcpBindingKey identifies one binding. An own-secret binding is keyed by
// (project, toolkit, URL); a catalogue binding by (entry, URL).
type mcpBindingKey struct {
	projectID    objectids.ProjectID
	toolkitID    objectids.ToolkitID
	catalogueKey string
	startURL     string
}

// owner is the identity whose single entry a new binding replaces.
func (k mcpBindingKey) owner() string {
	if k.catalogueKey != "" {
		return "c/" + k.catalogueKey
	}
	return "p/" + k.projectID.String() + "/" + k.toolkitID.String()
}

type mcpBindingEntry struct {
	key       mcpBindingKey
	endpoints []string
	expires   time.Time
}

// mcpBindingCache remembers the token endpoints a server advertised so a
// refresh does not re-run discovery and a brief metadata outage does not strand
// a signed-in user. It is a bounded LRU: a full cache evicts its least recently
// used entry, never everything, and each toolkit holds at most one entry, so
// editing its URL replaces the old one.
type mcpBindingCache struct {
	mu       sync.Mutex
	capacity int
	order    *list.List
	entries  map[mcpBindingKey]*list.Element
	byOwner  map[string]mcpBindingKey
}

func (c *mcpBindingCache) init() {
	if c.order == nil {
		c.order = list.New()
		c.entries = make(map[mcpBindingKey]*list.Element)
		c.byOwner = make(map[string]mcpBindingKey)
	}
	if c.capacity <= 0 {
		c.capacity = mcpBindingCacheSize
	}
}

func (c *mcpBindingCache) remove(element *list.Element) {
	entry := element.Value.(*mcpBindingEntry)
	c.order.Remove(element)
	delete(c.entries, entry.key)
	if c.byOwner[entry.key.owner()] == entry.key {
		delete(c.byOwner, entry.key.owner())
	}
}

func (c *mcpBindingCache) lookup(key mcpBindingKey, endpoint *url.URL, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.init()
	element, ok := c.entries[key]
	if !ok {
		return false
	}
	entry := element.Value.(*mcpBindingEntry)
	if !now.Before(entry.expires) {
		c.remove(element)
		return false
	}
	c.order.MoveToFront(element)
	for _, candidate := range entry.endpoints {
		if trusted, err := validateMCPProxyURL(candidate); err == nil && sameMCPProxyEndpoint(endpoint, trusted) {
			return true
		}
	}
	return false
}

func (c *mcpBindingCache) store(key mcpBindingKey, endpoints []string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.init()
	if element, ok := c.entries[key]; ok {
		c.remove(element)
	}
	owner := key.owner()
	if previous, ok := c.byOwner[owner]; ok {
		if element, ok := c.entries[previous]; ok {
			c.remove(element)
		}
	}
	c.entries[key] = c.order.PushFront(&mcpBindingEntry{key: key, endpoints: endpoints, expires: now.Add(mcpBindingCacheTTL)})
	c.byOwner[owner] = key
	for c.order.Len() > c.capacity {
		c.remove(c.order.Back())
	}
}

// mcpDiscoveryBindsTokenEndpoint repeats the public discovery the worker ran,
// starting from req.startURL, and reports whether the server itself advertises
// the endpoint. Nothing the caller or model supplies can nominate the
// destination; a hint is honoured only when same-origin, and a failed hint
// falls back to the well-known locations.
func (h *Handler) mcpDiscoveryBindsTokenEndpoint(ctx context.Context, req mcpBindingRequest) bindingOutcome {
	resourceURL, err := validateMCPMetadataURL(req.startURL)
	if err != nil {
		return bindingUntrusted
	}
	key := mcpBindingKey{projectID: req.projectID, toolkitID: req.toolkitID, startURL: resourceURL.String()}
	cache := &h.mcpBindings
	if req.catalogue {
		key = mcpBindingKey{catalogueKey: req.catalogueKey, startURL: resourceURL.String()}
		cache = &h.mcpCatalogueBindings
	}
	now := time.Now
	if h.mcpBindingClock != nil {
		now = h.mcpBindingClock
	}
	if cache.lookup(key, req.tokenEndpoint, now()) {
		return bindingBound
	}
	source := h.authorizationMetadataSource()
	if h.mcpDiscoveryFetchTimeout > 0 {
		source.perFetch = h.mcpDiscoveryFetchTimeout
	}
	matches := func(issuer map[string]any) bool {
		advertised, _ := issuer["token_endpoint"].(string)
		trusted, err := validateMCPProxyURL(advertised)
		return err == nil && sameMCPProxyEndpoint(req.tokenEndpoint, trusted)
	}
	attempt := func(advertised string) (mcpDiscovered, error) {
		return source.discover(ctx, resourceURL, advertised, mcpBindingMaxServers, true, matches)
	}
	anyMatch := func(found mcpDiscovered) bool {
		for _, issuer := range found.issuers {
			if matches(issuer) {
				return true
			}
		}
		return false
	}
	var found mcpDiscovered
	hint, hintErr := validateMCPMetadataURL(req.advertised)
	if !req.confidential && !req.catalogue && req.advertised != "" && hintErr == nil && sameMCPProxyOrigin(hint, resourceURL) {
		// A public client's hint is a convenience: when it fails, or answers
		// without the endpoint asked about, the well-known locations decide.
		var err error
		found, err = attempt(req.advertised)
		if err != nil || !anyMatch(found) {
			found, _ = attempt("")
		}
	} else {
		found, _ = attempt("")
	}
	var endpoints []string
	bound := false
	for _, issuer := range found.issuers {
		if advertised, _ := issuer["token_endpoint"].(string); advertised != "" {
			endpoints = append(endpoints, advertised)
		}
		if matches(issuer) {
			bound = true
		}
	}
	switch {
	case bound:
		cache.store(key, endpoints, now())
		return bindingBound
	case found.timedOut:
		return bindingTimedOut
	default:
		return bindingUntrusted
	}
}
