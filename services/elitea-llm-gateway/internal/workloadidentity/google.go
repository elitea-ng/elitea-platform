package workloadidentity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// google.go — Vertex AI outside GKE: Google STS token exchange against a
// Workload Identity Federation provider, then an optional service-account
// impersonation.

const (
	googleTokenExchangeGrant = "urn:ietf:params:oauth:grant-type:token-exchange"
	googleAccessTokenType    = "urn:ietf:params:oauth:token-type:access_token"
	googleJWTTokenType       = "urn:ietf:params:oauth:token-type:jwt"
	googleSTSURL             = "https://sts.googleapis.com/v1/token"
)

func googleErrorCode(body []byte) string {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Error) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(e.Error, &s) == nil {
		return s // STS: {"error":"invalid_grant"}
	}
	var o struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(e.Error, &o) // IAM Credentials: {"error":{"status":"PERMISSION_DENIED"}}
	return o.Status
}

// google returns a Vertex access token: the federated token, or the
// impersonated service account's token when one is named.
func (f *Federation) google(ctx context.Context, provider, serviceAccount string) (*material, error) {
	stsURL := f.endpoints.GoogleSTS
	if err := f.checkEgress(ctx, TargetGCP, "GoogleSTS", stsURL); err != nil {
		return nil, err
	}
	var iamURL string
	if serviceAccount != "" {
		iamURL = f.endpoints.IAMCredentials(serviceAccount)
		// Both hosts are checked before either is contacted, so a refused
		// second host does not leave a federated token behind.
		if err := f.checkEgress(ctx, TargetGCP, "GenerateAccessToken", iamURL); err != nil {
			return nil, err
		}
	}
	subject, err := f.subjectToken(ctx, TargetGCP)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":           {googleTokenExchangeGrant},
		"audience":             {"//iam.googleapis.com/" + provider},
		"scope":                {VertexScope},
		"requested_token_type": {googleAccessTokenType},
		"subject_token_type":   {googleJWTTokenType},
		"subject_token":        {subject},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, stsURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: gcp GoogleSTS: bad endpoint", ErrExchange)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, err := f.do(ctx, f.public, req, TargetGCP, "GoogleSTS", googleErrorCode)
	if err != nil {
		return nil, err
	}
	var tok oauthToken
	uerr := json.Unmarshal(body, &tok)
	clear(body)
	secs, ok := numberish(tok.ExpiresIn)
	if uerr != nil || tok.AccessToken == "" || !ok {
		return nil, fmt.Errorf("%w: gcp GoogleSTS: the answer is incomplete", ErrExchange)
	}
	if serviceAccount == "" {
		return newMaterial(f.now().Add(time.Duration(secs)*time.Second), tok.AccessToken), nil
	}

	payload, _ := json.Marshal(map[string]any{"scope": []string{VertexScope}, "lifetime": "3600s"})
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, iamURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("%w: gcp GenerateAccessToken: bad endpoint", ErrExchange)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	body, err = f.do(ctx, f.public, req, TargetGCP, "GenerateAccessToken", googleErrorCode)
	if err != nil {
		return nil, err
	}
	defer clear(body)
	var imp struct {
		AccessToken string `json:"accessToken"`
		ExpireTime  string `json:"expireTime"`
	}
	exp, perr := time.Time{}, error(nil)
	if json.Unmarshal(body, &imp) == nil {
		exp, perr = time.Parse(time.RFC3339, imp.ExpireTime)
	}
	if imp.AccessToken == "" || perr != nil || exp.IsZero() {
		return nil, fmt.Errorf("%w: gcp GenerateAccessToken: the answer is incomplete", ErrExchange)
	}
	return newMaterial(exp, imp.AccessToken), nil
}

// VertexExternalAccount returns the Google `external_account` credential
// configuration bifrost's Vertex provider is given for a federated vertex_ai
// credential (kubernetes source).
//
// bifrost 1.20's Vertex provider takes no caller-minted access token: it
// builds its own token source from VertexKeyConfig.AuthCredentials. So the
// gateway hands it an EXPLICIT configuration that names the same provider,
// the same subject-token file and the same impersonation target the gateway's
// own exchange uses. It is not an ambient lookup: every field is the
// gateway's. It holds no secret (a file path and resource names only). The
// account runs the gateway's own exchange first (VertexToken), so a refused
// exchange fails with a named reason before bifrost tries.
//
// bifrost refreshes this token itself, with its own HTTP client, so the
// gateway's egress check cannot run at bifrost's refresh. Instead the check
// runs HERE, on every key build (every request), for the two URLs written
// into the document. bifrost can contact no other host from it, and a host
// removed from the allowlist refuses the next request before bifrost gets
// the key. The residual gap: a refresh inside one request that is already
// running uses the hosts that request admitted.
func (f *Federation) VertexExternalAccount(ctx context.Context, r VertexRequest) (string, error) {
	if err := f.CheckVertex(r); err != nil {
		return "", err
	}
	if f.source.Kind != SourceKubernetes {
		return "", fmt.Errorf("%w: only the kubernetes source federates vertex_ai", ErrSourceUnsupported)
	}
	provider, _ := NormalizeWIFProvider(r.Provider)
	if err := f.checkEgress(ctx, TargetGCP, "GoogleSTS", googleSTSURL); err != nil {
		return "", err
	}
	doc := map[string]any{
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/" + provider,
		"subject_token_type": googleJWTTokenType,
		"token_url":          googleSTSURL,
		"credential_source": map[string]any{
			"file":   f.source.TokenDir + "/" + string(TargetGCP),
			"format": map[string]string{"type": "text"},
		},
	}
	if r.ServiceAccount != "" {
		impersonation := DefaultEndpoints().IAMCredentials(r.ServiceAccount)
		if err := f.checkEgress(ctx, TargetGCP, "GenerateAccessToken", impersonation); err != nil {
			return "", err
		}
		doc["service_account_impersonation_url"] = impersonation
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("%w: vertex external account", ErrInvalidField)
	}
	return string(raw), nil
}
