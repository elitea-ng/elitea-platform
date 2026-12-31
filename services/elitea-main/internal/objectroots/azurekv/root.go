package azurekv

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// Provider is the value of project_keys.provider for this root.
const Provider = "azurekv"

const (
	algorithm  = "RSA-OAEP-256"
	apiVersion = "7.4"
	tagSize    = sha256.Size
	tagLabel   = "elitea/object-store/root-binding/v1\x00"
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
	client, err := objectroots.NewHTTPClient(cfg.Vault)
	if err != nil {
		return nil, err
	}
	cred, err := azidentity.NewWorkloadIdentityCredential(nil)
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials",
			"no workload identity: the pod needs the azure.workload.identity/use label and a service account that is federated", 0, "")
	}
	return NewWithClient(cfg, cred, client, objectroots.Policy{}), nil
}

// NewWithClient is New over a credential and a client of the caller's (tests).
func NewWithClient(cfg Config, cred azcore.TokenCredential, client *http.Client, policy objectroots.Policy) *Root {
	return &Root{keyID: cfg.KeyID, vault: cfg.Vault.String(), scope: cfg.Scope, cred: cred, client: client, policy: policy}
}

// KeyID is the configured key version. Each wrapped key names the version it used.
func (r *Root) KeyID() string { return r.keyID }

// bindingTag is HMAC-SHA256 of the binding, under the project key.
func bindingTag(ref objcrypt.KeyRef, key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(tagLabel + objectroots.Binding(ref)))
	return mac.Sum(nil)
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
	payload := append(append(make([]byte, 0, len(key)+tagSize), key...), bindingTag(ref, key)...)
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
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the stored root key id is not a key of the configured vault", 0, "")
	}
	answer, err := r.call(ctx, "unwrap", wrapped.RootKeyID, "unwrapkey", wrapped.Ciphertext)
	if err != nil {
		return nil, err
	}
	payload, decodeErr := base64.RawURLEncoding.DecodeString(answer.Value)
	defer clear(payload)
	if decodeErr != nil || len(payload) != objcrypt.KeySize+tagSize {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the wrapped key does not hold a project key", 0, "")
	}
	key, tag := payload[:objcrypt.KeySize], payload[objcrypt.KeySize:]
	if !hmac.Equal(tag, bindingTag(ref, key)) {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the wrapped key belongs to another project or version", 0, "")
	}
	return append([]byte(nil), key...), nil
}

// ownKey reports an identifier of a key version in the configured vault.
func (r *Root) ownKey(id string) bool {
	parsed, err := url.Parse(id)
	return err == nil && parsed.Scheme+"://"+parsed.Host == r.vault &&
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
			// A token server that is not there can come back; a federated
			// identity that it does not accept can not. The SDK does not
			// say which, so both are tried a few times and then stop.
			return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "no access token could be fetched", 0, "")
		}
		httpRequest, err := objectroots.NewRequest(ctx, keyID+"/"+verb+"?api-version="+apiVersion, "application/json", body)
		if err != nil {
			return err
		}
		httpRequest.Header.Set("Authorization", "Bearer "+token.Token)
		status, raw, err := objectroots.Do(r.client, Provider, op, httpRequest)
		defer clear(raw)
		if err != nil {
			return err
		}
		if status == http.StatusOK {
			answer = operation{}
			if json.Unmarshal(raw, &answer) != nil {
				return objectroots.NewError(objectroots.ErrRefused, Provider, op, "the answer is not understood", status, "")
			}
			return nil
		}
		return failure(op, status, raw)
	})
	return answer, err
}

// failure reads the code of a Key Vault error. The message is not kept.
func failure(op string, status int, raw []byte) error {
	var answer struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &answer)
	kind := objectroots.StatusKind(status)
	reason := "Key Vault refused the request"
	if kind == objectroots.ErrUnreachable {
		reason = "Key Vault did not do the request"
	}
	return objectroots.NewError(kind, Provider, op, reason, status, answer.Error.Code)
}
