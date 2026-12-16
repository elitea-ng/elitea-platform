package workloadidentity

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// azure.go — the Azure OpenAI exchanges.

// AzureCognitiveServicesScope is the Entra scope of Azure OpenAI. It is the
// scope bifrost's own Azure provider requests.
const AzureCognitiveServicesScope = "https://cognitiveservices.azure.com/.default"

// azureCognitiveServicesResource is the same audience in the IMDS (v1) form.
const azureCognitiveServicesResource = "https://cognitiveservices.azure.com"

type oauthToken struct {
	AccessToken string          `json:"access_token"`
	ExpiresIn   json.RawMessage `json:"expires_in"`
	ExpiresOn   json.RawMessage `json:"expires_on"`
}

func oauthErrorCode(body []byte) string {
	var e struct {
		Error      string `json:"error"`
		ErrorCodes []int  `json:"error_codes"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	if len(e.ErrorCodes) > 0 {
		return e.Error + ":AADSTS" + strconv.Itoa(e.ErrorCodes[0])
	}
	return e.Error
}

// numberish reads a JSON number or a JSON string holding one (IMDS sends
// strings, Entra sends numbers).
func numberish(raw json.RawMessage) (int64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0
}

// entra exchanges the source token for an Entra access token, with the token
// as the federated client assertion (client credentials grant).
func (f *Federation) entra(ctx context.Context, tenant, client string) (*material, error) {
	endpoint := f.endpoints.EntraToken(tenant)
	if err := f.checkEgress(ctx, TargetAzure, "EntraToken", endpoint); err != nil {
		return nil, err
	}
	assertion, err := f.subjectToken(ctx, TargetAzure)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {client},
		"scope":                 {AzureCognitiveServicesScope},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: azure EntraToken: bad endpoint", ErrExchange)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, err := f.do(ctx, f.public, req, TargetAzure, "EntraToken", oauthErrorCode)
	if err != nil {
		return nil, err
	}
	defer clear(body)
	var tok oauthToken
	if json.Unmarshal(body, &tok) != nil {
		return nil, fmt.Errorf("%w: azure EntraToken: unreadable answer", ErrExchange)
	}
	secs, ok := numberish(tok.ExpiresIn)
	if tok.AccessToken == "" || !ok {
		return nil, fmt.Errorf("%w: azure EntraToken: the answer is incomplete", ErrExchange)
	}
	return newMaterial(f.now().Add(time.Duration(secs)*time.Second), tok.AccessToken), nil
}

// azureIMDS reads a managed identity token from Azure IMDS. clientID selects a
// user-assigned identity; empty is the system-assigned one.
func (f *Federation) azureIMDS(ctx context.Context, clientID string) (*material, error) {
	q := url.Values{"api-version": {"2018-02-01"}, "resource": {azureCognitiveServicesResource}}
	if clientID != "" {
		q.Set("client_id", clientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.endpoints.AzureIMDS+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: azure IMDS: bad endpoint", ErrSourceToken)
	}
	req.Header.Set("Metadata", "true")
	body, err := f.do(ctx, f.linkLocal, req, TargetAzure, "IMDS", oauthErrorCode)
	if err != nil {
		return nil, err
	}
	defer clear(body)
	var tok oauthToken
	if json.Unmarshal(body, &tok) != nil {
		return nil, fmt.Errorf("%w: azure IMDS: unreadable answer", ErrExchange)
	}
	expiry := time.Time{}
	if on, ok := numberish(tok.ExpiresOn); ok {
		expiry = time.Unix(on, 0)
	} else if in, ok := numberish(tok.ExpiresIn); ok {
		expiry = f.now().Add(time.Duration(in) * time.Second)
	}
	if tok.AccessToken == "" || expiry.IsZero() {
		return nil, fmt.Errorf("%w: azure IMDS: the answer is incomplete", ErrExchange)
	}
	return newMaterial(expiry, tok.AccessToken), nil
}
