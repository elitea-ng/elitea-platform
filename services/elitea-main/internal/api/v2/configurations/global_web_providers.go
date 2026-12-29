package configurations

// Platform-wide web search provider keys — `/api/v2/console/web-providers`.
//
// ## What this is, and what it is not
//
// A web search provider key is a per-project credential (`tavily`,
// `firecrawl`, `brave_search`) that the freeze resolves for every web toolkit:
// the project's own, else a `shared = true` row of the PUBLIC project
// (application/configurations/web_providers_resolution.go). The platform policy
// that turns a provider on lives in the Configuration section `web_search`, and
// it has no key field.
//
// So a key for the whole platform is a row that already has a home, the same
// way a platform LLM credential is (global_providers.go). What was missing was
// a surface that an administrator can find: to publish a Tavily key they had to
// leave the console, switch to the public project, create the credential and
// tick "shared". This file is that surface and nothing more.
//
// ## It is the SAME write path, not a second one
//
// Every write delegates to this package's own Create, Update and Delete after
// rewriting the request, and the connection test delegates to the stored check,
// exactly as the LLM provider surface does. That is deliberate: those handlers
// carry the vault sealing that keeps a key out of the row, the web provider
// normalizer (one token of printable ASCII), the stored-row checks and the
// change hook that appends the audit event in the write's transaction. A
// parallel copy would have to be right about all of it, forever.
//
// The rewrite is three things and no more:
//
//  1. the project is the public project — the caller never names one;
//  2. `shared` is true — a platform key that is not shared is invisible to every
//     project, including the one holding it;
//  3. the type is one of tavily, firecrawl, brave_search. Shodan is refused with
//     its own fault code: its terms bar one account from serving every project,
//     so SharedConfigurationAllowed refuses it on save and the freeze ignores a
//     shared row of it. Accepting the write would store a row nobody reads.
//
// Which row is "the platform's key for a provider" is the one the freeze reads:
// the OLDEST shared row of the type in the public project
// (FindCurrentConfigurationByType). A write goes to that row, so an edit here
// always changes what agents use.
//
// ## A key never leaves the server
//
// The listing and every answer carry a status — set, sealed, admitted — and
// never a value, not even the `{{secret.NAME}}` reference. The delegated
// handlers answer with the stored row, so their answers are buffered here and
// replaced with this surface's own item; an error body that contains the key
// just sent is replaced as well. The connection test answers a closed
// vocabulary: a free-text message from the probe is never forwarded, because
// that text is written by code that holds the resolved key.
//
// ## Authorisation
//
// Central, administration mode, per route: the listing takes
// `llm.catalogue.view`, every other route `llm.catalogue.manage`, the gates the
// LLM provider surface uses (router.go builds both to accept
// `configuration.governance` too). This is the Models and spend catalogue: the
// key chooses which vendor account every project's agents spend on, which is
// the same kind of decision as a platform LLM credential. A narrower permission
// would split a duty that no deployment divides, and would need a migration to
// seed it for every installation.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// maxWebProviderBodyBytes bounds the body of a key write. A key is a few
// hundred bytes at most.
const maxWebProviderBodyBytes = 16 * 1024

// webProviderSurface is one provider this surface can hold a platform key
// for: the configuration type that stores the key, the id the platform policy
// (`web_search.enabled_providers`) knows it by, and the title and label of the
// row the first write creates.
type webProviderSurface struct {
	Type       string
	ProviderID string
	Label      string
	Title      string
}

// webProviderSurfaces are the providers a platform key can be set for, in the
// order the console lists them.
var webProviderSurfaces = []webProviderSurface{
	{Type: configurationapp.TavilyConfigurationType, ProviderID: "tavily", Label: "Tavily", Title: "platform_tavily"},
	{Type: configurationapp.FirecrawlConfigurationType, ProviderID: "firecrawl", Label: "Firecrawl", Title: "platform_firecrawl"},
	{Type: configurationapp.BraveSearchConfigurationType, ProviderID: "brave", Label: "Brave Search", Title: "platform_brave_search"},
}

func webProviderSurfaceFor(configurationType string) (webProviderSurface, bool) {
	for _, surface := range webProviderSurfaces {
		if surface.Type == configurationType {
			return surface, true
		}
	}
	return webProviderSurface{}, false
}

// WebProviderRoutes is the admin surface for platform-wide web search provider
// keys, each route behind its catalogue gate.
func (h *Handler) WebProviderRoutes(gates CatalogueGates) chi.Router {
	view, manage := gates.must("web providers")
	r := chi.NewRouter()
	r.With(view).Get("/", h.ListWebProviders)
	r.With(manage).Put("/{provider}", h.PutWebProviderKey)
	r.With(manage).Delete("/{provider}", h.DeleteWebProviderKey)
	r.With(manage).Post("/{provider}/test", h.TestWebProviderKey)
	return r
}

// WebProvider is one provider as the admin listing reports it. It carries no
// `data`: what an operator needs is whether a key is SET, never what it is.
type WebProvider struct {
	// Type is the configuration type that holds the key, and the {provider}
	// of the write routes.
	Type string `json:"type"`
	// ProviderID is the id `web_search.enabled_providers` knows the provider
	// by (the Brave type is `brave_search`, its id `brave`).
	ProviderID string `json:"provider_id"`
	Label      string `json:"label"`
	// PerProjectOnly is true for a provider whose terms bar a shared key
	// (Shodan): the surface lists it so the console can say so, and refuses
	// every write to it.
	PerProjectOnly bool `json:"per_project_only"`
	// Keyless is true for a provider that needs no key (DuckDuckGo instant
	// answers): it is only an enable switch, so it has no write route either.
	Keyless bool `json:"keyless"`
	// KeySet reports a stored platform key. Sealed is whether that key is in
	// the vault rather than in the row; an unsealed key is a finding.
	KeySet bool `json:"key_set"`
	Sealed bool `json:"sealed"`
	// StatusOK reads "in order": a key is set and sealed in the vault. It is
	// derived from the row's own data, not from the `status_ok` column: the
	// column is the AI provider admission (provider_admission.go), which
	// manages no web provider row, so it stays false for every one of them
	// and nothing that reads a web key asks for it. False for a provider with
	// no row or no key.
	StatusOK  bool                      `json:"status_ok"`
	ConfigID  objectids.ConfigurationID `json:"config_id,omitzero"`
	UpdatedAt string                    `json:"updated_at,omitempty"`
}

// The listing's rows for the two providers that hold no platform key. They
// never read the table: nothing it could find there would be used.
func keylessWebProvider() WebProvider {
	return WebProvider{
		Type:       configurationapp.DuckDuckGoInstantConfigurationType,
		ProviderID: "ddg_instant",
		Label:      "DuckDuckGo instant answers",
		Keyless:    true,
	}
}

func shodanWebProvider() WebProvider {
	return WebProvider{
		Type:           configurationapp.ShodanConfigurationType,
		ProviderID:     "shodan",
		Label:          "Shodan",
		PerProjectOnly: true,
	}
}

const listWebProviderRowsSQL = `
	SELECT id, type, data, created_at, updated_at
	  FROM %s.configuration
	 WHERE type = ANY($1) AND shared = true
	 ORDER BY seq`

// webProviderTypes are the configuration types the surface reads and writes.
func webProviderTypes() []string {
	types := make([]string, 0, len(webProviderSurfaces))
	for _, surface := range webProviderSurfaces {
		types = append(types, surface.Type)
	}
	return types
}

func (h *Handler) publicSchemaIdentifier() string {
	return tenantschema.QuoteOrInvalid(h.publicProjectID.String())
}

// readWebProviders reads one report per provider: the oldest shared row of each
// type, which is the row the freeze resolves.
func (h *Handler) readWebProviders(ctx context.Context) ([]WebProvider, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(listWebProviderRowsSQL, h.publicSchemaIdentifier()), webProviderTypes())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	found := map[string]WebProvider{}
	for rows.Next() {
		var (
			id                   objectids.ConfigurationID
			configurationType    string
			data                 []byte
			createdAt, updatedAt *time.Time
		)
		if err := rows.Scan(&id, &configurationType, &data, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		if _, taken := found[configurationType]; taken {
			continue // the older row is the one the freeze reads
		}
		surface, ok := webProviderSurfaceFor(configurationType)
		if !ok {
			continue
		}
		item := webProviderReport(surface, data)
		item.ConfigID = id
		if stamp := updatedAt; stamp != nil {
			item.UpdatedAt = stamp.UTC().Format(time.RFC3339)
		} else if createdAt != nil {
			item.UpdatedAt = createdAt.UTC().Format(time.RFC3339)
		}
		found[configurationType] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	items := make([]WebProvider, 0, len(webProviderSurfaces)+2)
	for _, surface := range webProviderSurfaces {
		if item, ok := found[surface.Type]; ok {
			items = append(items, item)
			continue
		}
		items = append(items, WebProvider{Type: surface.Type, ProviderID: surface.ProviderID, Label: surface.Label})
	}
	return append(items, keylessWebProvider(), shodanWebProvider()), nil
}

// webProviderReport reports a row's key as booleans. Only `api_key` is looked
// at, so a field a later schema adds is never published by accident.
func webProviderReport(surface webProviderSurface, raw []byte) WebProvider {
	item := WebProvider{Type: surface.Type, ProviderID: surface.ProviderID, Label: surface.Label}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return item
	}
	key, _ := data["api_key"].(string)
	item.KeySet = strings.TrimSpace(key) != ""
	item.Sealed = item.KeySet && strings.HasPrefix(strings.TrimSpace(key), "{{secret.")
	item.StatusOK = item.Sealed
	return item
}

func (h *Handler) webProviderStoreReady(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	return h.pinPublicProject(w, r)
}

// ListWebProviders serves GET /console/web-providers.
func (h *Handler) ListWebProviders(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.webProviderStoreReady(w, r); !ok {
		return
	}
	items, err := h.readWebProviders(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "list web providers failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": len(items), "public_project_id": h.publicProjectID,
	})
}

// admitWebProviderType resolves {provider}. Shodan answers its fault code, any
// other unknown name 404.
func (h *Handler) admitWebProviderType(w http.ResponseWriter, r *http.Request) (webProviderSurface, bool) {
	name := chi.URLParam(r, "provider")
	if name == configurationapp.ShodanConfigurationType {
		httperr.Write(w, r, slog.Default(), http.StatusUnprocessableEntity,
			faults.New(faults.ToolkitWebProviderNotShareable, errors.New("shodan has no platform key")))
		return webProviderSurface{}, false
	}
	surface, ok := webProviderSurfaceFor(name)
	if !ok {
		apierr.WriteStatus(w, http.StatusNotFound, "unknown web search provider")
		return webProviderSurface{}, false
	}
	return surface, true
}

// platformWebProviderRow is the row the freeze reads for one type, found
// again by the same ordering.
func (h *Handler) platformWebProviderRow(ctx context.Context, configurationType string) (objectids.ConfigurationID, bool, error) {
	var id objectids.ConfigurationID
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.configuration WHERE type = $1 AND shared = true ORDER BY seq LIMIT 1`,
		h.publicSchemaIdentifier()), configurationType).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ConfigurationID{}, false, nil
	}
	if err != nil {
		return objectids.ConfigurationID{}, false, err
	}
	return id, true, nil
}

// bufferedResponse captures a delegated handler's answer so this surface can
// replace it with its own.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newBufferedResponse() *bufferedResponse {
	return &bufferedResponse{header: http.Header{}, status: http.StatusOK}
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }

// writeWebProviderRefusal forwards a delegated refusal. The delegated body is
// an `{"error": ...}` the handler wrote about the request, not about the
// stored row, but the one thing this surface promises is that a key is never
// echoed: a body that contains the key just sent is replaced.
// bodyCarriesSecret reports whether a body holds the key as sent or as a JSON
// string would carry it: encoding/json escapes quotes, backslashes and the
// HTML characters, so the raw bytes alone would miss a key that has one.
func bodyCarriesSecret(body []byte, secret string) bool {
	if bytes.Contains(body, []byte(secret)) {
		return true
	}
	escaped, err := json.Marshal(secret)
	if err != nil || len(escaped) < 2 {
		return false
	}
	return bytes.Contains(body, escaped[1:len(escaped)-1])
}

func writeWebProviderRefusal(w http.ResponseWriter, delegated *bufferedResponse, secret string) {
	body := delegated.body.Bytes()
	if secret != "" && bodyCarriesSecret(body, secret) {
		apierr.WriteStatus(w, delegated.status, "the key was refused")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(delegated.status)
	_, _ = w.Write(body)
}

// putWebProviderRequest is the body of a key write: the key and nothing else.
type putWebProviderRequest struct {
	APIKey string `json:"api_key"`
}

// PutWebProviderKey serves PUT /console/web-providers/{provider}: set or replace
// the platform key of one provider.
func (h *Handler) PutWebProviderKey(w http.ResponseWriter, r *http.Request) {
	surface, ok := h.admitWebProviderType(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxWebProviderBodyBytes+1))
	if err != nil || len(raw) > maxWebProviderBodyBytes {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var body putWebProviderRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// A reference such as {{secret.NAME}} would let a key write name any secret
	// of the public project's vault and send it to the vendor, so only a
	// literal key is accepted here.
	key, valid := configurationapp.NormalizeWebProviderAPIKey(body.APIKey)
	if !valid || strings.Contains(key, "{{") {
		apierr.WriteStatus(w, http.StatusBadRequest, "api_key must be one token of printable characters")
		return
	}
	request, ok := h.webProviderStoreReady(w, r)
	if !ok {
		return
	}

	id, found, err := h.platformWebProviderRow(r.Context(), surface.Type)
	if err != nil {
		slog.ErrorContext(r.Context(), "web provider row read failed", "type", surface.Type, "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return
	}

	// The first write of a provider creates its row under a fixed title, which
	// the table keeps UNIQUE (configuration_elitea_title_key): of two admins
	// who save the first key together, one creates the row and the other's
	// create is refused. The refused one is then an ordinary replace of the
	// row the first created, so it is retried once as an update.
	delegated, status := h.putWebProviderRow(w, request, surface, key, id, found)
	if delegated == nil {
		return
	}
	if delegated.status >= http.StatusMultipleChoices && !found {
		if again, exists, err := h.platformWebProviderRow(r.Context(), surface.Type); err == nil && exists {
			delegated, status = h.putWebProviderRow(w, request, surface, key, again, true)
			if delegated == nil {
				return
			}
		}
	}
	if delegated.status >= http.StatusMultipleChoices {
		writeWebProviderRefusal(w, delegated, key)
		return
	}
	h.writeWebProvider(w, r, surface, status)
}

// putWebProviderRow runs one delegated create (no row yet) or update of the
// platform row and returns the buffered answer and the status the surface
// reports on success. It returns nil when it already answered the caller.
func (h *Handler) putWebProviderRow(
	w http.ResponseWriter, request *http.Request, surface webProviderSurface, key string, id objectids.ConfigurationID, found bool,
) (*bufferedResponse, int) {
	// The data object holds the key alone: that is the whole row of these
	// types, and the delegated update writes `data` whole.
	delegatedBody := map[string]any{"shared": true, "data": map[string]any{"api_key": key}}
	status := http.StatusOK
	operation := ""
	if found {
		chi.RouteContext(request.Context()).URLParams.Add("configID", id.String())
	} else {
		status = http.StatusCreated
		operation = globalProviderCreated
		delegatedBody["type"] = surface.Type
		delegatedBody["elitea_title"] = surface.Title
		delegatedBody["label"] = surface.Label
	}
	encoded, ok := encodeGlobalBody(w, request, delegatedBody)
	if !ok {
		return nil, 0
	}
	encoded = h.withGlobalProviderEvent(encoded, globalProviderFields(delegatedBody, operation))

	delegated := newBufferedResponse()
	if found {
		h.Update(delegated, encoded)
	} else {
		h.Create(delegated, encoded)
	}
	return delegated, status
}

func (h *Handler) DeleteWebProviderKey(w http.ResponseWriter, r *http.Request) {
	surface, ok := h.admitWebProviderType(w, r)
	if !ok {
		return
	}
	request, ok := h.webProviderStoreReady(w, r)
	if !ok {
		return
	}
	// A key set by hand before this surface existed can leave more than one
	// shared row of the type. Withdrawing the platform key withdraws all of
	// them, in ONE transaction: the listing shows the oldest remaining row, and
	// a key that stays in force after "Remove key" is the one the operator
	// meant to withdraw. Either every row and its vault secrets are gone and
	// every audit event is written, or none is.
	withEvent := h.withGlobalProviderEvent(request, []string{globalProviderDeleted})
	rows, err := h.deleteSharedWebProviderRows(withEvent.Context(), surface.Type)
	if errors.Is(err, errTooManyWebProviderRows) {
		apierr.WriteStatus(w, http.StatusConflict, "too many shared rows for this provider")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "web provider delete failed", "type", surface.Type, "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if len(rows) == 0 {
		apierr.WriteStatus(w, http.StatusNotFound, "no platform key is set for this provider")
		return
	}
	for _, row := range rows {
		h.announceCredentialRow(r.Context(), h.publicProjectID, row.section, row.id)
	}
	w.WriteHeader(http.StatusNoContent)
}

var errTooManyWebProviderRows = errors.New("too many shared rows for one web provider")

type deletedWebProviderRow struct {
	id      objectids.ConfigurationID
	section string
}

// deleteSharedWebProviderRows deletes every shared row of one type in the
// public project, with the vault secrets only those rows referenced and one
// audit event per row, in a single transaction. It counts first and refuses a
// type with more rows than maxWebProviderRowsPerType before deleting any.
func (h *Handler) deleteSharedWebProviderRows(ctx context.Context, configurationType string) ([]deletedWebProviderRow, error) {
	schema := h.publicSchemaIdentifier()
	var deleted []deletedWebProviderRow
	err := h.inConfigurationTx(ctx, func(tx pgx.Tx) error {
		deleted = nil
		var count int
		if err := tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT count(*) FROM %s.configuration WHERE type = $1 AND shared = true`, schema), configurationType).Scan(&count); err != nil {
			return err
		}
		if count > maxWebProviderRowsPerType {
			return errTooManyWebProviderRows
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(
			`DELETE FROM %s.configuration WHERE type = $1 AND shared = true
			 RETURNING id, section, COALESCE(data, '{}'::jsonb)`, schema), configurationType)
		if err != nil {
			return err
		}
		type removed struct {
			row  deletedWebProviderRow
			data []byte
		}
		var gone []removed
		for rows.Next() {
			var item removed
			if err := rows.Scan(&item.row.id, &item.row.section, &item.data); err != nil {
				rows.Close()
				return err
			}
			gone = append(gone, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, item := range gone {
			if err := h.purgeOrphanedHiddenSecrets(ctx, tx, schema, h.publicProjectID, hiddenSecretReferencesIn(item.data)); err != nil {
				return err
			}
			if err := securityaudit.RunChangeHook(ctx, tx, item.row.id.String()); err != nil {
				return err
			}
			deleted = append(deleted, item.row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

// maxWebProviderRowsPerType bounds the rows one withdrawal removes: a type
// with more shared rows than this is not a state this surface is meant to fix.
const maxWebProviderRowsPerType = 20

func (h *Handler) writeWebProvider(w http.ResponseWriter, r *http.Request, surface webProviderSurface, status int) {
	items, err := h.readWebProviders(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "web provider re-read failed", "type", surface.Type, "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
		return
	}
	for _, item := range items {
		if item.Type == surface.Type {
			writeJSON(w, status, item)
			return
		}
	}
	apierr.WriteStatus(w, http.StatusInternalServerError, "internal server error")
}

// webProviderTestMessages is the whole vocabulary of the connection test's
// answer. The probe's own message is never forwarded: it is written by code
// that holds the resolved key.
var webProviderTestMessages = map[string]string{
	ToolkitCheckReasonOK:         "The key works.",
	ToolkitCheckReasonAuthFailed: "The provider refused this key.",
	ToolkitCheckReasonUnreachable: "The platform could not reach the provider. " +
		"Check that the provider's host is allowed for outbound calls.",
	ToolkitCheckReasonUnsupportedType: "This provider cannot be tested from the console.",
}

const webProviderTestFallbackMessage = "Could not verify the key right now. Try again."

// TestWebProviderKey serves POST /console/web-providers/{provider}/test: the
// stored check of the platform key, with the key read server-side and never
// sent by the caller.
func (h *Handler) TestWebProviderKey(w http.ResponseWriter, r *http.Request) {
	surface, ok := h.admitWebProviderType(w, r)
	if !ok {
		return
	}
	request, ok := h.webProviderStoreReady(w, r)
	if !ok {
		return
	}
	id, found, err := h.platformWebProviderRow(r.Context(), surface.Type)
	if err != nil {
		slog.ErrorContext(r.Context(), "web provider row read failed", "type", surface.Type, "err", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": webProviderTestFallbackMessage})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"success": false, "message": "No platform key is set for this provider.",
		})
		return
	}
	chi.RouteContext(request.Context()).URLParams.Add("configID", id.String())
	delegated := newBufferedResponse()
	h.CheckStoredConnection(delegated, request)

	var answer struct {
		Success bool   `json:"success"`
		Reason  string `json:"reason"`
	}
	if json.Unmarshal(delegated.body.Bytes(), &answer) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": webProviderTestFallbackMessage})
		return
	}
	message, known := webProviderTestMessages[answer.Reason]
	if !known {
		message = webProviderTestFallbackMessage
	}
	if answer.Success && delegated.status == http.StatusOK {
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "reason": answer.Reason, "message": message})
		return
	}
	reason := answer.Reason
	if !known {
		reason = ""
	}
	writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "reason": reason, "message": message})
}
