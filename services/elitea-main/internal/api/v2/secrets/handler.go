package secrets

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Handler serves the secrets API, backed by the same centry.secrets_key /
// centry.secrets_data tables that the legacy Python secrets plugin uses.
//
// Encryption scheme (Python cryptography.fernet.Fernet):
//
//	32-byte key   = <first-16 bytes: HMAC-SHA256 signing key>
//	                <last-16 bytes:  AES-128-CBC encryption key>
//	Token layout  = base64url( version[1] | timestamp[8] | iv[16] |
//	                            ciphertext[N] | hmac[32] )
//
// The project-level key is itself stored encrypted with a master key of the
// vault key ring (internal/vaultring: the mounted ELITEA_VAULT_KEYRING_FILE, or
// SECRETS_MASTER_KEY as the one-key ring {legacy}). The key row's key_id names
// the kid that wrapped it (issue 2956).
type Handler struct {
	pool *pgxpool.Pool
	// requireHosts replaces the read of the administrator setting "a project
	// secret needs a list of allowed hosts" (tests only).
	requireHosts secrethosts.Requirement
	// ring holds every master key a stored key row may name. nil when no
	// source is set (the development opt-out). New key rows are wrapped under
	// its active kid; masterKey is that kid's raw key.
	ring      *vaultkey.Ring
	masterKey []byte // nil when the ring is nil
	// masterKeyErr is set when a key source is present and malformed.
	// Every vault read and every vault write then fails with it, so the
	// handler stores NOTHING rather than storing project keys unwrapped
	// (#412). See MasterKeyFromEnv for why the two cases differ.
	masterKeyErr error
	// permissionResolver authorises BOTH mode families: the `administration`
	// routes (admin.go, central mode) and the project routes below (`default`
	// mode, keyed on the `{projectID}` in the path). nil for the two
	// programmatic constructors that never serve HTTP, which is safe: both
	// gates fail closed on a nil resolver.
	permissionResolver  auth.PermissionResolver
	defaultSecretPolicy func(context.Context) (defaultSecretPolicy, error)
	// credentialChanges announces a committed project vault change to the
	// LLM gateway's credential cache (issue #3515). nil announces nothing.
	credentialChanges credentialchange.Notifier
}

// Option configures a Handler. Same shape as the other v2 packages'.
type Option func(*Handler)

// WithPermissionResolver supplies the resolver EVERY route is gated on — the
// `administration`-mode ones in admin.go and the project ones in Routes().
// Without it every one of them answers 403.
func WithPermissionResolver(resolver auth.PermissionResolver) Option {
	return func(h *Handler) { h.permissionResolver = resolver }
}

// WithVaultKeyRing replaces the process's vault key ring with ring (nil: the
// unwrapped shape). For a caller that composes its own ring, such as a test or
// an operator command; the service itself takes the process ring.
func WithVaultKeyRing(ring *vaultkey.Ring) Option {
	return func(h *Handler) {
		clear(h.masterKey)
		h.ring, h.masterKey, h.masterKeyErr = ring, nil, nil
		if ring != nil {
			h.masterKey, h.masterKeyErr = ring.Raw(ring.Active())
		}
	}
}

// WithCredentialChanges announces every committed write of a project vault
// on n, so the LLM gateway drops the secrets it cached from that vault
// (issue #3515). The global ("admin") vault is not announced: no provider
// credential resolves from it.
func WithCredentialChanges(n credentialchange.Notifier) Option {
	return func(h *Handler) { h.credentialChanges = n }
}

// announceVaultChange announces a committed change of the vault vaultID. It
// runs after the commit and never fails the write.
func (h *Handler) announceVaultChange(ctx context.Context, vaultID string) {
	raw, ok := strings.CutPrefix(vaultID, "project-")
	if !ok {
		return
	}
	projectID, ok := objectids.Param[objectids.ProjectID](raw)
	if !ok {
		return
	}
	credentialchange.Notify(h.credentialChanges, func(n credentialchange.Notifier) {
		n.VaultChanged(ctx, projectID)
	})
}

// MasterKeyEnvVar names the single-key source of the vault key ring. Every
// message this package writes about the master key names it, so an operator
// can search the logs for it.
const MasterKeyEnvVar = vaultring.MasterKeyEnvVar

// AllowUnwrappedEnvVar is the explicit, development-only opt-out that lets
// cmd/elitea-main start with NO master key, storing project vault keys
// unwrapped. It follows the ELITEA_DEV_* convention of the other local-machine
// flags. Without it an absent master key stops the service at start-up.
const AllowUnwrappedEnvVar = "ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS"

// MasterKeyFromEnv reads the master key and validates it.
//
// It separates the two cases the old NewHandler answered identically:
//
//   - ABSENT: key is nil and err is nil. This function only parses; whether a
//     keyless start is allowed is decided by cmd/elitea-main, which refuses it
//     unless AllowUnwrappedEnvVar is set (and then logs a warning that names
//     the consequence).
//   - MALFORMED: err is not nil. The deployment asks for wrapped storage and
//     cannot get it. A wrong length, bad base64, or a stray space or tab from a
//     mounted secret is an operator error. It is never an instruction to
//     downgrade the storage.
//
// The old code read the second case as the first. It left masterKey nil, and
// the handler then minted and wrote UNWRAPPED vaults while the operator
// believed the keys were wrapped. Nothing logged and nothing failed, because
// every later read of an unwrapped vault also succeeds (#412).
//
// WHAT COUNTS AS MALFORMED IS UNCHANGED. This function validates with
// fernetDecodeKey, exactly as the old code did, and adds no whitespace rule of
// its own. That matters for one shape in particular: Go's base64 decoder
// IGNORES "\r" and "\n", so a key read from a file with a trailing newline
// decodes to the same 32 bytes and keeps working. Python's
// base64.urlsafe_b64decode ignores it too, so the legacy secrets engine agrees.
// Rejecting a newline here would stop a deployment that works today, which is
// the opposite of the repair. A space or a tab is a different matter: neither
// decoder pair agrees on it, so it stays an error.
//
// getenv is injected so a test can supply a value without t.Setenv, which
// forbids t.Parallel.
func MasterKeyFromEnv(getenv func(string) string) ([]byte, error) {
	value := getenv(MasterKeyEnvVar)
	if value == "" {
		return nil, nil
	}
	// A key that was published in the source repository is known to
	// everyone and wraps nothing (#2958). The check compares digests only,
	// and the error does not repeat the value.
	if secretstrength.Burned(value) {
		return nil, fmt.Errorf("%[1]s holds a key that was published in the source repository and must be treated as known; "+
			"replace it: while the LLM gateway reads %[1]s, re-wrap the stored project keys under a new key with "+
			"deploy/scripts/rewrap-centry-vault.py --from-key-file --to-key-file and give every service the new key; "+
			"once every LLM gateway replica runs a release that reads no project vault (#2974), set %[2]s=true, "+
			"add a new key id to the ring and run `elitea-main vault rotate` "+
			"(docs: /deployment/vault-key-rotation-runbook)", MasterKeyEnvVar, vaultring.GatewayDetachedEnvVar)
	}
	raw, err := fernetDecodeKey(value)
	if err != nil {
		return nil, fmt.Errorf(
			"%s is set and malformed: %w; supply a base64url-encoded 32-byte Fernet key "+
				"with no stray spaces or tabs", MasterKeyEnvVar, err)
	}
	return raw, nil
}

// RingFromEnv is the vault key ring every vault reader and writer of this
// process uses (internal/vaultring.Current), with the error the start-up gate
// already reported. Callers must not Destroy the ring; Clone it to own one.
func RingFromEnv(lookup func(string) (string, bool)) (*vaultkey.Ring, error) {
	loaded, err := vaultring.Current(lookup)
	if err != nil {
		return nil, err
	}
	return loaded.Ring, nil
}

// NewHandler constructs the secrets handler.  The pool is used for
// centry.secrets_key / centry.secrets_data reads and writes.
//
// A malformed SECRETS_MASTER_KEY does not stop construction, because this
// constructor cannot report an error: two of its four callers build a handler
// per request, so an error here would surface long after provisioning had
// already written vaults. cmd/elitea-main validates the variable at start-up
// instead, and stops. This constructor keeps the fault so that a handler built
// WITHOUT that gate still fails closed (#412).
func NewHandler(pool *pgxpool.Pool, opts ...Option) *Handler {
	h := &Handler{pool: pool}
	ring, err := RingFromEnv(os.LookupEnv)
	if err != nil {
		h.masterKeyErr = err
	} else if ring != nil {
		h.ring = ring
		h.masterKey, h.masterKeyErr = ring.Raw(ring.Active())
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// modeAdministration is the permission mode of the GLOBAL vault's routes: a
// different handler over a different store (row id "admin") than the project
// vault. See admin.go.
const modeAdministration = "administration"

// Routes returns the secrets subrouter.  It is Mount()ed at "/secrets" by
// internal/api/router.go, which reproduces the legacy URL shape exactly:
//
//	/api/v2/<plugin>/<resource-module>/<mode>/<params>
//
// The plugin is `secrets` (the mount prefix) and the resource modules are
// legacy/plugins/secrets/api/v2/{secrets,secret,hide}.py, so the served
// paths are /api/v2/secrets/{secrets,secret,hide}/…  The doubled "secrets"
// is the REAL legacy shape, not the double-mount bug #137 took it for: the
// pinned baseline client agrees (apps/elitea-ui/src/api/secrets.js:3 sets
// apiSlicePath = '/secrets' and appends '/secrets/default/<id>'), and so do
// elitea-sdk (runtime/clients/{client,sandbox_client}.py), admin_ui
// (frontend/src/api/secretsApi.js) and qa/elitea-api-testing
// (utils/utils.py:322).  #137 moved these routes to the v2 root and broke
// all four; #151 restores them and moves the new client onto this shape.
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	// The project vault: `default` and the project in the path. An address with
	// another word in the place of `default` is no route (404).
	r.Get("/secrets/default/{projectID}", h.projectGate(permSecretList, h.List))
	r.Post("/secrets/default/{projectID}", h.projectGate(permSecretCreate, h.Create))
	r.Get("/secret/default/{projectID}/{name}", h.projectGate(permSecretUnsecret, h.Get))
	r.Put("/secret/default/{projectID}/{name}", h.projectGate(permSecretEdit, h.Update))
	r.Delete("/secret/default/{projectID}/{name}", h.projectGate(permSecretDelete, h.Delete))
	r.Post("/hide/default/{projectID}/{name}", h.projectGate(permSecretHide, h.Hide))

	// The global vault (admin.go): one per platform, so its routes name no
	// project. It has no hidden section and no create of many secrets at once.
	r.With(h.adminGate(permSecretView)).Get("/secrets/console", h.AdminList)
	r.With(h.adminGate(permSecretView)).Get("/secret/console/{name}", h.AdminGet)
	r.With(h.adminGate(permSecretCreate)).Post("/secret/console/{name}", h.AdminCreate)
	r.With(h.adminGate(permSecretEdit)).Put("/secret/console/{name}", h.AdminUpdate)
	r.With(h.adminGate(permSecretDelete)).Delete("/secret/console/{name}", h.AdminDelete)

	// The mode-LESS form of the show route, which the legacy runtime also
	// serves (with_modes registers `<project_id>/<secret>` alongside
	// `<mode>/<project_id>/<secret>`) and which elitea-sdk is the sole
	// caller of: elitea_sdk/runtime/clients/client.py:108 and
	// sandbox_client.py:237 build
	// {api_v2}/secrets/secret/{project_id} and append /{name}.
	// Only this one variant is registered: the legacy runtime serves the
	// mode-less form of every route, but no consumer in the workspace calls any
	// of the others, and a route with no caller is a route no test can
	// discriminate.
	//
	// It carries the SAME gate as the mode-ful GET, because in the legacy
	// runtime it IS the mode-ful GET. `api_tools.with_modes` registers the
	// mode-less URL against the same `APIBase`, and `proxy_method`'s signature
	// is `def proxy_method(self, method, mode='default', **kwargs)` — so a
	// request with no mode segment dispatches to `DEFAULT_MODE` →
	// `ProjectAPI.get`, which declares
	// `configuration.secrets.secret.unsecret` (secret.py:26). The runtime is
	// therefore already passing this exact check against the legacy runtime in production;
	// gating it here is parity, not a new restriction.
	//
	// The principal is not a permission-less service identity: both SDK
	// clients send `Authorization: Bearer <auth_token>` of the invoking user
	// (runtime/clients/client.py:92, sandbox_client.py:228), and
	// legacyrbac.PostgresResolver resolves a token to its OWNING USER and
	// then that user's project roles. The `X-SECRET` header those clients
	// also send is not an auth credential — the legacy runtime compares it to
	// the `secrets_header_value` secret purely to decide whether to suppress
	// default secret keys (`ignore_default_secret_api`), and it grants
	// nothing.
	r.Get("/secret/{projectID}/{name}", h.projectGate(permSecretUnsecret, h.GetForRuntime))
	return r
}

// The permissions the legacy `ProjectAPI` methods declare that its `AdminAPI`
// ones do not (legacy/plugins/secrets/api/v2/{secrets,secret,hide}.py). The
// three the two families share — create, edit, delete — are declared once in
// admin.go and reused here; the values are the same strings in both modes.
const (
	permSecretList     = "configuration.secrets.secret.list"
	permSecretUnsecret = "configuration.secrets.secret.unsecret"
	permSecretHide     = "configuration.secrets.secret.hide"
)

// projectGate wraps a project-mode handler in the central permission check,
// resolved against the `{projectID}` in the path in `default` mode.
//
// It is applied here rather than in `router.go`, because this package is
// mounted as a sub-router and chi carries no per-route gate across a mount.
//
// Fail-closed by construction — RequireResolvedPermissionsForProject answers
// 403 when the resolver is nil, so a Handler built without one (the
// programmatic constructors in applications/ and conversations/, which never
// serve HTTP) exposes nothing.
func (h *Handler) projectGate(permission string, next http.HandlerFunc) http.HandlerFunc {
	gated := apimw.RequireResolvedPermissionsForProject(
		h.permissionResolver,
		auth.PermissionModeDefault,
		func(r *http.Request) (string, bool) {
			projectID := chi.URLParam(r, "projectID")
			return projectID, projectID != ""
		},
		permission,
	)(next)
	return gated.ServeHTTP
}

// ─── response models ─────────────────────────────────────────────────────────

// SecretListItem mirrors the Python SecretList pydantic model returned by
// the legacy secrets plugin for list responses.
type SecretListItem struct {
	Name       string `json:"name"`
	SecretName string `json:"secret_name"` // {{secret.<name>}}
	IsDefault  bool   `json:"is_default"`
	// AllowedHosts is the list of hosts the secret may be sent to (issue
	// 4105); empty when the secret has no list.
	AllowedHosts []string `json:"allowed_hosts"`
}

// SecretDetail mirrors the Python SecretDetail pydantic model.
type SecretDetail struct {
	Name       string `json:"name"`
	SecretName string `json:"secret_name"`
	IsDefault  bool   `json:"is_default"`
	IsHidden   bool   `json:"is_hidden"`
	Value      string `json:"value"`
	// AllowedHosts is the list of hosts the secret may be sent to; empty when
	// the secret has none.
	AllowedHosts []string `json:"allowed_hosts"`
}

// ─── vault data layout ────────────────────────────────────────────────────────

// vaultData (vault_data.go) is the JSON stored, after Fernet encryption, in
// centry.secrets_data.

func dbKey(projectID string) string {
	return fmt.Sprintf("project-%s", projectID)
}

// ─── handler methods ──────────────────────────────────────────────────────────

// List returns the names of all (non-hidden) secrets for a project.
// Response format: JSON array of SecretListItem (same as Python plugin).
//
// A project with no vault is an empty list: it simply has no secrets, and
// 500ing would make every new project look broken.  A vault that EXISTS and
// will not open is a 500 — it used to be an empty list too, which showed the
// page "no secrets" for a project whose secrets were all still there, and
// invited the create that would then have replaced them.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	policy, policyOK := h.readDefaultSecretPolicy(w, r)
	if !policyOK {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	vault, err := h.readVaultCtx(r.Context(), projectID)
	if errors.Is(err, ErrVaultAbsent) {
		writeJSON(w, http.StatusOK, []SecretListItem{})
		return
	}
	if err != nil {
		vaultUnreadable(w, r, err)
		return
	}
	visible := policy.visibleNames(vault, r)
	items := make([]SecretListItem, 0, len(visible))
	for _, name := range visible {
		items = append(items, SecretListItem{
			Name:       name,
			IsDefault:  policy.isDefault(name),
			SecretName: fmt.Sprintf("{{secret.%s}}", name),

			AllowedHosts: vault.hostsOf(name),
		})
	}
	writeJSON(w, http.StatusOK, items)
}

// secretNameTaken reports whether a project vault already holds `name`, in
// either map.
//
// Both maps matter. `{{secret.<name>}}` resolves one namespace, so a name that
// is present in `secrets` and in `hidden_secrets` at the same time is an
// ambiguous vault: Get returns the visible value and hides the other, and
// Delete then removes both.
func secretNameTaken(vault vaultData, name string) bool {
	if _, visible := vault.Secrets[name]; visible {
		return true
	}
	_, hidden := vault.HiddenSecrets[name]
	return hidden
}

// maxSecretNameLength is the bound the vault WRITER applies
// (infra/centrysecrets/mutate.go validSecretName). The API must agree with it,
// or the API accepts a name the writer refuses.
const maxSecretNameLength = 128

// invalidSecretNameMessage is the refusal the administration-mode routes give
// for the same name (admin.go). One rule, one message.
const invalidSecretNameMessage = "secret name must contain only letters, digits and underscores"

// acceptableSecretName reports whether `{{secret.<name>}}` can resolve to this
// name, and whether the vault writer accepts it.
func acceptableSecretName(name string) bool {
	return len(name) <= maxSecretNameLength && validSecretName.MatchString(name)
}

// Create adds a new secret.  Body: {"name": "...", "value": "..."}.
// Response: SecretListItem (201).
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	policy, policyOK := h.readDefaultSecretPolicy(w, r)
	if !policyOK {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	var body struct {
		Name         string   `json:"name"`
		Value        string   `json:"value"`
		AllowedHosts []string `json:"allowed_hosts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" {
		apierr.WriteStatus(w, http.StatusBadRequest, "name is required")
		return
	}
	hosts, hostsOK := normalizeHostsBody(w, body.AllowedHosts)
	if !hostsOK || refuseReservedHosts(w, body.Name, hosts) {
		return
	}
	audit := newHostsAudit(r)
	// A name outside this class can be STORED and can never be RESOLVED. The
	// 201 below hands the user `{{secret.<name>}}` as if it could be. The
	// expander matches [A-Za-z0-9_]+ (infra/storage/expansion_unsecreter.go).
	// It leaves a name it does not match as the literal placeholder. The
	// toolkit then sends `{{secret.openai-api-key}}` to the provider as the
	// API key. The administration-mode routes already refuse the same name
	// (admin.go AdminCreate).
	if !acceptableSecretName(body.Name) {
		apierr.WriteStatus(w, http.StatusBadRequest, invalidSecretNameMessage)
		return
	}

	// An absent vault is initialised here; an UNREADABLE one is refused.  The
	// fallback this replaced wrote a fresh empty vault on any read failure, so
	// one create against a vault that would not decrypt replaced every secret
	// in it and answered 201.
	err := h.mutateVaultCtx(withTxHook(r.Context(), audit.hook), projectID, true, func(vault *vaultData) (bool, error) {
		if policy.refuse(w, r, *vault, body.Name) {
			return false, errMutationRefused
		}
		// The hidden map is checked too. A name that lives in hidden_secrets is
		// taken: writing it into `secrets` as well puts one name in both maps,
		// and Get then returns the visible value and shadows the hidden one.
		if secretNameTaken(*vault, body.Name) {
			apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("Secret %q already exists", body.Name))
			return false, errMutationRefused
		}
		vault.Secrets[body.Name] = body.Value
		vault.setHosts(body.Name, hosts)
		audit.record(body.Name, nil, hosts)
		return true, nil
	})
	switch {
	case errors.Is(err, errMutationRefused):
		return
	case isVaultSaveFailure(err):
		vaultSaveFailed(w, r, err, "failed to save the secret")
		return
	case err != nil:
		vaultUnreadable(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, SecretListItem{
		Name:       body.Name,
		IsDefault:  policy.isDefault(body.Name),
		SecretName: fmt.Sprintf("{{secret.%s}}", body.Name),

		AllowedHosts: append([]string{}, hosts...),
	})
}

// Get returns a single secret including its plaintext value.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	h.get(w, r, false)
}

// GetForRuntime is the route the SDK clients call (/secret/{projectID}/{name}).
// The value goes to code that sends it where it chooses, so a secret with a
// list of allowed hosts is refused there. The person's own "show value" (Get)
// still returns it.
func (h *Handler) GetForRuntime(w http.ResponseWriter, r *http.Request) {
	h.get(w, r, true)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request, runtime bool) {
	policy, policyOK := h.readDefaultSecretPolicy(w, r)
	if !policyOK {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	name := chi.URLParam(r, "name")

	vault, err := h.readVaultCtx(r.Context(), projectID)
	if errors.Is(err, ErrVaultAbsent) {
		apierr.WriteStatus(w, http.StatusNotFound, "secret not found")
		return
	}
	if err != nil {
		vaultUnreadable(w, r, err)
		return
	}

	if policy.refuse(w, r, vault, name) {
		return
	}
	if policy.suppressed(vault, r) {
		writeJSON(w, http.StatusOK, SecretDetail{Name: name, SecretName: fmt.Sprintf("{{secret.%s}}", name)})
		return
	}
	if runtime && len(vault.hostsOf(name)) > 0 {
		refusal := &secrethosts.Refusal{Secret: name, Kind: secrethosts.KindNoDestination}
		secrethosts.LogRefusal(r.Context(), "secrets runtime route", refusal)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": refusal.Error(), "code": string(refusal.Code())})
		return
	}
	if val, ok := vault.Secrets[name]; ok {
		writeJSON(w, http.StatusOK, SecretDetail{
			Name:       name,
			IsDefault:  policy.isDefault(name),
			SecretName: fmt.Sprintf("{{secret.%s}}", name),
			Value:      val,

			AllowedHosts: vault.hostsOf(name),
		})
		return
	}
	if val, ok := vault.HiddenSecrets[name]; ok {
		writeJSON(w, http.StatusOK, SecretDetail{
			Name:       name,
			IsDefault:  policy.isDefault(name),
			SecretName: fmt.Sprintf("{{secret.%s}}", name),
			Value:      val,
			IsHidden:   true,

			AllowedHosts: vault.hostsOf(name),
		})
		return
	}
	apierr.WriteStatus(w, http.StatusNotFound, "secret not found")
}

// Update renames and/or changes the value of an existing secret.
// Body: {"name": "<new_name>", "value": "<new_value>"}.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	policy, policyOK := h.readDefaultSecretPolicy(w, r)
	if !policyOK {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	oldName := chi.URLParam(r, "name")

	// value and allowed_hosts are optional: a field that is absent keeps what
	// the secret holds (an explicit empty value stays an empty value; an empty
	// list removes the list).
	var body struct {
		Name         string    `json:"name"`
		Value        *string   `json:"value"`
		AllowedHosts *[]string `json:"allowed_hosts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Name == "" {
		body.Name = oldName
	}
	var newHosts *[]string
	if body.AllowedHosts != nil {
		normalized, hostsOK := normalizeHostsBody(w, *body.AllowedHosts)
		if !hostsOK {
			return
		}
		newHosts = &normalized
	}
	audit := newHostsAudit(r)
	// Validate ONLY a name that changes. A vault written before this rule can
	// hold a name outside the class, and the SDK route reads such a secret by
	// its exact name. A value-only edit of that secret must keep working, so
	// the check covers a rename and a create, never an unchanged name.
	if body.Name != oldName && !acceptableSecretName(body.Name) {
		apierr.WriteStatus(w, http.StatusBadRequest, invalidSecretNameMessage)
		return
	}

	var resultHosts []string
	err := h.mutateVaultCtx(withTxHook(r.Context(), audit.hook), projectID, false, func(vault *vaultData) (bool, error) {
		if policy.refuse(w, r, *vault, oldName, body.Name) {
			return false, errMutationRefused
		}
		if _, ok := vault.Secrets[oldName]; !ok {
			apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("secret %q not found", oldName))
			return false, errMutationRefused
		}
		// A rename onto an occupied name would silently destroy that entry.
		// The vault is one encrypted blob with no history, so the overwritten
		// value is unrecoverable. The administration-mode sibling AdminUpdate
		// has always refused this; the project-mode route did not, and
		// answered 200.
		if body.Name != oldName && secretNameTaken(*vault, body.Name) {
			apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("Secret %q already exists", body.Name))
			return false, errMutationRefused
		}
		// rename, not delete+set: a rename that leaves the value as it was
		// keeps its stored JSON type (an integer model id, a boolean).
		before := vault.hostsOf(oldName)
		value := vault.Secrets[oldName]
		if body.Value != nil {
			value = *body.Value
		}
		if refuseReservedHosts(w, body.Name, firstNonEmpty(newHosts, before)) {
			return false, errMutationRefused
		}
		vault.rename(oldName, body.Name, value)
		if newHosts != nil {
			vault.setHosts(body.Name, *newHosts)
		}
		resultHosts = vault.hostsOf(body.Name)
		audit.record(body.Name, before, resultHosts)
		return true, nil
	})
	switch {
	case errors.Is(err, errMutationRefused):
		return
	case errors.Is(err, ErrVaultAbsent):
		apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("secret %q not found", oldName))
		return
	case isVaultSaveFailure(err):
		vaultSaveFailed(w, r, err, "failed to save the secret")
		return
	case err != nil:
		vaultUnreadable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, SecretListItem{
		Name:       body.Name,
		IsDefault:  policy.isDefault(body.Name),
		SecretName: fmt.Sprintf("{{secret.%s}}", body.Name),

		AllowedHosts: append([]string{}, resultHosts...),
	})
}

// Delete removes a secret by name (from either secrets or hidden_secrets).
// Deleting from a project that has no vault is a no-op success, as in the
// legacy runtime.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	policy, policyOK := h.readDefaultSecretPolicy(w, r)
	if !policyOK {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	name := chi.URLParam(r, "name")
	audit := newHostsAudit(r)

	err := h.mutateVaultCtx(withTxHook(r.Context(), audit.hook), projectID, false, func(vault *vaultData) (bool, error) {
		if policy.refuse(w, r, *vault, name) {
			return false, errMutationRefused
		}
		audit.record(name, vault.hostsOf(name), nil)
		delete(vault.Secrets, name)
		delete(vault.HiddenSecrets, name)
		vault.forget(name)
		return true, nil
	})
	switch {
	case errors.Is(err, errMutationRefused):
		return
	case errors.Is(err, ErrVaultAbsent):
		w.WriteHeader(http.StatusNoContent)
		return
	case isVaultSaveFailure(err):
		// The write error was swallowed here, so a delete that did not persist
		// still answered 204 and the page removed the row it had just re-listed.
		vaultSaveFailed(w, r, err, "failed to delete the secret")
		return
	case err != nil:
		vaultUnreadable(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Hide moves a secret from secrets → hidden_secrets.
//
// It applies the default-secret policy as every other project route does, and
// as the legacy hide does (secrets/api/v2/hide.py: 400 "Default secrets API
// disabled"). Without it a project editor could move a platform-provisioned
// default secret into hidden_secrets with no X-SECRET, where List no longer
// shows it and LookupProjectSecret (regular secrets only) stops finding it.
func (h *Handler) Hide(w http.ResponseWriter, r *http.Request) {
	policy, policyOK := h.readDefaultSecretPolicy(w, r)
	if !policyOK {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	name := chi.URLParam(r, "name")

	err := h.mutateVaultCtx(r.Context(), projectID, false, func(vault *vaultData) (bool, error) {
		if policy.refuse(w, r, *vault, name) {
			return false, errMutationRefused
		}
		if !vault.moveToHidden(name) {
			apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("secret %q not found", name))
			return false, errMutationRefused
		}
		return true, nil
	})
	switch {
	case errors.Is(err, errMutationRefused):
		return
	case errors.Is(err, ErrVaultAbsent):
		apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("secret %q not found", name))
		return
	case isVaultSaveFailure(err):
		vaultSaveFailed(w, r, err, "failed to hide the secret")
		return
	case err != nil:
		vaultUnreadable(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Project secret was moved to hidden secrets"})
}

// ─── vault read / write ───────────────────────────────────────────────────────
//
// One vault is one `centry.secrets_key` row plus the `centry.secrets_data` row
// with the same id.  The three functions below are keyed by that id and know
// nothing else about the vault, so the project store (`project-<id>`) and the
// global store (`admin`, admin.go) go through the SAME code.  They used to be
// two implementations with two different error contracts, and only the global
// one distinguished "there is nothing here" from "I could not open this".
//
// The distinction is the whole point.  A read failure has two causes that look
// identical to a caller comparing against nil:
//
//   - the rows do not exist — a project that has never had a secret, where a
//     write must create them; and
//   - the rows exist and would not open — the wrong SECRETS_MASTER_KEY, a key
//     row in an unexpected format, a data row that is not a Fernet token, a
//     vault body that is not `{"secrets":{…},"hidden_secrets":{…}}`.
//
// Collapsing the two is a silent data loss: the project path's old
// readOrInitVault answered ANY read failure by writing a fresh empty vault, so
// a single POST against an unreadable-but-present vault replaced every secret
// in it and reported 201.  ErrVaultAbsent is returned for the first cause only,
// and only a caller that has checked for it may write.

// ErrVaultAbsent means the vault's rows do not exist yet — the only condition
// under which a write is allowed to create them.  Any OTHER read failure means
// rows exist that could not be opened, and must never be overwritten.
var ErrVaultAbsent = errors.New("secrets: vault has not been initialised")

// errVaultWrite marks a failure AFTER the vault was opened and mutated: the
// re-encryption, the row write or the commit.  Routes answer it as "failed to
// save" rather than as "unreadable", exactly as they did when the read and the
// write were two separate calls.
var errVaultWrite = errors.New("secrets: vault write failed")

// errMutationRefused is returned by a mutation callback that has already
// written the HTTP answer itself.  It rolls the transaction back and tells the
// route that the response is done.
var errMutationRefused = errors.New("secrets: mutation refused")

// errVaultTx marks a failure of the write's own machinery BEFORE the vault was
// read: beginning the transaction, minting or wrapping a new vault key, or
// inserting the key row. None of them says anything about the vault's
// contents — a pool that is exhausted or a database that is briefly away
// fails here — so a route answers it as "failed to save", never as "the vault
// is unreadable", and the log names it apart.
var errVaultTx = errors.New("secrets: vault write could not start")

// isVaultSaveFailure reports whether a mutateVaultByID error is a failed save
// (errVaultWrite, errVaultTx) rather than a vault that would not open.
func isVaultSaveFailure(err error) bool {
	return errors.Is(err, errVaultWrite) || errors.Is(err, errVaultTx)
}

// The classes of an unreadable vault. openVaultContents and openVault wrap
// each failure in one, so the log line for a 500 says WHICH part of the vault
// would not open without carrying any of its content.
var (
	errVaultRows        = errors.New("secrets: vault rows could not be read")
	errVaultHalfWritten = errors.New("secrets: vault has a key row but no data row")
	errVaultKey         = errors.New("secrets: vault key would not decrypt")
	errVaultCiphertext  = errors.New("secrets: vault data would not decrypt")
	errVaultDecode      = errors.New("secrets: vault data is not the expected JSON")
)

// vaultErrorClass names the class of a vault read failure for a log line.
func vaultErrorClass(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, ErrVaultAbsent):
		return "absent"
	case errors.Is(err, errVaultWrite):
		return "write"
	case errors.Is(err, errVaultTx):
		return "tx"
	case errors.Is(err, errVaultRows):
		return "rows"
	case errors.Is(err, errVaultHalfWritten):
		return "half_written"
	case errors.Is(err, errVaultKey):
		return "key"
	case errors.Is(err, errVaultCiphertext):
		return "ciphertext"
	case errors.Is(err, errVaultDecode):
		return "decode"
	default:
		return "other"
	}
}

// vaultQuerier is what the id-keyed primitives run their statements on: the
// pool for a plain read, and a transaction for a locked read-modify-write.
// Both *pgxpool.Pool and pgx.Tx satisfy it.
type vaultQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// newFernetKey returns 32 fresh random bytes — the raw form; `encryptKey`
// renders them in centry's on-disk representation.
func newFernetKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate fernet key: %w", err)
	}
	return key, nil
}

// openVault reads one vault's two rows on `q` and decrypts them, returning the
// vault and the project's Fernet key (the key the data row is sealed with, and
// the one a write back must use).
//
// With `lock` set, the rows are selected FOR UPDATE OF k, d — the SAME lock,
// in the SAME statement, that infra/db/repos.lockCurrentSecretVault takes on
// these rows — so a caller inside a transaction holds them until it commits,
// and every other writer through either path waits rather than reads stale
// bytes (#858).  Identical SQL matters beyond the lock itself: two statements
// that lock the same two rows in a different order can deadlock, and the
// planner orders the locks from the statement.
//
// It returns ErrVaultAbsent ONLY when neither row exists.  Every other failure —
// a key row beside no data row, a decrypt failure, a body that is not the
// expected shape — is returned as itself, so no caller can mistake "I could
// not open this" for "there is nothing here" and write over it.  pgx.ErrNoRows
// is never returned unwrapped, so a transport failure during the lookup cannot
// be read as an absent vault either.
func (h *Handler) openVaultContents(ctx context.Context, q vaultQuerier, vaultID string, lock bool) ([]byte, []byte, error) {
	query := `SELECT k.data, k.key_id, d.data
FROM centry.secrets_key AS k
JOIN centry.secrets_data AS d ON d.id = k.id
WHERE k.id = $1`
	keyOnly := `SELECT data FROM centry.secrets_key WHERE id = $1`
	if lock {
		query += `
FOR UPDATE OF k, d`
		keyOnly += ` FOR UPDATE`
	}
	var keyBytes, dataBytes []byte
	var keyID *string
	err := q.QueryRow(ctx, query, vaultID).Scan(&keyBytes, &keyID, &dataBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		// No joined row: either the vault is absent, or it is half there.  A
		// key with no data is a half-initialised vault, not an absent one.
		// Treating it as absent would let the next write mint a SECOND key over
		// the first, orphaning whatever data row arrives later.
		var orphanKey []byte
		switch err := q.QueryRow(ctx, keyOnly, vaultID).Scan(&orphanKey); {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, nil, ErrVaultAbsent
		case err != nil:
			return nil, nil, fmt.Errorf("%w: read %s secrets_key: %w", errVaultRows, vaultID, err)
		default:
			return nil, nil, fmt.Errorf("%w: vault %s has a key row but no data row", errVaultHalfWritten, vaultID)
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: read %s vault rows: %w", errVaultRows, vaultID, err)
	}

	fernetKey, err := h.decryptKey(keyBytes, keyID)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: decrypt %s vault key: %w", errVaultKey, vaultID, err)
	}
	plaintext, err := fernetDecrypt(fernetKey, dataBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: decrypt %s vault data: %w", errVaultCiphertext, vaultID, err)
	}
	return plaintext, fernetKey, nil
}

func (h *Handler) openVault(ctx context.Context, q vaultQuerier, vaultID string, lock bool) (vaultData, []byte, error) {
	plaintext, fernetKey, err := h.openVaultContents(ctx, q, vaultID, lock)
	if err != nil {
		return vaultData{}, nil, err
	}
	var v vaultData
	if err := json.Unmarshal(plaintext, &v); err != nil {
		return vaultData{}, nil, fmt.Errorf("%w: unmarshal %s vault data: %w", errVaultDecode, vaultID, err)
	}
	if v.Secrets == nil {
		v.Secrets = map[string]string{}
	}
	if v.HiddenSecrets == nil {
		v.HiddenSecrets = map[string]string{}
	}
	return v, fernetKey, nil
}

// readVaultByID reads and decrypts one vault, unlocked.  It is the read for a
// caller that will NOT write: a read that feeds a write goes through
// mutateVaultByID, where it runs under the row lock.
func (h *Handler) readVaultByID(ctx context.Context, vaultID string) (vaultData, error) {
	v, _, err := h.openVault(ctx, h.pool, vaultID, false)
	return v, err
}

// mutateVaultByID is the ONE read-modify-write of a vault: it opens the vault,
// hands it to `mutate`, and writes it back — all inside one transaction that
// holds `SELECT … FOR UPDATE OF k, d` on the vault's rows from the read to the
// commit.
//
// WHY A LOCK, AND WHY THIS ONE.  A vault is one encrypted blob.  Every write
// re-encrypts the WHOLE of it, so two writers that read the same version and
// write back their own edit do not merge: the second write replaces the first,
// and every secret only the first writer added is gone, silently, with 2xx
// answers to both.  The read and the write used to be two pool calls with
// nothing held between them, while infra/db/repos.CurrentSecretVaultRepository
// mutated the SAME rows under a row lock — so a Settings edit racing a
// credential save, or two Playwright workers creating secrets in one project,
// lost writes (#858).  Taking the repository's own lock here makes the two
// paths one queue.
//
// A VAULT THAT DOES NOT EXIST YET is the other half of the race.  Nothing can
// be locked before the rows exist, so with `init` the key row is inserted
// FIRST — `ON CONFLICT DO NOTHING RETURNING id` — and the answer says who
// minted it.  Two concurrent first writers both reach that INSERT; PostgreSQL
// makes the second wait for the first to commit, then reports no row to it,
// and its locked read then sees the first writer's committed vault.  Whatever
// key survives the insert is the key the data is sealed with, so no data row
// is ever written under a key that was not stored.  The insert never replaces
// an existing key row: an upsert would orphan the data row encrypted under the
// old key.
//
// Without `init`, an absent vault is ErrVaultAbsent and nothing is written —
// the contract every update-style route and the provisioning-time writers
// rely on, unchanged.  An UNREADABLE vault fails in either mode and its rows
// are left exactly as they are.
//
// `mutate` sees a vault whose two maps are never nil.  It reports whether the
// vault must be written back; a vault this call CREATED is written regardless,
// because a key row with no data row is the half state every reader refuses.
// Any error it returns rolls the transaction back and is returned as itself;
// errMutationRefused is the one a route uses after answering the request
// inside the callback.
func (h *Handler) mutateVaultByID(
	ctx context.Context,
	vaultID string,
	init bool,
	mutate func(v *vaultData) (write bool, err error),
) error {
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return fmt.Errorf("%w: begin %s vault write: %w", errVaultTx, vaultID, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	written, err := h.mutateVaultIn(ctx, tx, vaultID, init, mutate)
	if err != nil || !written {
		return err
	}
	// A hook of the request (the audit event of a list change) runs in the
	// same transaction: when it fails the write does not commit.
	if hook := txHookFrom(ctx); hook != nil {
		if err := hook(ctx, tx); err != nil {
			return fmt.Errorf("%w: audit %s vault write: %w", errVaultWrite, vaultID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit %s vault: %w", errVaultWrite, vaultID, err)
	}
	h.announceVaultChange(ctx, vaultID)
	return nil
}

// mutateVaultIn is mutateVaultByID in a READ COMMITTED transaction the caller
// owns. It reports whether it wrote the vault, and neither commits nor
// announces.
func (h *Handler) mutateVaultIn(
	ctx context.Context,
	tx pgx.Tx,
	vaultID string,
	init bool,
	mutate func(v *vaultData) (write bool, err error),
) (bool, error) {
	var (
		v         vaultData
		fernetKey []byte
		created   bool
		err       error
	)
	if init {
		fernetKey, created, err = h.claimVaultKey(ctx, tx, vaultID)
		if err != nil {
			return false, err
		}
	}
	if created {
		// The key row is this transaction's own uncommitted insert: no other
		// writer can lock it, insert beside it or see it until the commit, so
		// it is already held as firmly as FOR UPDATE would hold it.
		v = vaultData{Secrets: map[string]string{}, HiddenSecrets: map[string]string{}}
	} else {
		v, fernetKey, err = h.openVault(ctx, tx, vaultID, true)
		if err != nil {
			return false, err
		}
	}

	write, err := mutate(&v)
	if err != nil {
		return false, err
	}
	if !write && !created {
		return false, nil
	}
	return true, h.writeVaultRow(ctx, tx, vaultID, fernetKey, v)
}

// claimVaultKey inserts a freshly minted key row for `vaultID` if the vault has
// none, and reports whether THIS call inserted it.  The key is returned only
// on the created answer; otherwise the locked read that follows opens the
// vault under the key that is stored.
func (h *Handler) claimVaultKey(ctx context.Context, tx vaultQuerier, vaultID string) ([]byte, bool, error) {
	minted, err := newFernetKey()
	if err != nil {
		return nil, false, fmt.Errorf("%w: mint %s vault key: %w", errVaultTx, vaultID, err)
	}
	encoded, err := h.encryptKey(minted)
	if err != nil {
		return nil, false, fmt.Errorf("%w: encrypt %s vault key: %w", errVaultTx, vaultID, err)
	}
	var insertedID string
	err = tx.QueryRow(ctx,
		`INSERT INTO centry.secrets_key (id, data, key_id) VALUES ($1, $2, $3)
		 ON CONFLICT (id) DO NOTHING
		 RETURNING id`,
		vaultID, encoded, h.wrappingKeyID(),
	).Scan(&insertedID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// A key row exists (committed by somebody else, possibly just now).
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("%w: write %s secrets_key: %w", errVaultTx, vaultID, err)
	}
	return minted, true, nil
}

// writeVaultRow encrypts one vault under `fernetKey` and upserts its data row
// on `tx`.  Only mutateVaultByID calls it, with the key openVault or
// claimVaultKey returned inside the same transaction.
//
// The key row is stored in centry's on-disk form (the 44-byte base64 ENCODING
// of the 32 key bytes) via `encryptKey`, not as the raw bytes — see that
// function for why (#196/#197).
func (h *Handler) writeVaultRow(ctx context.Context, tx vaultQuerier, vaultID string, fernetKey []byte, v vaultData) error {
	plaintext, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("%w: marshal %s vault data: %w", errVaultWrite, vaultID, err)
	}
	ciphertext, err := fernetEncrypt(fernetKey, plaintext)
	if err != nil {
		return fmt.Errorf("%w: encrypt %s vault data: %w", errVaultWrite, vaultID, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO centry.secrets_data (id, data) VALUES ($1, $2)
		 ON CONFLICT (id) DO UPDATE SET data = excluded.data`,
		vaultID, ciphertext,
	); err != nil {
		return fmt.Errorf("%w: write %s secrets_data: %w", errVaultWrite, vaultID, err)
	}
	return nil
}

// writeVaultByID REPLACES one vault with `v`, creating it when absent.  It is
// a seed for tests and a whole-vault rewrite for nothing else: every product
// write edits the vault it read under the lock, through mutateVaultByID.
func (h *Handler) writeVaultByID(ctx context.Context, vaultID string, v vaultData) error {
	return h.mutateVaultByID(ctx, vaultID, true, func(current *vaultData) (bool, error) {
		*current = v
		return true, nil
	})
}

// ─── the project vault ────────────────────────────────────────────────────────

// readVaultCtx reads project `projectID`'s vault.  ErrVaultAbsent means the
// project has no vault yet; any other error means one exists and would not open.
func (h *Handler) readVaultCtx(ctx context.Context, projectID string) (vaultData, error) {
	return h.readVaultByID(ctx, dbKey(projectID))
}

// mutateVaultCtx is mutateVaultByID for project `projectID`'s vault.  With
// `init`, a project that has no vault gets an empty one to write; it does NOT
// fall back for an unreadable vault.
func (h *Handler) mutateVaultCtx(
	ctx context.Context,
	projectID string,
	init bool,
	mutate func(v *vaultData) (bool, error),
) error {
	return h.mutateVaultByID(ctx, dbKey(projectID), init, mutate)
}

// writeVaultCtx replaces project `projectID`'s vault wholesale — a test seed,
// see writeVaultByID.
func (h *Handler) writeVaultCtx(ctx context.Context, projectID string, v vaultData) error {
	return h.writeVaultByID(ctx, dbKey(projectID), v)
}

// logVaultFailure logs the cause of a vault 500 with its class (see
// vaultErrorClass). The cause is logged and never returned: a 500 with nothing
// in the log is what kept F1 (an integer default-model id the decoder refused)
// invisible until a regression run hit it. The error text carries vault ids
// and driver messages, never vault content.
func logVaultFailure(r *http.Request, message, vaultID string, err error) {
	slog.ErrorContext(r.Context(), message,
		"class", vaultErrorClass(err),
		"vault_id", vaultID,
		"error", err,
	)
}

// projectVaultID names the project vault a route works on, for a log line.
func projectVaultID(r *http.Request) string {
	return dbKey(chi.URLParam(r, "projectID"))
}

// vaultSaveFailed answers a project write that failed to save — after the
// vault was opened (errVaultWrite), or before it could be (errVaultTx).
func vaultSaveFailed(w http.ResponseWriter, r *http.Request, err error, message string) {
	logVaultFailure(r, "project vault write failed", projectVaultID(r), err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": message})
}

// vaultUnreadable answers the one failure every project route shares: the vault
// exists and could not be opened.  It is a 500 and not an empty result, because
// an empty result is what invites the write that destroys it.
func vaultUnreadable(w http.ResponseWriter, r *http.Request, err error) {
	logVaultFailure(r, "project vault is unreadable", projectVaultID(r), err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{
		"error": "project vault is unreadable",
	})
}

// adminVaultSaveFailed and adminVaultUnreadable are the administration-mode
// answers: the same logging, in the `{"message": …}` shape admin_ui reads.
func adminVaultSaveFailed(w http.ResponseWriter, r *http.Request, err error, message string) {
	logVaultFailure(r, "global vault write failed", adminVaultKey, err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"message": message})
}

func adminVaultUnreadable(w http.ResponseWriter, r *http.Request, err error) {
	logVaultFailure(r, "global vault is unreadable", adminVaultKey, err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "global vault is unreadable"})
}

// encryptKey renders a raw 32-byte Fernet key in the ON-DISK representation
// centry writes, then wraps it with the master key (if set).
//
// centry's database secret engine stores `cryptography.fernet.Fernet.
// generate_key()` output — the 44-byte URL-safe base64 ENCODING of the 32 key
// bytes — not the raw bytes (legacy/…/secret_engines/database.py `_write_key`).
// This handler used to persist the raw 32 bytes, which no other reader in this
// repository can open: `centrysecrets.decodeFernetKey` (the reader behind the
// current chat-config and Configurations vault paths) requires exactly 44
// base64 bytes and rejects a 32-byte row outright. A project whose vault this
// handler created was therefore unreadable by the current generation, and a
// project whose vault centry created was unwritable by this handler
// (`fernetEncrypt` would slice a 28-byte AES key out of the 44 and fail).
// Found while making the chat-config route reachable (#194).
func (h *Handler) encryptKey(raw []byte) ([]byte, error) {
	// A malformed master key stops the write here (#412). Returning the
	// unwrapped encoding instead is what made the defect silent: the vault was
	// minted in the clear and every later read of it succeeded.
	if h.masterKeyErr != nil {
		return nil, h.masterKeyErr
	}
	encoded := []byte(base64.URLEncoding.EncodeToString(raw))
	if h.masterKey == nil {
		return encoded, nil
	}
	return fernetEncrypt(h.masterKey, encoded)
}

// wrappingKeyID is the key_id a new key row records: the ring's active kid,
// or NULL for an unwrapped row (no ring, the development opt-out). A handler
// built with a bare masterKey (tests) wraps under the legacy kid.
func (h *Handler) wrappingKeyID() *string {
	if h.masterKey == nil {
		return nil
	}
	kid := vaultkey.LegacyKeyID
	if h.ring != nil {
		kid = h.ring.Active()
	}
	return &kid
}

// unwrapKeyFor returns the raw master key that wrapped a row with keyID.
func (h *Handler) unwrapKeyFor(keyID *string) ([]byte, bool, error) {
	if h.ring != nil {
		raw, err := h.ring.Raw(vaultkey.RowKeyID(keyID))
		return raw, true, err
	}
	if h.masterKey == nil {
		return nil, false, nil
	}
	if kid := vaultkey.RowKeyID(keyID); kid != vaultkey.LegacyKeyID {
		return nil, false, &vaultkey.UnknownKeyIDError{KeyID: kid}
	}
	return append([]byte(nil), h.masterKey...), true, nil
}

// decryptKey unwraps the stored key bytes back to a 32-byte Fernet key with
// the ring key the row's key_id names (NULL: legacy). It accepts BOTH
// representations: centry's 44-byte base64 encoding (what encryptKey now
// writes) and the raw 32 bytes earlier builds of this handler wrote, so an
// existing database keeps opening.
func (h *Handler) decryptKey(stored []byte, keyID *string) ([]byte, error) {
	// A malformed master key stops the read too (#412). A wrapped key row would
	// otherwise be read as an unwrapped one, which fails later and further away.
	if h.masterKeyErr != nil {
		return nil, h.masterKeyErr
	}
	masterKey, wrapped, err := h.unwrapKeyFor(keyID)
	if err != nil {
		// A *vaultkey.UnknownKeyIDError naming the kid, kept typed for the
		// caller and the log.
		return nil, err
	}
	if wrapped {
		unwrapped, err := fernetDecrypt(masterKey, stored)
		clear(masterKey)
		if err != nil {
			return nil, err
		}
		stored = unwrapped
	}
	if len(stored) == 32 {
		return stored, nil
	}
	return fernetDecodeKey(string(stored))
}

// ─── Fernet implementation ────────────────────────────────────────────────────
//
// Fernet spec: https://github.com/fernet/spec/blob/master/Spec.md
//
// Token = base64url( Version[1] | Timestamp[8] | IV[16] |
//                    Ciphertext[16*ceil(n/16)] | HMAC[32] )
//
// Key layout: first 16 bytes = HMAC-SHA256 signing key
//             last  16 bytes = AES-128-CBC encryption key

// fernetDecodeKey base64url-decodes a Fernet key string into 32 bytes.
func fernetDecodeKey(key string) ([]byte, error) {
	b, err := base64.URLEncoding.DecodeString(key)
	if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("fernet key must be 32 bytes, got %d", len(b))
	}
	return b, nil
}

// fernetEncrypt encrypts plaintext using a raw 32-byte Fernet key.
// The returned value is the base64url-encoded Fernet token as bytes.
func fernetEncrypt(key, plaintext []byte) ([]byte, error) {
	signingKey := key[:16]
	encKey := key[16:]

	// PKCS7-pad plaintext to a multiple of 16.
	padded, err := pkcs7Pad(plaintext, aes.BlockSize)
	if err != nil {
		return nil, err
	}

	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

	// Build the token body (before HMAC).
	ts := make([]byte, 8)
	binary.BigEndian.PutUint64(ts, uint64(time.Now().Unix()))

	var body bytes.Buffer
	body.WriteByte(0x80) // version
	body.Write(ts)
	body.Write(iv)
	body.Write(ciphertext)

	mac := hmac.New(sha256.New, signingKey)
	mac.Write(body.Bytes())
	body.Write(mac.Sum(nil))

	token := base64.URLEncoding.EncodeToString(body.Bytes())
	return []byte(token), nil
}

// fernetDecrypt decrypts a Fernet token (base64url bytes) with a raw 32-byte key.
func fernetDecrypt(key, token []byte) ([]byte, error) {
	signingKey := key[:16]
	encKey := key[16:]

	raw, err := base64.URLEncoding.DecodeString(string(token))
	if err != nil {
		return nil, fmt.Errorf("base64 decode: %w", err)
	}
	// Minimum: 1 (ver) + 8 (ts) + 16 (iv) + 16 (≥1 block) + 32 (hmac) = 73
	if len(raw) < 73 {
		return nil, fmt.Errorf("token too short (%d bytes)", len(raw))
	}
	if raw[0] != 0x80 {
		return nil, fmt.Errorf("unsupported fernet version 0x%02x", raw[0])
	}

	// Verify HMAC.
	mac := hmac.New(sha256.New, signingKey)
	mac.Write(raw[:len(raw)-32])
	if !hmac.Equal(mac.Sum(nil), raw[len(raw)-32:]) {
		return nil, fmt.Errorf("fernet HMAC mismatch")
	}

	iv := raw[9:25]
	ciphertext := raw[25 : len(raw)-32]
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ciphertext length not a multiple of block size")
	}

	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	plaintext := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)

	plaintext, err = pkcs7Unpad(plaintext)
	if err != nil {
		return nil, err
	}
	return plaintext, nil
}

// pkcs7Pad pads data to a multiple of blockSize using PKCS#7.
//
// Returns an error rather than padding blindly, for two reasons the previous
// signature could not express:
//
//   - blockSize must be in 1..255. PKCS#7 encodes the pad length in a single
//     byte, so a larger block size cannot be represented and `byte(pad)` would
//     silently truncate — producing padding that pkcs7Unpad rejects, or worse,
//     padding that unpads to the wrong length. The only current caller passes
//     aes.BlockSize, but a future one passing 256 would get silent corruption
//     of a SECRET rather than a loud failure.
//   - len(data)+pad must not overflow int (CodeQL go/allocation-size-overflow,
//     alert 11). Unreachable with today's caller, since data is a secret value
//     bounded long before here — but the guard costs one comparison and removes
//     the need for anyone to re-derive that reasoning.
func pkcs7Pad(data []byte, blockSize int) ([]byte, error) {
	if blockSize <= 0 || blockSize > 255 {
		return nil, fmt.Errorf("pkcs7: block size %d out of range (1..255)", blockSize)
	}
	pad := blockSize - (len(data) % blockSize)
	if len(data) > math.MaxInt-pad {
		return nil, fmt.Errorf("pkcs7: input too large to pad")
	}
	result := make([]byte, len(data)+pad)
	copy(result, data)
	for i := len(data); i < len(result); i++ {
		result[i] = byte(pad)
	}
	return result, nil
}

// pkcs7Unpad removes PKCS#7 padding.
func pkcs7Unpad(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty data")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(data) {
		return nil, fmt.Errorf("invalid PKCS#7 padding byte %d", pad)
	}
	for i := len(data) - pad; i < len(data); i++ {
		if data[i] != byte(pad) {
			return nil, fmt.Errorf("invalid PKCS#7 padding")
		}
	}
	return data[:len(data)-pad], nil
}

// EnsureProjectVault creates an EMPTY vault for a project that has none, and
// does nothing for a project that already has a readable one (#373).
//
// WHY PROVISIONING STILL DOES THIS. Every write route below mints a project's
// Fernet key lazily, so no read is BROKEN by a project that has none: an absent
// vault is now a distinct answer (storage.ErrVaultAbsent) and every reader that
// consults the vault for a DEFAULT — the model catalogue, the chat
// configuration, the index staleness timeout — reads it as "never set" and
// answers normally. It did not used to be. The loader reported absent rows as
// the generic ErrContentUnavailable, the model defaults reader failed the WHOLE
// read on it, and the configurations route turned that into a 500, so a project
// with no vault rows presented to its owner as "the product has no models".
// That is what #373 was.
//
// The step remains because it is what the legacy runtime does — the vault is
// part of a provisioned project, not an artefact of the first write — and
// because it keeps every project's vault minted by the one minter described
// below rather than by whichever route happens to write first.
// internal/application/projectprovisioning calls this as its project_secrets
// step.
//
// WHY IT IS HERE AND NOT IN THE PROVISIONER. This is the only code in the tree
// that mints a vault key, and it decides — from SECRETS_MASTER_KEY — whether
// the stored key is wrapped. A second minter with its own rule would write
// vaults this handler cannot open, and readVaultByID never overwrites an
// unreadable vault, so that project's secrets would 500 for ever with no way
// back. One minter, one rule.
//
// IDEMPOTENT, and deliberately narrow about which failure it acts on. Only
// ErrVaultAbsent — neither row present — permits a write. A vault that exists
// and will not open is reported, never replaced.
//
// The write CREATES and never updates. The ordinary vault write updates the
// data row, and that is correct for it; here it is not. Two callers can both
// read an absent vault, and the second one would then overwrite whatever the
// first one sealed in between with an empty object. The configurations write
// path calls this on the first credential save of a project, so that race
// would discard a provider credential the user had just saved. Under
// mutateVaultByID the two callers are serialised on the key row: the one that
// minted it writes the empty vault, and the other opens the vault that is
// there and leaves it untouched.
func (h *Handler) EnsureProjectVault(ctx context.Context, projectID string) error {
	return h.mutateVaultCtx(ctx, projectID, true, leaveVault)
}

// EnsureProjectVaultTx is EnsureProjectVault in a transaction the caller owns,
// for a caller that already holds one: a second connection from the pool would
// make concurrent callers wait for each other when the pool is empty.
func (h *Handler) EnsureProjectVaultTx(ctx context.Context, tx pgx.Tx, projectID string) error {
	_, err := h.mutateVaultIn(ctx, tx, dbKey(projectID), true, leaveVault)
	return err
}

// leaveVault changes nothing: a vault that exists stays as it is, and one the
// call created is written by mutateVaultIn regardless.
func leaveVault(*vaultData) (bool, error) { return false, nil }

// RemoveProjectVault deletes a project's vault rows.
//
// It is the compensation half of EnsureProjectVault, and the delete half of
// project deprovisioning. Neither centry.secrets_key nor centry.secrets_data
// carries a foreign key to centry.project — the id is the TEXT `project-<id>`
// rather than the integer — so nothing removes these rows for us, and a vault
// left behind would be adopted by the next project that draws the same id.
//
// Removing an absent vault is success, so a re-run and a compensation for a
// step that never ran both converge.
func (h *Handler) RemoveProjectVault(ctx context.Context, projectID string) error {
	vaultID := dbKey(projectID)
	// One transaction: a key row without its data row is the half state
	// readVaultByID reports as a hard error rather than as an absent vault.
	transaction, err := h.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s vault delete: %w", vaultID, err)
	}
	defer func() { _ = transaction.Rollback(context.WithoutCancel(ctx)) }()

	if err := h.RemoveProjectVaultTx(ctx, transaction, projectID); err != nil {
		return err
	}
	if err := transaction.Commit(ctx); err != nil {
		return err
	}
	h.announceVaultChange(ctx, vaultID)
	return nil
}

// RemoveProjectVaultTx is RemoveProjectVault inside a transaction the caller
// owns: it deletes the vault rows through tx and neither commits nor rolls
// back. The project delete uses it to revoke the vault in the transaction that
// removes the project row (#1211), so the credentials die with the row. The two
// statements run in the caller's transaction, which keeps the key and data rows
// together.
func (h *Handler) RemoveProjectVaultTx(ctx context.Context, tx pgx.Tx, projectID string) error {
	vaultID := dbKey(projectID)
	for _, statement := range []string{
		`DELETE FROM centry.secrets_data WHERE id = $1`,
		`DELETE FROM centry.secrets_key WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, vaultID); err != nil {
			return fmt.Errorf("delete %s vault rows: %w", vaultID, err)
		}
	}
	return nil
}

// LookupProjectSecret reads one regular secret from a project vault.
//
// It answers with the package's ONE not-found idiom, the ErrSecretNotFound
// sentinel below (#416). It used to answer with a `found bool` instead, which
// made this package state the same condition two ways: a caller had to know
// which function it held before it could tell "absent" from "failed".
//
// THE SENTINEL WON, for two reasons. It carries a cause, so the three answers
// stay separable through any number of wrapping layers: ErrSecretNotFound (the
// vault opened and holds no such name), ErrVaultAbsent (the project has no
// vault yet), and every other error (a vault that exists and would not open).
// A bool carries none of that, so a caller that wants the third case apart from
// the second must invent its own convention. And every neighbouring vault API
// already uses it — centrysecrets.ErrSecretNotFound and storage.ErrVaultAbsent
// — so one idiom now spans the whole vault path rather than stopping here.
//
// Vault behaviour is unchanged. An absent vault and an unreadable vault were
// errors before and stay errors, so no caller can read a key mismatch as an
// empty result.
func (h *Handler) LookupProjectSecret(
	ctx context.Context,
	projectID string,
	name string,
) (string, error) {
	vaultID := dbKey(projectID)
	if name == "" {
		return "", fmt.Errorf("look up %s secret: the name is empty", vaultID)
	}
	vault, err := h.readVaultCtx(ctx, projectID)
	if err != nil {
		return "", fmt.Errorf("look up %s secret: %w", vaultID, err)
	}
	if stored, ok := vault.Secrets[name]; ok {
		return stored, nil
	}
	return "", fmt.Errorf("look up %s secret: %w: %q", vaultID, ErrSecretNotFound, name)
}

// StoreSecret programmatically stores a secret value without going through HTTP.
func (h *Handler) StoreSecret(ctx context.Context, _ *http.Request, projectID, name, value string) error {
	return h.mutateVaultCtx(ctx, projectID, true, func(vault *vaultData) (bool, error) {
		vault.Secrets[name] = value
		return true, nil
	})
}

// ErrSecretNotFound means the vault opened and holds no secret of that name.
//
// It is this package's ONLY idiom for "not found" (#416). No exported function
// here reports the condition with a `found bool`, so a caller never has to know
// which function it holds before it can read the answer.
//
// It is distinct from ErrVaultAbsent (the project has no vault yet) and from
// every other read failure (a vault that exists and would not open). A caller
// that applies a default value must separate the three: only the first two mean
// "not set", and treating an unreadable vault as "not set" turns a broken vault
// into an accepted default.
var ErrSecretNotFound = errors.New("secrets: secret not found")

// ErrSecretNotString means the vault holds the name with a value that is not
// a string (a numeric model id, for one), which no reference can stand for.
var ErrSecretNotString = errors.New("selected secret is not a string")

// ResolveSecretValue resolves a {{secret.name}} reference to its plaintext value.
//
// A secret with a list of allowed hosts is refused (a *secrethosts.Refusal):
// the caller names no destination. Use ResolveSecretValueFor where it does.
func (h *Handler) ResolveSecretValue(ctx context.Context, projectID, secretRef string) (string, error) {
	return h.resolveSecretValue(ctx, projectID, secretRef, nil, false)
}

// ResolveSecretValueFor is ResolveSecretValue for a caller that sends the value
// to destinations (URLs): a secret with a list of allowed hosts resolves only
// when every destination is on the list, and a secret without a list is refused
// when the administrator requires one.
func (h *Handler) ResolveSecretValueFor(ctx context.Context, projectID, secretRef string, destinations ...string) (string, error) {
	return h.resolveSecretValue(ctx, projectID, secretRef, destinations, true)
}

// ResolveSecretValueReturned is for a caller that hands the value on to a
// reader that sends it (the expanded configuration an agent runtime receives).
// It names no destination, so a secret with a list is refused, and a secret
// without a list is refused when the administrator requires one.
func (h *Handler) ResolveSecretValueReturned(ctx context.Context, projectID, secretRef string) (string, error) {
	return h.resolveSecretValue(ctx, projectID, secretRef, nil, true)
}

func (h *Handler) resolveSecretValue(ctx context.Context, projectID, secretRef string, destinations []string, sent bool) (string, error) {
	name := strings.TrimSuffix(strings.TrimPrefix(secretRef, "{{secret."), "}}")
	plaintext, key, err := h.openVaultContents(ctx, h.pool, dbKey(projectID), false)
	if err != nil {
		return "", err
	}
	defer clear(plaintext)
	defer clear(key)
	// Current vaults also contain numeric model IDs. Decode only the selected
	// secret as a string; unrelated values must not break an exact lookup.
	var vault struct {
		Secrets       map[string]json.RawMessage `json:"secrets"`
		HiddenSecrets map[string]json.RawMessage `json:"hidden_secrets"`
		AllowedHosts  map[string][]string        `json:"allowed_hosts"`
	}
	if err := json.Unmarshal(plaintext, &vault); err != nil {
		return "", fmt.Errorf("decode vault: %w", err)
	}
	// A secret with a list of allowed hosts names no destination here: the
	// callers of this method send the value where they choose, so they get
	// none (issue 4105).
	list := vault.AllowedHosts[name]
	if len(list) > 0 {
		if err := secrethosts.Check(name, list, destinations); err != nil {
			return "", err
		}
	}
	if sent {
		if err := secrethosts.RequireList(ctx, h.hostsRequirement, name, list); err != nil {
			return "", err
		}
	}
	for _, collection := range []map[string]json.RawMessage{vault.Secrets, vault.HiddenSecrets} {
		if raw, ok := collection[name]; ok {
			var value string
			if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
				return "", ErrSecretNotString
			}
			return value, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrSecretNotFound, name)
}

// ─── helpers ──────────────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// hostsRequirement reads the administrator setting on every use.
func (h *Handler) hostsRequirement(ctx context.Context) (bool, error) {
	if h.requireHosts != nil {
		return h.requireHosts(ctx)
	}
	return platformconfig.LoadRequireSecretHosts(ctx, h.pool)
}

// firstNonEmpty is the list that will stand after an update: the one the body
// sets, or else the one the secret has.
func firstNonEmpty(set *[]string, current []string) []string {
	if set != nil {
		return *set
	}
	return current
}
