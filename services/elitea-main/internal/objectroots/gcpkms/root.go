package gcpkms

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"hash/crc32"
	"net/http"
	"regexp"
	"strconv"

	"cloud.google.com/go/compute/metadata"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// Provider is the value of project_keys.provider for this root.
const Provider = "gcpkms"

// Scope is the OAuth scope that the encrypt and decrypt methods accept.
const Scope = "https://www.googleapis.com/auth/cloudkms"

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// A name that Encrypt returns: the key and the version that did the work.
var versionName = regexp.MustCompile(`^(projects/[A-Za-z0-9:._-]{1,100}/locations/[a-z0-9-]{1,40}/keyRings/[A-Za-z0-9_-]{1,63}/cryptoKeys/[A-Za-z0-9_-]{1,63})/cryptoKeyVersions/[0-9]{1,10}$`)

// transient are the status names of the Google API errors that mean "try again".
var transient = map[string]bool{
	"UNAVAILABLE": true, "DEADLINE_EXCEEDED": true, "RESOURCE_EXHAUSTED": true, "INTERNAL": true, "ABORTED": true,
}

// Root wraps project keys under one Cloud KMS key. It is safe for concurrent use.
type Root struct {
	key      string
	endpoint string
	tokens   oauth2.TokenSource
	client   *http.Client
	policy   objectroots.Policy
}

var _ objcrypt.RootWrapper = (*Root)(nil)

// New builds the root from the application default credentials of the workload.
// A service account key file is refused. It does not call KMS.
func New(ctx context.Context, cfg Config) (*Root, error) {
	client, err := objectroots.NewHTTPClient(cfg.Endpoint, cfg.Allow)
	if err != nil {
		return nil, err
	}
	creds, err := google.FindDefaultCredentials(ctx, Scope)
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials", "no application default credentials: use GKE Workload Identity", 0, "")
	}
	if err := checkCredentialType(creds.JSON); err != nil {
		return nil, err
	}
	return NewWithClient(cfg, creds.TokenSource, client, objectroots.Policy{Breaker: objectroots.NewBreaker()}), nil
}

// checkCredentialType refuses a credentials file that holds a key. The metadata
// server of GKE has no file. A federated identity (external_account) holds no
// key; an impersonated service account holds none itself, and is accepted only
// when the identity it starts from holds none either.
func checkCredentialType(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	var file struct {
		Type   string          `json:"type"`
		Source json.RawMessage `json:"source_credentials"`
	}
	_ = json.Unmarshal(raw, &file)
	switch file.Type {
	case "external_account":
		return nil
	case "impersonated_service_account":
		var source struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(file.Source, &source) == nil && source.Type == "external_account" {
			return nil
		}
		return objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials",
			"an impersonated service account that starts from a key or a user login is refused: start from GKE Workload Identity or workload identity federation (external_account)", 0, "")
	}
	return objectroots.NewError(objectroots.ErrMisconfigured, Provider, "credentials",
		"a key file is refused: use GKE Workload Identity or workload identity federation", 0, "")
}

// NewWithClient is New over a token source and a client of the caller's (tests).
func NewWithClient(cfg Config, tokens oauth2.TokenSource, client *http.Client, policy objectroots.Policy) *Root {
	return &Root{key: cfg.Key, endpoint: cfg.Endpoint.String(), tokens: tokens, client: client, policy: policy}
}

// KeyID is the configured crypto key. Each wrapped key names the key version.
func (r *Root) KeyID() string { return r.key }

func crc(b []byte) string { return strconv.FormatUint(uint64(crc32.Checksum(b, castagnoli)), 10) }

func checksumIs(text string, b []byte) bool { return text != "" && text == crc(b) }

// Wrap implements objcrypt.RootWrapper.
func (r *Root) Wrap(ctx context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	if err := objectroots.CheckKey(ref, key); err != nil {
		return objcrypt.WrappedKey{}, err
	}
	aad := []byte(objectroots.Binding(ref))
	var answer struct {
		Name                  string `json:"name"`
		Ciphertext            string `json:"ciphertext"`
		CiphertextCrc32c      string `json:"ciphertextCrc32c"`
		VerifiedPlaintext     bool   `json:"verifiedPlaintextCrc32c"`
		VerifiedAdditionalAAD bool   `json:"verifiedAdditionalAuthenticatedDataCrc32c"`
	}
	err := r.call(ctx, "wrap", r.key, "encrypt", map[string]string{
		"plaintext": base64.StdEncoding.EncodeToString(key), "plaintextCrc32c": crc(key),
		"additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad), "additionalAuthenticatedDataCrc32c": crc(aad),
	}, &answer)
	if err != nil {
		return objcrypt.WrappedKey{}, err
	}
	ciphertext, decodeErr := base64.StdEncoding.DecodeString(answer.Ciphertext)
	if decodeErr != nil || len(ciphertext) == 0 || !versionName.MatchString(answer.Name) {
		return objcrypt.WrappedKey{}, objectroots.NewError(objectroots.ErrRefused, Provider, "wrap", "the answer is not understood", 0, "")
	}
	// A wrap that Google did not verify, or an answer that does not match its
	// checksum, was damaged on the way. Another try can succeed.
	if !answer.VerifiedPlaintext || !answer.VerifiedAdditionalAAD || !checksumIs(answer.CiphertextCrc32c, ciphertext) {
		return objcrypt.WrappedKey{}, objectroots.NewError(objectroots.ErrUnreachable, Provider, "wrap", "the checksums do not agree", 0, "")
	}
	return objcrypt.WrappedKey{RootKeyID: answer.Name, Ciphertext: ciphertext}, nil
}

// Unwrap implements objcrypt.RootWrapper. The crypto key of the row is used, so
// a key that was wrapped under a former configured key still opens.
func (r *Root) Unwrap(ctx context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	if !ref.Valid() || len(wrapped.Ciphertext) == 0 {
		return nil, objcrypt.ErrInvalidKey
	}
	match := versionName.FindStringSubmatch(wrapped.RootKeyID)
	if match == nil {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the stored root key id is not a Cloud KMS key version", 0, "")
	}
	aad := []byte(objectroots.Binding(ref))
	var answer struct {
		Plaintext       string `json:"plaintext"`
		PlaintextCrc32c string `json:"plaintextCrc32c"`
	}
	err := r.call(ctx, "unwrap", match[1], "decrypt", map[string]string{
		"ciphertext": base64.StdEncoding.EncodeToString(wrapped.Ciphertext), "ciphertextCrc32c": crc(wrapped.Ciphertext),
		"additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad), "additionalAuthenticatedDataCrc32c": crc(aad),
	}, &answer)
	if err != nil {
		return nil, err
	}
	plain, decodeErr := base64.StdEncoding.DecodeString(answer.Plaintext)
	if decodeErr != nil {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the answer is not understood", 0, "")
	}
	if !checksumIs(answer.PlaintextCrc32c, plain) {
		clear(plain)
		return nil, objectroots.NewError(objectroots.ErrUnreachable, Provider, "unwrap", "the checksums do not agree", 0, "")
	}
	return objectroots.CheckOpened(Provider, "unwrap", plain)
}

func (r *Root) call(ctx context.Context, op, key, method string, request map[string]string, into any) error {
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	defer clear(body)
	return objectroots.Retry(ctx, r.policy, func(ctx context.Context) error {
		// The token call takes no context: it is bounded by the attempt's timeout here.
		token, err := objectroots.Within(ctx, Provider, op, r.tokens.Token)
		if err != nil {
			return tokenError(op, err)
		}
		httpRequest, err := objectroots.NewRequest(ctx, r.endpoint+"/v1/"+key+":"+method, "application/json", body)
		if err != nil {
			return err
		}
		httpRequest.Header.Set("Authorization", "Bearer "+token.AccessToken)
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

// tokenError: a token server that answers no to us (a federation that does not
// trust the pod, a service account that is not bound) is a refusal; one that is
// not there, busy or slow is not reachable. An error that Within made is
// already a classified one.
func tokenError(op string, err error) error {
	var classified *objectroots.Error
	if errors.As(err, &classified) {
		return err
	}
	status := 0
	var retrieve *oauth2.RetrieveError
	var metadataError *metadata.Error
	switch {
	case errors.As(err, &retrieve) && retrieve.Response != nil:
		status = retrieve.Response.StatusCode
	case errors.As(err, &metadataError):
		status = metadataError.Code
	default:
		// The federation and impersonation steps of the library return their
		// answer as text only, "oauth2/google...: status code N: ...". Only the
		// number is read; the rest, which is the answer of the server, is not.
		status = federationStatus(err)
	}
	if status >= 400 && status < 500 && status != 408 && status != 425 && status != 429 {
		return objectroots.NewError(objectroots.ErrRefused, Provider, op, "the token server refused the workload identity", status, "")
	}
	return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "no access token could be fetched", 0, "")
}

var federationStatusText = regexp.MustCompile(`^oauth2/google(?:/externalaccount)?: status code ([0-9]{3}):`)

// federationStatus returns the HTTP status that a federation error of the
// library names, or 0.
func federationStatus(err error) int {
	m := federationStatusText.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	status, _ := strconv.Atoi(m[1])
	return status
}

// failure reads the status name of a Google API error. The message is not kept.
func failure(op string, reply objectroots.Reply) error {
	var answer struct {
		Error struct {
			Status string `json:"status"`
		} `json:"error"`
	}
	_ = json.Unmarshal(reply.Body, &answer)
	name := answer.Error.Status
	switch {
	case transient[name]:
		return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "Cloud KMS did not do the request", reply.Status, name).WithRetryAfter(reply.RetryAfter)
	case op == "unwrap" && name == "INVALID_ARGUMENT":
		// The ciphertext, its checksum or its additional data was not accepted.
		return objectroots.NewError(objectroots.ErrRowRefused, Provider, op, "Cloud KMS does not open this wrapped key", reply.Status, name)
	}
	failed := objectroots.StatusError(reply, Provider, op, "Cloud KMS refused the request", name)
	if errors.Is(failed, objectroots.ErrUnreachable) {
		failed.Reason = "Cloud KMS did not do the request"
	}
	return failed
}
