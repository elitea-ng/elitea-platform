package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	v2branding "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/branding"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/cleanupjournal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkittargetreport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/buildinfo"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftapps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type Handler struct {
	// membership tells a user the bulk invite added to a project (issue
	// 3707, membership_notify.go). Nil tells nobody.
	membership notifications.MembershipNotifier
	// memoryUsers journals the removal of a deleted user's personal memories;
	// nil when the deployment keeps none in the vector store.
	memoryUsers MemoryUserJournal
	// signalEraser erases a deleted user's security signals in the account
	// delete's transaction (ADR-0058 E0.7d1); nil erases nothing (unit
	// fixtures). The composition root always wires it.
	signalEraser SignalEraser
	// routeRecipients removes a deleted user from the security signal
	// notification routes in the same transaction (ADR-0058 E5.6a); nil
	// touches no route (unit fixtures). The router always wires it.
	routeRecipients RouteRecipientEraser
	// seedTable is set once elitea_auth.admin_role_seeds has been seen
	// (roles_crud.go, seededRoles).
	seedTable   atomic.Bool
	pool        *pgxpool.Pool
	resolver    auth.PermissionResolver
	suggestions ToolkitRegistrySource

	// maintenanceState reads the maintenance window in place of pool for
	// GET /console/maintenance/{mode} (WithMaintenanceState); nil reads pool.
	maintenanceState func(context.Context) (platformconfig.Maintenance, error)

	// The brand-pack resolver the Branding surface reads and invalidates
	// (branding.go). Nil unless WithBranding is applied.
	branding BrandingResolver
	// nativePolicy is the cached native client policy a save of the
	// native_client_policy section invalidates (native_client_policy.go).
	nativePolicy PolicyInvalidator
	// sessionPolicy and runCaps are the cached run-safety sections a save
	// drops (run_safety.go).
	sessionPolicy SectionInvalidator
	runCaps       SectionInvalidator
	// delegation is the cached delegation policy a save drops
	// (delegation.go).
	delegation SectionInvalidator
	// delegationReview is the review queue and scan of the delegation grants
	// that await review (delegation_review.go).
	delegationReview DelegationReviewSource
	// approvalPolicy is the cached approval policy a save drops
	// (approval_policy.go).
	approvalPolicy SectionInvalidator
	// webhookGrants ends the webhook grants a save of approvals.webhook_grants
	// no longer allows (approvals_webhook_grants.go).
	webhookGrants WebhookGrantLapser
	// contentControls is the cached content controls (ADR-0043) a save of
	// ai_disclosure, platform_preamble or approval_policy drops
	// (content_controls.go).
	contentControls SectionInvalidator
	// securitySignalOverrides is the severity override cache a security_signals
	// save drops (ADR-0058 decision 8).
	securitySignalOverrides SectionInvalidator
	// securityNotice is the blocked notice settings cache of this
	// replica's notices route (ADR-0058 E6.1b) a security_signals save drops.
	securityNotice SectionInvalidator
	// agentTools is the cached agents section (ADR-0050 decision 3) a save
	// of it drops (agent_tools.go).
	agentTools SectionInvalidator
	// cloudExecutorEncryption is the startup answer for the cloud executor's
	// storage encryption at rest ("confirmed", "attested", "refused"; empty
	// when the handoff is not composed). See WithCloudExecutorEncryption.
	cloudExecutorEncryption string
	// The brand asset store the upload route writes (branding.go). Nil unless
	// WithBrandingAssets is applied with an available store.
	brandingAssets *v2branding.AssetStore
	// Outbound e-mail (branding.go, user_invite.go). Nil unless WithMailer is
	// applied; invites then report `invitation_delivered: false`.
	mailer Mailer
	// The branding package service (branding.go, ADR-0024 decision 9). Nil
	// unless WithBrandingPackages is applied; the routes then answer 503.
	packages BrandingPackages
	// The pre-built MCP server catalogue and the vault its client secrets are
	// sealed into (mcp_prebuilt.go). Both nil unless WithPrebuiltMCPCatalogue
	// is applied, and the catalogue routes answer 503 while either is.
	prebuiltMCP      prebuiltCatalogue
	prebuiltMCPVault PrebuiltSecretStore
	// The typed identity provider definitions and the vault their secrets are
	// sealed into (identity_providers.go). Both nil unless
	// WithIdentityProviders is applied, and those routes answer 503 while
	// either is.
	identityProviders     IdentityProviderStore
	identityProviderVault IdentityProviderSecretStore
	// Outbound e-mail SETTINGS — the store the E-mail page writes and the
	// resolver that merges it over the environment defaults (email.go, gap
	// G7). Both nil unless WithEmailSettings is applied, and those routes
	// answer 503 while either is. Distinct from `mailer` above: that one
	// SENDS, these two say what it sends through.
	emailSettings EmailSettingsStore
	emailResolver EmailSettingsResolver
	// The authored SCIM group bindings (scim_group_bindings.go). Nil unless
	// WithSCIMGroupBindings is applied, and those routes answer 503 while it
	// is — never an empty list, which would read as "no group is bound".
	scimGroupBindings SCIMGroupBindingStore
	// The dedicated SCIM client credentials (scim_clients.go, shared migration
	// 0134). Nil unless WithSCIMClients is applied, and those routes answer
	// 503 while it is.
	scimClients SCIMClientStore
	// The toolkit TYPE availability policy behind `Admin › Toolkits`
	// (toolkit_types.go, shared migration 0114). Nil unless
	// WithToolkitTypePolicy is applied, and those routes answer 503 while it
	// is. It never degrades to an in-memory decision: a control that accepts a
	// decision and forgets it leaves the operator believing a type is off.
	toolkitTypePolicy ToolkitTypePolicyStore
	// The toolkit target report (toolkit_target_report.go). Both nil unless
	// WithToolkitTargetReport is applied, and the route answers 503 while so.
	targetReportGate   *connectorapproval.Gate
	targetReportSource toolkittargetreport.Source
	// The platform's own background jobs behind `Admin › Tasks`
	// (background_jobs.go). Nil unless WithBackgroundJobs is applied, and the
	// routes answer 503 while it is — never an empty list, which would read
	// as "nothing is running" when the truth is "this cannot be seen".
	backgroundJobs BackgroundJobsStore
	// The evaluation-run half of the Tasks page's cancel (background_jobs.go).
	// Nil unless WithEvalRunCancel is applied; an eval row's cancel then
	// answers 503 while every other kind still stops.
	evalRunCancel EvalRunCanceller
	// The personal-access-token expiry producer behind the Tasks page's
	// run-now route (pat_expiry_notices.go). Nil unless
	// WithPATExpiryNotifier is applied, and the route answers 503 while it is
	// — never 200 with zero produced, which would read as "nobody was due".
	patExpiryNotifier PATExpiryNotifier
	// The recurring-routine registry behind `Admin › Schedules`
	// (platform_routines.go). Nil unless WithPlatformRoutines is applied, and
	// the routes answer 503 while it is.
	platformRoutines PlatformRoutineStore
	// The Microsoft Default app registry (microsoft_oauth_apps.go, shared
	// migration 0255): the store, the egress-guarded client a Test reads Entra's
	// metadata with, and the deployment's public origin. Nil store unless
	// WithMicrosoftApps is applied, and the routes answer 503 while it is.
	microsoftApps   MicrosoftAppStore
	microsoftDoer   microsoftapps.HTTPDoer
	microsoftOrigin string
	// The administrator export sinks (audit_export_sinks.go, ADR-0058
	// E4.3b): nil unless WithAuditExportSinks is applied, and every route
	// answers 503 sink_store_unavailable while it is.
	auditSinks AuditExportSinks

	// accessAudit appends the admin.access.changed events of the role write
	// paths in their transactions (ADR-0059 R1.5, access_events.go).
	accessAudit securityaudit.Appender
	// now is the clock of the time-dependent rules (the break-glass approval
	// switch, break_glass.go); nil is time.Now. See WithClock.
	now func() time.Time
}

// Option configures a Handler at construction time.
type Option func(*Handler)

// MemoryUserJournal is cleanupjournal's one interface (worker unit M9).
type MemoryUserJournal = cleanupjournal.MemoryUserJournal

// WithMemoryUserJournal wires the journal a user deletion writes to (project 0:
// every project). Unwired, nothing is journaled.
func WithMemoryUserJournal(journal MemoryUserJournal) Option {
	return func(h *Handler) {
		if usable := cleanupjournal.UsableMemoryUserJournal(journal); usable != nil {
			h.memoryUsers = usable
		}
	}
}

// SignalEraser erases deleted users' security signals inside the
// transaction that deletes the accounts (securitysignal.Eraser, ADR-0058
// E0.7d1). An error rolls the whole delete back.
type SignalEraser interface {
	EraseUsers(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) (securitysignal.Erasure, error)
}

// WithSignalEraser wires the eraser the account delete calls. Unwired,
// nothing is erased (unit fixtures only).
func WithSignalEraser(eraser SignalEraser) Option {
	return func(h *Handler) {
		if eraser != nil {
			h.signalEraser = eraser
		}
	}
}

// RouteRecipientEraser removes deleted users from the security signal
// notification routes, with their deliveries and counters, inside the
// transaction that deletes the accounts (notify.RecipientEraser, ADR-0058
// E5.6a). An error rolls the whole delete back.
type RouteRecipientEraser interface {
	EraseRouteRecipients(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) error
}

// WithRouteRecipientEraser wires the route step of the account delete.
// Unwired, the routes are not touched (unit fixtures only).
func WithRouteRecipientEraser(eraser RouteRecipientEraser) Option {
	return func(h *Handler) {
		if eraser != nil {
			h.routeRecipients = eraser
		}
	}
}

// WithPermissionResolver supplies the resolver the WRITE handlers in users.go
// use for their own, finer-grained checks — specifically the `super_admin`
// escalation guard, which the route-level middleware cannot express because it
// depends on the request body and on the TARGET user's current roles.
//
// Route middleware still gates every write on `admin.auth.users`; this resolver
// is an ADDITIONAL server-side check, never a replacement for it. Fail-closed:
// when it is nil, the escalation-sensitive branches answer 403 rather than
// proceeding unchecked.
func WithPermissionResolver(resolver auth.PermissionResolver) Option {
	return func(h *Handler) { h.resolver = resolver }
}

// WithToolkitRegistry supplies the toolkit registry behind
// `GET /console/plugin_config_suggestions/{mode}/{key}` — see config_suggestions.go.
// Unassigned, the two toolkit sources report that this deployment cannot
// enumerate them, rather than answering an empty list.
func WithToolkitRegistry(source ToolkitRegistrySource) Option {
	return func(h *Handler) {
		// A nil interface is not stored, so an unwired composition root leaves
		// the field nil rather than boxing one. A nil POINTER inside a non-nil
		// interface still gets past this, which is why the handler also treats an
		// empty registry as no registry — see toolkitRegistryTypes.
		if source == nil {
			return
		}
		h.suggestions = source
	}
}

// WithMaintenanceState reads the maintenance window through state instead of
// the platform_settings rows of the pool, the reader the maintenance gate
// takes (api.RouterConfig.MaintenanceState). Nil keeps the pool read.
func WithMaintenanceState(state func(context.Context) (platformconfig.Maintenance, error)) Option {
	return func(h *Handler) { h.maintenanceState = state }
}

func NewHandler(pool *pgxpool.Pool, options ...Option) *Handler {
	handler := &Handler{pool: pool, accessAudit: defaultAccessAppender()}
	for _, option := range options {
		option(handler)
	}
	return handler
}

// SystemInfo answers `GET /console/system_info/{mode}` and its ungated
// `GET /console/system_info/prompt_lib` sibling (issue #892, option (a) of the
// two the issue named).
//
// # Why this used to be a permanent 501
//
// The legacy `system_info` reports the versions of six NAMED plugins —
// elitea_core, admin, notifications, configurations, sdk_plugin and
// indexer_worker — read out of `self.module.remote_runtimes`, the registry of
// runtimes that announced themselves on the Arbiter bus in the last 60 seconds
// (legacy/plugins/admin/api/v2/system_info.py). It is a FLEET inventory: the
// answer names other processes, not the process that serves the request.
// AGENTS.md names legacy plugin loading and
// Arbiter transport as things the target architecture does not preserve, so
// this service loads no plugins and has no such fleet to ask — that part of
// the legacy answer has no equivalent here and never will, and this handler
// must not invent one (#219: it once answered 200 with a hardcoded
// `elitea_core`/ `auth` map at a literal "2.0.0", in the wrong shape besides —
// the legacy runtime returns `plugins` as an ARRAY, not an object — so it
// rendered as nothing and nobody noticed).
//
// # What changed
//
// The 501 was never really about the fleet question; it was that this route
// answered NOTHING, because this service ALSO had no build-version plumbing
// for the one thing it genuinely can report about itself. That gap is closed:
// `internal/buildinfo` carries a `Version` set at build time by `-ldflags -X`
// (see services/elitea-main/Containerfile, which used to declare
// `ARG VERSION=dev` and never use it), and `elitea_runtime.schema_migrations`
// (internal/infra/db/migrate/ledger.go) already records the highest applied
// shared-scope migration version — a fact this process's own database
// connection can read directly, no fleet bus required.
//
// So the route now reports two REAL, LOCAL facts — this binary's own release
// version and the schema version its database is running — as `components`,
// in the same `[{name, version}]` shape the legacy runtime used, so the
// existing Help Center tooltip rendering needs no reshaping. It still reports
// NOTHING about plugins, workers or the gateway: this service has no fleet
// telemetry for any of those, and a `components` entry that named one without a
// real source would be exactly the #219 defect again in new clothes. That
// remains open (tracked in #892's follow-up), not faked here.
//
// The migration read degrades openly rather than failing the whole request:
// if the pool is nil (unit tests) or the query errors (a database blip), the
// response still carries `elitea-main`'s own version and simply omits the
// `migrations` entry — a fail-open choice, made for an informational tooltip
// rather than a security check.
func (h *Handler) SystemInfo(w http.ResponseWriter, r *http.Request) {
	components := []map[string]any{
		{"name": "elitea-main", "version": buildinfo.Version},
	}
	if head, ok := h.migrationHead(r.Context()); ok {
		components = append(components, map[string]any{
			"name":    "migrations",
			"version": fmt.Sprintf("%04d", head),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"components": components})
}

// migrationHead reads the highest applied shared-scope migration version out
// of elitea_runtime.schema_migrations. It reports (0, false) rather than an
// error when the pool is nil or the query fails: SystemInfo is an
// informational tooltip, not a health check, and a database blip here must
// not turn into a 500 on a page load.
func (h *Handler) migrationHead(ctx context.Context) (int64, bool) {
	if h.pool == nil {
		return 0, false
	}
	var head int64
	if err := h.pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM elitea_runtime.schema_migrations WHERE target_kind = 'shared'`,
	).Scan(&head); err != nil {
		slog.Warn("system_info: read migration head", "err", err)
		return 0, false
	}
	if head == 0 {
		return 0, false
	}
	return head, true
}

// ResourcesConfig, PluginConfigValues and PluginConfigValuesSave are implemented
// in config_values.go (unit A14). All three were stubs of the three shapes this
// unit exists to remove:
//
//   - `ResourcesConfig` — the route the Help Center calls — answered with chat
//     and upload limits (`max_file_size`, `max_context_length`, …) under no
//     `values` wrapper. It had a route, it returned 200, and it answered a
//     different question than the page asked. Issue #26 records the symptom:
//     every Help Center card renders "No links configured".
//   - `PluginConfigValues` returned the schema's DEFAULTS for EVERY section at
//     once, ignoring the `{plugin}` segment entirely.
//   - `PluginConfigValuesSave` never read the request body.

// Projects and ProjectSuspend live in projects.go (unit A14).

// PluginConfigSchemas lists the sections the caller may read (ADR-0059 R0.5):
// a section the caller can open on neither path is absent, so the list names
// no section whose values would answer 403. Each listed section carries its
// `level` for the caller (R3.7, issue 2538): `write` when a save would pass
// the section check, `read` otherwise.
func (h *Handler) PluginConfigSchemas(w http.ResponseWriter, r *http.Request) {
	readable, held := h.readableSections(r)
	sections := make([]map[string]any, 0, len(readable))
	for _, s := range readable {
		section := s.raw
		section[sectionLevelKey] = s.levelFor(held)
		if s.id == platformconfig.SectionCloudExecutor {
			if notice := cloudExecutorEncryptionNotice(h.cloudExecutorEncryption); notice != "" {
				section["notice"] = notice
			}
		}
		if s.id == codingclients.Section {
			if notice := codingClientsNotice(); notice != "" {
				section["notice"] = notice
			} else {
				delete(section, "notice")
			}
		}
		sections = append(sections, section)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sections": sections,
		// Whether the caller may VIEW the descriptors page, which is a different
		// question from whether this section can edit them (it cannot — see
		// serviceDescriptorsSection).
		"can_view_service_descriptors": true,
	})
}

// PluginConfigSuggestions is implemented in config_suggestions.go.

// `ModerationStatuses` and `ModerationStatusSingle` used to sit here: two copies
// of a `_ *http.Request` stub answering a fixed empty page, one mounted ungated
// on `/admin/moderation_statuses/{mode}` and the other mounted on no route at
// all. Unit A14 replaces them with a real read and a real write over
// `centry.moderation_state` — see internal/api/v2/moderation/requests.go.

// Maintenance reports the resolved maintenance state, `GET /console/maintenance/{mode}`.
//
// # History, because both previous answers were wrong in different ways
//
// It was first registered on BOTH verbs pointing at one handler, so the PUT
// discarded its body and the GET reported `enabled: false` unconditionally — a
// switch that always read "off" and could never be turned on. Unit A14 replaced
// that with a 501 saying the legacy maintenance mode is a request hook this
// service does not install, which was true then and is the sentence the
// Configuration section has now earned its way out of:
// `internal/api/middleware`'s Maintenance middleware enforces the switch.
//
// # Why this is READ-ONLY
//
// The state is AUTHORED on the admin Configuration page's Maintenance section,
// which stores it in `centry.platform_config` like every other section on that
// page, and this endpoint reads the same rows the middleware reads. A second
// write path is how a switch acquires two sources of truth that disagree.
//
// The legacy PUT took `splash_template` HTML, and that capability IS ported —
// as the `maintenance_html` field of the same Configuration section, validated
// on the way in (config_values.go's validateSplashHTML). The GET below reports
// it under the legacy key so a reference-shaped client reads what it expects;
// the WRITE stays on the one path.
//
// The route therefore answers 405 on PUT rather than 501: the capability exists,
// this is not where it is exercised, and the reason names where it is.
//
// The runtime id is not marshalled. The reference returned it because
// maintenance was per-runtime state and an operator had to know WHICH runtime
// they had just taken down. Here it is one platform-wide row, and inventing an
// id for a process that has none would restate a topology this platform does
// not have.
func (h *Handler) Maintenance(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"error": "maintenance mode is authored on the admin Configuration page's Maintenance section, " +
				"which writes the same rows this endpoint reads",
		})
		return
	}

	read := func(ctx context.Context) (platformconfig.Maintenance, error) {
		return platformconfig.LoadMaintenance(ctx, h.pool)
	}
	if h.maintenanceState != nil {
		read = h.maintenanceState
	}
	state, err := read(r.Context())
	if err != nil {
		// NOT permissive, unlike the middleware's own read. An operator asking
		// this endpoint whether the platform is in maintenance must never be
		// told "no" by a failed query — that is the answer they would act on.
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "failed to read the maintenance state",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": state.Enabled,
		"title":   state.Title,
		"message": state.Message,
		// The legacy key for the same value, so a reference-shaped client
		// reads the splash body without knowing this platform's field name.
		"splash_template": state.HTML,
	})
}

func paginationParams(r *http.Request) (limit, offset int) {
	limit = 20
	offset = 0
	if l := r.URL.Query().Get("limit"); l != "" {
		if v, err := strconv.Atoi(l); err == nil && v > 0 && v <= 100 {
			limit = v
		}
	}
	if o := r.URL.Query().Get("offset"); o != "" {
		if v, err := strconv.Atoi(o); err == nil && v >= 0 {
			offset = v
		}
	}
	return
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
