package azurekv

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// Provider is the value of project_keys.provider for this root.
const Provider = "azurekv"

const (
	algorithm = "RSA-OAEP-256"
	// apiVersion is the version of the current Key Vault REST reference for
	// keys (the reference's wrap and unwrap pages are at 2025-07-01; the
	// numbered 7.x line ended at 7.6). The two operations are unchanged in
	// shape across them: {alg, value} in, {kid, value} out. The newest version
	// is used so that the one that Microsoft documents is the one we test
	// against; a sovereign cloud that does not yet serve it answers 400 on
	// the first wrap, and the start check names that as a refusal.
	apiVersion  = "2025-07-01"
	digestSize  = sha256.Size
	digestLabel = "elitea/object-store/root-binding/v1\x00"
)

// Root wraps project keys under one Key Vault key. It is safe for concurrent use.
type Root struct {
	keyID  string
	vault  string
	scope  string
	cred   azcore.TokenCredential
	client *http.Client
	policy objectroots.Policy
}

var _ objcrypt.RootWrapper = (*Root)(nil)

// New builds the root from the workload identity of the pod. It does not call
// Key Vault. The client secret and certificate credentials are not used.
func New(cfg Config) (*Root, error) {
	client, err := objectroots.NewHTTPClient(cfg.Vault, cfg.Allow)
	if err != nil {
		return nil, err
	}
	cred, err := azidentity.NewWorkloadIdentityCredential(nil)
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials",
			"no workload identity: the pod needs the azure.workload.identity/use label and a service account that is federated", 0, "")
	}
	return NewWithClient(cfg, cred, client, objectroots.Policy{Breaker: objectroots.NewBreaker()}), nil
}

// NewWithClient is New over a credential and a client of the caller's (tests).
func NewWithClient(cfg Config, cred azcore.TokenCredential, client *http.Client, policy objectroots.Policy) *Root {
	return &Root{keyID: cfg.KeyID, vault: strings.ToLower(cfg.Vault.String()), scope: cfg.Scope, cred: cred, client: client, policy: policy}
}

// KeyID is the configured key version. Each wrapped key names the version it used.
func (r *Root) KeyID() string { return r.keyID }

// bindingDigest is SHA-256 of the binding. An RSA key has no context, so the
// digest travels inside the wrapped bytes. It is an integrity check, not a
// secret: it catches a wrapped key that was moved to another project or
// version (a row copied by mistake), and nothing more. Whoever has the public
// key of the vault key can make a wrapping with any digest.
func bindingDigest(ref objcrypt.KeyRef) []byte {
	sum := sha256.Sum256([]byte(digestLabel + objectroots.Binding(ref)))
	return sum[:]
}

type operation struct {
	KID   string `json:"kid"`
	Value string `json:"value"`
}

// Wrap implements objcrypt.RootWrapper.
func (r *Root) Wrap(ctx context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	if err := objectroots.CheckKey(ref, key); err != nil {
		return objcrypt.WrappedKey{}, err
	}
	payload := append(append(make([]byte, 0, len(key)+digestSize), key...), bindingDigest(ref)...)
	defer clear(payload)
	answer, err := r.call(ctx, "wrap", r.keyID, "wrapkey", payload)
	if err != nil {
		return objcrypt.WrappedKey{}, err
	}
	wrapped, decodeErr := base64.RawURLEncoding.DecodeString(answer.Value)
	if decodeErr != nil || len(wrapped) == 0 || !r.ownKey(answer.KID) {
		return objcrypt.WrappedKey{}, objectroots.NewError(objectroots.ErrRefused, Provider, "wrap", "the answer is not understood", 0, "")
	}
	return objcrypt.WrappedKey{RootKeyID: answer.KID, Ciphertext: wrapped}, nil
}

// Unwrap implements objcrypt.RootWrapper. The key version of the row is used,
// so a key that an earlier version wrapped still opens.
func (r *Root) Unwrap(ctx context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	if !ref.Valid() || len(wrapped.Ciphertext) == 0 {
		return nil, objcrypt.ErrInvalidKey
	}
	if !r.ownKey(wrapped.RootKeyID) {
		return nil, objectroots.NewError(objectroots.ErrMisconfigured, Provider, "unwrap", "the stored root key id is not a key of the configured vault", 0, "")
	}
	answer, err := r.call(ctx, "unwrap", wrapped.RootKeyID, "unwrapkey", wrapped.Ciphertext)
	if err != nil {
		return nil, err
	}
	payload, decodeErr := base64.RawURLEncoding.DecodeString(answer.Value)
	defer clear(payload)
	if decodeErr != nil || len(payload) != objcrypt.KeySize+digestSize {
		return nil, objectroots.NewError(objectroots.ErrRowRefused, Provider, "unwrap", "the wrapped key does not hold a project key", 0, "")
	}
	key, digest := payload[:objcrypt.KeySize], payload[objcrypt.KeySize:]
	if subtle.ConstantTimeCompare(digest, bindingDigest(ref)) != 1 {
		return nil, objectroots.NewError(objectroots.ErrRowRefused, Provider, "unwrap", "the wrapped key belongs to another project or version", 0, "")
	}
	return append([]byte(nil), key...), nil
}

// ownKey reports an identifier of a key version in the configured vault.
func (r *Root) ownKey(id string) bool {
	parsed, err := url.Parse(id)
	// Host names are case-insensitive: the answer may spell the host as it likes.
	return err == nil && parsed.Scheme+"://"+strings.ToLower(parsed.Host) == strings.ToLower(r.vault) &&
		parsed.User == nil && parsed.RawQuery == "" && keyPath.MatchString(parsed.Path)
}

func (r *Root) call(ctx context.Context, op, keyID, verb string, input []byte) (operation, error) {
	body, err := json.Marshal(map[string]string{"alg": algorithm, "value": base64.RawURLEncoding.EncodeToString(input)})
	if err != nil {
		return operation{}, err
	}
	defer clear(body)
	var answer operation
	err = objectroots.Retry(ctx, r.policy, func(ctx context.Context) error {
		token, err := r.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{r.scope}})
		if err != nil {
			return tokenError(ctx, op, err)
		}
		httpRequest, err := objectroots.NewRequest(ctx, keyID+"/"+verb+"?api-version="+apiVersion, "application/json", body)
		if err != nil {
			return err
		}
		httpRequest.Header.Set("Authorization", "Bearer "+token.Token)
		reply, err := objectroots.Do(r.client, Provider, op, httpRequest)
		defer clear(reply.Body)
		if err != nil {
			return err
		}
		if reply.Status == http.StatusOK {
			answer = operation{}
			return objectroots.Decode(Provider, op, reply, &answer)
		}
		return failure(op, reply)
	})
	return answer, err
}

// tokenError: Microsoft Entra answering no (a federated credential that does
// not match the issuer or subject, a client id that does not exist) is a
// refusal and the same try gives the same answer. A token endpoint that is not
// there, busy (408, 429) or failing (5xx) is not reachable.
func tokenError(ctx context.Context, op string, err error) error {
	if ctx.Err() != nil {
		return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "the access token was not fetched in time", 0, "")
	}
	status := 0
	var failed *azidentity.AuthenticationFailedError
	var response *azcore.ResponseError
	switch {
	case errors.As(err, &failed) && failed.RawResponse != nil:
		status = failed.RawResponse.StatusCode
	case errors.As(err, &response):
		status = response.StatusCode
	}
	if status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
		return objectroots.NewError(objectroots.ErrRefused, Provider, op, "Entra did not accept the workload identity (check the federated credential)", status, "")
	}
	return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "no access token could be fetched", 0, "")
}

// failure reads the code of a Key Vault error. The message is not kept.
func failure(op string, reply objectroots.Reply) error {
	var answer struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(reply.Body, &answer)
	if op == "unwrap" && reply.Status == http.StatusBadRequest && answer.Error.Code == "BadParameter" {
		// The vault could not open these bytes with this key: about the row, not the vault.
		return objectroots.NewError(objectroots.ErrRowRefused, Provider, op, "Key Vault does not open this wrapped key", reply.Status, answer.Error.Code)
	}
	failed := objectroots.StatusError(reply, Provider, op, "Key Vault refused the request", answer.Error.Code)
	if errors.Is(failed, objectroots.ErrUnreachable) {
		failed.Reason = "Key Vault did not do the request"
	}
	return failed
}
