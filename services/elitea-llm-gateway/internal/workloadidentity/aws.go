package workloadidentity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// aws.go — the Bedrock exchanges. Plain HTTP against the regional STS host,
// not the AWS SDK's STS client: the SDK client loads shared config, endpoint
// overrides and a default credential chain from the environment, and none of
// those may decide where the gateway's identity token goes.

// stsDurationSeconds is the requested session length. One hour is the maximum
// for a chained role, and the cache refreshes five minutes before it ends.
const stsDurationSeconds = "3600"

type stsCredentials struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type stsResult struct {
	Credentials stsCredentials `xml:"Credentials"`
}

type assumeRoleWithWebIdentityResponse struct {
	Result stsResult `xml:"AssumeRoleWithWebIdentityResult"`
}

type assumeRoleResponse struct {
	Result stsResult `xml:"AssumeRoleResult"`
}

type stsErrorResponse struct {
	Error struct {
		Code string `xml:"Code"`
	} `xml:"Error"`
}

func stsErrorCode(body []byte) string {
	var e stsErrorResponse
	if xml.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Error.Code
}

// exchangeAWS runs the exchange for the source:
//
//	gcp, kubernetes   AssumeRoleWithWebIdentity(row role)
//	aws-irsa          AssumeRoleWithWebIdentity(AWS_ROLE_ARN), then AssumeRole(row role) when it differs
//	aws-pod-identity  the agent's credentials, then AssumeRole(row role) when set
func (f *Federation) exchangeAWS(ctx context.Context, r BedrockRequest) (AWSCredentials, error) {
	switch f.source.Kind {
	case SourceGCP, SourceKubernetes:
		return f.assumeRoleWithWebIdentity(ctx, r.Region, r.RoleARN, r.SessionName)
	case SourceAWSIRSA:
		base, err := f.assumeRoleWithWebIdentity(ctx, r.Region, f.source.AWSRoleARN, r.SessionName)
		if err != nil || r.RoleARN == "" || r.RoleARN == f.source.AWSRoleARN {
			return base, err
		}
		return f.assumeRole(ctx, base, r.Region, r.RoleARN, r.SessionName)
	case SourceAWSPodIdentity:
		base, err := f.podIdentity(ctx)
		if err != nil || r.RoleARN == "" {
			return base, err
		}
		return f.assumeRole(ctx, base, r.Region, r.RoleARN, r.SessionName)
	default:
		return AWSCredentials{}, fmt.Errorf("%w: source %s cannot sign in to AWS", ErrSourceUnsupported, f.source.Kind)
	}
}

func (f *Federation) assumeRoleWithWebIdentity(ctx context.Context, region, roleARN, session string) (AWSCredentials, error) {
	endpoint := f.endpoints.AWSSTS(region)
	if err := f.checkEgress(ctx, TargetAWS, "AssumeRoleWithWebIdentity", endpoint); err != nil {
		return AWSCredentials{}, err
	}
	token, err := f.subjectToken(ctx, TargetAWS)
	if err != nil {
		return AWSCredentials{}, err
	}
	form := url.Values{
		"Action":           {"AssumeRoleWithWebIdentity"},
		"Version":          {"2011-06-15"},
		"RoleArn":          {roleARN},
		"RoleSessionName":  {session},
		"DurationSeconds":  {stsDurationSeconds},
		"WebIdentityToken": {token},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws AssumeRoleWithWebIdentity: bad endpoint", ErrExchange)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Set("Accept", "application/xml")
	body, err := f.do(ctx, f.public, req, TargetAWS, "AssumeRoleWithWebIdentity", stsErrorCode)
	if err != nil {
		return AWSCredentials{}, err
	}
	defer clear(body)
	var out assumeRoleWithWebIdentityResponse
	if xml.Unmarshal(body, &out) != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws AssumeRoleWithWebIdentity: unreadable answer", ErrExchange)
	}
	return completeAWS(out.Result.Credentials, "AssumeRoleWithWebIdentity")
}

// assumeRole chains from base into roleARN with a SigV4-signed sts:AssumeRole.
func (f *Federation) assumeRole(ctx context.Context, base AWSCredentials, region, roleARN, session string) (AWSCredentials, error) {
	endpoint := f.endpoints.AWSSTS(region)
	if err := f.checkEgress(ctx, TargetAWS, "AssumeRole", endpoint); err != nil {
		return AWSCredentials{}, err
	}
	form := url.Values{
		"Action":          {"AssumeRole"},
		"Version":         {"2011-06-15"},
		"RoleArn":         {roleARN},
		"RoleSessionName": {session},
		"DurationSeconds": {stsDurationSeconds},
	}
	payload := []byte(form.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws AssumeRole: bad endpoint", ErrExchange)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Set("Accept", "application/xml")
	sum := sha256.Sum256(payload)
	creds := aws.Credentials{
		AccessKeyID: base.AccessKeyID, SecretAccessKey: base.SecretAccessKey, SessionToken: base.SessionToken,
	}
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "sts", region, f.now()); err != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws AssumeRole: the request could not be signed", ErrExchange)
	}
	body, err := f.do(ctx, f.public, req, TargetAWS, "AssumeRole", stsErrorCode)
	if err != nil {
		return AWSCredentials{}, err
	}
	defer clear(body)
	var out assumeRoleResponse
	if xml.Unmarshal(body, &out) != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws AssumeRole: unreadable answer", ErrExchange)
	}
	return completeAWS(out.Result.Credentials, "AssumeRole")
}

// completeAWS refuses an answer that lacks any part: an incomplete AWS
// credential is exactly what bifrost fills from the pod's ambient identity
// (issue #454).
func completeAWS(c stsCredentials, step string) (AWSCredentials, error) {
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(c.Expiration))
	if c.AccessKeyID == "" || c.SecretAccessKey == "" || c.SessionToken == "" || err != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws %s: the answer is incomplete", ErrExchange, step)
	}
	return AWSCredentials{
		AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, Expiry: exp,
	}, nil
}

// podIdentity reads the EKS Pod Identity agent's credentials. The URI was
// checked at startup to be the agent (checkPodIdentityURI); it is checked
// again here so a SourceConfig built another way cannot point elsewhere.
func (f *Federation) podIdentity(ctx context.Context) (AWSCredentials, error) {
	uri := f.source.PodIdentityURI
	if !f.endpoints.PodIdentityHTTP {
		if err := checkPodIdentityURI(uri); err != nil {
			return AWSCredentials{}, fmt.Errorf("%w: the container credentials URI is not the EKS Pod Identity agent", ErrSourceToken)
		}
	}
	token, err := readTokenFile(f.source.PodIdentityTokenFile)
	if err != nil {
		return AWSCredentials{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws pod identity: bad endpoint", ErrSourceToken)
	}
	req.Header.Set("Authorization", token)
	body, err := f.do(ctx, f.linkLocal, req, TargetAWS, "PodIdentity", func(b []byte) string {
		var e struct{ Code string }
		_ = json.Unmarshal(b, &e)
		return e.Code
	})
	if err != nil {
		return AWSCredentials{}, err
	}
	defer clear(body)
	var out struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
		Expiration      string `json:"Expiration"`
	}
	if json.Unmarshal(body, &out) != nil {
		return AWSCredentials{}, fmt.Errorf("%w: aws pod identity: unreadable answer", ErrExchange)
	}
	return completeAWS(stsCredentials{
		AccessKeyID: out.AccessKeyID, SecretAccessKey: out.SecretAccessKey,
		SessionToken: out.Token, Expiration: out.Expiration,
	}, "PodIdentity")
}
