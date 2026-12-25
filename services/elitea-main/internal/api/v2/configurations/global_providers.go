package configurations

// Global LLM providers — `/api/v2/admin/gateway/providers`.
//
// ## What "global" means here, and why it needed no new storage
//
// A platform-wide provider credential ALREADY EXISTS in this architecture, and
// the gateway already resolves one. `services/elitea-llm-gateway`'s account
// package reads two scopes for every request: the caller's own project schema,
// and the PUBLIC project's schema restricted to `shared = true` (issue #316,
// `shared_credentials_test.go`). A credential published there resolves for
// every project on the platform, with the secret read from the public project's
// own Fernet vault and the bifrost Key ID prefixed `shared:` so two schemas
// cannot collide.
//
// So nothing about the credential model changes here, and deliberately so.
// Inventing a second, platform-level credential table would mean teaching the
// gateway a second resolution path beside one that is already built, tested and
// enforcing the self-referential guard — and the two would then have to agree
// about precedence, sharing, vault scope and `status_ok` forever.
//
// What was missing was the SURFACE. To publish a platform credential an
// operator had to know that "project 1, ticked shared" is the global scope, open
// that project's ordinary settings screen, and be a member of it. Nothing said
// so anywhere, and nothing on the admin panel mentioned providers at all. That
// is what this file adds: the same rows, authored on purpose, from the LLM Proxy
// section that already explains the gateway.
//
// ## It is the SAME handlers, not a second implementation
//
// Every route below delegates to this package's own List/Create/Update/Delete
// after rewriting the request. That is the point: those handlers carry the
// self-referential guard, the vault sealing that keeps an api_key out of the
// row, the `section` resolution, provider admission (`status_ok`, which the
// gateway requires and which nothing else in a shipped stack writes) and the
// partial-update semantics that a naive re-implementation got wrong badly enough
// to erase credentials (see Update's header). A parallel copy would have to be
// right about all of it, forever, and would be discovered to be wrong the way
// those were.
//
// The rewrite is three things and no more:
//
//  1. the project is pinned to the public project — the caller never names one;
//  2. `shared` is forced true on every write, because a platform credential that
//     is not shared is invisible to every project including the one holding it;
//  3. `type` must be a provider credential type the gateway can dispatch to.
//
// (3) is what keeps this from being a general-purpose writer for the public
// project's whole configuration table under one central permission. Without it,
// the same route would author toolkit credentials, model rows and project
// context in a schema every tenant reads.
//
// ## Authorisation
//
// Central, in administration mode, per route (ADR-0059 R0.3): the listing
// takes `llm.catalogue.view`, every other route `llm.catalogue.manage`, and
// router.go builds both gates to accept `configuration.governance` too, so a
// holder of the legacy name sees no change. GlobalProviderRoutes takes the
// gates (CatalogueGates), so the routes cannot be mounted without them.
//
// `check`, `revalidate` and the provider model listing are POSTs that change
// little or nothing, and are still `manage`: each makes an outbound call with
// the stored credential, which a holder of the view permission must not be
// able to trigger. The listing never returns a credential value
// (global_providers_redaction_test.go).
//
// The privilege is real but narrow: a holder could already write these exact
// rows through `/api/v2/configurations` if they were an admin of the public
// project.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// GlobalProviderSection is the configuration section a provider credential
// lives in. The listing is pinned to it, so this router cannot read the public
// project's models, toolkit credentials or project context.
const GlobalProviderSection = "ai_credentials"

// GlobalProviderRoutes is the admin surface for platform-wide provider
// credentials, each route behind its catalogue gate.
func (h *Handler) GlobalProviderRoutes(gates CatalogueGates) chi.Router {
	view, manage := gates.must("global providers")
	r := chi.NewRouter()
	r.With(view).Get("/", h.ListGlobalProviders)
	r.With(manage).Post("/", h.CreateGlobalProvider)
	r.With(manage).Put("/{configID}", h.UpdateGlobalProvider)
	r.With(manage).Delete("/{configID}", h.DeleteGlobalProvider)
	// The two operations on a SAVED platform credential, delegated to the same
	// executors the project plane calls (stored_check.go, revalidate.go).
	//
	// They are the pair the listing above made necessary. `status_ok` is the
	// column the gateway requires, and the listing publishes it — so an
	// operator can now SEE a platform credential the gateway will refuse, and
	// until these routes existed the only repair was to open that row in the
	// public project's ordinary settings screen and save it again. The whole
	// point of this surface is that an operator should not have to know that
	// screen exists.
	//
	// The two are separate for the reason revalidate.go's header states at
	// length: `check` dials the provider and writes NOTHING, `revalidate`
	// re-runs admission and writes nothing but `status_ok`. Merging them would
	// let a provider outage withdraw every platform credential from the
	// gateway.
	//
	// THERE IS NO MODEL-LEVEL TWIN, deliberately. A platform model's health is
	// its credential's: `global_models.go` pairs a public model with public
	// credentials only, so a check of a model row would either re-check the
	// credential under another name — reporting the same fact twice, from two
	// screens that can then disagree — or dial the provider with a row that
	// holds no secret at all. `GlobalModelRoutes` therefore gets neither route.
	r.With(manage).Post("/{configID}/check", h.CheckGlobalProviderConnection)
	r.With(manage).Post("/{configID}/revalidate", h.RevalidateGlobalProvider)
	// The THIRD operation on a saved platform credential: what models does its
	// provider offer? It is the successor to legacy's `import_llm_models`,
	// which read LiteLLM's own model table — a table Bifrost does not keep, so
	// the provider's own listing is the inventory. See
	// global_provider_models.go, which owns the whole route; nothing else in
	// this file changes for it.
	//
	// It READS ONLY. Adoption is a separate, per-model write through
	// GlobalModelRoutes, so the one place that derives a model's section,
	// validates its credential link and runs admission stays the only author
	// of those rows.
	r.With(manage).Post("/{configID}/models", h.ListGlobalProviderModels)
	return r
}

// CheckGlobalProviderConnection serves POST /admin/gateway/providers/{configID}/check.
//
// It is the project plane's single stored check, pointed at the public
// project's row: no request body, HTTP 200 with {"success":true} on a proven
// round trip and HTTP 400 with {"success":false,"message":…} for every
// failure. The contract is the delegated handler's because it IS the delegated
// handler — the browser control that renders this answer is the one the
// credentials screen already uses.
//
// The secret is never sent by the caller and never reaches this file: the row
// is read server-side and redeemed through the same resolver the gateway's
// admission uses. That is the property stored_check.go exists for, and the
// reason this route can exist at all — the api_key of a platform credential is
// sealed in the PUBLIC project's vault, so an operator holding
// `llm.catalogue.manage` or `configuration.governance` has no copy of it to
// re-type.
func (h *Handler) CheckGlobalProviderConnection(w http.ResponseWriter, r *http.Request) {
	request, ok := h.pinPublicProject(w, r)
	if !ok {
		return
	}
	// The refusals are written HERE rather than by the fence, because the check
	// answers `{"success":…,"message":…}` in every branch — including its 404 —
	// and one browser control renders all of them. An `{"error":…}` body, which
	// is what apierr writes and what the three CRUD verbs correctly answer,
	// would leave that control with no message to show and a `success` field
	// that reads as undefined.
	switch err := h.admitGlobalProviderRow(request); {
	case errors.Is(err, errGlobalProviderRowUnreadable):
		// A failed READ is not a deleted credential. stored_check.go refuses to
		// conflate the two for its own statement, and the fence in front of it
		// must not reintroduce the conflation: a saturated pool would then tell
		// an operator that every platform credential has been deleted.
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"message": globalProviderCheckUnverifiedMessage,
		})
		return
	case err != nil:
		writeJSON(w, http.StatusNotFound, map[string]any{
			"success": false,
			"message": "Configuration not found",
		})
		return
	}
	h.CheckStoredConnection(w, request)
}

// RevalidateGlobalProvider serves POST /admin/gateway/providers/{configID}/revalidate.
//
// It re-runs ADMISSION for the public project's row and persists `status_ok`,
// answering with the row as it now stands — the same Configuration object the
// project-plane twin returns, so the admin screen can replace the row it holds
// without a second read.
//
// This is the repair for the state the listing surfaced: a platform credential
// whose referenced secret was removed, or whose vault entry was rewritten,
// keeps `status_ok = true` until something re-derives it, and every gateway
// read selects on that column.
func (h *Handler) RevalidateGlobalProvider(w http.ResponseWriter, r *http.Request) {
	request, ok := h.pinPublicProject(w, r)
	if !ok {
		return
	}
	switch err := h.admitGlobalProviderRow(request); {
	case errors.Is(err, errGlobalProviderRowUnreadable):
		// The delegated handler answers 500 for a failed read of the row and
		// 404 only for a row that is absent, and says why: a status control
		// that reports "deleted" whenever the pool is saturated sends an
		// operator to re-create a credential that is still there. The fence in
		// front of it draws the same line.
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return
	case err != nil:
		apierr.WriteStatus(w, http.StatusNotFound, "configuration not found")
		return
	}
	h.RevalidateConfiguration(w, request)
}

// globalProviderCheckUnverifiedMessage is stored_check.go's own wording for a
// failure that is not a provider verdict, repeated byte for byte because the
// same control renders this answer and that one.
const globalProviderCheckUnverifiedMessage = "Could not verify the connection right now. Please try again."

// errGlobalProviderRowMissing and errGlobalProviderRowUnreadable are the two
// ways the fence below refuses.
//
// They are DISTINCT values because the two routes in front of them answer them
// differently, and because collapsing them is the recurring defect this
// repository keeps meeting: absence read as correctness. "The row is not on
// this surface" is a verdict about the row; "the read failed" is a verdict
// about the platform, and only the first should ever be shown as a 404.
var (
	errGlobalProviderRowMissing    = errors.New("no provider row of this surface")
	errGlobalProviderRowUnreadable = errors.New("the public project's configuration row could not be read")
)

// admitGlobalProviderRow fences a stored-row route on this surface's section.
//
// It is requireGlobalRowSection's decision — the same query, through the same
// helper — reported as an error instead of written as a response, because the
// check and the revalidation answer in two different shapes.
//
// WITHOUT IT EACH ROUTE ADDRESSES THE WHOLE TABLE, exactly as Update and
// Delete did before requireGlobalRowSection existed: both delegated handlers
// address a row by id alone, so `POST /providers/{toolkit credential id}/check`
// would make the platform dial GitHub with the public project's toolkit
// credential, and `POST /providers/{model id}/revalidate` would re-derive a
// platform MODEL's status column from this surface — under a permission
// granted for governance.
func (h *Handler) admitGlobalProviderRow(r *http.Request) error {
	configID := configurationPathID(r)
	if configID.IsZero() {
		return errGlobalProviderRowMissing
	}
	section, found, err := h.globalRowSection(r.Context(), configID)
	if err != nil {
		return errGlobalProviderRowUnreadable
	}
	if !found || section != GlobalProviderSection {
		return errGlobalProviderRowMissing
	}
	return nil
}

// pinPublicProject rewrites the request so the delegated handler reads the
// public project, and reports whether this deployment has one.
//
// The project id is written into chi's route context rather than into the path,
// because that is what `chi.URLParam` reads and it is therefore the one place a
// delegated handler can be reached from. Writing a new URL would leave the route
// context saying something else, and any handler that consulted it would get the
// caller's — which on this router is nothing at all.
//
// An UNCONFIGURED public project refuses rather than defaulting. Guessing
// project 1 would publish a credential into a schema this deployment's gateway
// may never read, and the operator would be shown a success.
func (h *Handler) pinPublicProject(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	if !h.publicProjectID.Valid() {
		apierr.WriteStatus(w, http.StatusServiceUnavailable,
			"this deployment names no public project, so a platform-wide provider has nowhere to be "+
				"published. Set ELITEA_AI_PROJECT_ID to the shared project's id — the same variable "+
				"the LLM gateway reads, so setting it once arms both.")
		return nil, false
	}
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the configuration store is not available")
		return nil, false
	}

	routeCtx := chi.RouteContext(r.Context())
	if routeCtx == nil {
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return nil, false
	}
	routeCtx.URLParams.Add("projectID", h.publicProjectID.String())
	return r, true
}

// GlobalProvider is one platform provider credential as the admin listing
// reports it.
//
// It carries NO `data` object, and that is the reason this route has a query of
// its own instead of delegating to List like the three writes delegate.
//
// Sealing makes the stored reference the redaction — a write through this
// platform replaces every schema-declared password with `{{secret.NAME}}`
// before the row is stored — but the listing must not DEPEND on that having
// happened. A row imported from a legacy deployment, or written before sealing
// existed, can still hold a literal api_key, and an admin screen over the public
// project's credentials is precisely where such a value would be handed to a
// browser and then to a browser cache, a screenshot and a support ticket.
//
// So the secret fields never leave the server at all. What an operator needs
// from a credential list is which provider it is, where it points, whether the
// gateway will admit it, and whether each secret is SET — never what the secret
// is. `Secrets` answers the last of those as booleans.
type GlobalProvider struct {
	ID objectids.ConfigurationID `json:"id"`
	// UUID is the same GUID as ID. The contract still names both.
	UUID  objectids.ConfigurationID `json:"uuid"`
	Name  string                    `json:"elitea_title"`
	Label string                    `json:"label"`
	Type  string                    `json:"type"`
	// StatusOK is the column the gateway requires. A credential with false here
	// is stored, listed and completely inert, which is a state an operator has
	// no other way to see.
	StatusOK   bool   `json:"status_ok"`
	StatusLogs string `json:"status_logs"`
	// Endpoint is `api_base` — not a secret, and the field an operator most
	// often needs to check.
	Endpoint string `json:"endpoint"`
	// AuthMode is "key" or "workload_identity" (keyless_credentials.go). It is
	// always set, so a client does not have to know that an absent field is
	// the key mode. An unreadable stored value is reported as it is stored:
	// the gateway refuses that row, and the screen must not call it "key".
	AuthMode string `json:"auth_mode"`
	// TokenAudience is the AI DIAL ID-token audience, empty for the default
	// (the api_base origin). Not a secret.
	TokenAudience string `json:"token_audience,omitempty"`
	// Settings are the remaining NON-SECRET fields, by provider: api_version for
	// Azure/DIAL, the AWS region and access-key id for Bedrock, the Vertex
	// project and location. An allowlist rather than "data minus the secrets",
	// because a field added to a provider schema later would otherwise be
	// published here without anyone deciding it was safe.
	Settings map[string]string `json:"settings"`
	// Secrets reports, per secret field the row carries, whether it holds a
	// value AND whether that value is sealed. An unsealed value is a finding:
	// the credential works, and the row is readable by every holder of the
	// project-scoped configuration permissions on the public project.
	Secrets   []GlobalProviderSecret `json:"secrets"`
	CreatedAt string                 `json:"created_at"`
	UpdatedAt string                 `json:"updated_at"`
}

// GlobalProviderSecret is one secret field's disclosure-free status.
type GlobalProviderSecret struct {
	Field string `json:"field"`
	Set   bool   `json:"set"`
	// Sealed is false when the row holds the value literally rather than as a
	// {{secret.NAME}} reference. The value is still never sent.
	Sealed bool `json:"sealed"`
}

// globalProviderSecretFields are the `data` keys that hold secret material,
// across every provider type the gateway dispatches to.
//
// Listed explicitly rather than derived from the pinned catalogue's `password`
// properties. The catalogue is the authority for SEALING, where a type it does
// not describe correctly keeps its data verbatim; here the failure direction is
// the opposite — a secret this list forgets is a secret published to a browser —
// so it is enumerated, and a type outside the enumeration discloses nothing
// because only these keys are ever inspected.
var globalProviderSecretFields = []string{
	"api_key", "api_token", "aws_secret_access_key", "vertex_credentials",
}

// globalProviderSettingFields are the non-secret `data` keys the listing
// publishes. See GlobalProvider.Settings for why this is an allowlist.
var globalProviderSettingFields = []string{
	"api_version", "aws_access_key_id", "aws_region_name",
	"vertex_project", "vertex_location", "use_anthropic_endpoints",
	// The keyless fields of #3887 (a role ARN, an Entra tenant and client,
	// a federation provider, a service account email): none is a secret.
	configurationapp.CredentialAWSRoleARNField, configurationapp.CredentialAWSRoleSessionNameField,
	configurationapp.CredentialAzureTenantIDField, configurationapp.CredentialAzureClientIDField,
	configurationapp.CredentialVertexWIFProviderField, configurationapp.CredentialVertexServiceAccountField,
}

// listGlobalProvidersSQL reads the public project's shared credential rows.
//
// The schema is interpolated because a schema name cannot be a bind parameter;
// it is built from `h.publicProjectID`, an operator-configured integer, and
// never from request data. The two predicates are constants.
const listGlobalProvidersSQL = `
	SELECT id, COALESCE(label, ''), elitea_title, type,
	       data, status_ok, COALESCE(status_logs, ''), created_at, updated_at
	  FROM %s.configuration
	 WHERE section = '` + GlobalProviderSection + `' AND shared = true
	 ORDER BY elitea_title, seq`

// ListGlobalProviders serves GET /admin/gateway/providers.
func (h *Handler) ListGlobalProviders(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.pinPublicProject(w, r); !ok {
		return
	}
	ctx := r.Context()
	schema := tenantschema.QuoteOrInvalid(h.publicProjectID.String())

	rows, err := h.pool.Query(ctx, fmt.Sprintf(listGlobalProvidersSQL, schema))
	if err != nil {
		writeConfigurationQueryFailure(ctx, w, "list global providers failed", schema, err)
		return
	}
	defer rows.Close()

	items := make([]GlobalProvider, 0)
	for rows.Next() {
		item, scanErr := scanGlobalProvider(rows.Scan)
		if scanErr != nil {
			writeConfigurationRowFailure(ctx, w, schema, scanErr)
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		writeConfigurationQueryFailure(ctx, w, "list global providers failed", schema, rows.Err())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": len(items),
		// Echoed so an operator can confirm WHICH project this deployment
		// treats as the shared one. Getting that wrong is the failure where
		// every credential is published correctly into a schema the gateway
		// does not read.
		"public_project_id": h.publicProjectID,
		// The types this deployment will publish, so the form offers exactly
		// what the server admits. A hardcoded client list would drift from the
		// catalogue the moment a registry snapshot changed, and the drift would
		// show up as a refusal on save rather than as an absent option.
		"provider_types": h.admittedGlobalProviderTypes(),
	})
}

// scanGlobalProvider turns one row into its disclosure-free report.
//
// It takes `rows.Scan` rather than the `pgx.Rows`, so the redaction rules — the
// part with the disclosure decision in them — are testable without a database.
//
// The timestamps are scanned as POINTERS because `updated_at` is nullable in
// the tenant projection and a freshly created row leaves it NULL — Create
// writes `created_at` only. Scanning into a `time.Time` made pgx refuse the
// row with `cannot scan NULL into *time.Time`, and because the refusal is
// raised per row on a listing, ONE never-updated credential turned every
// operator's GET /admin/gateway/providers into 500 "list failed": creating a
// platform provider bricked the screen that shows it. Every other reader in
// this package (handler.go List/Get/Update, revalidate.go) already scans these
// two columns this way; these two scanners were the outliers.
func scanGlobalProvider(scan func(...any) error) (GlobalProvider, error) {
	var item GlobalProvider
	var data []byte
	var createdAt, updatedAt *time.Time
	if err := scan(&item.ID, &item.Label, &item.Name, &item.Type,
		&data, &item.StatusOK, &item.StatusLogs, &createdAt, &updatedAt); err != nil {
		return GlobalProvider{}, err
	}
	item.UUID = item.ID

	var decoded map[string]any
	// A row whose `data` will not decode is reported as a credential with no
	// settings and no secrets rather than failing the whole listing: one corrupt
	// row must not make the platform's provider screen unreachable, which is
	// the exact shape of the `meta = 'null'` defect Create's header records.
	_ = json.Unmarshal(data, &decoded)

	item.Endpoint = globalProviderString(decoded, "api_base")
	item.AuthMode = globalProviderAuthMode(decoded)
	item.TokenAudience = globalProviderString(decoded, configurationapp.CredentialTokenAudienceField)
	item.Settings = map[string]string{}
	for _, field := range globalProviderSettingFields {
		if value := globalProviderString(decoded, field); value != "" {
			item.Settings[field] = value
		}
	}
	item.Secrets = make([]GlobalProviderSecret, 0, len(globalProviderSecretFields))
	for _, field := range globalProviderSecretFields {
		value := globalProviderString(decoded, field)
		if value == "" {
			continue
		}
		item.Secrets = append(item.Secrets, GlobalProviderSecret{
			Field:  field,
			Set:    true,
			Sealed: configurationapp.IsCurrentSecretReference(value),
		})
	}
	// A never-updated row reports NO update time rather than borrowing its
	// creation time: `updated_at` answers "when was this last changed", and
	// "never" is the honest answer for a row nobody has edited. That is what
	// the detail route already reports for the same row.
	if createdAt != nil {
		item.CreatedAt = createdAt.Format(time.RFC3339)
	}
	if updatedAt != nil {
		item.UpdatedAt = updatedAt.Format(time.RFC3339)
	}
	return item, nil
}

// globalProviderAuthMode reports the row's keyless mode. A stored value that is
// not a known mode is reported verbatim (or as "invalid" when it is not even a
// string), never as "key": the gateway refuses that row.
func globalProviderAuthMode(data map[string]any) string {
	if mode, ok := configurationapp.CredentialAuthMode(data); ok {
		return mode
	}
	if raw := globalProviderString(data, configurationapp.CredentialAuthModeField); raw != "" {
		return raw
	}
	return "invalid"
}

// globalProviderString reads one `data` key as a string.
//
// A non-string value yields "" rather than its formatted form. That matters for
// the SECRET fields: a secret stored as a number or an object must not be
// rendered into a string here on its way to a browser, and reporting it as
// "not set" is the safe error — the write paths type-check these fields, so a
// value of another type is a row nothing on this platform wrote.
func globalProviderString(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	switch value := data[key].(type) {
	case string:
		return value
	case bool:
		if value {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// CreateGlobalProvider serves POST /admin/gateway/providers.
func (h *Handler) CreateGlobalProvider(w http.ResponseWriter, r *http.Request) {
	request, ok := h.pinPublicProject(w, r)
	if !ok {
		return
	}
	rewritten, ok := h.rewriteGlobalProviderBody(w, request, true)
	if !ok {
		return
	}
	h.Create(w, rewritten)
}

// UpdateGlobalProvider serves PUT /admin/gateway/providers/{configID}.
//
// The type is optional on an update — the delegated handler applies a PARTIAL
// change — but when it IS present it is checked, so a row cannot be edited out
// of the provider set and left behind on this surface.
func (h *Handler) UpdateGlobalProvider(w http.ResponseWriter, r *http.Request) {
	request, ok := h.pinPublicProject(w, r)
	if !ok {
		return
	}
	if !h.requireGlobalRowSection(w, request, GlobalProviderSection) {
		return
	}
	rewritten, ok := h.rewriteGlobalProviderBody(w, request, false)
	if !ok {
		return
	}
	h.Update(w, rewritten)
}

// DeleteGlobalProvider serves DELETE /admin/gateway/providers/{configID}.
//
// It carries no body, so there is nothing to rewrite and nothing to force. The
// route is still pinned to the public project, which is what stops a `configID`
// from naming a row in some other tenant's schema.
func (h *Handler) DeleteGlobalProvider(w http.ResponseWriter, r *http.Request) {
	request, ok := h.pinPublicProject(w, r)
	if !ok {
		return
	}
	if !h.requireGlobalRowSection(w, request, GlobalProviderSection) {
		return
	}
	h.Delete(w, h.withGlobalProviderEvent(request, []string{globalProviderDeleted}))
}

// maxGlobalProviderBodyBytes bounds the body this router buffers in order to
// rewrite it. It matches the delegated handlers' own bound, so a body this
// router accepts is never one they would then refuse for size — the rewrite
// must not become a second, looser gate.
const maxGlobalProviderBodyBytes = maxConfigurationRequestBytes

// rewriteGlobalProviderBody forces `shared: true` and checks the `type`.
//
// The body is buffered and re-encoded rather than streamed, because both facts
// have to be established BEFORE the delegated handler reads a byte: forcing
// `shared` afterwards is impossible, and refusing a type afterwards would mean
// the row was already written. The bound above keeps that buffering finite.
//
// `creating` separates the two verbs, matching the two delegated handlers' own
// contracts: a create must name a type — one with no type stores an empty
// `section` and is useless — and must carry every field the row contract
// requires, while an update names only the fields it changes.
func (h *Handler) rewriteGlobalProviderBody(
	w http.ResponseWriter, r *http.Request, creating bool,
) (*http.Request, bool) {
	body, ok := decodeGlobalBody(w, r)
	if !ok {
		return nil, false
	}
	// What the write changes, read from the body as the caller sent it,
	// before the stored data is merged under it (ADR-0059 R1.5).
	operation := ""
	if creating {
		operation = globalProviderCreated
	}
	fields := globalProviderFields(body, operation)
	if !h.admitGlobalProviderType(w, body, creating) {
		return nil, false
	}
	if !admitGlobalShared(w, body) {
		return nil, false
	}
	// SECTION IS FORCED, never accepted — the same rule the model surface
	// applies, and it was missing here.
	//
	// `sectionFor` returns a caller-supplied `section` verbatim, so a body
	// carrying `"section": "llm"` stored a CREDENTIAL row outside
	// `ai_credentials`. That row is then invisible to this listing (filtered on
	// the section) AND to the gateway's credential read (same predicate), so the
	// operator got a 201, an empty list, and an orphan row holding a sealed key.
	body["section"] = GlobalProviderSection
	var guard *storedRowGuard
	if creating {
		completeGlobalRowLabel(body)
	} else {
		stored, ok := h.readStoredGlobalProvider(w, r)
		if !ok {
			return nil, false
		}
		before := stored.dataCopy()
		kept := mergeStoredGlobalProviderData(body, stored)
		// A kept key stays with its address (saved_value.go). It is judged
		// first: a save that writes nothing is no route change to flag.
		if failure := h.refuseMovedProviderKey(body, stored, before, kept); failure != nil {
			failure.write(w)
			return nil, false
		}
		// The token rule of the action table (ADR-0059 R1.2b, issue 2993):
		// an update that changes the endpoint, the credential or the keyless
		// identity is the critical `route` outcome, one that changes only
		// the settings fields is not (adminaccess.GlobalProviderUpdateAction).
		action := adminaccess.GlobalProviderUpdateAction(globalProviderChanges(body, stored, before))
		if adminaccess.RefuseToken(w, r, http.MethodPut, adminaccess.GlobalProviderUpdatePattern, action) {
			return nil, false
		}
		// The elevation rule on the same entry (ADR-0059 R2.8a): a route
		// change under an elevation is flagged for the review.
		if adminaccess.RestrictElevation(w, r, http.MethodPut, adminaccess.GlobalProviderUpdatePattern, action) {
			return nil, false
		}
		// A token that may not make the route change made a settings one
		// against the row it read. The write holds it to that row, so a
		// concurrent route change is not written back over by the merged data.
		// A `type` in the body is written too, so it is held the same way: a
		// type equal to the stored one counts as no change, and would write
		// the type it read over a newer one. A body with neither leaves both
		// columns alone, so it needs none.
		_, merges := body["data"].(map[string]any)
		_, typed := body["type"]
		if (merges || typed) && stored.found && adminaccess.TokenRefused(r.Context(), http.MethodPut,
			adminaccess.GlobalProviderUpdatePattern, adminaccess.OutcomeRoute) {
			guard = &storedRowGuard{data: before, configType: stored.configType}
		}
	}
	request, ok := encodeGlobalBody(w, r, body)
	if !ok {
		return nil, false
	}
	if guard != nil {
		request = request.WithContext(withStoredRowGuard(request.Context(), *guard))
	}
	// The ONLY place that may arm the keyless `auth_mode`: this request is
	// pinned to the public project and forced to shared, which is exactly the
	// row the gateway accepts as a platform credential (keyless_credentials.go).
	request = request.WithContext(withPlatformCredentialWrite(request.Context()))
	return h.withGlobalProviderEvent(request, fields), true
}

// storedGlobalProvider is the stored row an update is merged with and
// classified against. found is false only when there is no store to read
// (a unit test that calls the rewrite directly).
type storedGlobalProvider struct {
	found      bool
	configType string
	data       map[string]any
}

// dataCopy is a copy of the stored data, one level deep: the merge writes
// into the body's map, never into this one, and a nested value is compared,
// never changed.
func (s storedGlobalProvider) dataCopy() map[string]any {
	out := make(map[string]any, len(s.data))
	for key, value := range s.data {
		out[key] = value
	}
	return out
}

// readStoredGlobalProvider reads the stored row's type and `data`. A missing
// row is the 404 of the update.
//
// A nil pool is reachable only from a unit test that calls the rewrite
// directly: every route reaches it through pinPublicProject, which answers
// 503 for a missing store before this runs.
func (h *Handler) readStoredGlobalProvider(w http.ResponseWriter, r *http.Request) (storedGlobalProvider, bool) {
	if h.pool == nil {
		return storedGlobalProvider{}, true
	}
	configID := configurationPathID(r)
	schema := tenantschema.QuoteOrInvalid(h.publicProjectID.String())
	var raw []byte
	stored := storedGlobalProvider{found: true}
	err := h.pool.QueryRow(r.Context(), fmt.Sprintf(
		`SELECT data, type FROM %s.configuration WHERE id = $1`,
		schema), configID).Scan(&raw, &stored.configType)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apierr.WriteStatus(w, http.StatusNotFound, "configuration not found")
			return storedGlobalProvider{}, false
		}
		slog.ErrorContext(r.Context(), "global provider stored data read failed",
			"schema", schema, "configuration_id", configID, "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return storedGlobalProvider{}, false
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &stored.data); err != nil {
			apierr.WriteStatus(w, http.StatusInternalServerError, "invalid stored configuration")
			return storedGlobalProvider{}, false
		}
	}
	return stored, true
}

// mergeStoredGlobalProviderData lays the stored row's `data` UNDER the body's,
// so an update keeps every key the body omits.
//
// The delegated Update is partial per COLUMN: a present `data` is written
// whole. The provider dialog never reads a secret back, so an edit that leaves
// the key blank omits it — and a whole-column write then erased the sealed
// `{{secret.NAME}}` reference, leaving a platform credential with no key after
// an endpoint fix. On this surface an omitted key means "keep". The merged
// stored reference is passed through by sealing, and a switch to the keyless
// mode still clears it (admitKeylessCredentialData runs on the merged object).
//
// A body with no `data` object is left alone: the delegated handler then does
// not touch the column, and a malformed `data` is its refusal to make.
//
// It returns the keys it brought back: a key among them keeps its address
// (refuseMovedProviderKey).
func mergeStoredGlobalProviderData(body map[string]any, stored storedGlobalProvider) []string {
	incoming, isObject := body["data"].(map[string]any)
	if !isObject || !stored.found {
		return nil
	}
	var kept []string
	sent := make(map[string]struct{}, len(incoming))
	for key := range incoming {
		sent[key] = struct{}{}
	}
	for key, value := range stored.data {
		if _, present := incoming[key]; !present {
			incoming[key] = value
			kept = append(kept, key)
		}
	}
	dropMergedModeFields(incoming, sent)
	// api_token is the older name of api_key: a new key replaces both.
	if _, typed := sent["api_key"]; typed && holdsProviderKey(incoming["api_key"]) && slices.Contains(kept, "api_token") {
		delete(incoming, "api_token")
	}
	return kept
}

// globalProviderForcedFields are the top-level fields this router sets itself
// (rewriteGlobalProviderBody): they change nothing a caller chose.
var globalProviderForcedFields = []string{"section", "shared"}

// globalProviderChanges names what an update changes, one level deep, for
// adminaccess.GlobalProviderUpdateAction: every top-level field of the body
// but `data` and the forced ones (a `type` equal to the stored one excepted),
// and every key of the merged `data` whose value differs from the stored
// row's, a key the merge removed included. Without a stored row every key
// the body names counts as changed.
func globalProviderChanges(body map[string]any, stored storedGlobalProvider, before map[string]any) []string {
	var changed []string
	for field, value := range body {
		switch {
		case field == "data", slices.Contains(globalProviderForcedFields, field):
		case field == "type" && stored.found && value == stored.configType:
		default:
			changed = append(changed, field)
		}
	}
	merged, isObject := body["data"].(map[string]any)
	if !isObject {
		if _, present := body["data"]; present {
			changed = append(changed, "data")
		}
		return changed
	}
	for key, value := range merged {
		if previous, had := before[key]; !had || !stored.found || !reflect.DeepEqual(previous, value) {
			changed = append(changed, key)
		}
	}
	for key := range before {
		if _, kept := merged[key]; !kept {
			changed = append(changed, key)
		}
	}
	return changed
}

// keyModeOnlyFields are the `data` keys that mean something only in the
// keyless mode. A switch back to the key mode must not keep them: the merge
// above would otherwise resurrect a stale `token_audience` the dialog no
// longer shows or sends.
var keyModeOnlyFields = configurationapp.KeylessOnlyFields

// dropMergedModeFields removes what the merge brought back that the merged
// auth mode does not use. Only keys the body did NOT send are touched: a value
// the operator typed is still judged by admitKeylessCredentialData.
//
//   - keyless mode: every stored key field. A stored key in ANY form (a
//     `{{secret.NAME}}` reference, a legacy reference, plaintext, a JSON
//     object) is the old mode's key; refusing it would fail the switch with
//     a 400 naming a field the dialog does not even show.
//   - key mode: the keyless-only fields.
//
// The stored row is read outside the update's transaction, so two concurrent
// edits are last-writer-wins, as every edit of this surface already is.
func dropMergedModeFields(data map[string]any, sent map[string]struct{}) {
	mode, ok := configurationapp.CredentialAuthMode(data)
	if !ok {
		return // refused later with its own message
	}
	drop := keyModeOnlyFields
	if mode == configurationapp.CredentialAuthModeWorkloadIdentity {
		drop = keylessClearedFields
	}
	for _, field := range drop {
		if _, typed := sent[field]; !typed {
			delete(data, field)
		}
	}
}

// completeGlobalRowLabel gives a CREATE the display label the row contract
// requires, because THIS SURFACE HAS NO FIELD FOR ONE.
//
// The panel collects a single name, sends it as `elitea_title`, and renders
// that same field in its listing; there is no second control for a label, on
// either platform surface. The create contract, however, requires `label` for
// every type the registry carries (required_fields.go reads it from the pinned
// snapshot), so a body from these panels was refused with a 400 naming a field
// no control on the screen can fill. `shared` and `section` are in exactly that
// position and are forced here for the same reason: what the surface does not
// offer, the surface supplies.
//
// This is not the refusal being hidden. The refusal exists to stop a row that
// no reader can use and no screen can explain — an unlabelled row is an error
// to the model catalogue reader, not a skipped one — and a platform row whose
// label is the name its operator typed is explicable everywhere. The
// project-scoped create still refuses a body that names neither, which is the
// case the API journey pins.
//
// It runs on CREATE alone. The delegated update is a PARTIAL write by
// contract, so completing an update body would rewrite the stored label on
// every edit that changed something else.
func completeGlobalRowLabel(body map[string]any) {
	if strings.TrimSpace(strVal(body, "label")) != "" {
		return
	}
	// The same two keys the delegated handler reads for the title, in the same
	// order, so the label a row gets is the title it is stored under.
	title := strings.TrimSpace(firstStrVal(body, "elitea_title", "name"))
	if title == "" {
		return
	}
	body["label"] = title
}

// decodeGlobalBody buffers and decodes the request body under the same bound
// the delegated handlers apply.
//
// Shared by both platform surfaces, because the bound is the part that must not
// differ: a rewrite with a looser bound would make this router the one place an
// operator can push a body the rest of the service refuses, and one with no
// bound would buffer without limit.
func decodeGlobalBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxGlobalProviderBodyBytes+1))
	if err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	if int64(len(raw)) > maxGlobalProviderBodyBytes {
		apierr.WriteStatus(w, http.StatusRequestEntityTooLarge, "request body too large")
		return nil, false
	}

	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, true
}

// admitGlobalShared forces `shared: true`, refusing an explicit false.
//
// A caller that explicitly asked NOT to share is refused rather than silently
// overridden. The two differ for the operator: an override reports success for
// the opposite of what they asked, and the row they get back says
// `shared: true` with no explanation of where their value went.
func admitGlobalShared(w http.ResponseWriter, body map[string]any) bool {
	if requested, present := body["shared"]; present {
		if shared, isBool := requested.(bool); !isBool || !shared {
			apierr.WriteStatus(w, http.StatusBadRequest,
				"a platform configuration is always shared: one that is not shared is invisible to "+
					"every project, including the one that holds it")
			return false
		}
	}
	body["shared"] = true
	return true
}

// encodeGlobalBody re-encodes the rewritten body onto a cloned request.
//
// The Content-Length is reset with it: leaving the caller's would make the
// delegated handler's bounded decoder read a truncated object.
func encodeGlobalBody(
	w http.ResponseWriter, r *http.Request, body map[string]any,
) (*http.Request, bool) {
	rewritten, err := json.Marshal(body)
	if err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	request := r.Clone(r.Context())
	request.Body = io.NopCloser(bytes.NewReader(rewritten))
	request.ContentLength = int64(len(rewritten))
	return request, true
}

// admittedGlobalProviderTypes are the credential types this surface will
// publish: the ones the GATEWAY can dispatch to AND the pinned catalogue
// describes, in the catalogue's own order.
//
// THE INTERSECTION IS THE POINT, and getting it wrong is not a validation
// nicety — it publishes a broken, leaking row. Two things depend on the
// catalogue having an entry, and both fail silently without one:
//
//   - `sectionFor` resolves the `section` column from the catalogue entry. No
//     entry means the row is stored with `section = ”`, and the gateway's
//     credential read is `WHERE section = 'ai_credentials'`. The credential is
//     stored, listed, admitted by provider admission, and invisible.
//   - `sealConfigurationSecrets` reads the entry's data schema to find the
//     password fields. No entry used to mean "keep the data verbatim" — so the
//     api_key was written into the row IN PLAINTEXT, in the public project's
//     schema, which is the one schema every tenant on the platform can read.
//     That write is refused now, but the refusal is a 400 an operator meets
//     late; this list keeps such a type off the screen in the first place.
//
// The catalogue now describes all nine types `CurrentProviderCredentialType`
// admits. `open_ai_azure`, `anthropic` and `vllm` — the three the gateway added
// on its own (lifecycle_reconciler.go says so) — were refused here while the
// catalogue held only six, because publishing one produced an inert row with a
// plaintext key in it and every signal on the admin screen still read healthy.
//
// The refusal was never a statement about those providers. It was the
// intersection doing its job. They were fixed the documented way: their data
// schemas were added to the pinned registry snapshot, so `sectionFor` places
// them and `sealConfigurationSecrets` vaults their key. This function is
// unchanged, and it admits them now because the catalogue does.
//
// KEEP IT AN INTERSECTION. A hard-coded list here would publish a type the
// next catalogue change removes, and that is the same defect in reverse.
func (h *Handler) admittedGlobalProviderTypes() []string {
	if h.catalog == nil {
		return nil
	}
	entries := h.catalog.PinnedEntries(GlobalProviderSection)
	types := make([]string, 0, len(entries))
	for _, entry := range entries {
		if configurationapp.CurrentProviderCredentialType(entry.Type) {
			types = append(types, entry.Type)
		}
	}
	return types
}

// admitsGlobalProviderType reports whether one type is on that list.
func (h *Handler) admitsGlobalProviderType(configType string) bool {
	for _, admitted := range h.admittedGlobalProviderTypes() {
		if admitted == configType {
			return true
		}
	}
	return false
}

// admitGlobalProviderType refuses a type this surface cannot publish safely.
//
// It is also what stops this route from being a general-purpose writer for the
// public project's whole configuration table: without it the same request
// authors a toolkit credential, a model row or a project context in a schema
// every tenant reads, under a permission granted for governance.
func (h *Handler) admitGlobalProviderType(
	w http.ResponseWriter, body map[string]any, required bool,
) bool {
	raw, present := body["type"]
	if !present {
		if required {
			apierr.WriteStatus(w, http.StatusBadRequest, "a provider type is required")
			return false
		}
		return true
	}
	configType, isString := raw.(string)
	if !isString || !h.admitsGlobalProviderType(configType) {
		// The message names the admitted set rather than only refusing, because
		// the refusal an operator most often hits is a type the gateway DOES
		// support and this deployment's catalogue does not describe — and
		// "unsupported" would send them looking in the wrong place.
		apierr.WriteStatus(w, http.StatusBadRequest,
			"this platform can publish credentials of these types only: "+
				strings.Join(h.admittedGlobalProviderTypes(), ", "))
		return false
	}
	return true
}

// requireGlobalRowSection refuses a {configID} that does not name a row of this
// surface's own section.
//
// WITHOUT IT EACH SURFACE WRITES THE WHOLE TABLE. The delegated Update and
// Delete address a row by id alone — `DELETE FROM p_1.configuration WHERE
// id = $1`, with no section predicate — so `DELETE /providers/{id}` given a
// MODEL's id deleted that model, `DELETE /platform_models/{id}` deleted a
// credential, and a PUT carrying only `data` (type is optional on an update, so
// the type check passes) overwrote a project_context or service_prompt row.
// Every one of those is a row in the public project, which every tenant reads.
//
// The listing was already scoped by its own `WHERE section = …`; these two verbs
// were not, and the file header's claim that this router "cannot read the public
// project's models, toolkit credentials or project context" was true of the read
// and false of the writes.
//
// A row in another section answers 404, not 403: which rows the public project
// holds outside this surface is not something this surface should disclose, and
// "not found here" is the accurate statement either way.
func (h *Handler) requireGlobalRowSection(
	w http.ResponseWriter, r *http.Request, allowed ...string,
) bool {
	configID := configurationPathID(r)
	if configID.Valid() {
		if section, found, err := h.globalRowSection(r.Context(), configID); found && err == nil {
			for _, want := range allowed {
				if section == want {
					return true
				}
			}
		}
	}
	apierr.WriteStatus(w, http.StatusNotFound, "configuration not found")
	return false
}

// globalRowSection reads one public-project row's `section`.
//
// The three-valued return is the point: a row that is THERE, a row that is
// NOT, and a read that FAILED are three different facts, and only the caller
// knows which of them its own response shape can express. Update and Delete
// answer 404 to all three, for the reason requireGlobalRowSection states; the
// two stored-row routes do not, because the executors behind them do not.
//
// It is shared by every verb of this surface that addresses a stored row, so
// the fence's QUERY exists once: a second copy would be where a later edit
// makes one surface's scoping disagree with another's.
func (h *Handler) globalRowSection(ctx context.Context, configID objectids.ConfigurationID) (string, bool, error) {
	schema := tenantschema.QuoteOrInvalid(h.publicProjectID.String())

	var section string
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		// COALESCE so a NULL section is a clean refusal rather than a scan
		// error logged as a failure: a row with no section belongs to no
		// surface, which is the same answer either way.
		`SELECT COALESCE(section, '') FROM %s.configuration WHERE id = $1`,
		schema), configID).Scan(&section)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		slog.ErrorContext(ctx, "global configuration section check failed",
			"schema", schema, "configuration_id", configID, "err", err)
		return "", false, err
	}
	return section, true, nil
}
