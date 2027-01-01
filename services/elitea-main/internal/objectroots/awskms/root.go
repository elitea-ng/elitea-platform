package awskms

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/smithy-go"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// Provider is the value of project_keys.provider for this root.
const Provider = "awskms"

const (
	service     = "kms"
	contentType = "application/x-amz-json-1.1"
)

// rowRefused are the errors that are about the one wrapped key that was sent:
// the ciphertext does not open for this encryption context, or was made by
// another key. They are final, and a move between roots counts the row and
// goes on. (AccessDenied, DisabledException and the like are about the root
// and end the pass.)
var rowRefused = map[string]bool{"InvalidCiphertextException": true, "IncorrectKeyException": true}

// transient are the errors that the KMS API Reference says can be tried again,
// and the throttling answers.
var transient = map[string]bool{
	"DependencyTimeoutException": true, "KeyUnavailableException": true, "KMSInternalException": true,
	"ThrottlingException": true, "RequestLimitExceeded": true, "ServiceUnavailable": true,
	"ServiceUnavailableException": true, "InternalFailure": true, "TooManyRequestsException": true,
	"IDPCommunicationError": true, "RequestThrottled": true, "RequestThrottledException": true,
	"ProvisionedThroughputExceededException": true, "SlowDown": true,
}

// isTransient: an error name that says "try again" although the HTTP status is
// 400: the KMS and STS throttling answers (any name that starts with
// Throttling), and the identity provider that STS could not reach.
func isTransient(name string) bool {
	return transient[name] || strings.HasPrefix(name, "Throttl")
}

// Root wraps project keys under one KMS key. It is safe for concurrent use.
type Root struct {
	keyID    string
	region   string
	endpoint string
	creds    aws.CredentialsProvider
	client   *http.Client
	policy   objectroots.Policy
	signer   *v4.Signer
	now      func() time.Time
}

var _ objcrypt.RootWrapper = (*Root)(nil)

// New builds the root from the credential chain of the workload. It does not
// call KMS.
func New(ctx context.Context, cfg Config) (*Root, error) {
	client, err := objectroots.NewHTTPClient(cfg.Endpoint, cfg.Allow)
	if err != nil {
		return nil, err
	}
	loaded, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials", "the credential chain could not be loaded", 0, "")
	}
	return NewWithClient(cfg, loaded.Credentials, client, objectroots.Policy{Breaker: objectroots.NewBreaker()}), nil
}

// NewWithClient is New over credentials and a client of the caller's (tests).
func NewWithClient(cfg Config, creds aws.CredentialsProvider, client *http.Client, policy objectroots.Policy) *Root {
	return &Root{
		keyID: cfg.KeyID, region: cfg.Region, endpoint: cfg.Endpoint.String(), creds: creds, client: client,
		policy: policy, signer: v4.NewSigner(), now: time.Now,
	}
}

// KeyID is the configured KMS key. Each wrapped key names the key that wrapped it.
func (r *Root) KeyID() string { return r.keyID }

func encryptionContext(ref objcrypt.KeyRef) map[string]string {
	return map[string]string{
		"elitea:purpose":     objectroots.Purpose,
		"elitea:project":     ref.Project.String(),
		"elitea:key_version": strconv.FormatUint(uint64(ref.Version), 10),
	}
}

// Wrap implements objcrypt.RootWrapper.
func (r *Root) Wrap(ctx context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	if err := objectroots.CheckKey(ref, key); err != nil {
		return objcrypt.WrappedKey{}, err
	}
	var answer struct {
		CiphertextBlob string `json:"CiphertextBlob"`
		KeyID          string `json:"KeyId"`
	}
	err := r.call(ctx, "wrap", "Encrypt", map[string]any{
		"KeyId": r.keyID, "Plaintext": base64.StdEncoding.EncodeToString(key), "EncryptionContext": encryptionContext(ref),
	}, &answer)
	if err != nil {
		return objcrypt.WrappedKey{}, err
	}
	blob, decodeErr := base64.StdEncoding.DecodeString(answer.CiphertextBlob)
	if decodeErr != nil || len(blob) == 0 || answer.KeyID == "" {
		return objcrypt.WrappedKey{}, objectroots.NewError(objectroots.ErrRefused, Provider, "wrap", "the answer is not understood", 0, "")
	}
	return objcrypt.WrappedKey{RootKeyID: answer.KeyID, Ciphertext: blob}, nil
}

// Unwrap implements objcrypt.RootWrapper. The key of the row is named in the
// request, so KMS refuses a blob that another key made (IncorrectKeyException).
func (r *Root) Unwrap(ctx context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	if !ref.Valid() || len(wrapped.Ciphertext) == 0 {
		return nil, objcrypt.ErrInvalidKey
	}
	request := map[string]any{
		"CiphertextBlob": base64.StdEncoding.EncodeToString(wrapped.Ciphertext), "EncryptionContext": encryptionContext(ref),
	}
	if keyARN.MatchString(wrapped.RootKeyID) {
		request["KeyId"] = wrapped.RootKeyID
	}
	var answer struct {
		Plaintext string `json:"Plaintext"`
	}
	if err := r.call(ctx, "unwrap", "Decrypt", request, &answer); err != nil {
		return nil, err
	}
	plain, err := base64.StdEncoding.DecodeString(answer.Plaintext)
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the answer is not understood", 0, "")
	}
	return objectroots.CheckOpened(Provider, "unwrap", plain)
}

func (r *Root) call(ctx context.Context, op, target string, request map[string]any, into any) error {
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	defer clear(body)
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	return objectroots.Retry(ctx, r.policy, func(ctx context.Context) error {
		credentials, err := r.creds.Retrieve(ctx)
		if err != nil {
			return identityError(ctx, op, err)
		}
		// A key that cannot expire is a long-lived key, wherever it comes from
		// (the environment, a shared config file, a static provider). The
		// credentials of a workload identity (web identity, Pod Identity, an
		// instance role, an assumed role) are short-lived and say so.
		if !credentials.CanExpire {
			return objectroots.NewError(objectroots.ErrMisconfigured, Provider, op,
				"the credentials never expire (a static key): use IRSA, EKS Pod Identity or an instance role", 0, "")
		}
		httpRequest, err := objectroots.NewRequest(ctx, r.endpoint+"/", contentType, body)
		if err != nil {
			return err
		}
		httpRequest.Header.Set("X-Amz-Target", "TrentService."+target)
		if err := r.signer.SignHTTP(ctx, credentials, httpRequest, hash, service, r.region, r.now()); err != nil {
			return objectroots.NewError(objectroots.ErrMisconfigured, Provider, op, "the request could not be signed", 0, "")
		}
		reply, err := objectroots.Do(r.client, Provider, op, httpRequest)
		defer clear(reply.Body)
		if err != nil {
			return err
		}
		if reply.Status == http.StatusOK {
			return objectroots.Decode(Provider, op, reply, into)
		}
		return failure(op, reply)
	})
}

// identityError tells a credential chain that cannot be reached from one that
// answered no. A wrong trust policy or a rejected web identity token is a
// client-side fault of the STS call: the same try gives the same answer.
func identityError(ctx context.Context, op string, err error) error {
	if ctx.Err() != nil {
		return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "the credentials could not be fetched in time", 0, "")
	}
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorFault() == smithy.FaultClient && !isTransient(api.ErrorCode()) {
		return objectroots.NewError(objectroots.ErrRefused, Provider, op, "the identity was not accepted (check the trust policy of the role)", 0, api.ErrorCode())
	}
	var response *awshttp.ResponseError
	if errors.As(err, &response) && (api == nil || !isTransient(api.ErrorCode())) && response.HTTPStatusCode() >= 400 && response.HTTPStatusCode() < 500 &&
		response.HTTPStatusCode() != http.StatusRequestTimeout && response.HTTPStatusCode() != http.StatusTooManyRequests {
		return objectroots.NewError(objectroots.ErrRefused, Provider, op, "the identity was not accepted (check the trust policy of the role)", response.HTTPStatusCode(), "")
	}
	return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "the credentials could not be fetched", 0, "")
}

var typePattern = regexp.MustCompile(`[A-Za-z0-9]+$`)

// failure reads the documented error name from an error answer. The text of the
// answer is never kept.
func failure(op string, reply objectroots.Reply) error {
	var answer struct {
		Type string `json:"__type"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(reply.Body, &answer)
	name := answer.Type
	if name == "" {
		name = answer.Code
	}
	if i := strings.LastIndex(name, "#"); i >= 0 {
		name = name[i+1:]
	}
	name = typePattern.FindString(name)
	failed := objectroots.StatusError(reply, Provider, op, "KMS refused the request", name)
	switch {
	case isTransient(name):
		failed = objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "KMS did not do the request", reply.Status, name).WithRetryAfter(reply.RetryAfter)
	case rowRefused[name] && op == "unwrap":
		failed = objectroots.NewError(objectroots.ErrRowRefused, Provider, op, "KMS does not open this wrapped key", reply.Status, name)
	case errors.Is(failed, objectroots.ErrUnreachable):
		failed.Reason = "KMS did not do the request"
	}
	return failed
}
