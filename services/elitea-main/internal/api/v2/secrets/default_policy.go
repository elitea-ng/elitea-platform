package secrets

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"sort"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/jackc/pgx/v5/pgxpool"
)

const DefaultSecretPolicySection = "default_secrets"

type defaultSecretPolicy struct {
	names    map[string]struct{}
	suppress bool
}

// WithPlatformDefaultSecretPolicy shares the admin policy across REST and MCP.
func WithPlatformDefaultSecretPolicy(pool *pgxpool.Pool) Option {
	return func(h *Handler) {
		h.defaultSecretPolicy = func(ctx context.Context) (defaultSecretPolicy, error) {
			if pool == nil {
				return defaultSecretPolicy{}, errors.New("secret policy storage is unavailable")
			}
			values, err := platformconfig.Load(ctx, pool, DefaultSecretPolicySection)
			if err != nil {
				return defaultSecretPolicy{}, err
			}
			return parseDefaultSecretPolicy(values)
		}
	}
}

func parseDefaultSecretPolicy(values platformconfig.Values) (defaultSecretPolicy, error) {
	policy := defaultSecretPolicy{names: map[string]struct{}{}}
	if value, present := values["ignore_default_secret_api"]; present {
		flag, ok := value.(bool)
		if !ok {
			return policy, errors.New("invalid default secret policy")
		}
		policy.suppress = flag
	}
	if _, err := platformconfig.RequireSecretHostsFromValues(values); err != nil {
		return policy, errors.New("invalid secret hosts requirement")
	}
	if value, present := values["default_secret_keys"]; present {
		names, ok := value.([]any)
		if !ok || len(names) > 100 {
			return policy, errors.New("invalid default secret names")
		}
		for _, value := range names {
			name, ok := value.(string)
			if !ok || !acceptableSecretName(name) {
				return policy, errors.New("invalid default secret name")
			}
			policy.names[name] = struct{}{}
		}
	}
	return policy, nil
}

func (h *Handler) readDefaultSecretPolicy(w http.ResponseWriter, r *http.Request) (defaultSecretPolicy, bool) {
	if h.defaultSecretPolicy == nil {
		return defaultSecretPolicy{}, true
	}
	policy, err := h.defaultSecretPolicy(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "secret policy is unavailable"})
		return defaultSecretPolicy{}, false
	}
	return policy, true
}

func (p defaultSecretPolicy) isDefault(name string) bool {
	_, found := p.names[name]
	return found
}

func (p defaultSecretPolicy) suppressed(vault vaultData, r *http.Request) bool {
	if !p.suppress {
		return false
	}
	// A header value stored as a JSON number, boolean, null or structure is
	// no value: its text is guessable (`X-SECRET: null`), and the legacy
	// runtime compares the Python value, which no header string equals. Fail
	// closed.
	expected, _, usable := vault.credential(SecretsHeaderValueName)
	supplied := r.Header.Get("X-SECRET")
	return !usable || expected == "" || supplied == "" || subtle.ConstantTimeCompare([]byte(expected), []byte(supplied)) != 1
}

func (p defaultSecretPolicy) refuse(w http.ResponseWriter, r *http.Request, vault vaultData, names ...string) bool {
	if !p.suppressed(vault, r) {
		return false
	}
	for _, name := range names {
		if p.isDefault(name) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Default secrets API disabled"})
			return true
		}
	}
	return false
}

// ValidateDefaultSecretPolicy checks the same fields consumed by vault handlers.
func ValidateDefaultSecretPolicy(values map[string]any) error {
	_, err := parseDefaultSecretPolicy(platformconfig.Values(values))
	return err
}

// ReadableSecretNames lists the names of the secrets of a project vault a
// caller of the list route sees: the same set List answers, without the values
// and without the HTTP envelope. The caller holds the list permission already.
// A default secret the policy hides from this request is not in the list.
func (h *Handler) ReadableSecretNames(r *http.Request, projectID string) ([]string, error) {
	policy := defaultSecretPolicy{}
	if h.defaultSecretPolicy != nil {
		var err error
		if policy, err = h.defaultSecretPolicy(r.Context()); err != nil {
			return nil, err
		}
	}
	vault, err := h.readVaultCtx(r.Context(), projectID)
	if errors.Is(err, ErrVaultAbsent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return policy.visibleNames(vault, r), nil
}

// visibleNames are the names of the vault's secrets a request sees, sorted: a
// default secret the policy suppresses for this request is not among them. The
// list route and ReadableSecretNames both answer from it.
func (p defaultSecretPolicy) visibleNames(vault vaultData, r *http.Request) []string {
	names := make([]string, 0, len(vault.Secrets))
	for name := range vault.Secrets {
		if p.isDefault(name) && p.suppressed(vault, r) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
