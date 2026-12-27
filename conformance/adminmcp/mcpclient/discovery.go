package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ResourcePath is the path of the administration endpoint.
const ResourcePath = "/mcp/console"

// Agent is one registered `mcp` client against one deployment.
type Agent struct {
	// Origin is the deployment origin, e.g. http://localhost:8082.
	Origin string
	// ClientID is the registered client.
	ClientID string
	// HTTP sends every request that carries no browser state. It does not
	// follow redirects: a redirect on this endpoint is a finding.
	HTTP *http.Client
	// Secrets is what the run has held, for the pages it scans.
	Secrets *Secrets
}

// New builds an agent.
func New(origin, clientID string) *Agent {
	return &Agent{
		Origin:   strings.TrimRight(origin, "/"),
		ClientID: clientID,
		HTTP: &http.Client{
			Timeout:       60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Secrets: NewSecrets(),
	}
}

// Resource is the audience of the administration endpoint.
func (a *Agent) Resource() string { return a.Origin + ResourcePath }

// Discovery is what a client learns from the endpoint alone.
type Discovery struct {
	// Challenge is the WWW-Authenticate value of the first, unauthenticated
	// request.
	Challenge string
	// MetadataURL is the `resource_metadata` of that challenge.
	MetadataURL string
	// Resource is the protected resource document's `resource`.
	Resource string
	// ScopesSupported are the scopes the protected resource document names.
	ScopesSupported []string
	// Issuer and the three endpoints are the authorization server document's.
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	RevocationEndpoint    string
}

var resourceMetadataParam = regexp.MustCompile(`resource_metadata="([^"]+)"`)

// Discover runs the discovery of the MCP authorization specification: the
// first request is refused 401 with the address of the protected resource
// document (RFC 9728), whose authorization server has a metadata document at
// its well-known path (RFC 8414).
func (a *Agent) Discover(ctx context.Context) (Discovery, error) {
	var found Discovery
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "ping",
	})
	if err != nil {
		return found, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.Resource(), bytes.NewReader(body))
	if err != nil {
		return found, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	first, err := a.sendScanned(request)
	if err != nil {
		return found, err
	}
	if first.Status != http.StatusUnauthorized {
		return found, fmt.Errorf("the first request with no credential answered %d, want 401", first.Status)
	}
	found.Challenge = first.Header.Get("WWW-Authenticate")
	match := resourceMetadataParam.FindStringSubmatch(found.Challenge)
	if len(match) != 2 {
		return found, errors.New("the 401 names no resource_metadata in its WWW-Authenticate challenge")
	}
	if strings.Contains(found.Challenge, "error=") {
		return found, errors.New("the challenge of a request with no credential carries an error: it is not a refused credential")
	}
	found.MetadataURL = match[1]

	var resource struct {
		Resource               string   `json:"resource"`
		AuthorizationServers   []string `json:"authorization_servers"`
		ScopesSupported        []string `json:"scopes_supported"`
		BearerMethodsSupported []string `json:"bearer_methods_supported"`
	}
	if err := a.getJSON(ctx, found.MetadataURL, &resource); err != nil {
		return found, fmt.Errorf("protected resource metadata: %w", err)
	}
	if resource.Resource != a.Resource() {
		return found, fmt.Errorf("the protected resource document names resource %q, want %q", resource.Resource, a.Resource())
	}
	if !slices.Contains(resource.BearerMethodsSupported, "header") {
		return found, fmt.Errorf("the protected resource document does not offer the header bearer method: %v", resource.BearerMethodsSupported)
	}
	if len(resource.AuthorizationServers) != 1 {
		return found, fmt.Errorf("the protected resource document names %d authorization servers, want 1", len(resource.AuthorizationServers))
	}
	found.Resource, found.ScopesSupported = resource.Resource, resource.ScopesSupported

	issuer := strings.TrimRight(resource.AuthorizationServers[0], "/")
	var server struct {
		Issuer                        string   `json:"issuer"`
		AuthorizationEndpoint         string   `json:"authorization_endpoint"`
		TokenEndpoint                 string   `json:"token_endpoint"`
		RevocationEndpoint            string   `json:"revocation_endpoint"`
		CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
		GrantTypesSupported           []string `json:"grant_types_supported"`
		ResponseIssParameter          bool     `json:"authorization_response_iss_parameter_supported"`
	}
	if err := a.getJSON(ctx, issuer+"/.well-known/oauth-authorization-server", &server); err != nil {
		return found, fmt.Errorf("authorization server metadata: %w", err)
	}
	if server.Issuer != issuer {
		return found, fmt.Errorf("the authorization server document names issuer %q, want %q", server.Issuer, issuer)
	}
	if !slices.Contains(server.CodeChallengeMethodsSupported, "S256") {
		return found, fmt.Errorf("the authorization server does not offer S256: %v", server.CodeChallengeMethodsSupported)
	}
	if !slices.Contains(server.GrantTypesSupported, "refresh_token") || !server.ResponseIssParameter {
		return found, errors.New("the authorization server offers no refresh_token grant or no iss parameter")
	}
	for name, endpoint := range map[string]string{
		"authorization_endpoint": server.AuthorizationEndpoint,
		"token_endpoint":         server.TokenEndpoint,
		"revocation_endpoint":    server.RevocationEndpoint,
	} {
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return found, fmt.Errorf("the authorization server document has no usable %s", name)
		}
	}
	found.Issuer = server.Issuer
	found.AuthorizationEndpoint = server.AuthorizationEndpoint
	found.TokenEndpoint = server.TokenEndpoint
	found.RevocationEndpoint = server.RevocationEndpoint
	return found, nil
}

// Response is a fully read HTTP response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r *Response) String() string {
	body := r.Body
	if len(body) > 400 {
		body = body[:400]
	}
	return fmt.Sprintf("HTTP %d %s", r.Status, body)
}

func (a *Agent) send(request *http.Request) (*Response, error) {
	response, err := a.HTTP.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", request.Method, request.URL.Path, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: read body: %w", request.Method, request.URL.Path, err)
	}
	return &Response{Status: response.StatusCode, Header: response.Header, Body: raw}, nil
}

// sendScanned is send for a response that must show no credential.
func (a *Agent) sendScanned(request *http.Request) (*Response, error) {
	response, err := a.send(request)
	if err != nil {
		return nil, err
	}
	if err := a.Secrets.Scan(request.Method+" "+request.URL.Path, response.Body); err != nil {
		return nil, err
	}
	return response, nil
}

func (a *Agent) getJSON(ctx context.Context, address string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	response, err := a.sendScanned(request)
	if err != nil {
		return err
	}
	if response.Status != http.StatusOK {
		return fmt.Errorf("GET %s: %s", address, response)
	}
	if err := json.Unmarshal(response.Body, target); err != nil {
		return fmt.Errorf("GET %s: not JSON: %w", address, err)
	}
	return nil
}
