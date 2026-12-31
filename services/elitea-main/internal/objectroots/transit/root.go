package transit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore/vault"
)

// Provider is the value of project_keys.provider for this root.
const Provider = "transit"

// Conn is what the root needs from the connection (vault.Conn).
type Conn interface {
	Do(ctx context.Context, role, method, path string, body []byte) (int, []byte, error)
}

// Root wraps project keys under one Transit key. It is safe for concurrent use.
type Root struct {
	conn   Conn
	role   string
	mount  string
	key    string
	policy objectroots.Policy
}

var _ objcrypt.RootWrapper = (*Root)(nil)

// New connects to the OpenBao of cfg. It does not dial.
func New(cfg Config) (*Root, error) {
	conn, err := vault.Open(cfg.Vault)
	if err != nil {
		return nil, err
	}
	return NewWithConn(conn, cfg, objectroots.Policy{Breaker: objectroots.NewBreaker()}), nil
}

// NewWithConn is New over a connection of the caller's (tests).
func NewWithConn(conn Conn, cfg Config, policy objectroots.Policy) *Root {
	return &Root{conn: conn, role: cfg.Role, mount: cfg.Mount, key: cfg.Key, policy: policy}
}

// KeyID is the name of the Transit key. The version is named by each wrapped key.
func (r *Root) KeyID() string { return r.key }

type transitData struct {
	Data struct {
		Ciphertext string `json:"ciphertext"`
		Plaintext  string `json:"plaintext"`
	} `json:"data"`
}

// Wrap implements objcrypt.RootWrapper.
func (r *Root) Wrap(ctx context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	if err := objectroots.CheckKey(ref, key); err != nil {
		return objcrypt.WrappedKey{}, err
	}
	body, err := json.Marshal(map[string]string{
		"plaintext": base64.StdEncoding.EncodeToString(key),
		"context":   base64.StdEncoding.EncodeToString([]byte(objectroots.Binding(ref))),
	})
	if err != nil {
		return objcrypt.WrappedKey{}, err
	}
	defer clear(body)
	decoded, err := r.call(ctx, "wrap", "encrypt", r.key, body)
	if err != nil {
		return objcrypt.WrappedKey{}, err
	}
	version, ok := ciphertextVersion(decoded.Data.Ciphertext)
	if !ok {
		return objcrypt.WrappedKey{}, objectroots.NewError(objectroots.ErrRefused, Provider, "wrap", "the root returned a ciphertext of an unknown shape", 0, "")
	}
	return objcrypt.WrappedKey{
		RootKeyID:  r.key + ":v" + strconv.Itoa(version),
		Ciphertext: []byte(decoded.Data.Ciphertext),
	}, nil
}

// Unwrap implements objcrypt.RootWrapper. The Transit key is named by the row,
// so a key that was moved to another name still opens while the old one exists.
func (r *Root) Unwrap(ctx context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	if !ref.Valid() || len(wrapped.Ciphertext) == 0 {
		return nil, objcrypt.ErrInvalidKey
	}
	name, _, _ := strings.Cut(wrapped.RootKeyID, ":")
	if !namePattern.MatchString(name) {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the stored root key id is not a Transit key name", 0, "")
	}
	body, err := json.Marshal(map[string]string{
		"ciphertext": string(wrapped.Ciphertext),
		"context":    base64.StdEncoding.EncodeToString([]byte(objectroots.Binding(ref))),
	})
	if err != nil {
		return nil, err
	}
	defer clear(body)
	decoded, err := r.call(ctx, "unwrap", "decrypt", name, body)
	if err != nil {
		return nil, err
	}
	plain, err := base64.StdEncoding.DecodeString(decoded.Data.Plaintext)
	if err != nil {
		return nil, objectroots.NewError(objectroots.ErrRefused, Provider, "unwrap", "the root returned a value that is not base64", 0, "")
	}
	return objectroots.CheckOpened(Provider, "unwrap", plain)
}

// call sends one request, with the bounded retry, and reads the answer.
func (r *Root) call(ctx context.Context, op, verb, name string, body []byte) (transitData, error) {
	path := "/v1/" + r.mount + "/" + verb + "/" + name
	var decoded transitData
	err := objectroots.Retry(ctx, r.policy, func(ctx context.Context) error {
		status, raw, err := r.conn.Do(ctx, r.role, http.MethodPost, path, body)
		defer clear(raw)
		switch {
		case errors.Is(err, vault.ErrConnEgress):
			return objectroots.NewError(objectroots.ErrMisconfigured, Provider, op,
				"the egress guard refused the address of the server (name its range in "+objectroots.EnvEgressAllowlist+")", 0, "")
		case errors.Is(err, vault.ErrConnUnavailable):
			return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "no answer", 0, "")
		case err != nil:
			return objectroots.NewError(objectroots.ErrRefused, Provider, op, "the login was refused", 0, "")
		case status == http.StatusOK:
			decoded = transitData{}
			return objectroots.Decode(Provider, op, objectroots.Reply{Status: status, Body: raw}, &decoded)
		case status >= 300 && status < 400:
			// A standby node sends us to the active one. We do not follow, and
			// another try can reach the active node.
			return objectroots.NewError(objectroots.ErrUnreachable, Provider, op, "the node is not the active one", status, "")
		case status == http.StatusBadRequest && verb == "decrypt":
			// Transit says 400 for a ciphertext that does not open with this
			// context (the project or the version differs, or it was altered).
			return objectroots.NewError(objectroots.ErrRowRefused, Provider, op, "the root does not open this wrapped key", status, "")
		}
		// 503 is a sealed or standby server, 429 and 5xx are busy.
		return objectroots.NewError(objectroots.StatusKind(status), Provider, op, "the root answered with an error", status, "")
	})
	return decoded, err
}

// ciphertextVersion reads the key version out of "vault:v<N>:<data>".
func ciphertextVersion(ciphertext string) (int, bool) {
	parts := strings.SplitN(ciphertext, ":", 3)
	if len(parts) != 3 || parts[0] != "vault" || !strings.HasPrefix(parts[1], "v") || parts[2] == "" {
		return 0, false
	}
	version, err := strconv.Atoi(parts[1][1:])
	return version, err == nil && version >= 1
}
