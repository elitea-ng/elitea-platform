package awskms

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// Provider is the value of project_keys.provider for this root.
const Provider = "awskms"

const (
	service     = "kms"
	contentType = "application/x-amz-json-1.1"
)

// The credential providers of the workload. Anything else is a key that lives
// in a file or in the environment.
var workloadSources = map[string]bool{
	"WebIdentityCredentials":      true, // IRSA
	"CredentialsEndpointProvider": true, // EKS Pod Identity, ECS
	"EC2RoleProvider":             true, // instance role
}

// transient are the errors that the KMS API Reference says can be tried again,
// and the throttling answers.
var transient = map[string]bool{
	"DependencyTimeoutException": true, "KeyUnavailableException": true, "KMSInternalException": true,
	"ThrottlingException": true, "RequestLimitExceeded": true, "ServiceUnavailable": true,
	"ServiceUnavailableException": true, "InternalFailure": true, "TooManyRequestsException": true,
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
	client, err := objectroots.NewHTTPClient(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	loaded, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials", "the credential chain could not be loaded", 0, "")
	}
	return NewWithClient(cfg, loaded.Credentials, client, objectroots.Policy{}), nil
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
			if ctx.Err() != nil {
				return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "the credentials could not be fetched in time", 0, "")
			}
			return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "the credentials could not be fetched", 0, "")
		}
		if !workloadSources[credentials.Source] {
			return objectroots.NewError(objectroots.ErrMisconfigured, Provider, op,
				"the credentials are a static key or a profile: use IRSA, EKS Pod Identity or an instance role", 0, "")
		}
		httpRequest, err := objectroots.NewRequest(ctx, r.endpoint+"/", contentType, body)
		if err != nil {
			return err
		}
		httpRequest.Header.Set("X-Amz-Target", "TrentService."+target)
		if err := r.signer.SignHTTP(ctx, credentials, httpRequest, hash, service, r.region, r.now()); err != nil {
			return objectroots.NewError(objectroots.ErrMisconfigured, Provider, op, "the request could not be signed", 0, "")
		}
		status, raw, err := objectroots.Do(r.client, Provider, op, httpRequest)
		defer clear(raw)
		if err != nil {
			return err
		}
		if status == http.StatusOK {
			if json.Unmarshal(raw, into) != nil {
				return objectroots.NewError(objectroots.ErrRefused, Provider, op, "the answer is not understood", status, "")
			}
			return nil
		}
		return failure(op, status, raw)
	})
}

var typePattern = regexp.MustCompile(`[A-Za-z0-9]+$`)

// failure reads the documented error name from an error answer. The text of the
// answer is never kept.
func failure(op string, status int, raw []byte) error {
	var answer struct {
		Type string `json:"__type"`
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &answer)
	name := answer.Type
	if name == "" {
		name = answer.Code
	}
	if i := strings.LastIndex(name, "#"); i >= 0 {
		name = name[i+1:]
	}
	name = typePattern.FindString(name)
	kind := objectroots.StatusKind(status)
	if transient[name] {
		kind = objectroots.ErrUnreachable
	}
	reason := "KMS refused the request"
	if kind == objectroots.ErrUnreachable {
		reason = "KMS did not do the request"
	}
	return objectroots.NewError(kind, Provider, op, reason, status, name)
}
