package nativeauth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The admin registry editor (the `native_clients` Configuration section's
// managed surface). The router gates every route on
// `configuration.native_clients` in the administration mode (coordinator
// decision 6, granted by shared 0141).
//
//	GET    /api/v2/admin/native_clients/administration
//	PUT    /api/v2/admin/native_clients/administration/{client_id}
//	DELETE /api/v2/admin/native_clients/administration/{client_id}

// AdminClientRow is one row of the admin list.
type AdminClientRow struct {
	domain.Client
	ActiveDevices int64 `json:"active_devices"`
}

// AdminList answers the effective registry with each client's live devices.
func (h *Handler) AdminList(w http.ResponseWriter, r *http.Request) {
	clients, err := h.cfg.Registry.Clients(r.Context())
	if err != nil {
		h.adminUnavailable(w, r, err)
		return
	}
	counts, err := h.cfg.Store.ActiveDeviceCounts(r.Context())
	if err != nil {
		h.adminUnavailable(w, r, err)
		return
	}
	rows := make([]AdminClientRow, 0, len(clients))
	for _, client := range clients {
		rows = append(rows, AdminClientRow{Client: client, ActiveDevices: counts[client.ClientID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": rows})
}

type adminClientBody struct {
	DisplayName  *string  `json:"display_name"`
	RedirectURIs []string `json:"redirect_uris"`
	Enabled      *bool    `json:"enabled"`
	// MinClientVersion is optional; absent or "" sets no per-client minimum.
	MinClientVersion *string `json:"min_client_version"`
	// Kind is optional: absent keeps the kind of a registered client and is
	// `app` for a new one. The kind of a registered client never changes.
	Kind *string `json:"kind"`
	// MetadataDocumentURL is optional, for an `mcp` client; absent keeps the
	// stored one, "" removes it.
	MetadataDocumentURL *string `json:"metadata_document_url"`
}

// client is the client the save asks for, on top of the registered one.
func (body adminClientBody) client(clientID string, current domain.Client, registered bool) domain.Client {
	client := domain.Client{ClientID: clientID, RedirectURIs: body.RedirectURIs, Enabled: true, Kind: domain.KindApp}
	if registered {
		client.Kind, client.MetadataDocumentURL = current.EffectiveKind(), current.MetadataDocumentURL
	}
	if body.Kind != nil {
		client.Kind = strings.TrimSpace(*body.Kind)
	}
	if body.MetadataDocumentURL != nil {
		client.MetadataDocumentURL = strings.TrimSpace(*body.MetadataDocumentURL)
	}
	if body.DisplayName != nil {
		client.DisplayName = *body.DisplayName
	}
	if body.Enabled != nil {
		client.Enabled = *body.Enabled
	}
	if body.MinClientVersion != nil {
		client.MinClientVersion = strings.TrimSpace(*body.MinClientVersion)
	}
	return client
}

// AdminSave upserts a DB-layer client. Invalid input is a 422 with a reason per
// field and per redirect URI. Disabling a client revokes its devices in the
// same transaction.
//
// A save of a client of the kind `mcp` that does more than switch it off asks
// more than this route's gate (ADR-0064 decision 4): no token and no elevation
// does it, the caller holds the global administrator's permission by a standing
// role, and it carries a reason. It raises platform.control_disabled in the
// transaction of the save.
func (h *Handler) AdminSave(w http.ResponseWriter, r *http.Request) {
	clientID := chi.URLParam(r, "clientID")
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var body adminClientBody
	if err := decoder.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request_body"})
		return
	}
	if h.cfg.PublicOrigin == "" {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "public_origin_required",
			"message": "set DEPLOYMENT_URL to this deployment's public origin before registering a native client: " +
				"it is the issuer every native sign-in carries",
		})
		return
	}
	// The registry is cached for a few seconds per server; the classification
	// below decides on the client as it is stored now.
	h.cfg.Registry.Invalidate()
	clients, err := h.cfg.Registry.Clients(r.Context())
	if err != nil {
		h.adminUnavailable(w, r, err)
		return
	}
	var current domain.Client
	at := slices.IndexFunc(clients, func(c domain.Client) bool { return c.ClientID == clientID })
	registered := at >= 0
	if registered {
		current = clients[at]
	}
	client := body.client(clientID, current, registered)
	if registered && client.Kind != current.EffectiveKind() {
		writeAdminFault(w, r, http.StatusConflict, "client_kind_fixed", faults.NativeAuthClientKindFixed)
		return
	}
	mcp := client.Kind == domain.KindMCP
	if registered && mcp && disablesOnly(body, current) {
		client = current
		client.Enabled = false
	}
	onlyOff := registered && !client.Enabled && disablesOnly(body, current)
	var record []func(context.Context, pgx.Tx, bool) error
	if adminaccess.NativeClientSaveAction(mcp, onlyOff) == adminaccess.OutcomeWiden {
		if h.refusesAgentClientSave(w, r) {
			return
		}
		record = append(record, func(ctx context.Context, tx pgx.Tx, created bool) error {
			return h.cfg.RecordAgentClientSaved(ctx, tx, clientID, created, userref.Ref(callerID(r)))
		})
	}
	if url := client.MetadataDocumentURL; url != "" && slices.ContainsFunc(clients, func(c domain.Client) bool {
		return c.ClientID != clientID && c.MetadataDocumentURL == url
	}) {
		writeClientReasons(w, map[string]string{"metadata_document_url": "another client names this metadata document"})
		return
	}
	revoked, err := h.cfg.Store.UpsertClient(r.Context(), client, callerID(r), record...)
	if errors.Is(err, domain.ErrClientKindFixed) {
		writeAdminFault(w, r, http.StatusConflict, "client_kind_fixed", faults.NativeAuthClientKindFixed)
		return
	}
	var invalid *domain.ClientValidationError
	if errors.As(err, &invalid) {
		writeClientReasons(w, invalid.Reasons)
		return
	}
	if err != nil {
		h.adminUnavailable(w, r, err)
		return
	}
	h.cfg.Registry.Invalidate()
	action := "Native client saved: " + clientID
	if !client.Enabled {
		action = "Native client disabled: " + clientID
	}
	audit.Annotate(r.Context(), audit.Annotation{
		Action: action, EntityType: "native_client", EntityName: clientID,
	})
	writeJSON(w, http.StatusOK, map[string]any{"client_id": clientID, "revoked_devices": revoked})
}

func writeClientReasons(w http.ResponseWriter, reasons map[string]string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid_native_client", "reasons": reasons})
}

// refusesAgentClientSave applies the rules of a save that registers, enables or
// changes an `mcp`-kind client, writes the refusal and answers true when one
// refuses. A handler that was not given what a rule needs refuses.
func (h *Handler) refusesAgentClientSave(w http.ResponseWriter, r *http.Request) bool {
	const pattern, action = adminaccess.NativeClientSavePattern, adminaccess.OutcomeWiden
	if adminaccess.RefuseToken(w, r, http.MethodPut, pattern, action) ||
		adminaccess.RestrictElevation(w, r, http.MethodPut, pattern, action) {
		return true
	}
	if h.cfg.Permissions == nil || h.cfg.RecordAgentClientSaved == nil {
		h.adminUnavailable(w, r, errors.New("the rules of an agent client save are not composed"))
		return true
	}
	user, _ := auth.UserFromContext(r.Context())
	standing, err := auth.ResolveStandingAdministration(r.Context(), h.cfg.Permissions, user)
	if err != nil && !errors.Is(err, auth.ErrPermissionDenied) {
		h.adminUnavailable(w, r, err)
		return true
	}
	if err != nil || !slices.Contains(standing.Permissions, adminaccess.AdminAuthUsersSuperAdmin) {
		middleware.SignalAuthzDenied(r, auth.PermissionModeAdministration, adminaccess.AdminAuthUsersSuperAdmin)
		writeAdminFault(w, r, http.StatusForbidden, "forbidden", faults.NativeAuthAgentClientPermission)
		return true
	}
	if audit.ReasonCodeFromContext(r.Context()) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "a save of an MCP client needs a reason_code", "code": adminaccess.CodeReasonRequired,
		})
		return true
	}
	return false
}

// disablesOnly reports a save that switches the client off and changes no other
// field it names.
func disablesOnly(body adminClientBody, current domain.Client) bool {
	return body.Enabled != nil && !*body.Enabled &&
		(body.DisplayName == nil || *body.DisplayName == current.DisplayName) &&
		(body.RedirectURIs == nil || slices.Equal(body.RedirectURIs, current.RedirectURIs)) &&
		(body.MinClientVersion == nil || strings.TrimSpace(*body.MinClientVersion) == current.MinClientVersion) &&
		(body.MetadataDocumentURL == nil || strings.TrimSpace(*body.MetadataDocumentURL) == current.MetadataDocumentURL)
}

func writeAdminFault(w http.ResponseWriter, r *http.Request, status int, reason string, code faults.Code) {
	slog.WarnContext(r.Context(), "native clients admin: the save was refused", "code", string(code))
	writeJSON(w, status, map[string]string{"error": reason, "message": code.Sentence(), "code": string(code)})
}

// AdminDelete removes a DB-layer client and revokes its devices. A file entry
// with the same id applies again afterwards.
func (h *Handler) AdminDelete(w http.ResponseWriter, r *http.Request) {
	clientID := chi.URLParam(r, "clientID")
	revoked, err := h.cfg.Store.DeleteClient(r.Context(), clientID, callerID(r))
	if errors.Is(err, domain.ErrClientNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		h.adminUnavailable(w, r, err)
		return
	}
	h.cfg.Registry.Invalidate()
	audit.Annotate(r.Context(), audit.Annotation{
		Action: "Native client removed: " + clientID, EntityType: "native_client", EntityName: clientID,
	})
	writeJSON(w, http.StatusOK, map[string]any{"client_id": clientID, "revoked_devices": revoked})
}

func (h *Handler) adminUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "native clients admin: store did not answer", "err", err)
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store_unavailable"})
}

func callerID(r *http.Request) objectids.UserID {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return objectids.UserID{}
	}
	id, resolved := user.OwningUserID()
	if !resolved {
		return objectids.UserID{}
	}
	return id
}

/* ── the discovery seam ─────────────────────────────────────────────────── */

// NativeAuth implements v2discovery.NativeAuthSource: the endpoints while at
// least one client is enabled, nil otherwise (`native_auth: null`).
func (h *Handler) NativeAuth(ctx context.Context, origin string) (*v2discovery.NativeAuth, error) {
	enabled, err := h.cfg.Registry.AnyEnabled(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	issuer := h.cfg.PublicOrigin
	if issuer == "" {
		// Unreachable on a configured deployment: registering a client needs
		// DEPLOYMENT_URL. Publish nothing rather than an issuer the
		// authorization responses would not carry.
		return nil, nil
	}
	_ = origin
	return &v2discovery.NativeAuth{
		Issuer:                        issuer,
		AuthorizationEndpoint:         issuer + AuthorizePath,
		TokenEndpoint:                 issuer + TokenPath,
		RevocationEndpoint:            issuer + RevokePath,
		CodeChallengeMethodsSupported: []string{"S256"},
	}, nil
}
