package eliteacore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/webhook"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/cleanupjournal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	appmailer "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agenttype"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/toolrelation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

func generateID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error on supported platforms
	return hex.EncodeToString(b)
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

type Handler struct {
	// auditAccountsPresent remembers that the account table exists, so the
	// audit reads probe for it once (audit_identity.go).
	auditAccountsPresent atomic.Bool
	// The Audit Trail export (audit_export.go): its row cap (0 is
	// auditExportDefaultCap), and the read and the audit row, nil for the
	// database. Tests replace them.
	auditExportCap    int
	auditExportRead   func(context.Context, auditExportRequest, func(int64) error, func(auditSpan) error) error
	auditExportRecord func(context.Context, auditExportRecord) error
	// listingsOnce and listingsBackfill build the Marketplace listings of
	// versions published before they existed (marketplace_read.go).
	listingsOnce     sync.Once
	listingsBackfill *marketplace.Backfill
	// connectors is the connector catalogue gate (ADR-0044 decision 1,
	// #1501): mcp_connector_gate.go. Nil is the open mode.
	connectors *connectorapproval.Gate
	// memoryUsers journals the removal of a user's personal memories from a
	// project the user leaves; nil when the deployment keeps none in the
	// vector store.
	memoryUsers        MemoryUserJournal
	pool               *pgxpool.Pool
	permissionResolver auth.PermissionResolver
	// forkHolds and forkChecksToolkits: see WithForkCreatePermissions.
	forkHolds          func(r *http.Request, permission string) (bool, error)
	forkChecksToolkits bool
	// chainLinkKeys verify the re-anchor links of the audit chain
	// (audit_chain.go); nil holds none.
	chainLinkKeys chainlink.KeySource
	// toolkitCredentials checks the credentials an agent's toolkits name, for
	// the version validator's toolkit_errors (version_toolkit_errors.go); nil
	// reports none.
	toolkitCredentials ToolkitCredentialChecker
	// accessAudit appends the admin.access.changed events of the central
	// member routes (users_write_events.go); nil is the PostgreSQL appender.
	accessAudit securityaudit.Appender

	// maintenanceState reads the maintenance window in place of pool for the
	// platform_settings flag read (WithMaintenanceState); nil reads pool.
	maintenanceState func(context.Context) (platformconfig.Maintenance, error)

	httpClient *http.Client
	// mcpEgressGuard pins every production MCP dial (Load Tools, metadata
	// reads) to a resolved, checked public address. It is used only when no
	// WithHTTPClient override is configured.
	mcpEgressGuard *webhook.DestinationGuard
	// The egress guard of the MCP OAuth and DCR proxies (mcp_oauth_egress.go)
	// and the client built from httpClient with the guard's dialer. The
	// proxies are viewer-reachable, so they keep their own allowlist.
	mcpAuthorizationGuard MCPAuthorizationEgressGuard
	guardedClientOnce     sync.Once
	guardedClient         *http.Client
	store                 storage.ObjectStore
	// mediaReadable overrides the check that the caller may read another
	// project's avatar media when a fork or import copies it (tests); nil
	// uses callerCanReadProjectMedia.
	mediaReadable func(ctx context.Context, owner string) bool
	// The pre-built MCP server catalogue and the vault holding its client
	// secrets (mcp_prebuilt_resolution.go). Both nil unless
	// WithPrebuiltMCPCatalogue is applied, in which case resolution is a no-op.
	prebuiltMCP prebuiltLookup
	mcpBindings mcpBindingCache // own-secret bindings, by (project, toolkit, URL)
	// mcpCatalogueBindings holds operator-secret bindings by (entry, URL): a
	// separate cache, so neither kind can evict the other.
	mcpCatalogueBindings mcpBindingCache
	mcpBindingClock      func() time.Time
	// mcpDiscoveryFetchTimeout overrides the per-fetch discovery timeout (tests).
	mcpDiscoveryFetchTimeout time.Duration
	// mcpDiscoveryBudget and mcpExchangeBudget override the two OAuth proxy
	// windows (tests).
	mcpDiscoveryBudget time.Duration
	mcpExchangeBudget  time.Duration
	prebuiltMCPVault   PrebuiltSecretReader
	// mcpHeaderSecrets resolves the `{{secret.NAME}}` references in the
	// headers Load Tools sends, from the project vault (mcp_header_secrets.go).
	mcpHeaderSecrets MCPHeaderSecretReader
	// importSecretSealer seals an imported or forked MCP toolkit's header
	// values into the project vault (import_toolkit_secrets.go).
	importSecretSealer ImportSecretSealer
	// toolkitSettings decides what of a toolkit's settings may leave the
	// project (export_settings.go); nil knows the built-in types only.
	toolkitSettings ToolkitSettingsExporter
	// toolkitTypes judges the type of an imported toolkit as a save does
	// (import_type_check.go); nil knows the built-in types only.
	toolkitTypes    ToolkitTypeChecker
	delegatedAuth   DelegatedAuthToolkitSettingsResolver
	dcrClients      MCPDCRClients
	delegatedTokens MCPDelegatedTokens
	// Outbound e-mail for project invitations (users_write.go); nil means
	// the invite result reports no delivery.
	mailer InviteMailer
	// membership tells a user an invite added to a project (issue 3707,
	// membership_notify.go). Nil tells nobody.
	membership notifications.MembershipNotifier
	// costBudgets says whether LLM cost tracking exists on this deployment, so
	// PlatformSettings can publish `cost_budgets_enabled`. See
	// WithCostBudgets for what it is derived from.
	costBudgets bool
	// artifactImageHosts are the object store's public hosts, which the
	// markdown image host list adds in allowlist mode
	// (WithArtifactImageHosts); markdownImagesLoad reads the list, nil for
	// platformconfig.LoadMarkdownImageSettings (markdown_images.go).
	artifactImageHosts []string
	markdownImagesLoad func(context.Context) (platformconfig.MarkdownImageSettings, error)
	// markdownImagesLog limits the read-failure log to one line a minute:
	// every client calls the route, and an outage must not flood the log.
	markdownImagesLog *readFailureLog
	// events backs the agent.version.published / agent.version.unpublished
	// producers (#876's second half). nil leaves Publish/Unpublish exactly
	// as before.
	events EventEmitter
	// publishModelClient backs the AI step of publish validation
	// (publish_ai_validation.go, #940 A18). nil answers
	// `ai_validation_available: false`, which is what every deployment
	// answered before that step existed and is still the honest answer for
	// one with no gateway.
	publishModelClient PublishModelClient
	// releases records agent releases on publish and withdraws them on
	// unpublish (releases.go, ADR-0040 decision 2). nil records none.
	releases ReleaseRecorder
	// governor holds a direct publish to the agent's tier and records its
	// change request (publish_core.go, ADR-0040 decision 3). nil governs
	// nothing.
	governor PublishGovernor
	// suspender stops the agents that hold a yanked listing version when an
	// administrator asks (marketplace_yank.go, ADR-0051 decision 4). nil
	// answers that the suspension is unavailable.
	suspender ListingSuspender
	// holdsWorkforceManage answers whether the caller holds
	// agents.workforce.manage in a project (marketplace_feedback.go). nil
	// refuses every caller.
	holdsWorkforceManage func(r *http.Request, projectID string) (bool, error)
	// delegation proposes and revokes the delegation grant of an edge in the
	// transaction that attaches or detaches it (ADR-0044 amendment 1). Nil
	// leaves attachments as they were.
	delegation DelegationGrantHook
	// The setup step of a team import (team_setup.go). Each is optional.
	importDelegations       ImportDelegations
	importTierSetter        ImportTierSetter
	importToolkitDefs       toolkits.ToolkitSettingsDefinitionSource
	importSettingsValidator toolkits.ToolkitSettingsValidator
	// runCaps refuses an imported agent's meta.run_caps above the platform's
	// cap for a new agent's tier (import_validation.go, ADR-0041 decision 3).
	// Nil checks the caps' shape only.
	runCaps *workerruncaps.Checker
	// memoryAuto limits meta.memory.write auto to the agent's tier on the
	// plan and apply routes of an agent file. Nil checks nothing more.
	memoryAuto MemoryAutoGate

	// importModels is the model catalogue an import pins each agent's model
	// against (issue 3143, import_model.go); nil stores the file's settings.
	importModels ImportModelCatalog
	// webhookGrants says which webhooks of a version hold an active grant
	// (agentfile_bindings.go); nil reads the grants table when it exists.
	webhookGrants WebhookGrantReader
}

// EventEmitter is the seam to internal/events.Publisher, declared locally so
// this package does not import internal/events and close a cycle.
// *events.Publisher satisfies this structurally.
type EventEmitter interface {
	Emit(ctx context.Context, projectID, eventType string, payload any)
}

// WithEvents wires the agent.version.published and agent.version.unpublished
// producers.
//
// Guarded by eventEmitterPresent (see conversations.Handler.WithEvents'
// identical comment in that package): a nil *events.Publisher boxed into
// this interface parameter is non-nil, and unguarded would panic Publish's
// or Unpublish's first Emit call.
func WithEvents(emitter EventEmitter) Option {
	return func(handler *Handler) {
		if eventEmitterPresent(emitter) {
			handler.events = emitter
		}
	}
}

func eventEmitterPresent(emitter EventEmitter) bool {
	if emitter == nil {
		return false
	}
	v := reflect.ValueOf(emitter)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface:
		return !v.IsNil()
	default:
		return true
	}
}

// WithCostBudgets declares that this deployment tracks LLM cost, which is what
// `cost_budgets_enabled` means to a client.
//
// The reference answered the same question with an RPC into the LiteLLM plugin
// (`litellm_budgets_mode`, true for "observe" and "enforce") and the Usage tab
// was hidden when it was false. This platform's equivalent is whether the LLM
// gateway is composed: the gateway is what bills a call, publishes the budget
// delta and populates gateway.llm_budget_accumulators, so with no gateway
// address configured every spend figure the Usage tab renders is structurally
// zero and every budget row is authored against nothing.
//
// It is deliberately NOT the stronger claim "enforcement is on". Enforcement
// additionally needs GATEWAY_NATS_URL, and the gateway reports that itself
// through `GET /governance/status`, proxied at
// `GET /api/v2/console/gateway/status`. Folding that into this flag would make an
// unreachable gateway hide a Usage tab whose accumulator history is still
// perfectly readable from PostgreSQL — a network fault silently removing a
// screenful of real data. The admin Budgets page reads the status route
// directly and warns there instead.
func WithCostBudgets(enabled bool) Option {
	return func(handler *Handler) {
		handler.costBudgets = enabled
	}
}

// InviteMailer is the seam to internal/application/mailer.
//
// Configured takes a context because outbound e-mail is configured at runtime
// (gap G7): the answer comes from `centry.platform_config` laid over the
// environment, so it is a read rather than a boot-time fact.
type InviteMailer interface {
	Configured(ctx context.Context) bool
	SendInvitation(ctx context.Context, invitation appmailer.Invitation) error
}

// WithInviteMailer supplies the composer project invites send through.
func WithInviteMailer(m InviteMailer) Option {
	return func(handler *Handler) {
		if m != nil {
			handler.mailer = m
		}
	}
}

type Option func(*Handler)

// MemoryUserJournal is cleanupjournal's one interface (worker unit M9).
type MemoryUserJournal = cleanupjournal.MemoryUserJournal

// WithMemoryUserJournal wires the journal a project-membership removal writes
// to. Unwired, nothing is journaled.
func WithMemoryUserJournal(journal MemoryUserJournal) Option {
	return func(handler *Handler) {
		if usable := cleanupjournal.UsableMemoryUserJournal(journal); usable != nil {
			handler.memoryUsers = usable
		}
	}
}

// WithMaintenanceState reads the maintenance window through state instead of
// the platform_settings rows of the pool, the same reader the maintenance gate
// takes (api.RouterConfig.MaintenanceState). Nil keeps the pool read.
func WithMaintenanceState(state func(context.Context) (platformconfig.Maintenance, error)) Option {
	return func(handler *Handler) {
		handler.maintenanceState = state
	}
}

// WithChainLinkKeys gives the audit chain verify route the checkpoint
// public key set (ADR-0058 E4.15b): a break whose re-anchor link verifies
// with it is acknowledged and the walk resumes after it. Nil holds no key:
// every re-anchored break is still reported, with the reason.
func WithChainLinkKeys(keys chainlink.KeySource) Option {
	return func(handler *Handler) {
		handler.chainLinkKeys = keys
	}
}

// WithForkCreatePermissions gives Fork the answer to "does the caller hold this
// permission in the project of the route". Fork asks it for skills.create and
// tools.create when the body carries skills or toolkits (#4975). checkToolkits
// is false when FEATURE_FLAG_TOOLKIT_PROJECT_ACCESS turns the toolkit
// permissions off, as it does for the toolkit routes. Without this option a
// fork that carries skills or toolkits is refused.
func WithForkCreatePermissions(holds func(r *http.Request, permission string) (bool, error), checkToolkits bool) Option {
	return func(handler *Handler) {
		handler.forkHolds = holds
		handler.forkChecksToolkits = checkToolkits
	}
}

func WithPermissionResolver(resolver auth.PermissionResolver) Option {
	return func(handler *Handler) {
		handler.permissionResolver = resolver
	}
}

// WithMCPEgressGuard sets the dial-time egress guard for the MCP requests
// this handler makes. Without it, a guard with an empty allowlist applies:
// loopback, private, link-local and multicast destinations are refused.
func WithMCPEgressGuard(guard *webhook.DestinationGuard) Option {
	return func(handler *Handler) {
		if guard != nil {
			handler.mcpEgressGuard = guard
		}
	}
}

// WithHTTPClient configures the client used by the MCP OAuth and DCR proxies.
// It replaces the egress-guarded default client, so it is for tests and for a
// deployment that supplies its own audited transport.
func WithHTTPClient(client *http.Client) Option {
	return func(handler *Handler) {
		if client != nil {
			handler.httpClient = client
		}
	}
}

// DelegatedAuthToolkitSettingsResolver materializes one actor-visible
// toolkit through Main's configuration and vault graph. Plaintext exists only
// for the outbound OAuth request and must never be logged or returned.
type DelegatedAuthToolkitSettingsResolver interface {
	ResolveDelegatedAuthToolkitSettings(
		context.Context,
		objectids.ProjectID,
		objectids.UserID,
		objectids.ToolkitID,
	) (toolkitexecutionapp.DelegatedAuthToolkitSettings, bool, error)
}

// WithDelegatedAuthToolkitSettingsResolver supplies the claim-mode settings
// resolver used by the OAuth proxy. A nil resolver leaves stored-credential
// fallback unavailable; caller-supplied and DCR credentials still work.
func WithDelegatedAuthToolkitSettingsResolver(resolver DelegatedAuthToolkitSettingsResolver) Option {
	return func(handler *Handler) {
		if resolver != nil {
			handler.delegatedAuth = resolver
		}
	}
}

// DelegationGrantHook creates and revokes the delegation grant of an attached
// edge in the attach's own transaction (repos.DelegationGrants).
type DelegationGrantHook interface {
	AttachTx(ctx context.Context, tx pgx.Tx, attach repos.DelegationAttach) error
	DetachTx(ctx context.Context, tx pgx.Tx, attach repos.DelegationAttach) error
}

// WithDelegationGrants composes the delegation grant hook of the agent-as-tool
// attach and detach (ADR-0044 amendment 1, A1.2 rule 2).
func WithDelegationGrants(hook DelegationGrantHook) Option {
	return func(handler *Handler) { handler.delegation = hook }
}

// WithWorkforceManagerCheck sets the check that the caller manages agents in a
// project (agents.workforce.manage). The publish of a workforce report takes it
// (ADR-0051 decision 6); without it the route refuses every caller.
func WithWorkforceManagerCheck(check func(r *http.Request, projectID string) (bool, error)) Option {
	return func(handler *Handler) { handler.holdsWorkforceManage = check }
}

// WithRunCapsChecker makes both import routes refuse an agent whose
// meta.run_caps raises the platform's cap for the tier of a new agent, the
// rule the applications handler's version save applies (WithRunCapsChecker
// there). Nil keeps the shape check only.
func WithRunCapsChecker(checker *workerruncaps.Checker) Option {
	return func(handler *Handler) { handler.runCaps = checker }
}

// WithObjectStore wires S20b's icon byte path (UploadIcon/DeleteIcon) onto
// the object store instead of ICONS_DATA_DIR. Left nil, UploadIcon reports a
// clear 500 for a real upload attempt (never for its "no file" no-op) rather
// than silently falling back to disk; DeleteIcon stays unconditionally 204
// either way, matching its pre-S20b best-effort semantics.
func WithObjectStore(store storage.ObjectStore) Option {
	return func(handler *Handler) {
		handler.store = store
	}
}

// WithMediaSourceReadable replaces the project-access check a fork or import
// makes before it copies another project's avatar media (tests).
func WithMediaSourceReadable(readable func(ctx context.Context, owner string) bool) Option {
	return func(handler *Handler) { handler.mediaReadable = readable }
}

func NewHandler(pool *pgxpool.Pool, opts ...Option) *Handler {
	handler := &Handler{pool: pool, markdownImagesLog: &readFailureLog{}}
	for _, opt := range opts {
		opt(handler)
	}
	if handler.httpClient == nil {
		// MCP URLs are tenant-chosen, so the default client is never
		// http.DefaultClient: each dial re-resolves the host and refuses
		// internal addresses, which also closes DNS rebinding.
		guard := handler.mcpEgressGuard
		if guard == nil {
			guard = webhook.NewDestinationGuard(egress.SurfaceMCP, nil)
		}
		handler.httpClient = &http.Client{Transport: guard.Transport()}
	}
	return handler
}

func (h *Handler) PlatformSettings(w http.ResponseWriter, r *http.Request) {
	defaults := map[string]any{
		"chat_enabled":         true,
		"applications_enabled": true,
		"skills_enabled":       true,
		"toolkits_enabled":     true,
		"datasources_enabled":  true,
		"pipelines_enabled":    true,
		"publishing_enabled":   true,
		"moderation_enabled":   false,
		"mcp_enabled":          true,
		"support_chat_enabled": false,
	}

	projectID := chi.URLParam(r, "projectID")
	if h.pool != nil && projectID != "" {
		ctx := r.Context()
		s, schemaOK := tenantSchema(w, projectID)
		if !schemaOK {
			return
		}
		q := fmt.Sprintf(`SELECT data FROM %s.configuration WHERE type = 'environment_settings' ORDER BY seq LIMIT 1`, s)
		var data []byte
		if err := h.pool.QueryRow(ctx, q).Scan(&data); err == nil && len(data) > 0 {
			var dbSettings map[string]any
			if json.Unmarshal(data, &dbSettings) == nil {
				for k, v := range dbSettings {
					defaults[k] = v
				}
			}
		}
	}

	// The platform-wide MCP switch is applied LAST, after the per-project
	// overlay, and that ordering is the whole point of it.
	//
	// A project's `environment_settings` row can carry `mcp_enabled`, so a
	// global switch applied before it would be a kill switch any project could
	// re-open for itself — which is not what "master switch … across the entire
	// application" means, and not what the operator who turned it off believes
	// they did. Applied last it is a floor: globally off is off everywhere.
	// While globally on, a project may still disable MCP for itself, which is
	// the pre-existing behaviour and is unaffected.
	//
	// `mcp_in_menu_enabled` is added rather than overlaid: it is a NEW key, the
	// second half of the pair the reference's own platform_settings endpoint
	// returned (legacy/plugins/elitea_core/api/v2/platform_settings.py:45-46)
	// and the one apps/elitea-web's four `useIsMcpVisible` hooks each document
	// as missing from the wire. The schema declares
	// `additionalProperties: true`, so this is an addition the contract already
	// permits.
	mcp := h.mcpFlags(r.Context())
	if !mcp.enabled {
		defaults["mcp_enabled"] = false
	}
	defaults["mcp_in_menu_enabled"] = mcp.inMenu

	// The Voice Features pair, for the same reason and by the same route.
	// `widgets/chat/ui/chat-button/VoiceButton.tsx` hardcoded both of these as
	// module constants — `true` and `false` — so the admin switch named after
	// the control had no relationship to it. The button IS mounted: `/chat` →
	// `ChatBox` → `buildChatBoxInputSlots()` → `<VoiceButton>`.
	voice := h.voiceFlags(r.Context())
	defaults["voice_features_enabled"] = voice.enabled
	defaults["voice_features_temporarily_disabled"] = voice.temporarilyDisabled

	// The two publishing guardrails, so the product UI can gate its Publish
	// controls on the same answer the publish handlers enforce.
	//
	// Both pairs, because the reference publishes both here
	// (legacy/plugins/elitea_core/api/v2/platform_settings.py) and because the
	// pair a client is missing is the pair whose button it renders enabled into
	// a 403. `is_skill_publish_blocked` is the SKILL switch and is independent
	// of the agent one: `internal/api/v2/skillpublish` enforces the skill
	// section, `Publish` here enforces the agent section.
	//
	// The whitelists are published rather than a resolved boolean because the
	// UI needs them for the project it is IN, and this endpoint is already
	// per-project — a client that has both can also explain to a user why the
	// button is off, which "blocked: true" cannot.
	//
	// Added rather than overlaid, like the MCP and voice pairs above and under
	// the same `additionalProperties: true` permission: a project's own
	// `environment_settings` row must not be able to unblock a platform freeze
	// for itself.
	agentGuard := h.publishGuardrail(r.Context())
	defaults["is_publish_blocked"] = agentGuard.blocked
	defaults["publish_whitelist_project_ids"] = projectIDList(agentGuard.whitelist)
	skillGuard := h.skillPublishGuardrail(r.Context())
	defaults["is_skill_publish_blocked"] = skillGuard.blocked
	defaults["skill_publish_whitelist_project_ids"] = projectIDList(skillGuard.whitelist)

	// The guardrails blocklist, for the product UI to mark a toolkit blocked.
	//
	// This is the counterpart of a decision taken on the server: the toolkit
	// INSTANCE list is deliberately not filtered, so an administrator can still
	// see and delete toolkits of a type they have blocked rather than having
	// them vanish with their stored settings and vault references. A client that
	// is shown those rows needs to know which of them are blocked, or it renders
	// a toolkit as usable that no agent will run.
	//
	// It is the canonical keys that are published, not the operator's raw
	// strings. The client compares with the same normalisation
	// (`canonToolkitKey` in apps/elitea-web) and sending the raw values would
	// make correctness depend on the client repeating a rule it can only get
	// wrong — the list is for comparison, never for display.
	//
	// Added rather than overlaid, for the reason the MCP pair above is: the
	// schema declares `additionalProperties: true`, so this is an addition the
	// contract already permits and no spec edit follows.
	defaults["blocked_toolkits"] = h.blockedToolkits(r.Context())

	// The two platform-wide announcements. Added rather than overlaid, like the
	// MCP and voice pairs above and by the same contract permission
	// (`additionalProperties: true`): a per-project `environment_settings` row
	// must not be able to raise or silence a PLATFORM banner, nor claim the
	// platform is in maintenance when it is not.
	//
	// These are the only two keys here that are objects rather than scalars.
	// They are objects because each is a message plus the rules for showing it,
	// and flattening them into `banner_enabled` / `banner_message` / … would
	// scatter one setting across five sibling keys that a client would have to
	// know to reassemble.
	banner, maintenance := h.announcements(r.Context())
	defaults["dedicated_banner"] = banner
	defaults["maintenance"] = h.maintenancePayload(r.Context(), maintenance)

	// The Analytics visibility switch, ported off the withheld `observability`
	// section (config_schemas.go's "Observability, Runtime and Admin Panel are
	// GONE too" note) onto the Features page. Added under
	// `additionalProperties: true`, like the pairs above: apps/elitea-web's
	// Settings page hides its Analytics tab when this is false. The routes
	// themselves are gated independently, in internal/api/router.go, so a
	// client that ignores this key still meets a 403 rather than an open
	// endpoint behind a hidden button.
	defaults["analytics_enabled"] = h.analyticsFlags(r.Context()).enabled

	// The id of the PUBLIC project, published so a client stops guessing it.
	//
	// The same project was configured in three places that could not check each
	// other: `ELITEA_AI_PROJECT_ID` here, the identically named variable in the
	// LLM gateway, and `VITE_PUBLIC_PROJECT_ID` baked into the SPA image by
	// apps/elitea-web/docker-entrypoint.sh. Nothing compared the SPA's copy with
	// the server's, and one page did not even read the SPA's copy —
	// `pages/settings/ServicePrompts.tsx` compared the selected project against
	// the literal '1' and gated its query on the result, so on a deployment
	// whose public project is not id 1 the Service Prompts cards rendered empty
	// with no request made and no error shown.
	//
	// This endpoint is the right carrier: it is already ungated, already polled
	// by the app shell, and per-project, so the answer costs no extra request.
	// The SPA now prefers this value and keeps its build-time copy only as the
	// fallback for a deployment too old to send this key.
	//
	// Added rather than overlaid, like every pair above and under the same
	// contract permission (`additionalProperties: true`): a project's own
	// `environment_settings` row must not be able to tell a client that some
	// OTHER project is the public one.
	//
	// The GUID text, the form every project id has on the wire. A deployment
	// with no public project sends null, never the nil GUID: the client reads
	// null as "use the build-time copy", and the nil GUID would name a project.
	if public := publicproject.ID(); public.Valid() {
		defaults["public_project_id"] = public
	} else {
		defaults["public_project_id"] = nil
	}
	// The cost-budget switch, which gates Settings → Usage exactly as the
	// reference's own platform_settings endpoint gated it
	// (legacy/plugins/elitea_core/api/v2/platform_settings.py
	// `_is_cost_budgets_enabled`, true for LiteLLM budget modes "observe" and
	// "enforce"). Without it the tab had no way to know the platform keeps no
	// cost data, and rendered a page of structural zeroes as if they were
	// measurements.
	//
	// Added rather than overlaid, under the same `additionalProperties: true`
	// permission as the pairs above: a project's own `environment_settings` row
	// must not be able to claim cost tracking this deployment does not do.
	//
	// This is NOT a claim that enforcement is on. See WithCostBudgets.
	defaults["cost_budgets_enabled"] = h.costBudgets

	// The client telemetry policy of the caller's own kind (ADR-0058 §12,
	// E9.1a): web for a browser. Added rather than overlaid, like every key
	// above: a project's `environment_settings` row must not be able to turn
	// on reporting the platform administrator forbade.
	defaults["client_telemetry"] = h.clientTelemetryEntry(r.Context())

	// The clients' image host list (ADR-0058 E3.13): the mode and the hosts
	// a client may load a markdown image from. Added rather than overlaid,
	// like every key above: a project's `environment_settings` row must not
	// be able to open a control the platform administrator closed.
	mode, hosts := h.markdownImages(r.Context())
	defaults["markdown_image_mode"] = mode
	defaults["markdown_image_hosts"] = hosts

	// The longest lifetime a share link may be created with (issue 3749).
	// Added rather than overlaid, like every key above. A read that fails
	// answers the 30-day default, never a longer ceiling.
	shareLifetime, shareErr := platformconfig.LoadShareLinkMaxLifetime(r.Context(), h.pool)
	if shareErr != nil {
		slog.WarnContext(r.Context(), "platform_settings: the share-link lifetime could not be read; reporting 30d", "err", shareErr)
	}
	defaults["share_link_max_lifetime"] = string(shareLifetime)

	writeJSON(w, http.StatusOK, defaults)
}

// ProjectInfo REFUSES. It is reachable only when ELITEA_PROJECT_INFO_ENABLED
// is off, which is the default.
//
// # WHY THERE IS NOTHING TO SERVE HERE
//
// It used to answer 200 with `{"name": …, "icon_meta": null}`, and every part
// of that was a claim it had not measured:
//
//   - `icon_meta` was the literal nil on BOTH branches. The project's icon
//     lives in the tenant `configuration` row (type='project_icon',
//     elitea_title='project_icon_{N}'), which this handler never read. A
//     project with an icon selected was told, with a 200, that it had none.
//   - `teammates_count` was omitted entirely, and the web client turns the
//     absent key into a rendered 0 via `?? 0`
//     (apps/elitea-web/src/features/settings/ui/project-context/ProjectParamsHeader.tsx).
//     Every project displayed "Teammates: 0" — a counted figure the server had
//     never counted.
//   - a failed query took the SAME 200, with an empty name. A dropped
//     connection, a missing table and a project that genuinely has no name all
//     arrived at the browser indistinguishable from each other, and from
//     success.
//
// The real handler is internal/api/v2/projectinfo, which counts distinct
// project members and reads the icon row.
//
// When ELITEA_PROJECT_INFO_ENABLED is on, cmd/elitea-main composes
// projectinfo.CurrentProjectInfoRoute and internal/api/production_router.go
// registers it at this exact path. chi resolves that explicitly registered
// path ahead of the nested r.Route registration this handler sits behind, so
// the real route wins and this function is never reached there.
//
// 501 with a machine-readable `code`, not 500, for the reason
// internal/api/v2/analytics/handler.go:64-78 sets out: an absent producer is
// the server's final answer, and it will be the final answer to the next
// identical request too. apps/elitea-web/src/app/providers/queryClient.ts
// classifies 501 as final (`isFinalClientAnswer`) and does not retry it, so
// this refusal costs one request per screen rather than two.
func (h *Handler) ProjectInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error": "project info is not available on this deployment",
		"code":  "project_info_not_available",
		"detail": "teammates_count and icon_meta are served by the reviewed " +
			"project-info route, which this deployment has not enabled " +
			"(ELITEA_PROJECT_INFO_ENABLED)",
	})
}

// UpdateProjectInfo writes what the caller sent. It used to read only
// body["name"] and answer `{"ok":true}` — while the web client's only caller
// of this route PUTs `{icon_meta}` and nothing else
// (apps/elitea-web/src/entities/project/api/projectContextApi.ts,
// updateProjectInfo). Selecting a project icon therefore returned success,
// invalidated the query, refetched, and rendered no icon, forever, with two
// 200s in the network tab.
//
// The icon is now written to the row projectinfo READS BACK — the same tenant
// `configuration` row, matched on all three of project_id, type and
// elitea_title (internal/api/v2/projectinfo/handler.go:113-124). The `data`
// shape is the one the create-time normalizer produces for this type
// (internal/application/configurations/local_configurations_normalizer.go:212),
// i.e. `{"icon_meta": {"name": …, "url": …}}` with either field nullable, or
// `{"icon_meta": null}` to clear it. Nothing here invents a URL.
//
// A write that fails is reported as a failure. The previous version discarded
// every Exec error and still answered `{"ok":true}`, which is the same defect
// in the other direction: the caller was told its edit had been saved when the
// database had refused it.
func (h *Handler) UpdateProjectInfo(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	ctx := r.Context()

	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body) // body is optional; ignore EOF/empty-body errors

	name, renaming := body["name"].(string)
	renaming = renaming && name != ""

	// An absent key means "leave the icon alone". An explicit null means "clear
	// it" — the two are different requests and must not collapse, which is why
	// this tests presence rather than nil-ness.
	rawIcon, iconRequested := body["icon_meta"]

	// The caller's own mistake is answered before any server-side precondition,
	// so a malformed body gets 400 rather than being blamed on the database.
	if renaming {
		if code, message := invalidProjectName(name); code != "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": message, "code": code})
			return
		}
	}
	var iconMeta map[string]any
	if iconRequested {
		var err error
		if iconMeta, err = normalizeProjectIconMeta(rawIcon); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "icon_meta must be null or an object with string name/url",
				"code":  "invalid_icon_meta",
			})
			return
		}
	}

	// The pool is only a precondition for a request that actually asks for a
	// write. A PUT with neither field is a no-op, and answering it 500 would
	// invent a failure the same way the old code invented a success.
	if (renaming || iconRequested) && h.pool == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": projectInfoWriteFailed,
			"code":  "project_info_write_failed",
		})
		return
	}

	response := map[string]any{"ok": true}

	if renaming {
		if !h.renameProject(ctx, w, projectID, name) {
			return // renameProject has already answered.
		}
		response["name"] = name
	}

	if !iconRequested {
		writeJSON(w, http.StatusOK, response)
		return
	}
	if err := h.writeProjectIcon(ctx, w, projectID, iconMeta); err != nil {
		return // writeProjectIcon has already answered.
	}
	response["icon_meta"] = iconMeta
	writeJSON(w, http.StatusOK, response)
}

const projectInfoWriteFailed = "failed to save project info"

// maxProjectNameLength is the width of centry.project.name (VARCHAR(256)).
const maxProjectNameLength = 256

// invalidProjectName checks the shape of a new project name. It returns an
// empty code for a valid name. The reserved prefix is checked in
// renameProject, because sending a personal project's own name back is a
// no-op and must not be refused.
func invalidProjectName(name string) (code, message string) {
	switch {
	case strings.TrimSpace(name) == "":
		return "invalid_project_name", "the project name must not be blank"
	case utf8.RuneCountInString(name) > maxProjectNameLength:
		return "invalid_project_name", fmt.Sprintf(
			"the project name must be at most %d characters", maxProjectNameLength)
	case !utf8.ValidString(name) || strings.ContainsRune(name, 0):
		return "invalid_project_name", "the project name must be UTF-8 text without NUL characters"
	}
	return "", ""
}

// reservedProjectName reports whether name is in the personal-project
// namespace. Every resolver of a personal project (the ensurer,
// /social/author, the project resolver and the settings-route ownership check)
// finds the row by the exact name `project_user_<uid>`. A team project renamed
// into that namespace could pass for somebody's personal project.
func reservedProjectName(name string) bool {
	return personalproject.ReservedName(name)
}

// renameProject renames a project and answers the request itself on failure.
// It reports whether the caller may continue.
//
// A PERSONAL project keeps its name. Its row is found by the exact name
// `project_user_<owner_id>` everywhere (see invalidProjectName). A renamed
// personal project is orphaned: the ensurer provisions a second one on the
// next sign-in, /social/author points at that one, and the owner's
// settings-route exception stops matching. The UPDATE refuses that row in
// the same statement, so no read-then-write race can let a rename through.
//
// Zero rows changed is not success. It is an unknown project (404), a
// personal project (409), a reserved new name (400), or a no-op rename to the
// same name (200).
func (h *Handler) renameProject(ctx context.Context, w http.ResponseWriter, projectText, name string) bool {
	projectID, known := objectids.Param[objectids.ProjectID](projectText)
	if !known {
		// A malformed id answers like a project nobody has (ADR-0068).
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "project not found",
			"code":  "project_not_found",
		})
		return false
	}
	reserved := reservedProjectName(name)
	if !reserved {
		tag, err := h.pool.Exec(ctx, `
UPDATE centry.project
SET name = $1
WHERE id = $2
  AND name IS DISTINCT FROM $1
  AND name <> $3 || owner_id::text`,
			name, projectID, personalproject.NamePrefix)
		if err != nil {
			slog.ErrorContext(ctx, "update project info: rename failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"error": projectInfoWriteFailed,
				"code":  "project_info_write_failed",
			})
			return false
		}
		if tag.RowsAffected() == 1 {
			return true
		}
	}

	var current string
	var personal bool
	err := h.pool.QueryRow(ctx, `
SELECT name, name = $2 || owner_id::text
FROM centry.project
WHERE id = $1`, projectID, personalproject.NamePrefix).Scan(&current, &personal)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "project not found",
			"code":  "project_not_found",
		})
		return false
	case err != nil:
		slog.ErrorContext(ctx, "update project info: rename check failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": projectInfoWriteFailed,
			"code":  "project_info_write_failed",
		})
		return false
	case current == name:
		return true
	case reserved:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "names that start with " + strconv.Quote(personalproject.NamePrefix) +
				" are reserved for personal projects",
			"code": "reserved_project_name",
		})
		return false
	case personal:
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "a personal project cannot be renamed",
			"code":  "personal_project_rename",
		})
		return false
	default:
		// The row changed between the two statements. Report it as a failed
		// write rather than claim a rename that did not happen.
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "the project changed while it was renamed; retry",
			"code":  "project_rename_conflict",
		})
		return false
	}
}

// normalizeProjectIconMeta mirrors normalizeCurrentLocalProjectIcon in
// internal/application/configurations — the create-time normalizer for
// type='project_icon' — rather than importing it, because that function is
// unexported and takes/returns the whole configuration `data` object. Keeping
// the shape here identical to that one is what makes a row written by this
// route indistinguishable from a row written through the configurations API.
//
// A nil return means an explicit null: clear the icon.
func normalizeProjectIconMeta(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	icon, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("icon_meta must be an object or null")
	}
	normalized := make(map[string]any, 2)
	for _, field := range [...]string{"name", "url"} {
		value, present := icon[field]
		if !present || value == nil {
			normalized[field] = nil
			continue
		}
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("icon_meta.%s must be a string", field)
		}
		normalized[field] = text
	}
	return normalized, nil
}

// writeProjectIcon upserts the one tenant configuration row
// internal/api/v2/projectinfo reads. It answers the request itself on failure
// and returns a non-nil error to tell the caller it has done so.
//
// project_id, type and elitea_title are all set because the read matches on
// all three; a row missing any of them reads back as "no icon" and the write
// would be invisible again. `section` is 'project_settings' — the section the
// configurations catalogue records for this type
// (internal/application/configurations/current_available_snapshot.json).
//
// ON CONFLICT targets elitea_title alone: that is the column's own UNIQUE
// constraint (internal/infra/db/migrations/001_initial.sql). A partial
// conflict target (`... WHERE type = 'project_icon'`) needs a matching partial
// unique index, which this table does not have.
func (h *Handler) writeProjectIcon(
	ctx context.Context,
	w http.ResponseWriter,
	projectID string,
	iconMeta map[string]any,
) error {
	schema, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return errors.New("invalid project id")
	}
	project, known := objectids.Param[objectids.ProjectID](projectID)
	if !known {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "project not found"})
		return errors.New("invalid project id")
	}

	// json.Marshal of a map[string]any built above cannot fail.
	data, _ := json.Marshal(map[string]any{"icon_meta": iconMeta})
	title := "project_icon_" + project.String()

	query := fmt.Sprintf(`
		INSERT INTO %s.configuration
			(project_id, label, elitea_title, type, section, data, status_ok, created_at)
		VALUES ($1, 'Project Icon', $2, 'project_icon', 'project_settings', $3, true, (NOW() AT TIME ZONE 'UTC'))
		ON CONFLICT (elitea_title) DO UPDATE
			SET data = EXCLUDED.data, updated_at = (NOW() AT TIME ZONE 'UTC')`, schema)
	if _, err := h.pool.Exec(ctx, query, project, title, data); err != nil {
		slog.ErrorContext(ctx, "update project info: icon write failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": projectInfoWriteFailed,
			"code":  "project_info_write_failed",
		})
		return err
	}
	return nil
}

// usersCountQuery and usersPageQuery list the members of one project, plus the
// central platform administrators.
//
// THE MODE PREDICATE IS LOAD-BEARING. A role name alone does not identify a
// platform administrator. auth_core__role is UNIQUE (name, mode), so a legacy
// database carries a `super_admin` role in the `default` and `developer` modes
// as well. Only the `administration` mode grants central access. Without
// `r.mode = 'administration'` every holder of a same-named role joined every
// project's member list as a phantom member.
//
// The central administrators are found by the role NAME super_admin, on
// purpose and with the scope of projectaccess.Membership (ADR-0059 decision 7,
// story R0.13): a custom role or an elevation is not listed.
//
// They are package constants rather than locals for a second reason:
// scripts/validate_contract_static.sh reads only the first 80 lines of the
// Users function to find its writeJSON call. Inline, the two queries pushed
// that call to line 81 and the gate reported the response shape as unmeasured.
const usersCountQuery = `
			SELECT COUNT(*) FROM (
				SELECT au.id FROM auth_core__user au
				JOIN auth_core__project_user_role pur ON pur.user_id = au.id AND pur.project_id = $1
				WHERE au.email NOT LIKE '%@centry.user'
					AND ($2 = '' OR au.email ILIKE $2 OR COALESCE(au.name, '') ILIKE $2)
			UNION
				SELECT au.id FROM auth_core__user au
				JOIN auth_core__user_role ur ON ur.user_id = au.id
				JOIN auth_core__role r ON r.id = ur.role_id
				WHERE r.name = 'super_admin' AND r.mode = 'administration'
					AND au.email NOT LIKE '%@centry.user'
					AND ($2 = '' OR au.email ILIKE $2 OR COALESCE(au.name, '') ILIKE $2)
			) combined
		`

// usersPageQuery is usersCountQuery's page: project roles for a member, and the
// literal `super_admin` for a central administrator who is not one.
const usersPageQuery = `
			SELECT id, email, name, roles FROM (
				SELECT au.id, au.email, COALESCE(au.name, '') as name,
					COALESCE(array_agg(pr.name) FILTER (WHERE pr.name IS NOT NULL), ARRAY['viewer']) as roles
				FROM auth_core__user au
				JOIN auth_core__project_user_role pur ON pur.user_id = au.id AND pur.project_id = $1
				LEFT JOIN auth_core__project_role pr ON pr.id = pur.role_id
				WHERE au.email NOT LIKE '%@centry.user'
					AND ($4 = '' OR au.email ILIKE $4 OR COALESCE(au.name, '') ILIKE $4)
				GROUP BY au.id, au.email, au.name
			UNION
				SELECT au.id, au.email, COALESCE(au.name, '') as name,
					ARRAY['super_admin'] as roles
				FROM auth_core__user au
				JOIN auth_core__user_role ur ON ur.user_id = au.id
				JOIN auth_core__role r ON r.id = ur.role_id
				WHERE r.name = 'super_admin' AND r.mode = 'administration'
					AND au.email NOT LIKE '%@centry.user'
					AND ($4 = '' OR au.email ILIKE $4 OR COALESCE(au.name, '') ILIKE $4)
					AND au.id NOT IN (
						SELECT pur2.user_id FROM auth_core__project_user_role pur2 WHERE pur2.project_id = $1
					)
			) combined
			ORDER BY name, id
			LIMIT $2 OFFSET $3
		`

// membersSearchMaxRunes bounds a member search term.
const membersSearchMaxRunes = 100

// membersSearchPattern turns the `search` term of the member list into an
// ILIKE pattern over the email and the name, "" for no filter. The term is
// bound as a parameter with its LIKE wildcards escaped, so `%` and `_` match
// themselves.
func membersSearchPattern(term string) string {
	term = strings.TrimSpace(term)
	if runes := []rune(term); len(runes) > membersSearchMaxRunes {
		term = string(runes[:membersSearchMaxRunes])
	}
	if term == "" {
		return ""
	}
	return "%" + escapeLikePattern(term) + "%"
}

func (h *Handler) Users(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	ctx := r.Context()

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if limit <= 0 {
		limit = 20
	}
	pattern := membersSearchPattern(r.URL.Query().Get("search"))

	items := make([]map[string]any, 0)
	total := 0
	provisional := []provisionalMember{}

	// A malformed project id lists nobody, like a GUID no project has.
	if project, known := objectids.Param[objectids.ProjectID](projectID); known {
		provisional = h.provisionalMembers(ctx, project)
		_ = h.pool.QueryRow(ctx, usersCountQuery, project, pattern).Scan(&total) // failure leaves total=0, which is safe

		rows, err := h.pool.Query(ctx, usersPageQuery, project, limit, offset, pattern)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id objectids.UserID
				var email, name string
				var roles []string
				if rows.Scan(&id, &email, &name, &roles) != nil {
					continue
				}
				if roles == nil {
					roles = []string{"viewer"}
				}
				items = append(items, map[string]any{
					"id": id, "email": email, "name": name, "roles": roles,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"rows": items, "total": total, "provisional": provisional})
}

func (h *Handler) Roles(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	ctx := r.Context()

	items := make([]map[string]any, 0)

	if project, known := objectids.Param[objectids.ProjectID](projectID); known {
		q := `SELECT id, name FROM auth_core__project_role WHERE project_id = $1 ORDER BY seq`
		rows, err := h.pool.Query(ctx, q, project)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id objectids.RoleID
				var name string
				if rows.Scan(&id, &name) != nil {
					continue
				}
				items = append(items, map[string]any{"id": id, "name": name})
			}
		}
	}

	// If no project-specific roles, return global defaults
	if len(items) == 0 {
		items = []map[string]any{
			{"id": "1", "name": "admin"},
			{"id": "2", "name": "editor"},
			{"id": "3", "name": "viewer"},
		}
	}

	// UI roleList query expects a plain array (roles.map(...))
	writeJSON(w, http.StatusOK, items)
}

func (h *Handler) ChatConfig(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	// Get configured LLM integrations as available models
	q := fmt.Sprintf(`
		SELECT elitea_title, type, data
		FROM %s.configuration
		WHERE section = 'llm' AND status_ok = true
		ORDER BY created_at, seq`, s)

	rows, err := h.pool.Query(ctx, q)

	models := make([]map[string]any, 0)
	defaultModel := ""
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var title, cType string
			var data []byte
			if rows.Scan(&title, &cType, &data) != nil {
				continue
			}
			models = append(models, map[string]any{
				"name":        title,
				"config_type": cType,
			})
			if defaultModel == "" {
				defaultModel = title
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"models":        models,
		"default_model": defaultModel,
	})
}

func (h *Handler) Notifications(w http.ResponseWriter, r *http.Request) {
	// This fallback is shadowed by the reviewed notification API wherever a
	// store is composed. It has no delta, and silently ignoring
	// `changes_since` would hand a syncing client a full page it would read
	// as "nothing was deleted" — so it refuses instead (ADR-0025 WP6).
	if r.URL.Query().Has("changes_since") {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid_sync_request",
			"message": "changes_since is not supported by this composition",
		})
		return
	}
	projectID := chi.URLParam(r, "projectID")
	ctx := r.Context()

	user, ok := auth.UserFromContext(ctx)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"notifications": []any{}, "total": 0})
		return
	}

	project, known := objectids.Param[objectids.ProjectID](projectID)
	if !known {
		// A malformed project id lists nothing, like a GUID no project has.
		writeJSON(w, http.StatusOK, map[string]any{"rows": []map[string]any{}, "total": 0})
		return
	}
	rows, err := h.pool.Query(ctx, `
		SELECT id, is_seen, meta, event_type, created_at
		FROM centry.notifications
		WHERE (project_id = $1 OR project_id IS NULL) AND user_id = $2
		ORDER BY created_at DESC, seq DESC
		LIMIT 50`, project, user.ID)

	items := make([]map[string]any, 0)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id objectids.NotificationID
			var eventType string
			var isSeen bool
			var meta []byte
			// timestamptz since shared 0316: written in UTC, as before.
			var createdAt time.Time
			if rows.Scan(&id, &isSeen, &meta, &eventType, &createdAt) == nil {
				var metaObj any
				_ = json.Unmarshal(meta, &metaObj) // meta is a DB jsonb column; malformed means nil metaObj
				items = append(items, map[string]any{
					"id": id, "is_seen": isSeen,
					"meta": metaObj, "event_type": eventType, "created_at": createdAt.UTC(),
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": items, "total": len(items)})
}

// publishActorID names the user a published version is attributed to, and
// reports whether there is one to name.
//
// The acting principal first, the draft's own author as the fallback — the
// same rule the skill publish path applies (internal/api/v2/skillpublish's
// actingUserID). A token principal that carries no owner resolves to no
// principal at all, and then the author is the honest answer: somebody
// published this version, and the only identity the request carries is the one
// stored on the row.
//
// The `false` return matters. A version whose author column holds nothing
// leaves the key OUT of the meta bag, so the dashboard reports `null` — "this
// platform does not know who published it" — rather than user 0, which reads
// as a real account and belongs to nobody.
func publishActorID(ctx context.Context, fallbackAuthorID objectids.UserID) (objectids.UserID, bool) {
	if actor, ok := importPrincipalUserID(ctx); ok {
		return actor.ID(), true
	}
	if fallbackAuthorID.Valid() {
		return fallbackAuthorID, true
	}
	return objectids.UserID{}, false
}

func (h *Handler) Publish(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// A project or version id that is not a GUID is the zero id: it matches no
	// row and no whitelist entry, so it answers like a GUID nobody has.
	project, _ := objectids.Param[objectids.ProjectID](projectID)
	versionID, _ := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	ctx := r.Context()

	// The publishing guardrail, enforced.
	//
	// Until this unit the admin Features page offered "Block Agent Publishing"
	// and this — the only publish path in the service — never asked. The switch
	// was a form control over a value nothing read, which on a guardrail is
	// worse than a missing feature: an operator who blocked publishing during an
	// incident would have been told it was blocked while every publish kept
	// succeeding.
	//
	// Checked FIRST, before the body is decoded and before the version is
	// looked up. A refusal that arrives after validation leaks which version
	// ids exist and whether their names collide, to a caller the platform has
	// just decided may not publish at all.
	if guard := h.publishGuardrail(ctx); !guard.allows(project) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "publishing is blocked on this deployment",
		})
		return
	}

	// The tenant schema is resolved AFTER the guardrail, and the order matters.
	// A blocked deployment must answer 403 for every caller, including one who
	// sends a project id this service cannot parse. Resolving the schema first
	// answers such a caller with 400, which tells them their id was the problem
	// and not the block — and it makes "is publishing blocked?" answerable by
	// the shape of the URL. TestGuardrailRefusesAProjectIdItCannotParse pins
	// this order.
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}

	var body struct {
		VersionName     string `json:"version_name"`
		ValidationToken string `json:"validation_token"`
		Category        string `json:"category"`
		ReleaseNotes    string `json:"release_notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if body.VersionName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": []map[string]any{
				{"loc": []string{"body", "version_name"}, "msg": "field required", "type": "value_error.missing"},
			},
		})
		return
	}

	// Validate version name: only alphanumeric, hyphens, underscores, dots
	for _, c := range body.VersionName {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": []map[string]any{
					{"loc": []string{"body", "version_name"}, "msg": "string does not match regex \"^[a-zA-Z0-9._-]+$\"", "type": "value_error.str.regex"},
				},
			})
			return
		}
	}

	// An agent installed from the Marketplace is someone else's work: it is
	// not published again as it stands. Fork it first (ADR-0051 decision 3).
	if marketplace.IsInstalledVersion(ctx, h.pool, s, versionID) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "installed_agent_not_publishable",
			"msg":   "This agent was installed from the Marketplace. Fork it before you publish it.",
		})
		return
	}

	// Agent lifecycle governance (ADR-0040 decision 3): a tier that needs
	// approval publishes only through an approved change request, so a
	// direct publish answers 409 change_request_required before the
	// publish checks and before anything is written. The transaction below
	// checks the tier again under the registry row's lock. A version that cannot be read is left
	// to the precheck's 404.
	if h.governor != nil {
		var versionAppID objectids.ApplicationID
		if err := h.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT application_id FROM %s.application_versions WHERE id = $1`, s), versionID).Scan(&versionAppID); err == nil {
			if err := h.governor.CheckDirectPublish(ctx, project, versionAppID); err != nil {
				writeGovernanceError(ctx, w, err)
				return
			}
		}
	}

	// The checks before the clone: the version, its name, its category, its
	// model and the validation gate (publish_core.go).
	appID, vAuthorID, refusal := h.publishPrecheck(ctx, s, projectID, versionID,
		body.VersionName, body.Category, publishValidation{token: body.ValidationToken, callerID: publishCallerID(r)})
	if refusal != nil {
		writeJSON(w, refusal.Status, refusal.Body)
		return
	}

	// A publish is all-or-nothing, for the reason ForkAgent is
	// (internal/api/oapiserver/publishing.go). The version clone, the two
	// attachment copies, the catalogue twin, the sub-agent copies and the
	// release run in one transaction. The tool copy used to run on the pool
	// with its error discarded, so a failed copy published a version and
	// answered 200. The user then saw a published agent that had lost every
	// toolkit, and nothing was logged. A published shell is worse than a
	// refusal the caller can retry, because the caller cannot see that it
	// must retry.
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to publish agent"})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op once Commit has run

	// The registry row's lock is the transaction's first statement, before
	// the version and release head locks the publish takes: the final
	// approval of a change request locks in that order too, so the two
	// publish paths cannot deadlock on one agent.
	if h.governor != nil {
		if err := h.governor.LockRegistryTx(ctx, tx, project, appID); err != nil {
			writeGovernanceError(ctx, w, err)
			return
		}
	}

	publishedBy, hasPublisher := publishActorID(ctx, vAuthorID)
	outcome, refusal := h.publishTx(ctx, tx, publishWrite{
		schema: s, projectID: projectID, appID: appID, versionID: versionID,
		versionName: body.VersionName, category: body.Category,
		publishedBy: publishedBy, hasPublisher: hasPublisher, releaseActorID: releaseActorID(r),
		releaseNotes: body.ReleaseNotes,
	})
	if refusal != nil {
		writeJSON(w, refusal.Status, refusal.Body)
		return
	}

	// The change request of this direct publish, approved by the publisher
	// alone, recorded in the same transaction for the audit trail.
	if h.governor != nil {
		if err := h.governor.RecordDirectPublishTx(ctx, tx, agentlifecycle.DirectPublish{
			ProjectID: project, ApplicationID: appID,
			SourceVersionID: versionID, PublishedVersionID: outcome.cloneID,
			ReleaseID: outcome.releaseID, VersionName: body.VersionName, Category: body.Category,
			ActorID: releaseActorID(r),
		}); err != nil {
			writeGovernanceError(ctx, w, err)
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to publish agent"})
		return
	}

	h.announcePublished(ctx, projectID, appID, outcome.cloneID, versionID, body.VersionName)
	writeJSON(w, http.StatusOK, publishResponse(appID, versionID, body.VersionName, outcome))
}

// deleteEmbeddedSubAgents removes the EMBEDDED COPIES a publish made under
// versionID. It does not touch the author's own agents.
//
// THE DISTINCTION IS THE WHOLE FUNCTION. A published version carries TWO
// sub-agent references for each sub-agent its draft had: the mapping the
// publish copied, which still names the AUTHOR'S OWN child agent, and the link
// to the private copy `embedSubAgents` then made. This walked both and deleted
// every application either of them named — so unpublishing a parent, or
// deleting it, destroyed the child agent the author still had open in the
// list. Nothing reported it: the deletes are best-effort by design, and the
// author's next read of that agent was a plain 404.
//
// `status = 'embedded'` is the marker `embedSubAgentsRecursive` writes on the
// copy it creates, and the same marker the recursion below already reads, so
// the two halves of this function now agree on what an embedded copy is. A
// reference whose version cannot be read leaves the application alone: an
// orphaned copy costs storage, and the alternative costs somebody their agent.
func (h *Handler) deleteEmbeddedSubAgents(ctx context.Context, q relationQuerier, schema string, versionID objectids.ApplicationVersionID) {
	refs, err := listApplicationToolReferences(ctx, q, schema, versionID)
	if err != nil {
		return
	}
	var embeddedAppIDs []objectids.ApplicationID
	for _, ref := range refs {
		if ref.ApplicationID.IsZero() || ref.VersionID.IsZero() {
			continue
		}
		var refStatus string
		if statusErr := q.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(status, '') FROM %s.application_versions WHERE id = $1`, schema),
			ref.VersionID).Scan(&refStatus); statusErr != nil {
			continue
		}
		if refStatus != "embedded" {
			continue
		}
		embeddedAppIDs = append(embeddedAppIDs, ref.ApplicationID)
	}

	for _, eAppID := range embeddedAppIDs {
		// ONLY an application that really holds an embedded version may be
		// deleted here, and the read below is the proof — not a lookup for the
		// recursion alone.
		//
		// A published version carries TWO application references per sub-agent,
		// not one. Publish copies the source version's entity_tool_mapping rows
		// onto the clone verbatim, which brings the author's own reference
		// across, and embedSubAgents then links the embedded copy beside it. So
		// the list above holds the author's private sub-agent as well as the
		// embedded snapshot, and the unguarded delete that used to follow
		// removed the author's agent — every version of it — the moment they
		// withdrew the parent. The agent simply vanished from their project,
		// with a 200 on the withdrawal and nothing in the log.
		//
		// `status = 'embedded'` is the discriminator because embedSubAgents
		// writes exactly that status on every copy it makes, at every level, and
		// nothing else does.
		var eVerID objectids.ApplicationVersionID
		_ = q.QueryRow(ctx, fmt.Sprintf(
			`SELECT id FROM %s.application_versions WHERE application_id = $1 AND status = 'embedded' LIMIT 1`, schema), eAppID).Scan(&eVerID) // failure leaves eVerID zero, safe
		if eVerID.IsZero() {
			continue
		}
		// Recursively delete sub-agents of this embedded agent
		h.deleteEmbeddedSubAgents(ctx, q, schema, eVerID)
		// Delete in FK-safe order: tool references → versions → application.
		// The reference cleanup walks the embedded app's versions so each
		// mapping is removed before its tool row is considered orphaned.
		versionRows, versionErr := q.Query(ctx, fmt.Sprintf(
			`SELECT id FROM %s.application_versions WHERE application_id = $1`, schema), eAppID)
		if versionErr == nil {
			var embeddedVersionIDs []objectids.ApplicationVersionID
			for versionRows.Next() {
				var id objectids.ApplicationVersionID
				if versionRows.Scan(&id) == nil {
					embeddedVersionIDs = append(embeddedVersionIDs, id)
				}
			}
			versionRows.Close()
			for _, embeddedVersionID := range embeddedVersionIDs {
				_, _ = deleteApplicationToolReferences(ctx, q, schema, embeddedVersionID, objectids.ApplicationID{}, objectids.ApplicationVersionID{})
			}
		}
		// The skill attachments of the embedded versions go with them, so the
		// frozen skill versions they pin are left unreferenced for the purge
		// the caller runs (#3714). The table has no version foreign key.
		// Probed first: a failed statement would abort the caller's
		// transaction, and this function's deletes are best effort.
		var hasSkillMapping bool
		_ = q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".entity_skill_mapping").Scan(&hasSkillMapping) // failure leaves false: skip
		if hasSkillMapping {
			_, _ = q.Exec(ctx, fmt.Sprintf(
				`DELETE FROM %[1]s.entity_skill_mapping WHERE entity_version_id IN (SELECT id FROM %[1]s.application_versions WHERE application_id = $1)`, schema), eAppID)
		}
		_, _ = q.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.application_versions WHERE application_id = $1`, schema), eAppID)
		_, _ = q.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.applications WHERE id = $1`, schema), eAppID)
	}
	// Clean up the sub-agent references on this version itself
	_, _ = deleteApplicationToolReferences(ctx, q, schema, versionID, objectids.ApplicationID{}, objectids.ApplicationVersionID{})
}

// embedSubAgents clones application-type tools from sourceVersionID onto targetVersionID.
// For each sub-agent tool, it creates a new embedded application+version, copies the
// tool and skill attachments of that sub-agent onto the embedded version, and links it.
//
// q is the publish transaction. Every copy is part of the publish: the
// release the publish records pins the embedded copies, so a failed copy
// fails the publish instead of publishing an agent that lost a sub-agent
// (it used to run on the pool after the commit, with failures logged only).
//
// It answers the skill-check findings of the skill texts the embed froze
// (#3714), for the publish to refuse.
func (h *Handler) embedSubAgents(ctx context.Context, q pgx.Tx, schema, projectID string, sourceVersionID, targetVersionID objectids.ApplicationVersionID) ([]map[string]any, error) {
	var findings []map[string]any
	err := h.embedSubAgentsRecursive(ctx, q, schema, projectID, sourceVersionID, targetVersionID, 0, &findings)
	return findings, err
}

func (h *Handler) embedSubAgentsRecursive(ctx context.Context, q pgx.Tx, schema, projectID string, sourceVersionID, targetVersionID objectids.ApplicationVersionID, depth int, findings *[]map[string]any) error {
	if depth > 5 {
		return nil
	}

	// Look up the parent published app ID (the application that owns targetVersionID)
	var parentAppID objectids.ApplicationID
	if err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT application_id FROM %s.application_versions WHERE id = $1`, schema), targetVersionID).Scan(&parentAppID); err != nil {
		return fmt.Errorf("read the parent of version %s: %w", targetVersionID, err)
	}

	refs, err := listApplicationToolReferences(ctx, q, schema, sourceVersionID)
	if err != nil {
		return fmt.Errorf("read the sub-agent references of version %s: %w", sourceVersionID, err)
	}

	ownerProjectID, known := objectids.Param[objectids.ProjectID](projectID)
	if !known && len(refs) > 0 {
		return fmt.Errorf("project id %q is not a project GUID", projectID)
	}

	for _, ref := range refs {
		// Skip pipeline sub-agents — they cannot be published/embedded —
		// and a reference whose version is gone: there is nothing to copy,
		// as before this ran in the publish transaction.
		var subAgentType string
		err := q.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(agent_type, '') FROM %s.application_versions WHERE id = $1`, schema), ref.VersionID).Scan(&subAgentType)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read sub-agent version %s: %w", ref.VersionID, err)
		}
		if subAgentType == "pipeline" {
			continue
		}

		// Clone the sub-agent application
		var embeddedAppID objectids.ApplicationID
		if err := q.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.applications (name, description, owner_id, created_at, updated_at)
			SELECT name, description, owner_id, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC'
			FROM %s.applications WHERE id = $1
			RETURNING id`, schema, schema), ref.ApplicationID).Scan(&embeddedAppID); errors.Is(err, pgx.ErrNoRows) {
			continue
		} else if err != nil {
			return fmt.Errorf("clone sub-agent application %s: %w", ref.ApplicationID, err)
		}

		// Clone the sub-agent version as 'embedded', adding source and parent metadata.
		// projectID is the caller's validated project id. It is NOT recovered
		// from schema: schema is a quoted identifier, so trimming the "p_"
		// prefix off it would leave the quotes in source_project_id.
		var embeddedVerID objectids.ApplicationVersionID
		if err := q.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.application_versions
				(application_id, name, status, author_id, llm_settings, instructions,
				 conversation_starters, welcome_message, agent_type, meta, pipeline_settings, soul, avatar_pack, created_at)
			SELECT $1, name, 'embedded', author_id, llm_settings, instructions,
				   conversation_starters, welcome_message, agent_type,
				   `+internaltools.StripSQL(`COALESCE(meta, '{}'::jsonb) || jsonb_build_object(
					   'source_version_id', $3::text,
					   'source_application_id', $4::text,
					   'source_project_id', $5::text,
					   'parent_published_app_id', $6::text,
					   'parent_published_version_id', $7::text
				   )`)+`,
				   pipeline_settings, soul, avatar_pack,
				   now() AT TIME ZONE 'UTC'
			FROM %s.application_versions WHERE id = $2
			RETURNING id`, schema, schema),
			embeddedAppID, ref.VersionID, ref.VersionID.String(), ref.ApplicationID.String(), projectID,
			parentAppID.String(), targetVersionID.String()).Scan(&embeddedVerID); err != nil {
			return fmt.Errorf("clone sub-agent version %s: %w", ref.VersionID, err)
		}

		// Clone entity_tool_mapping for the embedded version.
		if _, err := q.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
			SELECT $2, $3, entity_type, tool_id, selected_tools, keep_ready, now() AT TIME ZONE 'UTC'
			FROM %s.entity_tool_mapping WHERE entity_version_id = $1 ORDER BY id`, schema, schema),
			ref.VersionID, embeddedVerID, embeddedAppID); err != nil {
			return fmt.Errorf("copy the tool attachments of sub-agent version %s: %w", ref.VersionID, err)
		}

		// The skill attachments of the embedded version, FROZEN as the
		// publish freezes its own (#3714, repos/skill_freeze.go). The embed used
		// to copy the attachment rows as they were (#406), so the embedded
		// sub-agent pinned the author's editable skill versions and ran every
		// later edit of them.
		frozen, err := repos.FreezeSkillAttachmentsTx(ctx, q, schema, projectID, ref.VersionID, embeddedVerID)
		if err != nil {
			return fmt.Errorf("copy the skill attachments of sub-agent version %s: %w", ref.VersionID, err)
		}
		var subAgentName, subAgentVersionName string
		_ = q.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(a.name, ''), COALESCE(v.name, '') FROM %[1]s.application_versions v JOIN %[1]s.applications a ON a.id = v.application_id WHERE v.id = $1`, schema),
			embeddedVerID).Scan(&subAgentName, &subAgentVersionName) // a missing name only shortens the finding's context
		*findings = append(*findings, frozenSkillFindings(frozen, fmt.Sprintf("sub-agent: %s (%s)", subAgentName, subAgentVersionName))...)

		// Link the embedded copy onto the published version through the real
		// pair of tables. The author is the embedded version's own author and
		// the owner is the project, mirroring the attach path.
		var embeddedAuthorID objectids.UserID
		if err := q.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(author_id, '00000000-0000-0000-0000-000000000000'::uuid) FROM %s.application_versions WHERE id = $1`, schema),
			embeddedVerID).Scan(&embeddedAuthorID); err != nil {
			return fmt.Errorf("read embedded version %s: %w", embeddedVerID, err)
		}
		if err := insertApplicationToolReference(
			ctx, q, schema, targetVersionID, ref.Name,
			embeddedAppID, embeddedVerID,
			ownerProjectID, embeddedAuthorID,
		); err != nil {
			return fmt.Errorf("link embedded version %s: %w", embeddedVerID, err)
		}

		// Recursively embed sub-agents of this sub-agent
		if err := h.embedSubAgentsRecursive(ctx, q, schema, projectID, ref.VersionID, embeddedVerID, depth+1, findings); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) Unpublish(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// A version id that is not a GUID is the zero id: no row has it, so it
	// answers 404 like a GUID nobody has.
	versionID, _ := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // optional body; ignore decode errors

	// Check version exists and get meta
	var status string
	var metaStr string
	var authorID *objectids.UserID
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT status, COALESCE(meta::text, '{}'), author_id FROM %s.application_versions WHERE id = $1`, s), versionID).Scan(&status, &metaStr, &authorID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "version not found"})
		return
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(metaStr), &meta) // DB jsonb column; malformed means nil meta

	// The catalogue rows this unpublish must also take down, and the
	// releases it withdraws, are the reverted versions collected per branch
	// below.
	//
	// ONE TRANSACTION. The embedded copies' removal, the revert to draft,
	// the catalogue removal and the release withdrawal commit together or
	// not at all. They used to run one after the other on the pool, so a
	// failed catalogue removal or release withdrawal answered 500 after the
	// revert had committed: the version was a draft, its release stayed
	// published and the head pointed at it, and the retry answered 409
	// "version is not published" — nothing could repair it. Now a failure
	// leaves the version published and a retry runs the whole unpublish.
	var revertedVersionIDs []objectids.ApplicationVersionID
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op once Commit has run

	switch status {
	case "published", "embedded":
		h.deleteEmbeddedSubAgents(ctx, tx, s, versionID)

		// Revert to draft
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.application_versions SET status = 'draft' WHERE id = $1`, s), versionID); err != nil {
			slog.ErrorContext(ctx, "unpublish: revert to draft", "schema", s, "version_id", versionID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
			return
		}
		revertedVersionIDs = append(revertedVersionIDs, versionID)
	case "draft":
		// Unpublish via the source draft version: find all published clones and delete them
		var appID objectids.ApplicationID
		_ = tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT application_id FROM %s.application_versions WHERE id = $1`, s), versionID).Scan(&appID) // failure leaves appID zero
		pubRows, err := tx.Query(ctx, fmt.Sprintf(
			`SELECT id FROM %s.application_versions WHERE application_id = $1 AND status IN ('published','embedded') AND id != $2`, s), appID, versionID)
		if err != nil {
			slog.ErrorContext(ctx, "unpublish: read the published versions", "schema", s, "version_id", versionID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
			return
		}
		var pubVerIDs []objectids.ApplicationVersionID
		for pubRows.Next() {
			var pvid objectids.ApplicationVersionID
			if pubRows.Scan(&pvid) != nil {
				continue
			}
			pubVerIDs = append(pubVerIDs, pvid)
		}
		pubRows.Close()
		if len(pubVerIDs) == 0 {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "version is not published"})
			return
		}
		for _, pvid := range pubVerIDs {
			h.deleteEmbeddedSubAgents(ctx, tx, s, pvid)
			revertedVersionIDs = append(revertedVersionIDs, pvid)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.application_versions SET status = 'draft' WHERE application_id = $1 AND status IN ('published', 'embedded')`, s), appID); err != nil {
			slog.ErrorContext(ctx, "unpublish: revert to draft", "schema", s, "application_id", appID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
			return
		}
	default:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "version is not published"})
		return
	}

	// A reverted version is a draft again, so it follows its skills again: its
	// attachments are thawed from the frozen copies the publish made back to
	// the skill versions they were made from, and the copies nothing pins any
	// more are deleted (#3714, repos/skill_freeze.go). The withdrawn release
	// keeps its digest; the Marketplace snapshot keeps its own copy of the
	// text.
	for _, revertedID := range revertedVersionIDs {
		if err := repos.ThawSkillAttachmentsTx(ctx, tx, s, revertedID); err != nil {
			slog.ErrorContext(ctx, "unpublish: thaw the skill attachments", "schema", s, "version_id", revertedID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
			return
		}
	}
	if err := repos.PurgeUnreferencedFrozenSkillVersionsTx(ctx, tx, s, projectID); err != nil {
		slog.ErrorContext(ctx, "unpublish: purge the frozen skill versions", "schema", s, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
		return
	}

	// The Marketplace snapshots stay while a project holds them: the versions
	// are withdrawn, not deleted, and a listing with none left is delisted.
	// This runs first, because it reads the twin rows the next call deletes.
	if err := withdrawListingVersions(ctx, tx, projectID, revertedVersionIDs); err != nil {
		slog.ErrorContext(ctx, "unpublish: marketplace withdraw failed", "project_id", projectID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to withdraw the agent from the marketplace"})
		return
	}
	if err := removeCatalogTwins(ctx, tx, projectID, revertedVersionIDs); err != nil {
		slog.ErrorContext(ctx, "unpublish: catalog twin removal failed", "project_id", projectID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to remove the agent from the catalog"})
		return
	}
	// The releases of the reverted versions are withdrawn: they stay
	// readable, and stop being the published release.
	if err := h.withdrawReleases(ctx, tx, r, projectID, revertedVersionIDs); err != nil {
		slog.ErrorContext(ctx, "unpublish: withdraw the agent releases", "project_id", projectID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to withdraw the agent release"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.ErrorContext(ctx, "unpublish: commit", "project_id", projectID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to unpublish agent"})
		return
	}

	// …and give the release names back, one at a time, after the commit:
	// the rename is best effort (unpublish_name_release.go), it retries a
	// name a concurrent withdrawal took, and the replacement names are
	// per-row, so the counter has to see the names the previous rename
	// wrote (issue 854). The reverted row used to keep its name, which
	// spent the name for good.
	for _, revertedID := range revertedVersionIDs {
		h.releaseWithdrawnVersionName(ctx, s, revertedID)
	}

	if h.events != nil {
		h.events.Emit(ctx, projectID, "agent.version.unpublished", map[string]any{
			"source_version_id":    versionID,
			"reverted_version_ids": revertedVersionIDs,
			"reason":               body.Reason,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

// placeholderTextMarkers are substrings (checked case-insensitively) that mark
// a field as unfinished draft text rather than real content — #910/#911/#912.
var placeholderTextMarkers = []string{
	"todo", "tbd", "lorem ipsum", "placeholder", "xxx", "fixme",
	"fill me in", "fill this in", "describe your agent", "n/a",
}

// isPlaceholderText reports whether value looks like draft/placeholder text
// rather than real authored content.
func isPlaceholderText(value string) bool {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "" {
		return false
	}
	for _, marker := range placeholderTextMarkers {
		if strings.Contains(v, marker) {
			return true
		}
	}
	return false
}

// genericSubAgentNames blocklists sub-agent names that carry no discovery
// value on their own — #910.
var genericSubAgentNames = map[string]bool{
	"agent": true, "assistant": true, "bot": true, "chatbot": true,
	"untitled": true, "new agent": true, "test agent": true, "my agent": true,
}

// incompleteModelSettings reports the ONE llm_settings shape #908 is about: a
// model was chosen (the name is there) but the project it belongs to is not
// recorded, so nothing downstream can resolve it.
//
// The no-model-at-all case is deliberately NOT this: the legacy runtime raises
// its own, differently-worded "No LLM model configured" Critical for it
// (legacy/plugins/elitea_core/utils/publish_utils.py:2984-2990), which this
// port does not have — an agent published without naming a model still gets
// the platform default, and promoting that to a refusal is a separate
// behaviour change from the one #908 asks for.
func incompleteModelSettings(llm map[string]any) bool {
	name, _ := llm["model_name"].(string)
	if strings.TrimSpace(name) == "" {
		return false
	}
	mpid, ok := llm["model_project_id"]
	if !ok || mpid == nil {
		return true
	}
	// A present-but-empty id ("" from a form that submitted a blank select) is
	// the same absence, one encoding over.
	if s, isStr := mpid.(string); isStr && strings.TrimSpace(s) == "" {
		return true
	}
	return false
}

// genericPublishTags is the legacy runtime's `GENERIC_TAG_SET`
// (legacy/plugins/elitea_core/utils/publish_utils.py:112) verbatim — a tag set
// that says nothing about what an agent is FOR, and so cannot make it findable
// in the marketplace. #913.
var genericPublishTags = map[string]bool{
	"agent": true, "assistant": true, "ai": true, "bot": true, "helper": true,
}

// versionTagNames answers the names of the tags associated with a version, in
// a stable order. An unreadable association table answers an EMPTY list, which
// the tags rules read as "no tags" — the same thing the count-based query it
// replaced did on failure.
func (h *Handler) versionTagNames(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) []string {
	names := make([]string, 0)
	if h.pool == nil || schema == "" {
		return names
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT t.name
		FROM %s.application_version_tag_association a
		JOIN %s.tags t ON t.id = a.tag_id
		WHERE a.version_id = $1
		ORDER BY t.name`, schema, schema), versionID)
	if err != nil {
		slog.ErrorContext(ctx, "could not read the tag names of a version for publish validation",
			"schema", schema, "version_id", versionID, "err", err)
		return names
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			slog.ErrorContext(ctx, "could not scan a tag name for publish validation",
				"schema", schema, "version_id", versionID, "err", err)
			return names
		}
		names = append(names, name)
	}
	return names
}

// secretValuePrefixes are literal prefixes (checked case-sensitively, since
// provider key formats are case-sensitive) that reliably identify a value as
// an API key or credential rather than ordinary configuration — #909.
var secretValuePrefixes = []string{
	"sk-", "sk_live_", "sk_test_", "pk_live_", "pk_test_", "rk_live_",
	"AKIA", "ASIA", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "glpat-",
	"xoxb-", "xoxp-", "xoxa-", "xoxr-", "ya29.", "AIza", "Bearer ",
	"-----BEGIN",
}

// secretVariableNamePattern flags variable NAMES that suggest their value is
// a credential, so a shorter/less-distinctive secret value under such a name
// is still caught — #909.
var secretVariableNamePattern = regexp.MustCompile(`(?i)(api[_-]?key|secret|password|passwd|token|credential)`)

// looksLikeSecret reports whether an application variable's name/value pair
// looks like it stores a secret or API key that should not be published in
// plain text — #909.
func looksLikeSecret(name, value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}
	for _, prefix := range secretValuePrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	if secretVariableNamePattern.MatchString(name) && len(trimmed) >= 8 {
		return true
	}
	return false
}

// semverPattern matches a plain semantic-version-shaped string (an optional
// leading "v", MAJOR.MINOR.PATCH) — #914.
var semverPattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// runPublishValidation performs the pre-publish check for one version.
//
// projectID and callerID are threaded in for the AI step alone
// (publish_ai_validation.go, #940 A18): the advisory turn is billed and
// authorised against the CALLER asking for the validation, not against the
// agent being validated. Every deterministic rule below is unchanged by them.
//
// withAIStep is false on the publish route's inline gate (publish_core.go):
// the AI step only ever adds recommendations, the gate reads only `status`,
// so a model call there is latency the publish waits for and throws away.
// Only validate_for_publish, whose caller reads the recommendations, runs it.
func (h *Handler) runPublishValidation(
	ctx context.Context, s, projectID, callerID string, versionID objectids.ApplicationVersionID, versionName string, withAIStep bool,
) (map[string]any, int) {
	criticalIssues := []map[string]any{}
	warnings := []map[string]any{}
	recommendations := []map[string]any{}

	var vName, vStatus string
	var appID objectids.ApplicationID
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT application_id, name, status FROM %s.application_versions WHERE id = $1`, s), versionID).Scan(&appID, &vName, &vStatus)
	if err != nil {
		return nil, 0
	}

	// The fingerprint BEFORE the checks read anything: the token is issued
	// only when the agent still hashes the same afterwards, so a write that
	// lands while the check runs is not covered by a token for text the check
	// never saw.
	hashBefore := h.publishTokenContentHash(ctx, s, versionID)

	if vStatus == "published" {
		criticalIssues = append(criticalIssues, map[string]any{"field": "version", "issue": "version is already published", "source": "deterministic"})
	}

	// Check version name collision
	var nameExists bool
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s.application_versions WHERE application_id = $1 AND name = $2)`, s),
		appID, versionName).Scan(&nameExists) // failure leaves nameExists=false, safe
	if nameExists {
		criticalIssues = append(criticalIssues, map[string]any{"rule": "version_name_exists_in_source", "field": "version_name", "issue": "version name already exists", "source": "deterministic"})
	}

	// Check for generic version names
	genericNames := map[string]bool{"v1": true, "v2": true, "v3": true, "latest": true, "new": true, "test": true}
	isGenericVersionName := genericNames[strings.ToLower(versionName)]
	if isGenericVersionName {
		warnings = append(warnings, map[string]any{"field": "version_name", "issue": fmt.Sprintf("'%s' is a generic version name — consider something more descriptive", versionName), "source": "deterministic"})
	}

	// Suggest semantic versioning for a valid, non-generic name that is not
	// already semver-shaped — #914 (the one row ELITEA-0174 documents that had
	// no implementation; format and uniqueness are enforced elsewhere).
	if !isGenericVersionName && !nameExists && !semverPattern.MatchString(versionName) {
		recommendations = append(recommendations, map[string]any{
			"field":      "version_name",
			"suggestion": fmt.Sprintf("consider a semantic version like 1.0.0 instead of '%s'", versionName),
			"source":     "deterministic",
		})
	}

	// Main agent's own Name and Description — #911. `runPublishValidation`
	// otherwise only ever reads the VERSION row; the application row itself
	// (name, description) was never checked at all.
	var appName, appDescription string
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(name, ''), COALESCE(description, '') FROM %s.applications WHERE id = $1`, s), appID).
		Scan(&appName, &appDescription) // failure leaves both empty, safe

	// No upper-length warning here: names built from AUTOTEST_PREFIX (an
	// operational fixture concern, not a product one) routinely run past any
	// reasonable ceiling, and an upper bound is not what ELITEA-0169 tests for.
	trimmedAppName := strings.TrimSpace(appName)
	switch {
	case isPlaceholderText(trimmedAppName):
		criticalIssues = append(criticalIssues, map[string]any{"field": "name", "issue": "agent name looks like placeholder text and should be replaced with a descriptive name", "source": "deterministic"})
	case len(trimmedAppName) < 3:
		criticalIssues = append(criticalIssues, map[string]any{"field": "name", "issue": "agent name is too short (must be at least 3 characters)", "source": "deterministic"})
	}

	trimmedAppDescription := strings.TrimSpace(appDescription)
	switch {
	case isPlaceholderText(trimmedAppDescription):
		criticalIssues = append(criticalIssues, map[string]any{"field": "description", "issue": "agent description looks like placeholder text and should be replaced with a real description", "source": "deterministic"})
	case len(trimmedAppDescription) < 20:
		warnings = append(warnings, map[string]any{"field": "description", "issue": "agent description is too short for meaningful discovery", "source": "deterministic"})
	}

	// Collect sub-agent references
	type subAgentInfo struct {
		name      string
		appID     objectids.ApplicationID
		versionID objectids.ApplicationVersionID
		appName   string
		verName   string
		agentType string
	}
	toolRefs, saErr := listApplicationToolReferences(ctx, h.pool, s, versionID)
	var subAgents []subAgentInfo
	if saErr == nil {
		for _, ref := range toolRefs {
			var saAppName, saVerName, saAgentType string
			_ = h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(name,'') FROM %s.applications WHERE id = $1`, s), ref.ApplicationID).Scan(&saAppName)
			_ = h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(name,''), COALESCE(agent_type,'') FROM %s.application_versions WHERE id = $1`, s), ref.VersionID).Scan(&saVerName, &saAgentType)
			subAgents = append(subAgents, subAgentInfo{name: ref.Name, appID: ref.ApplicationID, versionID: ref.VersionID, appName: saAppName, verName: saVerName, agentType: saAgentType})
		}
	}

	// Cycle and nesting bounds — if broken, short-circuit (FU-244, PLAN §8.8).
	// The shared composition check, the one attach, save and run start use: a
	// circular reference through agents OR pipelines, at most 3 agent levels.
	// (This used to be its own walk that counted pipeline hops as levels and
	// never looked inside a pipeline's Agent nodes.)
	root := applicationcomposition.Identity{ApplicationID: appID, VersionID: versionID}
	err = applicationcomposition.Check(ctx, repos.NewCompositionSource(h.pool, s), root, nil)
	if refusal := applicationcomposition.Refusal(err); refusal != nil {
		return map[string]any{
			"status": "FAIL",
			"critical_issues": []map[string]any{{
				"field":   "sub_agents",
				"issue":   refusal.Message,
				"source":  "deterministic",
				"context": nil,
				"fix":     "Remove or change the attachment named in the issue",
			}},
			"warnings":                []map[string]any{},
			"recommendations":         []map[string]any{},
			"summary":                 fmt.Sprintf("Validation FAIL for version %s", versionID),
			"counts":                  map[string]any{"critical": 1, "warnings": 0, "suggestions": 0},
			"ai_validation_available": false,
			"validation_token":        nil,
		}, http.StatusUnprocessableEntity
	}
	if err != nil {
		slog.ErrorContext(ctx, "publish validation: composition check failed", "error", err)
	}

	// Load version details for content validation
	var instructions, welcomeMsg string
	var conversationStarters []byte
	var toolCount int
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(instructions, ''), COALESCE(welcome_message, ''), COALESCE(conversation_starters::text, '[]')::bytea FROM %s.application_versions WHERE id = $1`, s), versionID).Scan(&instructions, &welcomeMsg, &conversationStarters) // failure leaves empty strings
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COUNT(*) FROM %s.entity_tool_mapping WHERE entity_version_id = $1`, s), versionID).Scan(&toolCount) // failure leaves toolCount=0
	// The tag NAMES, not merely the count — #913's generic-tag rule reads them.
	tagNames := h.versionTagNames(ctx, s, versionID)

	// Parse conversation_starters
	var starters []string
	_ = json.Unmarshal(conversationStarters, &starters) // DB jsonb column; malformed means empty starters

	// Sparse agent: instructions too short (< 50 chars)
	if len(strings.TrimSpace(instructions)) < 50 {
		criticalIssues = append(criticalIssues, map[string]any{"field": "instructions", "issue": "agent instructions are too short for a meaningful public agent", "source": "deterministic"})
	}
	// Placeholder text and secret-shaped values in the instructions and in
	// every attached skill's content — issue 3534 (publish_content_checks.go).
	criticalIssues = append(criticalIssues, instructionsContentFindings(instructions, "")...)
	criticalIssues = append(criticalIssues, h.skillContentFindings(ctx, s, versionID.String(), "")...)

	// No conversation starters
	if len(starters) == 0 {
		warnings = append(warnings, map[string]any{"field": "conversation_starters", "issue": "no conversation starters — users won't know how to begin", "source": "deterministic"})
	}

	// Tags — #913, the three rules the legacy `TagsChecker` has
	// (legacy/plugins/elitea_core/utils/publish_utils.py:2824-2851), which this
	// port had collapsed into a single "fewer than three tags" Recommendation
	// that said the OPPOSITE of the first of them:
	//
	//   no tags at all      -> Critical  ("No tags defined")
	//   every tag generic   -> Warning   ("All tags are generic")
	//   more than two tags  -> Suggestion("Recommend 1-2 tags ...")
	//
	// The old rule fired a Recommendation for 0, 1 and 2 tags and stayed silent
	// for the case the legacy runtime recommends about, so an author with no tags
	// at all was told the same thing as an author with two good ones.
	switch {
	case len(tagNames) == 0:
		criticalIssues = append(criticalIssues, map[string]any{"field": "tags", "issue": "no tags defined — add at least one relevant tag", "source": "deterministic"})
	default:
		allGeneric := true
		for _, name := range tagNames {
			if !genericPublishTags[strings.ToLower(strings.TrimSpace(name))] {
				allGeneric = false
				break
			}
		}
		if allGeneric {
			warnings = append(warnings, map[string]any{"field": "tags", "issue": "all tags are generic — add domain-specific tags", "source": "deterministic"})
		}
		if len(tagNames) > 2 {
			recommendations = append(recommendations, map[string]any{"field": "tags", "suggestion": "recommend 1-2 tags for optimal discoverability in the marketplace", "source": "deterministic"})
		}
	}

	// Secrets/API keys stored in application variables — #909.
	// `runPublishValidation` never read this table at all before.
	rows, varErr := h.pool.Query(ctx, fmt.Sprintf(
		`SELECT name, COALESCE(value, '') FROM %s.application_variables WHERE application_version_id = $1`, s), versionID)
	if varErr == nil {
		for rows.Next() {
			var varName, varValue string
			if scanErr := rows.Scan(&varName, &varValue); scanErr != nil {
				continue
			}
			if looksLikeSecret(varName, varValue) {
				criticalIssues = append(criticalIssues, map[string]any{
					"field":   "application_variables",
					"issue":   fmt.Sprintf("variable '%s' appears to contain a secret or API key and should not be stored in application variables", varName),
					"source":  "deterministic",
					"context": fmt.Sprintf("variable: %s", varName),
				})
			}
		}
		rows.Close()
	}

	// Sub-agent validation (no cycle): check duplicates, skip pipelines, recurse
	if len(subAgents) > 0 {
		// Detect duplicate sub-agent names (excluding pipelines)
		nameCount := map[string]int{}
		for _, sa := range subAgents {
			if sa.agentType == "pipeline" {
				continue
			}
			nameCount[sa.appName]++
		}
		for name, count := range nameCount {
			if count > 1 {
				ctx1 := fmt.Sprintf("sub-agent: %s", name)
				criticalIssues = append(criticalIssues, map[string]any{
					"field":   "name",
					"issue":   fmt.Sprintf("sub-agent name is not unique (%d occurrences found)", count),
					"source":  "deterministic",
					"context": ctx1,
				})
			}
		}

		// Recursively validate sub-agents (skip pipelines)
		contentChecked := map[objectids.ApplicationVersionID]bool{}
		var validateSubAgents func(verID objectids.ApplicationVersionID, depth int)
		validateSubAgents = func(verID objectids.ApplicationVersionID, depth int) {
			if depth > 5 {
				return
			}
			saRefs, saErr2 := listApplicationToolReferences(ctx, h.pool, s, verID)
			if saErr2 != nil {
				return
			}
			for _, ref := range saRefs {
				var saAppName, saVerName, saAgentType, saInstr, saDesc string
				_ = h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(name,''), COALESCE(description,'') FROM %s.applications WHERE id = $1`, s), ref.ApplicationID).Scan(&saAppName, &saDesc)
				_ = h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(name,''), COALESCE(agent_type,''), COALESCE(instructions,'') FROM %s.application_versions WHERE id = $1`, s), ref.VersionID).Scan(&saVerName, &saAgentType, &saInstr)
				if saAgentType == "pipeline" {
					continue
				}
				saContext := fmt.Sprintf("sub-agent: %s (%s)", saAppName, saVerName)
				// The model findings of the sub-agent say which model (#3755);
				// the sub-agent's other findings keep the plain context.
				saModelContext := saContext
				if model := h.versionModelName(ctx, s, ref.VersionID); model != "" {
					saModelContext += ", model: " + model
				}
				if len(strings.TrimSpace(saInstr)) < 50 {
					criticalIssues = append(criticalIssues, map[string]any{
						"field":   "instructions",
						"issue":   "agent instructions are too short for a meaningful public agent",
						"source":  "deterministic",
						"context": saContext,
					})
				}
				// Issue 3534: the same content checks for the sub-agent and its
				// skills, once per sub-agent version however often it is reached.
				if !contentChecked[ref.VersionID] {
					contentChecked[ref.VersionID] = true
					criticalIssues = append(criticalIssues, instructionsContentFindings(saInstr, saContext)...)
					criticalIssues = append(criticalIssues, h.skillContentFindings(ctx, s, ref.VersionID.String(), saContext)...)
				}

				// Sub-agent Description — #912: a placeholder-text description is a
				// Critical, worded "Sub-agent '[name]': ..." per the documented case;
				// otherwise the existing <30-char Warning applies (raised from the
				// prior undocumented 20-char threshold).
				trimmedSaDesc := strings.TrimSpace(saDesc)
				switch {
				case isPlaceholderText(trimmedSaDesc):
					criticalIssues = append(criticalIssues, map[string]any{
						"field":   "description",
						"issue":   fmt.Sprintf("Sub-agent '%s': Description contains placeholder text and must be replaced with a real description", saAppName),
						"source":  "deterministic",
						"context": saContext,
					})
				case len(trimmedSaDesc) < 30:
					warnings = append(warnings, map[string]any{
						"field":   "description",
						"issue":   "sub-agent description is too short for meaningful discovery",
						"source":  "deterministic",
						"context": saContext,
					})
				}

				// Sub-agent Name — #910: length floor, generic blocklist and
				// placeholder text, beyond the existing duplicate-name uniqueness
				// check above. No upper-length ceiling: AUTOTEST_PREFIX-based
				// fixture names routinely run long for operational reasons that
				// have nothing to do with this rule.
				trimmedSaName := strings.TrimSpace(saAppName)
				switch {
				case isPlaceholderText(trimmedSaName):
					warnings = append(warnings, map[string]any{"field": "name", "issue": "sub-agent name looks like placeholder text and should be replaced", "source": "deterministic", "context": saContext})
				case len(trimmedSaName) < 3:
					warnings = append(warnings, map[string]any{"field": "name", "issue": "sub-agent name is too short (must be at least 3 characters)", "source": "deterministic", "context": saContext})
				case genericSubAgentNames[strings.ToLower(trimmedSaName)]:
					warnings = append(warnings, map[string]any{"field": "name", "issue": fmt.Sprintf("'%s' is a generic sub-agent name — consider something more descriptive", trimmedSaName), "source": "deterministic", "context": saContext})
				}

				// Sub-agent's own model — #936: the identical private-model rule the
				// MAIN agent already gets, applied to a sub-agent's llm_settings (the
				// recursive walk previously never read this column at all).
				var saLlmStr *string
				_ = h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT llm_settings::text FROM %s.application_versions WHERE id = $1`, s), ref.VersionID).Scan(&saLlmStr)
				if saLlmStr != nil {
					var saLlm map[string]any
					_ = json.Unmarshal([]byte(*saLlmStr), &saLlm) // DB jsonb column; malformed means empty map
					if incompleteModelSettings(saLlm) {
						// #908, sub-agent half — the same rule, attributed to
						// the sub-agent the settings belong to.
						criticalIssues = append(criticalIssues, map[string]any{
							"field":   "llm_settings",
							"issue":   "LLM model settings are incomplete (missing model_project_id) — re-select the LLM model in the agent editor before publishing",
							"source":  "deterministic",
							"context": saModelContext,
						})
					} else if mpid, ok := saLlm["model_project_id"]; ok && mpid != nil {
						if fmt.Sprintf("%v", mpid) != publicproject.IDString() {
							criticalIssues = append(criticalIssues, map[string]any{
								"field":   "llm_settings",
								"issue":   "model is not shared and cannot be used in published agents",
								"source":  "deterministic",
								"context": saModelContext,
							})
						}
					}
				}

				validateSubAgents(ref.VersionID, depth+1)
			}
		}
		validateSubAgents(versionID, 0)
	}

	// Check LLM model is from an accessible project
	var llmStr *string
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT llm_settings::text FROM %s.application_versions WHERE id = $1`, s), versionID).Scan(&llmStr) // failure leaves nil, safe
	if llmStr != nil {
		var llm map[string]any
		_ = json.Unmarshal([]byte(*llmStr), &llm) // DB jsonb column; malformed means empty map
		if incomplete := incompleteModelSettings(llm); incomplete {
			// #908 — the shape a cross-project import leaves behind: the model
			// NAME survives, the project it came from does not. Both this check
			// and Publish's own hard-check read the key only as
			// `ok && mpid != nil`, so an ABSENT key skipped the whole rule and
			// the agent published with settings nothing could resolve. The legacy
			// `LLMSharedModelChecker` raises this as a Critical
			// (legacy/plugins/elitea_core/utils/publish_utils.py:2993-3001).
			criticalIssues = append(criticalIssues, map[string]any{
				"field":  "llm_settings",
				"issue":  "LLM model settings are incomplete (missing model_project_id) — re-select the LLM model in the agent editor before publishing",
				"source": "deterministic",
			})
		} else if mpid, ok := llm["model_project_id"]; ok && mpid != nil {
			mpidStr := fmt.Sprintf("%v", mpid)
			// One project, for the reason Publish's hard-check above states.
			if mpidStr != publicproject.IDString() {
				criticalIssues = append(criticalIssues, map[string]any{
					"field":  "llm_settings",
					"issue":  "model is not shared and cannot be used in published agents",
					"source": "deterministic",
				})
			} else if refusal := h.publishGrantRefusal(ctx, llm); refusal != "" {
				// The same rule the publish itself applies, raised HERE so the
				// author reads it in the pre-publish check rather than only in
				// the refusal of the publish they then attempt.
				criticalIssues = append(criticalIssues, map[string]any{
					"field":  "llm_settings",
					"issue":  refusal,
					"source": "deterministic",
				})
			}
		}
	}

	// The agent's own findings name the agent (#3755), the way a sub-agent's
	// findings name the sub-agent in `context`; the model findings add the
	// model, so a check of an agent that wires several models and sub-agents
	// does not say "model is not shared" without saying whose. A finding that
	// already names a skill or a sub-agent keeps its own context.
	parentContext := fmt.Sprintf("agent: %s (%s)", appName, vName)
	parentModelContext := parentContext
	if model := h.versionModelName(ctx, s, versionID); model != "" {
		parentModelContext += ", model: " + model
	}
	for _, list := range [][]map[string]any{criticalIssues, warnings} {
		for _, issue := range list {
			if existing, present := issue["context"]; present && existing != nil {
				continue
			}
			if issue["field"] == "llm_settings" {
				issue["context"] = parentModelContext
			} else {
				issue["context"] = parentContext
			}
		}
	}

	status := "PASS"
	httpStatus := http.StatusOK
	if len(criticalIssues) > 0 {
		status = "FAIL"
		httpStatus = http.StatusUnprocessableEntity
	} else if len(warnings) > 0 {
		status = "WARN"
	}

	// Generate validation token (non-FAIL only)
	//
	// The token is a signed grant for THIS version, and it expires. It used to
	// be two random ids the publish route recognised by their shape alone, so
	// the check it stands in for could be skipped with any hexadecimal string
	// (issue 855).
	var token *string
	if status != "FAIL" {
		if hash := h.publishTokenContentHash(ctx, s, versionID); hash != "" && hash == hashBefore {
			t := issuePublishValidationToken(versionID, hash, time.Now().Add(publishValidationTokenTTL))
			token = &t
		}
	}

	// The AI step (#940 A18), AFTER `status` and the token are decided.
	//
	// That order is the rule, not an implementation detail: an advisory model
	// pass must not be able to change the outcome of a publishing gate, nor
	// which versions get a validation token. Its findings join
	// `recommendations`, which no status branch reads. A model that is broken,
	// absent or babbling answers `ai_validation_available: false` and leaves
	// everything above exactly as it was — which is ELITEA-0146 itself.
	var (
		aiFindings  []map[string]any
		aiAvailable bool
	)
	if withAIStep {
		aiFindings, aiAvailable = h.runPublishAIValidation(ctx, s, projectID, callerID, versionID.String())
	}
	recommendations = append(recommendations, aiFindings...)

	resp := map[string]any{
		"status":                  status,
		"critical_issues":         criticalIssues,
		"warnings":                warnings,
		"recommendations":         recommendations,
		"summary":                 fmt.Sprintf("Validation %s for version %s", status, versionID),
		"counts":                  map[string]any{"critical": len(criticalIssues), "warnings": len(warnings), "suggestions": len(recommendations)},
		"ai_validation_available": aiAvailable,
		"validation_token":        token,
	}

	return resp, httpStatus
}

// versionModelName is the model_name of a version's llm_settings, or "" when
// it names none.
func (h *Handler) versionModelName(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) string {
	var raw *string
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT llm_settings::text FROM %s.application_versions WHERE id = $1`, schema), versionID).Scan(&raw) // failure leaves nil, safe
	if raw == nil {
		return ""
	}
	var llm map[string]any
	_ = json.Unmarshal([]byte(*raw), &llm) // DB jsonb column; malformed means no model
	name, _ := llm["model_name"].(string)
	return strings.TrimSpace(name)
}

func (h *Handler) PublishValidate(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// A version id that is not a GUID is the zero id and finds no version.
	versionID, _ := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	// Parse body for version_name
	var body struct {
		VersionName string `json:"version_name"`
		Category    string `json:"category"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	// Validate version_name
	if body.VersionName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": []map[string]any{
				{"loc": []string{"body", "version_name"}, "msg": "field required", "type": "value_error.missing"},
			},
		})
		return
	}
	for _, c := range body.VersionName {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": []map[string]any{
					{"loc": []string{"body", "version_name"}, "msg": "string does not match regex \"^[a-zA-Z0-9._-]+$\"", "type": "value_error.str.regex"},
				},
			})
			return
		}
	}

	// Check version exists
	var exists bool
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s.application_versions WHERE id = $1)`, s), versionID).Scan(&exists) // failure leaves exists=false, returns 404
	if !exists {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "version not found"})
		return
	}

	resp, httpStatus := h.runPublishValidation(ctx, s, projectID, publishCallerID(r), versionID, body.VersionName, true)
	if resp == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "version not found"})
		return
	}

	writeJSON(w, httpStatus, resp)
}

func (h *Handler) VersionValidator(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// An id that is not a GUID is the zero id and finds nothing.
	applicationID, _ := objectids.Param[objectids.ApplicationID](chi.URLParam(r, "applicationID"))
	versionID, _ := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()
	q := fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s.application_versions WHERE id = $1 AND application_id = $2)`, s)
	var valid bool
	_ = h.pool.QueryRow(ctx, q, versionID, applicationID).Scan(&valid) // failure leaves valid=false, which is correct (not found)
	// Issue 3721: the toolkit card on the agent page warns from
	// toolkit_errors. `valid` keeps meaning "the version exists", and the
	// answer stays 200, so a reader of `valid` sees no change.
	toolkitErrors := []map[string]any{}
	definitionErrors := []map[string]any{}
	if valid {
		toolkitErrors = h.versionToolkitErrors(ctx, s, projectID, versionID)
		// Issue 4245: a pipeline the Worker refuses is not valid. The rules
		// are the ones a run applies when it starts (pipelinelimits).
		definitionErrors = h.versionDefinitionErrors(ctx, s, versionID)
		valid = len(definitionErrors) == 0
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": valid, "toolkit_errors": toolkitErrors, "definition_errors": definitionErrors})
}

func (h *Handler) publicApplicationDetail(w http.ResponseWriter, r *http.Request, ctx context.Context, applicationText string) {
	// An id that is not a GUID is the zero id and finds no application.
	applicationID, _ := objectids.Param[objectids.ApplicationID](applicationText)
	versionName := chi.URLParam(r, "versionName")
	publicProjectID := publicProjectIDOrDefault()
	schema := publicTenantSchema()

	// Find the application and its published version
	var appName, appDesc string
	var appID objectids.ApplicationID
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT id, name, COALESCE(description, '')
		FROM %s.applications WHERE id = $1`, schema), applicationID).Scan(&appID, &appName, &appDesc)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "application not found"})
		return
	}

	// Find the version
	var versionQuery string
	if versionName != "" {
		versionQuery = fmt.Sprintf(`
			SELECT id, name, status, agent_type, COALESCE(instructions, ''),
				COALESCE(welcome_message, ''), COALESCE(llm_settings::text, '{}'),
				COALESCE(meta::text, '{}'), COALESCE(conversation_starters::text, '[]'),
				COALESCE(pipeline_settings::text, '{}'), author_id
			FROM %s.application_versions
			WHERE application_id = $1 AND name = $2 AND status = 'published'`, schema)
	} else {
		versionQuery = fmt.Sprintf(`
			SELECT id, name, status, agent_type, COALESCE(instructions, ''),
				COALESCE(welcome_message, ''), COALESCE(llm_settings::text, '{}'),
				COALESCE(meta::text, '{}'), COALESCE(conversation_starters::text, '[]'),
				COALESCE(pipeline_settings::text, '{}'), author_id
			FROM %s.application_versions
			WHERE application_id = $1 AND status = 'published'
			ORDER BY created_at DESC, id DESC LIMIT 1`, schema)
	}

	var vID objectids.ApplicationVersionID
	var vName, vStatus, agentType, instrVal, welcomeVal string
	var llmJSON, metaJSON, startersJSON, pipelineJSON []byte
	var authorID *objectids.UserID

	var scanErr error
	if versionName != "" {
		scanErr = h.pool.QueryRow(ctx, versionQuery, applicationID, versionName).Scan(
			&vID, &vName, &vStatus, &agentType, &instrVal, &welcomeVal,
			&llmJSON, &metaJSON, &startersJSON, &pipelineJSON, &authorID)
	} else {
		scanErr = h.pool.QueryRow(ctx, versionQuery, applicationID).Scan(
			&vID, &vName, &vStatus, &agentType, &instrVal, &welcomeVal,
			&llmJSON, &metaJSON, &startersJSON, &pipelineJSON, &authorID)
	}
	if scanErr != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "published version not found"})
		return
	}

	var llmSettings, meta, starters, pipelineSettings any
	_ = json.Unmarshal(llmJSON, &llmSettings)           // DB jsonb columns
	_ = json.Unmarshal(metaJSON, &meta)                 // DB jsonb columns
	_ = json.Unmarshal(startersJSON, &starters)         // DB jsonb columns
	_ = json.Unmarshal(pipelineJSON, &pipelineSettings) // DB jsonb columns

	// Fetch tools
	tools := make([]map[string]any, 0)
	toolRows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT etm.tool_id, etm.entity_type, COALESCE(etm.selected_tools::text, '{}'),
			t.name, t.type, t.settings, etm.keep_ready
		FROM %s.entity_tool_mapping etm
		LEFT JOIN %s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1
		  AND COALESCE(t.type, '') <> 'application'
		ORDER BY etm.id`, schema, schema), vID)
	if err == nil {
		defer toolRows.Close()
		for toolRows.Next() {
			var toolID objectids.ToolkitID
			var entityType, selectedToolsStr string
			var tName, tType *string
			var tSettings []byte
			var keepReady bool
			if toolRows.Scan(&toolID, &entityType, &selectedToolsStr, &tName, &tType, &tSettings, &keepReady) != nil {
				continue
			}
			var selectedTools any
			_ = json.Unmarshal([]byte(selectedToolsStr), &selectedTools) // DB jsonb column
			var settings map[string]any
			if tSettings != nil {
				_ = json.Unmarshal(tSettings, &settings) // DB jsonb column
			}
			tool := map[string]any{
				"id":             toolID,
				"tool_id":        toolID,
				"entity_type":    entityType,
				"selected_tools": selectedTools,
			}
			if tName != nil {
				tool["name"] = *tName
			}
			if tType != nil {
				tool["type"] = *tType
			}
			if settings != nil {
				tool["settings"] = settings
			}
			if keepReady {
				tool["keep_ready"] = true
			}
			tools = append(tools, tool)
		}
		toolRows.Close()
	}
	// The same rule as an exported document.
	export := h.toolkitSettingsExporter()
	for _, tool := range tools {
		if settings, ok := tool["settings"].(map[string]any); ok {
			toolkitType, _ := tool["type"].(string)
			// On a schema read error every typed value is withheld, and the
			// agent can still be read.
			tool["settings"], _ = export(ctx, toolkitType, settings)
		}
	}

	// Fetch the sub-agent references. They live in the same two tables the
	// generic tool read above walks, but the baseline serialises them as their
	// own entries with the settings pair surfaced, so the expanded view keeps
	// that shape.
	if subAgentRefs, refErr := listApplicationToolReferences(ctx, h.pool, schema, vID); refErr == nil {
		for _, ref := range subAgentRefs {
			tools = append(tools, map[string]any{
				"id":   ref.ToolID,
				"name": ref.Name,
				"type": "application",
				"settings": map[string]any{
					"application_id":         ref.ApplicationID,
					"application_version_id": ref.VersionID,
				},
				"project_id": publicProjectID,
			})
		}
	}

	authorIDStr := ""
	if authorID != nil {
		authorIDStr = authorID.String()
	}

	versionDetails := map[string]any{
		"id":                    vID.String(),
		"application_id":        appID.String(),
		"name":                  vName,
		"status":                vStatus,
		"agent_type":            agentType,
		"instructions":          instrVal,
		"welcome_message":       welcomeVal,
		"llm_settings":          llmSettings,
		"meta":                  meta,
		"conversation_starters": starters,
		"pipeline_settings":     pipelineSettings,
		"author_id":             authorIDStr,
		"tools":                 tools,
		"tags":                  []any{},
	}

	resp := map[string]any{
		"id":              appID.String(),
		"name":            appName,
		"description":     appDesc,
		"version_details": versionDetails,
	}
	writeJSON(w, http.StatusOK, resp)
}

// `AdminPublishedAgents` used to sit here: dead code with no caller — no route
// in internal/api/router.go referenced it — that walked EVERY `p_%` schema in
// information_schema, swallowed any query error into an empty page, reported
// `adoption` as two hardcoded zeroes and returned no pagination at all. The
// real listing is internal/api/v2/eliteacore/admin_published_agents.go, which
// reads the public project the way the legacy original does and is registered
// on `GET /elitea_core/published_agents/console`.

func (h *Handler) TrendingAuthors(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []any{})
}

// `ModerationStatus` used to sit here, answering `{"status":"approved"}` to
// every caller for every entity — a gate that always said yes — while the POST
// registered on the same handler created nothing. Unit A14 replaces both with
// real project-scoped handlers over `centry.moderation_state`; see
// internal/api/v2/moderation/requests.go.

func (h *Handler) ApplicationRelation(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// A version id that is not a GUID is the zero id and finds nothing.
	versionID, _ := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	items := make([]map[string]any, 0)

	// Get skill mappings
	q := fmt.Sprintf(`SELECT skill_id FROM %s.entity_skill_mapping WHERE entity_version_id = $1`, s)
	rows, err := h.pool.Query(ctx, q, versionID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var skillID objectids.SkillID
			if rows.Scan(&skillID) != nil {
				continue
			}
			items = append(items, map[string]any{"type": "skill", "id": skillID})
		}
	}

	// Get tool mappings
	q2 := fmt.Sprintf(`SELECT tool_id FROM %s.entity_tool_mapping WHERE entity_version_id = $1`, s)
	rows2, err := h.pool.Query(ctx, q2, versionID)
	if err == nil {
		defer rows2.Close()
		for rows2.Next() {
			var toolID objectids.ToolkitID
			if rows2.Scan(&toolID) != nil {
				continue
			}
			items = append(items, map[string]any{"type": "tool", "id": toolID})
		}
	}

	// #894 — the question the route's NAME asks.
	//
	// Everything above answers the opposite one: the skills and tools THIS
	// version uses. `check_version_in_use` is routed here, and the agent
	// editor's delete flow needs the INVERSE — the parents that reference this
	// version as a sub-agent, and the versions it could be replaced by. The legacy
	// runtime answers exactly that
	// (`legacy/plugins/elitea_core/rpc/application.py: 1796-1868`: `in_use`,
	// `referencing_parents`, `replacement_versions`, `version_name`,
	// `application_id`), so the delete dialog could list the affected agents by
	// name and offer a replacement. Without it the dialog could only be wired to
	// data about the wrong relation, which is why it was never wired at all.
	//
	// `items` is kept beside the new keys rather than replaced: the same
	// handler also serves GET /application_relation/..., and an existing
	// reader of that list must not lose it.
	parents, replacements, versionName, applicationID := h.versionUsage(ctx, s, versionID)

	writeJSON(w, http.StatusOK, map[string]any{
		"items":                items,
		"in_use":               len(parents) > 0,
		"referencing_parents":  parents,
		"replacement_versions": replacements,
		"version_name":         versionName,
		"application_id":       applicationID,
	})
}

// versionUsage answers the four inverse facts #894 needs about one version:
// the parent versions that reference it as a sub-agent, the sibling versions
// it could be replaced by, its own name and its application id.
//
// A reference is a row of `elitea_tools` (type='application') whose settings
// name this version, JOINED to the parent through `entity_tool_mapping` — the
// exact pair `application_relation.go` writes. The join is what makes the
// answer trustworthy: the legacy runtime counts a tool row with NO valid parent
// mapping as an ORPHAN and reports `in_use: false` for it
// (rpc/application.py:1861-1863), because the delete cleans those up itself.
// Joining does the same thing, one statement instead of two loops.
//
// Every read is best-effort in the way the rest of this handler is: a failure
// answers "nothing references it", which is what the route answered for its
// whole life before this. It never turns a delete into a 500.
func (h *Handler) versionUsage(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) (parents []map[string]any, replacements []map[string]any, versionName string, applicationID string) {
	parents = make([]map[string]any, 0)
	replacements = make([]map[string]any, 0)
	var application objectids.ApplicationID
	if h.pool == nil {
		return parents, replacements, "", ""
	}

	var appID *objectids.ApplicationID
	var name *string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT application_id, name FROM %s.application_versions WHERE id = $1`, schema),
		versionID).Scan(&appID, &name); err != nil {
		slog.ErrorContext(ctx, "version usage: version read failed", "schema", schema, "version_id", versionID, "err", err)
		return parents, replacements, "", ""
	}
	if name != nil {
		versionName = *name
	}
	if appID != nil {
		applicationID = appID.String()
		application = *appID
	}

	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT parentApp.id, parentApp.name,
		       COALESCE(parentVersion.agent_type, ''),
		       parentVersion.id, parentVersion.name, tool.id
		FROM %s.elitea_tools AS tool
		JOIN %s.entity_tool_mapping AS mapping ON mapping.tool_id = tool.id
		JOIN %s.application_versions AS parentVersion ON parentVersion.id = mapping.entity_version_id
		JOIN %s.applications AS parentApp ON parentApp.id = parentVersion.application_id
		WHERE tool.type = 'application'
		  AND %s = $1
		ORDER BY parentApp.created_at, parentApp.id, parentVersion.created_at, parentVersion.id, tool.created_at, tool.id`,
		schema, schema, schema, schema, applicationToolSettingsVersionSQL), versionID)
	if err != nil {
		slog.ErrorContext(ctx, "version usage: referencing parents read failed", "schema", schema, "version_id", versionID, "err", err)
		return parents, replacements, versionName, applicationID
	}
	defer rows.Close()
	for rows.Next() {
		var (
			parentAppID     objectids.ApplicationID
			parentVersionID objectids.ApplicationVersionID
			toolID          objectids.ToolkitID
		)
		var parentAppName, parentAgentType, parentVersionName string
		if err := rows.Scan(&parentAppID, &parentAppName, &parentAgentType, &parentVersionID, &parentVersionName, &toolID); err != nil {
			slog.ErrorContext(ctx, "version usage: referencing parent scan failed", "err", err)
			break
		}
		parents = append(parents, map[string]any{
			"application_id":   parentAppID,
			"application_name": parentAppName,
			"application_type": parentAgentType,
			"version_id":       parentVersionID,
			"version_name":     parentVersionName,
			"tool_id":          toolID,
		})
	}

	if applicationID == "" {
		return parents, replacements, versionName, applicationID
	}
	versionRows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT id, name, created_at
		FROM %s.application_versions
		WHERE application_id = $1 AND id <> $2
		ORDER BY created_at, id`, schema), application, versionID)
	if err != nil {
		slog.ErrorContext(ctx, "version usage: replacement versions read failed", "schema", schema, "version_id", versionID, "err", err)
		return parents, replacements, versionName, applicationID
	}
	defer versionRows.Close()
	for versionRows.Next() {
		var id objectids.ApplicationVersionID
		var siblingName string
		var createdAt *time.Time
		if err := versionRows.Scan(&id, &siblingName, &createdAt); err != nil {
			slog.ErrorContext(ctx, "version usage: replacement version scan failed", "err", err)
			break
		}
		row := map[string]any{"id": id, "name": siblingName, "created_at": nil}
		if createdAt != nil {
			row["created_at"] = createdAt.Format(time.RFC3339)
		}
		replacements = append(replacements, row)
	}
	return parents, replacements, versionName, applicationID
}

func (h *Handler) Recommendations(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	q := fmt.Sprintf(`
		SELECT a.id, a.name, COALESCE(a.description, ''), COUNT(sl.id) as likes
		FROM %s.applications a
		LEFT JOIN %s.social_likes sl ON sl.entity_id = a.id AND sl.entity_name = 'application'
		WHERE COALESCE(a.meta ->> 'system', '') = ''
		GROUP BY a.id, a.name, a.description, a.created_at
		ORDER BY likes DESC, a.created_at DESC, a.id DESC
		LIMIT 10`, s, s)

	rows, err := h.pool.Query(ctx, q)
	items := make([]map[string]any, 0)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var id objectids.ApplicationID
			var name, desc string
			var likes int
			if rows.Scan(&id, &name, &desc, &likes) != nil {
				continue
			}
			items = append(items, map[string]any{
				"id": id.String(), "name": name, "description": desc, "likes": likes,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"applications": items, "total": len(items)})
}

func (h *Handler) UpdateAttachmentStorage(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// A version id that is not a GUID is the zero id and matches no row.
	versionID, _ := objectids.Param[objectids.ApplicationVersionID](chi.URLParam(r, "versionID"))
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	// The toolkit is named by its GUID. A text that is not one is a malformed
	// body; an absent toolkit_id stays an empty one, as before.
	toolkitID, _ := body["toolkit_id"].(string)
	if toolkitID != "" {
		if _, ok := objectids.Param[objectids.ToolkitID](toolkitID); !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
			return
		}
	}
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	_, _ = h.pool.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.application_versions
		SET meta = jsonb_set(COALESCE(meta, '{}')::jsonb, '{attachment_storage}', $1::jsonb)
		WHERE id = $2`, s),
		fmt.Sprintf(`{"toolkit_id":"%s"}`, toolkitID), versionID)

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// DefaultIconURLPrefix is the public path the default entity icons are served
// under. It follows /app/application_icon/ and /app/application_tool_icon/,
// the two static directories internal/api/router.go already mounts.
//
// The two-segment /icons/{projectID}/{filename} route is NOT this prefix: it
// serves the per-project icons a user uploads, out of the object store.
//
// NO ROUTE SERVES THIS PREFIX YET, and no build bakes icon files into the
// image. Read the consequence plainly. DefaultIconCatalogue enumerates a
// directory that no current image creates. GET
// /api/v2/elitea_core/default_icons/prompt_lib/{projectID} therefore answers
// `[]` in every build, and the "Default" section of the icon picker is empty.
//
// This state corrects a worse one. It is not the finished feature. The
// endpoint answered with five invented URLs before. Every one of them
// returned 404, and the picker drew five broken images, because it has no
// fallback for a url that fails. An empty section is honest.
//
// Three items complete the feature. The legacy runtime does all three
// (legacy/plugins/elitea_core/routes/application_icon.py:15 and
// legacy/plugins/elitea_core/module.py:599-616):
//
//  1. Mount a static file server on this prefix in internal/api/router.go,
//     beside /app/application_icon/ and /app/application_tool_icon/.
//  2. Add the prefix to internal/api/main_public_rules.go. A browser <img>
//     tag sends no Authorization header.
//  3. Give the pod the icon files. Legacy downloads the
//     EliteaAI/elitea_static archive into /data/static at start-up.
const DefaultIconURLPrefix = "/app/default_entity_icons/"

// defaultIconDataDir is the directory that holds the default entity icons.
// DEFAULT_ICON_DATA_DIR overrides it.
const defaultIconDataDir = "/data/static/elitea_static-main/default_entity_icons"

// iconDirEnvOr reads the icon directory override, or gives the compiled-in
// default.
//
// The `*Or(...)` NAME IS LOAD-BEARING, not a style choice. The env-drift gate
// (services/elitea-llm-gateway/scripts/env-drift-check.sh:117) sorts every env
// name the code reads by the shape of the call. A bare `os.Getenv("X")` counts
// as REQUIRED. It fails the gate when the chart never sets it. An
// `*Or("X", fallback)` call counts as DEFAULTED and only warns. This variable
// has a compiled-in default, so the second tier is the honest one. Read through
// a bare os.Getenv, it failed the gate. It then read as a feature that is
// silently broken in the deployed pod. It is not broken.
func iconDirEnvOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// DefaultIconCatalogue lists the default entity icons that exist on disk.
//
// It returns an empty slice when the directory is absent or empty. It NEVER
// invents a name: an entry the client cannot load renders as a broken image,
// because the icon picker has no fallback for a url that answers 404.
func DefaultIconCatalogue() []map[string]any {
	directory := iconDirEnvOr("DEFAULT_ICON_DATA_DIR", defaultIconDataDir)
	icons := make([]map[string]any, 0)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return icons
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		filename := entry.Name()
		if strings.HasPrefix(filename, ".") {
			continue
		}
		name := strings.TrimSuffix(filename, filepath.Ext(filename))
		icons = append(icons, map[string]any{
			"name": name,
			"url":  DefaultIconURLPrefix + url.PathEscape(filename),
		})
	}
	return icons
}

func (h *Handler) DefaultIcons(w http.ResponseWriter, _ *http.Request) {
	// The local is load-bearing. scripts/validate_contract_static.sh reads the
	// third argument of writeJSON to prove this route answers a plain array. Its
	// pattern accepts a slice literal or a lowercase identifier, so an inline
	// `DefaultIconCatalogue()` call left the shape unmeasured and failed the gate.
	icons := DefaultIconCatalogue()
	writeJSON(w, http.StatusOK, icons)
}

// iconBucket is the reserved system bucket every uploaded icon lands in
// (S20b) — fixed, not per-project-policy-configurable like S20a's
// attachment_bucket, since nothing in this stage's scope asks for that and
// icons have no retention/quota requirement distinct from "keep them".
const iconBucket = "icons"

func (h *Handler) UploadIcon(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	_ = r.ParseMultipartForm(512 * 1024) // ignore parse errors; FormFile will fail if parsing failed
	file, header, err := r.FormFile("file")
	if err != nil {
		// No file is a legitimate, storage-independent no-op (matches this
		// handler's pre-S20b behavior exactly) — do not gate it on h.store,
		// which only a real upload attempt needs.
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "url": ""})
		return
	}
	defer func() { _ = file.Close() }()

	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "icon storage is not configured"})
		return
	}

	if !validIconPathSegment(projectID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project"})
		return
	}

	filename := generateID() + safeIconExtension(header.Filename)
	ref, err := storage.NewObjectRef(projectID, iconBucket, filename)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project"})
		return
	}

	contentType := mime.TypeByExtension(safeIconExtension(header.Filename))
	if _, err := h.store.Put(r.Context(), ref, file, storage.PutOptions{ContentType: contentType, ContentLength: -1}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to save file"})
		return
	}

	url := fmt.Sprintf("/icons/%s/%s", projectID, filename)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":  true,
		"url": url,
		"icon_meta": map[string]any{
			"url":    url,
			"width":  64,
			"height": 64,
		},
	})
}

// DownloadIcon serves an uploaded icon at the exact URL UploadIcon already
// returns (/icons/{projectID}/{filename}) — before S20b nothing served this
// path at all (no route, no edge rule, no volume: every uploaded icon
// was unreachable). Deliberately not a *Handler method: this route must be
// mounted outside the authenticated /elitea_core route group — a browser
// <img src="..."> request carries no Authorization header — the same
// public, unauthenticated placement router.go already uses for the
// unrelated /app/application_icon/* and /app/application_tool_icon/*
// static file servers.
func DownloadIcon(store storage.ObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		projectID := chi.URLParam(r, "projectID")
		filename := chi.URLParam(r, "filename")
		ref, err := storage.NewObjectRef(projectID, iconBucket, filename)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		body, _, err := store.Get(r.Context(), ref, nil)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		defer func() { _ = body.Close() }()

		// nosniff + a content type derived only from the allowlisted
		// extension safeIconExtension itself enforces (never the backend-
		// reported ObjectInfo.ContentType, which for an object written
		// before this allowlist existed could still be arbitrary) — an
		// adversarial-review finding confirmed a stored-XSS path through
		// this route otherwise: it is public/unauthenticated by design (a
		// browser <img src> carries no auth header), so anything it serves
		// with a browser-sniffable or attacker-chosen Content-Type is
		// script-executable in the app's own origin.
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// nosniff is NOT sufficient on its own, because `.svg` is an allowlisted
		// icon extension and `image/svg+xml` is a genuine image type that a
		// browser executes script in when the response is rendered as a
		// DOCUMENT (top-level navigation, <object>, <embed>). nosniff only
		// suppresses MIME sniffing, so an uploaded SVG carrying a <script> would
		// otherwise run in this app's own origin, against the viewer's session
		// cookies, on a route that is public and unauthenticated by design.
		//
		// The upload side cannot close this: neither uploader validates the file
		// CONTENT, only the client-supplied extension. So it is closed here,
		// once, for every object this route can ever serve — including the ones
		// already stored before this header existed.
		//
		// `sandbox` with no tokens puts any rendered document in an opaque
		// origin with scripting disabled; `default-src 'none'` stops it fetching
		// anything. `Content-Disposition: attachment` makes a direct navigation
		// download the file instead of rendering it. None of the three affects
		// <img src>, which is how the product actually consumes these icons:
		// Content-Disposition is ignored for subresource loads, and an image is
		// not a document.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Content-Disposition", "attachment")
		if contentType := mime.TypeByExtension(safeIconExtension(filename)); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, body)
	}
}

func validIconPathSegment(value string) bool {
	return value != "" &&
		value != "." &&
		value != ".." &&
		len(value) <= 255 &&
		!strings.ContainsAny(value, "/\\\x00")
}

// allowedIconExtensions is the entire set safeIconExtension can return.
// S20b's adversarial review confirmed a stored-XSS path: without this
// allowlist, a caller could upload a "file.html"/"file.svg-with-script"-
// named part, have it stored and served back by DownloadIcon (a public,
// unauthenticated route, since a browser <img src> carries no auth header)
// with a browser-sniffable or attacker-chosen Content-Type, executing
// script in the app's own origin. Restricting storage to genuine image
// extensions closes this at the write path, which is more robust than
// relying on Content-Type alone at the read path (also hardened below).
var allowedIconExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".svg": true, ".webp": true, ".ico": true, ".bmp": true,
}

func safeIconExtension(filename string) string {
	const defaultExtension = ".png"

	lastSeparator := strings.LastIndexAny(filename, "/\\")
	if lastSeparator >= 0 {
		filename = filename[lastSeparator+1:]
	}
	lastDot := strings.LastIndexByte(filename, '.')
	if lastDot <= 0 || lastDot == len(filename)-1 {
		return defaultExtension
	}

	extension := strings.ToLower(filename[lastDot:])
	if len(extension) > 16 {
		return defaultExtension
	}
	for _, char := range extension[1:] {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') {
			return defaultExtension
		}
	}
	if !allowedIconExtensions[extension] {
		return defaultExtension
	}
	return extension
}

func (h *Handler) ListUploadedIcons(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"rows": []any{}, "total": 0})
}

func (h *Handler) UpdateIcon(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	versionID := chi.URLParam(r, "versionId")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	var iconMeta map[string]any
	if err := json.NewDecoder(r.Body).Decode(&iconMeta); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	// Update meta.icon_meta on the version
	_, _ = h.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.application_versions SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('icon_meta', $2::jsonb) WHERE id = $1`, s),
		versionID, mustJSON(iconMeta)) // best-effort update

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) DeleteIcon(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	name := chi.URLParam(r, "name")
	if !validIconPathSegment(projectID) || !validIconPathSegment(name) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ctx := r.Context()
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}

	// Clear icon_meta from all versions referencing this icon
	if h.pool != nil {
		_, _ = h.pool.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.application_versions SET meta = jsonb_set(meta, '{icon_meta}', '{}'::jsonb) WHERE meta->'icon_meta'->>'name' = $1`, s), name) // best-effort clear
	}

	// Best-effort remove — Delete is documented idempotent (S1 errors.go),
	// and this handler already returns 204 unconditionally below regardless
	// of outcome, matching its pre-S20b behavior for a missing/invalid file.
	if h.store != nil {
		if ref, err := storage.NewObjectRef(projectID, iconBucket, name); err == nil {
			_ = h.store.Delete(ctx, ref)
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// storedAgentType maps the `agent_type` an IMPORTED document carries onto the
// value `application_versions.agent_type` stores, and reports whether the
// import accepts it at all.
//
// The mapping exists because the platform's own markdown export does not write
// the stored spelling. `markdownAgentType` (export_markdown.go) writes `agent`
// for a stored `openai` agent, faithfully mirroring the legacy
// `_application_to_md`. The import's allow-list never had an `agent` member —
// the legacy `AgentTypes` enum has none either — so exporting an agent as
// markdown and posting its frontmatter back answered
// `Import function has been failed: invalid agent_type` (#845). The round trip
// closed only in a browser: both web clients rename `agent` to `openai` in
// their own file parser, and nothing in the API contract said they had to.
//
// The rename is done HERE rather than by changing the exporter, so that every
// `.agent.md` file already written — by this platform, by the legacy runtime,
// or by hand from the documented format — keeps importing.
//
// The empty string maps to `openai` as well: that is the column default this
// path applied before, and an entry that names no type is a plain agent.
func storedAgentType(raw string) (string, bool) {
	switch raw {
	case "":
		return agenttype.Agent, true
	default:
		return agenttype.Normalize(raw)
	}
}

// pipelineLimitRefusal applies the shared save-time pipeline bounds to every
// pipeline version an import or fork body carries. It runs before the
// application row is written, so a refused entry leaves nothing behind. Entries
// that are not JSON objects are skipped here and reported by the loop that
// handles them.
func pipelineLimitRefusal(versions []any) error {
	for _, raw := range versions {
		version, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if agentType, _ := version["agent_type"].(string); agentType != "pipeline" {
			continue
		}
		instructions, _ := version["instructions"].(string)
		if err := pipelinelimits.Check(instructions); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) ExportImportPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Checked before the body AND before the project id, because it is the
	// handler's own precondition and not the caller's fault. It shared a
	// branch with an empty entity list and answered 201, so an import that
	// could reach no database at all reported that it had imported
	// everything (#505).
	if h.pool == nil {
		slog.ErrorContext(ctx, "import: "+importWriteFailed)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": importWriteFailed})
		return
	}

	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}

	// Body can be either a flat array (import_wizard) or a map with an
	// "applications" key. Three faults lived in the ten lines this replaces,
	// and all three ended at the same 201 with an empty result:
	//
	//   - the io.ReadAll error was discarded, so a body that was cut off part
	//     way through was imported as far as it got, which is nothing;
	//   - both json.Unmarshal errors were discarded under a comment that said
	//     "malformed means empty entities", so a corrupt export file was a
	//     successful import of no entities;
	//   - the array branch tested bodyBytes[0], so a body with any leading
	//     whitespace — a newline from a text editor is enough — went to the map
	//     branch, failed to decode as a map, and took the same silent exit.
	//
	// bytes.TrimSpace removes the third. The other two are reported.
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxImportBody+1))
	if err != nil {
		slog.ErrorContext(ctx, "import: unable to read the request body", "schema", s, "error", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unable to read the request body"})
		return
	}
	if len(bodyBytes) > maxImportBody {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("the import file is larger than %d MiB", maxImportBody>>20)})
		return
	}
	entities, _, parseRefusal := importEntitiesFrom(bodyBytes)
	if parseRefusal != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": parseRefusal})
		return
	}

	if len(entities) == 0 {
		writeJSON(w, http.StatusCreated, map[string]any{
			"result": importChannels[any](nil, nil, nil),
			"errors": importChannels[any](nil, nil, nil),
		})
		return
	}

	userID, ok := importPrincipalUserID(ctx)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "an authenticated principal is required to import"})
		return
	}

	// Every agent entry is checked before anything is written; the first
	// failure answers 422 and names its field (import_validation.go).
	if !h.admitImport(w, r, projectID, entities) {
		return
	}

	// The toolkits the file asks to reuse are checked again before anything is
	// written (import_toolkit_reuse.go).
	reuse, refusal, err := h.toolkitReuseChoices(ctx, projectID, s, entities)
	if err != nil {
		slog.ErrorContext(ctx, "import: the toolkit choices could not be checked", "schema", s, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": importWriteFailed})
		return
	}
	if refusal != nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": refusal.message, "code": refusal.code,
			"import_uuid": refusal.importUUID, "toolkit_id": refusal.toolkitID,
		})
		return
	}

	outcome := h.runImport(ctx, h.pool, s, projectID, userID, entities, reuse)
	writeJSON(w, outcome.status(), outcome.envelope())
}

// runImport writes the entities of an import document through q: the pool
// for the import route, where each entity stands alone and a partial import
// answers 207, or one transaction for the team import, which keeps all of it
// or none (team_import.go).
//
// reuse holds the toolkit entries, by entity index, that use a toolkit the
// project already has instead of a new one (toolkitReuseChoices). Nil is every
// entry a new toolkit, as before.
func (h *Handler) runImport(ctx context.Context, q relationQuerier, s, projectID string, userID ownership.UserID, entities []any, reuse map[int]toolkitReuse) importOutcome {
	resultAgents := make([]map[string]any, 0)
	errorAgents := make([]any, 0)
	resultToolkits := make([]map[string]any, 0)
	errorToolkits := make([]any, 0)
	resultSkills := make([]map[string]any, 0)
	errorSkills := make([]any, 0)

	// Separate entities by type, preserving original indices for error reporting
	type toolkitEntry struct {
		entityIdx  int
		importUUID string
		raw        map[string]any
	}
	type agentEntry struct {
		entityIdx int
		raw       map[string]any
	}
	// A skill is an entity of its own, beside an agent and a toolkit. It had no
	// branch here, so every `entity: "skills"` entry the wizard sent fell to the
	// agent branch below and imported a phantom AGENT named after the skill
	// (#611). See import_skills.go.
	type skillEntry struct {
		entityIdx  int
		importUUID string
		raw        map[string]any
	}
	var agentEntries []agentEntry
	var toolkitEntries []toolkitEntry
	var skillEntries []skillEntry

	// An entry that is not a JSON object was dropped by a bare `continue`, so
	// the wizard showed it neither in the result nor in the errors and the
	// import still answered 201. It is reported on the agents channel because
	// nothing in an entry the handler cannot read says which channel it belongs
	// to, and the wizard maps an error entry by its index, not by its channel
	// (apps/elitea-ui, getErrorImportUUID).
	for i, raw := range entities {
		ent, ok := raw.(map[string]any)
		if !ok {
			errorAgents = append(errorAgents, map[string]any{
				"index": i, "name": "",
				"msg": "Import function has been failed: the entry is not a JSON object",
			})
			continue
		}
		entity, _ := ent["entity"].(string)
		switch entity {
		case "toolkits":
			iuuid, _ := ent["import_uuid"].(string)
			toolkitEntries = append(toolkitEntries, toolkitEntry{entityIdx: i, importUUID: iuuid, raw: ent})
		case "skills":
			iuuid, _ := ent["import_uuid"].(string)
			skillEntries = append(skillEntries, skillEntry{entityIdx: i, importUUID: iuuid, raw: ent})
		default:
			agentEntries = append(agentEntries, agentEntry{entityIdx: i, raw: ent})
		}
	}

	// Phase 0: Import the skills, so the per-version references the agents carry
	// have something to resolve against. `owner_id` on this table is the
	// DESTINATION PROJECT (#533), which is the same value the toolkit import
	// below reads through `tenantOwnerID`.
	// The destination project, resolved ONCE for both entity types. `owner_id`
	// on `skills` and on `elitea_tools` is the OWNING PROJECT and not a user
	// (#533), and both come from the same immutable path segment, so a second
	// resolution could only ever agree with the first — or drift away from it
	// after a later edit.
	destinationOwnerID, destinationOwnerErr := tenantOwnerID(projectID)

	importedSkills := map[string]importedSkill{}
	for _, se := range skillEntries {
		skillName, _ := se.raw["name"].(string)
		if destinationOwnerErr != nil {
			errorSkills = append(errorSkills, map[string]any{
				"index": se.entityIdx, "name": skillName,
				"msg": "Import function has been failed: " + destinationOwnerErr.Error(),
			})
			continue
		}
		created, err := h.importSkill(ctx, q, s, destinationOwnerID, userID, se.raw)
		// A skill can be written and still fail, because the row is inserted
		// before its versions are. The row then exists, so it is REPORTED and
		// REGISTERED rather than dropped: a caller that sees only
		// "it is not among the imported skills" cannot find the row it now owns,
		// and a reference to it can still resolve to the versions that landed.
		// The error is kept beside the result, which is the shape a failed
		// toolkit link already answers with (#420).
		if !created.id.IsZero() {
			if se.importUUID != "" {
				importedSkills[se.importUUID] = created
			}
			resultSkills = append(resultSkills, map[string]any{
				"id": created.id.String(), "name": skillName,
			})
		}
		if err != nil {
			slog.ErrorContext(ctx, "import: skill import failed",
				"schema", s, "name", skillName, "skill_id", created.id, "error", err)
			message := "Import function has been failed: " + err.Error()
			if !created.id.IsZero() {
				message = fmt.Sprintf(
					"Import function has been failed: skill %s was written and is incomplete: %s",
					created.id, err.Error())
			}
			errorSkills = append(errorSkills, map[string]any{
				"index": se.entityIdx, "name": skillName, "msg": message,
			})
		}
	}

	// Phase 1: Import agents and build import_uuid -> appID maps
	agentImportUUIDToAppID := map[string]objectids.ApplicationID{}
	importedByUUID := map[string]importedAgentRef{}
	agentVersionImportUUIDToVerID := map[string]objectids.ApplicationVersionID{}

	type importedAgentInfo struct {
		// appID is the zero id for an agent that was not written.
		appID    objectids.ApplicationID
		versions [][]map[string]any // per-version tool refs to resolve later
		skills   [][]any            // per-version skill refs, in the same order
		// versionIDs are the ids of the versions written, in the same order.
		versionIDs []objectids.ApplicationVersionID
	}
	importedAgents := make([]importedAgentInfo, 0)
	// One catalogue read for every agent of the import (issue 3143).
	var models importModelResolver
	if len(agentEntries) > 0 {
		models = h.importModelResolverFor(ctx, projectID)
	}

	for _, ae := range agentEntries {
		app := ae.raw
		name, _ := app["name"].(string)
		desc, _ := app["description"].(string)
		// An old export may carry text over the entity limits (issue 1968): cut, never fail.
		name, desc = entitylimits.Truncate(name, entitylimits.MaxNameLength), entitylimits.Truncate(desc, entitylimits.MaxDescriptionLength)

		versions, hasVersions := app["versions"].([]any)
		if !hasVersions || len(versions) == 0 {
			errorAgents = append(errorAgents, map[string]any{"index": ae.entityIdx, "name": name, "msg": "Import function has been failed: no versions provided"})
			importedAgents = append(importedAgents, importedAgentInfo{})
			continue
		}

		if firstVer, ok := versions[0].(map[string]any); ok {
			at, _ := firstVer["agent_type"].(string)
			if _, ok := storedAgentType(at); !ok {
				errorAgents = append(errorAgents, map[string]any{"index": ae.entityIdx, "name": name, "msg": "Import function has been failed: invalid agent_type: " + agenttype.Message(at)})
				importedAgents = append(importedAgents, importedAgentInfo{})
				continue
			}
		}

		if err := importedVersionsRefusal(versions); err != nil {
			errorAgents = append(errorAgents, map[string]any{"index": ae.entityIdx, "name": name, "msg": "Import function has been failed: " + err.Error()})
			importedAgents = append(importedAgents, importedAgentInfo{})
			continue
		}

		if destinationOwnerErr != nil {
			errorAgents = append(errorAgents, map[string]any{"index": ae.entityIdx, "name": name, "msg": "Import function has been failed: " + destinationOwnerErr.Error()})
			importedAgents = append(importedAgents, importedAgentInfo{})
			continue
		}
		// `applications.owner_id` is the DESTINATION PROJECT (#533), the same
		// value the skill and the toolkit imports above write. This statement
		// put the caller user id there, which made the agent invisible to every
		// legacy read: the legacy runtime filters `Application.owner_id ==
		// project_id`. The caller is the version author, one statement below.
		var appID objectids.ApplicationID
		err := q.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.applications (name, description, owner_id, created_at, updated_at)
			VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, s),
			name, desc, destinationOwnerID.ID()).Scan(&appID)
		if err != nil {
			errorAgents = append(errorAgents, map[string]any{"index": ae.entityIdx, "name": name, "msg": "Import function has been failed: " + err.Error()})
			importedAgents = append(importedAgents, importedAgentInfo{})
			continue
		}

		appImportUUID, _ := app["import_uuid"].(string)
		if appImportUUID != "" {
			agentImportUUIDToAppID[appImportUUID] = appID
		}

		createdVersions := make([]map[string]any, 0)
		var versionDetails map[string]any
		var versionToolRefs [][]map[string]any
		var versionSkillRefs [][]any
		var createdVersionIDs []objectids.ApplicationVersionID
		// The model the agent's first version runs on, as the import pinned it.
		var agentModel *importModelResolution

		for _, vRaw := range versions {
			v, ok := vRaw.(map[string]any)
			if !ok {
				errorAgents = append(errorAgents, map[string]any{
					"index": ae.entityIdx,
					"name":  name,
					"msg":   "Import function has been failed: a version entry is not a JSON object",
				})
				continue
			}
			vName, _ := v["name"].(string)
			if vName == "" {
				vName = "latest"
			}
			agentType, _ := v["agent_type"].(string)
			if stored, ok := storedAgentType(agentType); ok {
				agentType = stored
			}
			instructions, _ := v["instructions"].(string)
			welcomeMsg, _ := v["welcome_message"].(string)

			// Three jsonb columns, one rule. A key that is absent, or null,
			// keeps the column default. A key of the wrong JSON type, or one
			// that cannot be encoded, is reported. It used to take the same
			// empty default as an absent key, so a file whose llm_settings was
			// not an object imported an agent with no model, and answered 201.
			// The model is pinned to one this install holds, or to the
			// project's default, before the column is encoded (issue 3143).
			// A pipeline runs its nodes' models and keeps its settings. The
			// answer names the model of the first version actually created.
			var versionModel *importModelResolution
			if agentType != "pipeline" {
				versionModel = pinImportedModel(models, v)
			}
			llmJSON, llmErr := importedJSONObject(v, "llm_settings")
			startersJSON, startersErr := importedJSONArray(v, "conversation_starters")
			// Before meta is encoded: it rewrites meta.icon_meta to this
			// project's copy of the still (#1853).
			avatarPackJSON, avatarPackErr := h.carriedAvatarPack(ctx, v, projectID)
			// #3751: an exported agent may name the Code sandbox this install lacks.
			dropUnavailableImportedTools(v)
			metaJSON, metaErr := importedJSONObject(v, "meta")
			soulJSON, soulErr := importedSoul(v)
			pipelineSettingsJSON, pipelineSettingsErr := importedLayout(v)
			if columnErr := errors.Join(llmErr, startersErr, metaErr, soulErr, avatarPackErr, pipelineSettingsErr); columnErr != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": ae.entityIdx,
					"name":  name,
					"msg":   "Import function has been failed: unable to import version " + vName + ": " + columnErr.Error(),
				})
				continue
			}

			var vID objectids.ApplicationVersionID
			err = q.QueryRow(ctx, fmt.Sprintf(`
				INSERT INTO %s.application_versions (application_id, name, status, agent_type, instructions, welcome_message, llm_settings, conversation_starters, author_id, meta, pipeline_settings, soul, avatar_pack, created_at)
				VALUES ($1, $2, 'draft', $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9::jsonb, $12::jsonb, $10::jsonb, $11::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`, s),
				appID, vName, agentType, instructions, welcomeMsg, llmJSON, startersJSON, userID.ID(), metaJSON, soulJSON, avatarPackJSON, pipelineSettingsJSON).Scan(&vID)
			if err != nil {
				// Sibling of the tool-link defect below (#420). The bare
				// `continue` dropped the version and told nobody. The insert
				// above had already written the agent row. The import therefore
				// answered 201, and the agent held fewer versions than the file.
				// An agent whose every version failed held no version at all.
				slog.ErrorContext(ctx, "import: application version insert failed",
					"schema", s, "application_id", appID, "version_name", vName, "error", err)
				errorAgents = append(errorAgents, map[string]any{
					"index": ae.entityIdx,
					"name":  name,
					"msg":   "Import function has been failed: unable to import version " + vName + ": " + err.Error(),
				})
				continue
			}

			if agentModel == nil {
				agentModel = versionModel
			}

			vImportUUID, _ := v["import_version_uuid"].(string)
			if vImportUUID != "" {
				agentVersionImportUUIDToVerID[vImportUUID] = vID
			}

			// The version's authored variables. This path read the key not at
			// all, and the loss was total and silent: the export writes the
			// array from `p_<id>.application_variables`
			// (export_import.go, exportedVersionVariables), and every reader of
			// an agent reads that same table back — the version-detail GET the
			// editor reloads through, `GetVersionExpanded`, and the next
			// export. An import therefore answered 201 with an agent whose
			// declared variables were gone from the screen, gone from the API,
			// gone from the runtime, and gone from any document made of it
			// afterwards, so the round trip could not survive a second trip.
			//
			// `meta` is not the store and cannot stand in for it: it is carried
			// verbatim from the file above, so it holds a variable only when
			// the source project was this platform (`versionFromBody` mirrors
			// the list into it for the write echo) and never when the source
			// was the legacy runtime, whose `update_version` dumps with
			// `exclude={'tags', 'variables', 'tools'}`.
			//
			// Reported, not best-effort. A variable is a value the agent needs
			// to run, so a lost one is the same 201-with-a-broken-agent the
			// fork path's identical insert was changed away from, and the
			// caller reads both through the same wizard channel.
			//
			// `importedVariables` collects the rows that were WRITTEN, so the
			// echo below can report what the database holds rather than what
			// the file asked for.
			importedVariables := make([]map[string]any, 0)
			if vars, ok := v["variables"].([]any); ok {
				for _, varRaw := range vars {
					varMap, _ := varRaw.(map[string]any)
					if varMap == nil {
						continue
					}
					varName, _ := varMap["name"].(string)
					varValue, _ := varMap["value"].(string)
					if _, err := q.Exec(ctx, fmt.Sprintf(`
						INSERT INTO %s.application_variables (application_version_id, name, value, created_at) VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC')`, s),
						vID, varName, varValue); err != nil {
						slog.ErrorContext(ctx, "import: application variable insert failed",
							"schema", s, "version_id", vID, "variable", varName, "error", err)
						errorAgents = append(errorAgents, map[string]any{
							"index": ae.entityIdx,
							"name":  name,
							"msg":   "Import function has been failed: unable to import variable " + varName + ": " + err.Error(),
						})
						continue
					}
					importedVariables = append(importedVariables, map[string]any{
						"name": varName, "value": varValue,
					})
				}
			}

			// The version's tags, one key over from the variables and lost the
			// same way: the file carries them (export_import.go,
			// exportedVersionTags), and this path read the key not at all, so an
			// exported agent could not bring its tags home. They go to the store
			// the editor, the version-detail GET, the publish validation and the
			// next export all use. See importVersionTags for the store, the
			// conflict rule and why each failure is reported.
			importedTags, tagFailures := h.importVersionTags(ctx, q, s, vName, vID, v)
			for _, message := range tagFailures {
				slog.ErrorContext(ctx, "import: application version tag write failed",
					"schema", s, "version_id", vID, "message", message)
				errorAgents = append(errorAgents, map[string]any{
					"index": ae.entityIdx,
					"name":  name,
					"msg":   "Import function has been failed: " + message,
				})
			}

			// Collect tool refs for later resolution
			var toolRefs []map[string]any
			if tools, ok := v["tools"].([]any); ok {
				for _, toolRaw := range tools {
					if tr, ok := toolRaw.(map[string]any); ok {
						toolRefs = append(toolRefs, tr)
					}
				}
			}
			versionToolRefs = append(versionToolRefs, toolRefs)
			// Appended beside the tool refs and after the same successful
			// insert, so phase 3 can index all three against `createdVersions`.
			versionSkillRefs = append(versionSkillRefs, versionSkillReferences(v))
			createdVersionIDs = append(createdVersionIDs, vID)

			createdVersions = append(createdVersions, map[string]any{
				"id":             vID.String(),
				"application_id": appID.String(),
				"name":           vName,
				"status":         "draft",
			})

			var llmParsed, startersParsed, metaParsed any
			_ = json.Unmarshal([]byte(llmJSON), &llmParsed)           // already marshaled above; can't fail
			_ = json.Unmarshal([]byte(startersJSON), &startersParsed) // already marshaled above; can't fail
			_ = json.Unmarshal([]byte(metaJSON), &metaParsed)         // already marshaled above; can't fail

			// `meta`, `variables` and `tags` were all absent from this map,
			// while the sibling fork echo and the version-detail GET both carry
			// them. The echo therefore UNDER-REPORTED the write: the wizard read
			// back an agent with no variables and no tags from a request that
			// had just stored both, and a caller comparing the echo with the
			// file it sent would conclude the import had dropped them.
			//
			// Each key is what was PERSISTED, not what was asked for:
			// `variables` and `tags` hold the rows that were actually written —
			// a failed one is in `errors.agents` and must not also appear here —
			// and `tags` carries each tag's stored id and stored `data`, which
			// is the {id, name, data} shape the version-detail GET answers with
			// (applications/handler.go, versionTagsOrEmpty). `meta` is the value
			// the column took.
			versionDetails = map[string]any{
				"id":                    vID.String(),
				"application_id":        appID.String(),
				"name":                  vName,
				"status":                "draft",
				"author_id":             userID.String(),
				"agent_type":            agentType,
				"instructions":          instructions,
				"welcome_message":       welcomeMsg,
				"llm_settings":          llmParsed,
				"conversation_starters": startersParsed,
				"meta":                  metaParsed,
				"variables":             importedVariables,
				"tags":                  importedTags,
				"tools":                 []any{},
			}
		}

		// The definitions the file carries beside its versions: evaluation
		// datasets linked to the new agent and memory seeds as pending entries
		// (import_carried.go). Written only for an agent that has a version,
		// and reported like a variable: a lost one makes the answer 207, and
		// fails a team import whole.
		if len(createdVersions) > 0 {
			for _, message := range h.importCarriedDefinitions(ctx, q, s, projectID, appID, userID, app) {
				slog.ErrorContext(ctx, "import: carried definition write failed",
					"schema", s, "application_id", appID, "message", message)
				errorAgents = append(errorAgents, map[string]any{
					"index": ae.entityIdx, "name": name,
					"msg": "Import function has been failed: " + message,
				})
			}
		}

		if appImportUUID != "" && len(createdVersions) > 0 {
			importedByUUID[appImportUUID] = importedAgentRef{index: ae.entityIdx, appID: appID, versionID: createdVersionIDs[0], name: name}
		}
		agentResult := map[string]any{
			"id":              appID.String(),
			"name":            name,
			"description":     desc,
			"owner_id":        projectID,
			"versions":        createdVersions,
			"version_details": versionDetails,
		}
		if agentModel != nil && len(createdVersions) > 0 {
			agentResult["model"] = agentModel
		}
		resultAgents = append(resultAgents, agentResult)
		importedAgents = append(importedAgents, importedAgentInfo{
			appID: appID, versions: versionToolRefs, skills: versionSkillRefs, versionIDs: createdVersionIDs,
		})
	}

	// Phase 2: Import toolkits, resolving settings.import_uuid for type=application
	importUUIDToToolID := map[string]objectids.ToolkitID{}
	failedToolkitImportUUIDs := map[string]bool{}

	// What each imported toolkit IS, by the row id the link phase resolves to.
	//
	// Phase 3 used to describe every link it wrote as
	// `{"type": "custom", "name": ""}`, a literal, so the import answer named
	// no toolkit at all: an import of a real `application`, `github` or `mcp`
	// toolkit reported an unnamed custom one on the version it had just
	// attached it to, while `result.toolkits` — built from the same two values,
	// one phase earlier — named it correctly. The wizard shows the version's
	// tool list back to the user as the account of what the import did, so the
	// one screen that reports the attachment could not say which toolkit was
	// attached.
	//
	// The map is filled by the SAME statement that registers the id in
	// `importUUIDToToolID`, and phase 3 resolves a tool id only through that
	// map, so the two cannot disagree about a toolkit.
	type importedToolkitSummary struct {
		name        string
		toolkitType string
	}
	importedToolkitByID := map[objectids.ToolkitID]importedToolkitSummary{}
	// The toolkit entries that use an existing toolkit (import_toolkit_reuse.go),
	// by import uuid: the file's own settings, whose `selected_tools` is the
	// tool list a link of this toolkit carries when the link names none. A link
	// to one of them is merged per version and never edits the row.
	reusedFileSettings := map[string]map[string]any{}
	reusedToolIDs := map[objectids.ToolkitID]bool{}

	// elitea_tools.owner_id is the DESTINATION PROJECT and is NOT NULL on a
	// schema this repository's migration corpus made — see
	// importToolkitInsertSQL for the column's meaning and the evidence for it.
	// It is the value phase 0 already resolved.
	toolkitOwnerID, toolkitOwnerErr := destinationOwnerID, destinationOwnerErr

	// One checker per request: each schema source is read once.
	var checkToolkitType func(context.Context, string) error
	if len(toolkitEntries) > 0 {
		checkToolkitType = h.toolkitTypeChecker()
	}
	for _, tk := range toolkitEntries {
		tkName, _ := tk.raw["name"].(string)
		tkType, _ := tk.raw["type"].(string)
		if tkType == "" {
			tkType = "custom"
		}

		// A toolkit the person chose to reuse (import_toolkit_reuse.go) is not
		// written: no row, no settings, no tool list. The agents link to the
		// existing row, and the result says so.
		if existing, reused := reuse[tk.entityIdx]; reused {
			fileSettings, _ := tk.raw["settings"].(map[string]any)
			var unbound []string
			if existing.toolkitType != "application" && fileSettings != nil {
				_, unbound = unboundToolkitSettings(fileSettings)
			}
			if tk.importUUID != "" {
				importUUIDToToolID[tk.importUUID] = existing.id
				reusedFileSettings[tk.importUUID] = fileSettings
			}
			reusedToolIDs[existing.id] = true
			importedToolkitByID[existing.id] = importedToolkitSummary{name: existing.name, toolkitType: existing.toolkitType}
			// The person connects it only when it holds no connection of its
			// own and the file's toolkit needed one. dropped_settings is not
			// set: nothing of the file was applied.
			imported := map[string]any{"id": existing.id.String(), "name": existing.name, "type": existing.toolkitType, "reused": true}
			if !existing.connected && len(unbound) > 0 {
				imported["needs_connection"] = true
			}
			resultToolkits = append(resultToolkits, imported)
			continue
		}

		// A type the toolkits API refuses (400 "unknown toolkit type") is
		// refused here too (#4510): no row is written, the entry names the
		// toolkit and its type, and the agents that reference it import
		// without it.
		if refusal := importToolkitTypeRefusal(checkToolkitType(ctx, tkType), tkType); refusal != "" {
			errorToolkits = append(errorToolkits, map[string]any{
				"index": tk.entityIdx, "name": tkName, "type": tkType, "msg": refusal,
			})
			failedToolkitImportUUIDs[tk.importUUID] = true
			continue
		}

		// A toolkit's settings hold its URL, its repository and everything else
		// the toolkit needs to reach its service. A `settings` key of the wrong
		// JSON type was replaced with an empty object, so the toolkit imported,
		// answered 201 and could reach nothing.
		settings, hasSettings := tk.raw["settings"].(map[string]any)
		if !hasSettings {
			if raw, present := tk.raw["settings"]; present && raw != nil {
				errorToolkits = append(errorToolkits, map[string]any{
					"index": tk.entityIdx, "name": tkName,
					"msg": "Import function has been failed: settings must be a JSON object",
				})
				failedToolkitImportUUIDs[tk.importUUID] = true
				continue
			}
			settings = map[string]any{}
		}

		// For type=application, resolve settings.import_uuid to actual agent ID
		if tkType == "application" {
			settingsImportUUID, _ := settings["import_uuid"].(string)
			if settingsImportUUID != "" {
				if resolvedAppID, found := agentImportUUIDToAppID[settingsImportUUID]; found {
					// #3464: the settings are written as the id pair and the
					// project of the child (#4690) ALONE, the shape
					// insertApplicationToolReference writes and the run's
					// freeze admits (agentexecution,
					// freezeCurrentStoredApplicationReference). Kept beside the import keys, the attached
					// pipeline listed under Tools and refused to run. A
					// version key that names no imported version takes the
					// child's first imported version.
					versionID := importedByUUID[settingsImportUUID].versionID
					settingsVersionUUID, _ := settings["import_version_uuid"].(string)
					if vID, vfound := agentVersionImportUUIDToVerID[settingsVersionUUID]; vfound {
						versionID = vID
					}
					// A child none of whose versions was written has nothing to
					// point at: a link to version 0 would list under Tools and
					// refuse at run time, so it is refused here instead.
					if versionID.IsZero() {
						errorToolkits = append(errorToolkits, map[string]any{
							"index": tk.entityIdx,
							"name":  tkName,
							"msg":   "Unable to link toolkit_import_uuid: " + settingsImportUUID + " to any imported version of that application",
						})
						failedToolkitImportUUIDs[tk.importUUID] = true
						continue
					}
					settings = map[string]any{
						"application_id":         resolvedAppID,
						"application_version_id": versionID,
						// The child was imported into this project (#4690).
						"application_project_id": toolkitOwnerID.ID(),
					}
				} else {
					errorToolkits = append(errorToolkits, map[string]any{
						"index": tk.entityIdx,
						"name":  tkName,
						"msg":   "Unable to link toolkit_import_uuid: " + settingsImportUUID + " to any imported application",
					})
					failedToolkitImportUUIDs[tk.importUUID] = true
					continue
				}
			}
		}

		// Credentials never import (issue 3137): secret fields and
		// configuration references are dropped, so the toolkit lands unbound
		// and the result names what the person has to connect. A sub-agent
		// toolkit carries no credential and keeps its resolved ids.
		var unbound []string
		if tkType != "application" {
			if kept, ok := keptBindingsOf(ctx); ok {
				// A restore with passwords and keys keeps the references to what
				// it wrote itself, and drops and lists every other one.
				settings, unbound = boundToolkitSettings(settings, kept)
			} else {
				settings, unbound = unboundToolkitSettings(settings)
			}
		}

		settingsJSON, settingsErr := importedJSONEncode("settings", settings)
		if settingsErr != nil {
			errorToolkits = append(errorToolkits, map[string]any{
				"index": tk.entityIdx, "name": tkName,
				"msg": "Import function has been failed: " + settingsErr.Error(),
			})
			failedToolkitImportUUIDs[tk.importUUID] = true
			continue
		}

		tkDesc, _ := tk.raw["description"].(string)
		tkName, tkDesc = entitylimits.Truncate(tkName, entitylimits.MaxNameLength), entitylimits.Truncate(tkDesc, entitylimits.MaxDescriptionLength)
		if toolkitOwnerErr != nil {
			errorToolkits = append(errorToolkits, map[string]any{"index": tk.entityIdx, "name": tkName, "msg": "Import function has been failed: " + toolkitOwnerErr.Error()})
			failedToolkitImportUUIDs[tk.importUUID] = true
			continue
		}
		_ = settingsJSON // encodable; the insert seals an MCP toolkit's header values first (#4088)
		toolID, err := h.insertImportedToolkit(ctx, q, s, projectID, tkName, tkType, settings,
			toolkitOwnerID.ID(), userID.ID(), tkDesc, importedDiscoveryOff(tk.raw))
		if err == nil {
			if tk.importUUID != "" {
				importUUIDToToolID[tk.importUUID] = toolID
			}
			importedToolkitByID[toolID] = importedToolkitSummary{name: tkName, toolkitType: tkType}
			imported := map[string]any{"id": toolID.String(), "name": tkName, "type": tkType}
			if len(unbound) > 0 {
				imported["needs_connection"] = true
				imported["dropped_settings"] = unbound
			}
			resultToolkits = append(resultToolkits, imported)
		} else {
			errorToolkits = append(errorToolkits, map[string]any{"index": tk.entityIdx, "name": tkName, "msg": "Import function has been failed: " + err.Error()})
			failedToolkitImportUUIDs[tk.importUUID] = true
		}
	}

	// Phase 3: Link agent tool refs and update version_details.tools
	resultIdx := 0
	for i, ae := range agentEntries {
		info := importedAgents[i]
		if info.appID.IsZero() {
			continue
		}
		agentResult := resultAgents[resultIdx]
		resultIdx++

		name, _ := ae.raw["name"].(string)
		hasLinkError := false
		// #420: the insert below ran as `_, _ = q.Exec(...)`. A failed link
		// was therefore silent. `hasLinkError` above cannot carry this fault. That
		// flag has one message, and the message says the toolkit was not
		// imported. A failed insert is a different fault. The toolkit IS
		// imported, and the row that joins it to the agent is missing. Each lost
		// link therefore gets its own message.
		var linkInsertFailures []string
		// The skill attachments are reported on their own channel, with the
		// AGENT's index, because that is the entity the wizard marks and the
		// channel the legacy uses (rpc/import_wizzard.py, errors['skills']).
		var skillLinkFailures []string
		var vTools []any

		// Get version IDs from the created versions
		createdVersions, _ := agentResult["versions"].([]map[string]any)

		for vIdx, toolRefs := range info.versions {
			if vIdx >= len(createdVersions) {
				break
			}
			// The id phase 1 wrote, in the same order as the entry above.
			vID := info.versionIDs[vIdx]

			// What this version links to the toolkits it reuses, merged: two
			// entries of the file may name one existing toolkit. Read first, so
			// the link is made where the toolkit FIRST appears in the file: the
			// order of a version's links is the order of its tools on the agent
			// page and the order Keep ready goes by (ADR-0073).
			reusedLinks := map[objectids.ToolkitID]*reusedLink{}
			for _, toolRef := range toolRefs {
				refUUID, _ := toolRef["import_uuid"].(string)
				if refUUID == "" || failedToolkitImportUUIDs[refUUID] {
					continue
				}
				if toolID, found := importUUIDToToolID[refUUID]; found && reusedToolIDs[toolID] {
					link := reusedLinks[toolID]
					if link == nil {
						link = &reusedLink{}
						reusedLinks[toolID] = link
					}
					link.add(effectiveToolNames(toolRef["selected_tools"], reusedFileSettings[refUUID]))
					link.keepReady = link.keepReady || importedKeepReady(toolRef)
				}
			}
			linkedReused := map[objectids.ToolkitID]bool{}
			for _, toolRef := range toolRefs {
				refUUID, _ := toolRef["import_uuid"].(string)
				if refUUID == "" {
					continue
				}
				if failedToolkitImportUUIDs[refUUID] {
					hasLinkError = true
					continue
				}
				if toolID, found := importUUIDToToolID[refUUID]; found && reusedToolIDs[toolID] {
					if linkedReused[toolID] {
						continue
					}
					linkedReused[toolID] = true
					if _, err := q.Exec(ctx, fmt.Sprintf(`
						INSERT INTO %s.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
						VALUES ($1, $2, $3, $4, $5::jsonb, $6, now() AT TIME ZONE 'UTC')`, s),
						vID, info.appID, toolrelation.EntityType, toolID, reusedLinks[toolID].selectedJSON(), reusedLinks[toolID].keepReady); err != nil {
						slog.ErrorContext(ctx, "import: reused tool link insert failed",
							"schema", s, "application_id", info.appID, "version_id", vID, "tool_id", toolID, "error", err)
						linkInsertFailures = append(linkInsertFailures,
							"Import function has been failed: unable to link toolkit "+toolID.String()+": "+err.Error())
						continue
					}
					attached := importedToolkitByID[toolID]
					vTools = append(vTools, map[string]any{
						"id":   toolID.String(),
						"type": attached.toolkitType,
						"name": attached.name,
					})
					continue
				}
				if toolID, found := importUUIDToToolID[refUUID]; found {
					// THE DATA LOSS (#505). This read `selected_tools` as
					// `map[string]any` and wrote `{}` when the assertion
					// failed. The column holds a JSON ARRAY: `[]` is its own
					// default (001_initial.sql), the route the tool menu drives
					// writes an array of tool names (internal/api/v2/toolkits,
					// selectedToolsPayload), and the chat read only counts an
					// array (internal/db/queries/agent_chat.sql). The export
					// writes the column out as the database holds it. So every
					// selection a user had actually made failed the assertion,
					// became `{}` on import, and an export followed by an import
					// silently unchecked every tool of every toolkit.
					//
					// The value is now kept whatever its JSON type, so the
					// import reproduces the file it was given.
					selToolsJSON, selErr := importedJSONValue(toolRef, "selected_tools", "[]")
					if selErr != nil {
						linkInsertFailures = append(linkInsertFailures,
							"Import function has been failed: unable to link toolkit "+toolID.String()+": "+selErr.Error())
						continue
					}
					if _, err := q.Exec(ctx, fmt.Sprintf(`
						INSERT INTO %s.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
						VALUES ($1, $2, $3, $4, $5::jsonb, $6, now() AT TIME ZONE 'UTC')`, s),
						vID, info.appID, toolrelation.EntityType, toolID, selToolsJSON, importedKeepReady(toolRef)); err != nil {
						slog.ErrorContext(ctx, "import: tool link insert failed",
							"schema", s, "application_id", info.appID, "version_id", vID, "tool_id", toolID, "error", err)
						linkInsertFailures = append(linkInsertFailures,
							"Import function has been failed: unable to link toolkit "+toolID.String()+": "+err.Error())
						// The response must not name a link that has no row.
						continue
					}
					// The toolkit this link points at, named as it was
					// imported. See `importedToolkitByID` in phase 2 for what
					// the two literals that stood here reported instead.
					attached := importedToolkitByID[toolID]
					vTools = append(vTools, map[string]any{
						"id":   toolID.String(),
						"type": attached.toolkitType,
						"name": attached.name,
					})
				} else {
					hasLinkError = true
				}
			}

			if vIdx < len(info.skills) {
				skillLinkFailures = append(skillLinkFailures,
					h.attachImportedSkills(ctx, q, s, vID, info.skills[vIdx], importedSkills)...)
			}
		}

		// Update version_details.tools with resolved tools.
		//
		// `vd != nil` is load-bearing. It is not defensive. `versionDetails` in
		// phase 1 is a `var` of map type. Only a successful version insert fills
		// it. An agent whose every version insert fails therefore stores a NIL
		// map in this key. The type assertion below still succeeds, because the
		// interface holds a type. The write then panics with "assignment to entry
		// in nil map". A request can reach that panic today.
		if vd, ok := agentResult["version_details"].(map[string]any); ok && vd != nil {
			if vTools == nil {
				vTools = []any{}
			}
			vd["tools"] = vTools
		}

		if hasLinkError {
			errorAgents = append(errorAgents, map[string]any{
				"index": ae.entityIdx,
				"name":  name,
				"msg":   "Import function has been failed: unable to link tools cause the later was not imported",
			})
		}
		for _, message := range linkInsertFailures {
			errorAgents = append(errorAgents, map[string]any{
				"index": ae.entityIdx,
				"name":  name,
				"msg":   message,
			})
		}
		for _, message := range skillLinkFailures {
			errorSkills = append(errorSkills, map[string]any{
				"index": ae.entityIdx,
				"name":  name,
				"msg":   "Import function has been failed: " + message,
			})
		}
	}

	return importOutcome{
		resultAgents: resultAgents, errorAgents: errorAgents,
		resultToolkits: resultToolkits, errorToolkits: errorToolkits,
		resultSkills: resultSkills, errorSkills: errorSkills,
		agents:   importedByUUID,
		toolkits: newToolkitIDs(importUUIDToToolID, reusedToolIDs),
		skills:   importedSkills,
	}
}

// Fork copies one or more published applications into the caller's project.
//
// # It now has a route
//
// It had none. `POST /elitea_core/fork/prompt_lib/{projectID}` was registered
// on `ExportImportPost`, so this function was code with no caller and the fork
// button ran the import instead (#505). The two are not interchangeable. The
// export the fork button reads is fetched with `?fork=true`, which adds
// `owner_id`, `original_exported` and the shared-origin keys, and only this
// function reads them. Serving the route with the import meant that a forked
// agent:
//
//   - kept `llm_settings.model_project_id` pointing at the SOURCE project, so
//     the model the copy runs on belongs to a project the caller may not be a
//     member of. Only this function rewrites it to the destination;
//   - carried no `meta.parent_entity_id`, so nothing recorded where it came
//     from and the read path reported `is_forked: false` on a fork;
//   - lost every tag and every variable. That one is no longer a difference:
//     the import writes `application_variables`, and it writes the
//     `tags` / `application_version_tag_association` pair as well, because
//     those are the stores every reader of an agent looks in and an import
//     that skipped them dropped both out of the round trip entirely. The two
//     differences above remain, and are why the route needs this function.
//
// The registration is the repair. This function keeps the errors channel and
// the status rule the import uses, because the same wizard reads both.
//
// # Why every error entry carries an index
//
// `getErrorImportUUID` in `apps/elitea-ui` reads `selectedData[item.index]`
// with no guard. The entries this function used to build carried `name` and
// `error` and no index, so the first fork failure would have thrown a
// TypeError inside the wizard and stopped it. They now carry `index` and `msg`,
// which is the shape the import already writes and the wizard already maps.
func (h *Handler) Fork(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// The pool is the handler's own precondition, so it is checked before the
	// project id: a handler that cannot write must report that, not blame the
	// caller for the path segment.
	if h.pool == nil {
		slog.ErrorContext(ctx, "fork: "+importWriteFailed)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": importWriteFailed})
		return
	}

	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	// A body with no `applications` array named nothing to fork and answered
	// 201 with an empty result, which the wizard reads as a completed fork.
	// An `applications` key that IS an array and IS empty keeps that answer:
	// it asks for nothing and gets nothing.
	apps, hasApps := body["applications"].([]any)
	if !hasApps {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "the request body must carry an applications array"})
		return
	}
	// A fork of one skill or one toolkit has no agent: its `applications` array
	// is empty and its `skills` or `toolkits` array holds the one entry. That
	// body asks for something, so it goes on to the gates and the loops below.
	if skillsToWrite, toolkitsToWrite := forkWrites(body); len(apps) == 0 && !skillsToWrite && !toolkitsToWrite {
		writeJSON(w, http.StatusCreated, map[string]any{
			"result": importChannels[any](nil, nil, nil),
			"errors": importChannels[any](nil, nil, nil),
		})
		return
	}

	userID, ok := importPrincipalUserID(ctx)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "an authenticated principal is required to fork"})
		return
	}
	forkProject, _ := objectids.Param[objectids.ProjectID](projectID)

	// Before the first write: the skills and toolkits of this body need their
	// own create permissions, read from the body decoded above (#4975).
	if h.refuseForkWithoutCreate(w, r, body) {
		return
	}

	resultAgents := make([]map[string]any, 0)
	errorAgents := make([]any, 0)
	resultSkills := make([]map[string]any, 0)
	errorSkills := make([]any, 0)
	// #918 — the toolkits the forked versions are attached to.
	//
	// The fork used to forward `{applications, skills}` and nothing else, and
	// never read a `toolkits` key at all, so a toolkit attached to a version
	// was not merely credential-scrubbed on a cross-project fork — the
	// reference was dropped outright and the copy came back with an empty
	// `tools` array. The export has carried the array all along
	// (`exportedToolkits`, import_uuid-keyed and credential-scrubbed); only
	// this consumer of it was missing.
	resultToolkits := make([]map[string]any, 0)
	errorToolkits := make([]any, 0)

	// The skills the forked versions are attached to, copied into the caller's
	// project before the agents are written. The fork used to copy
	// `applications`, `application_versions`, `application_variables` and the
	// tags, and no row of `entity_skill_mapping`, so a forked agent came back
	// with every skill gone (#611).
	//
	// A `skills` array in the body, and not a copy out of the source schema: the
	// skill ids in an export belong to the project it came from, and
	// `p_<id>.entity_skill_mapping.skill_id` has a foreign key into
	// `p_<id>.skills`, so no cross-schema copy of those rows can hold. The
	// legacy fork reads the same key and hands it to the same import
	// (legacy/plugins/elitea_core/api/v2/fork.py).
	//
	// # The index space of every error entry
	//
	// ONE space for both arrays: the applications, then the skills. That is the
	// the legacy runtime's own numbering. `fork.py` concatenates
	// `(applications or []) + (skills or [])` into one entities list and hands
	// that list to `import_wizard`, which numbers every error and every result by
	// the position in it (`_wrap_import_error`, `_wrap_import_result`).
	//
	// Applications come first, so an agent-attributed error keeps the index it
	// already had. A skill entity carries `len(apps)` plus its own position, so
	// the entry names the skill that failed and not an unrelated agent.
	//
	// WHO READS THIS INDEX. `apps/elitea-web` is the UI, and it builds no import
	// wizard and no fork flow: no `import-wizard` slice exists under `src/`,
	// `AppShell.tsx` records the modal as "Not built", and the generated
	// `forkAgent` and `importWizard` clients have no caller — the endpoint
	// census carries `"usedBy": []` for both (shared/api/endpoints.manifest.json).
	// Only the EXPORT half is built (shared/lib/download.ts), so no shipped
	// screen reads this field and the index is free to say the true thing.
	// The old wizard in the `apps/elitea-ui` SUBMODULE does read it, through
	// `getErrorImportUUID`, which indexes the applications alone and dereferences
	// the result with no guard, so an index above `len(apps)-1` throws there.
	// That wizard is not the product and this repository does not change it. A
	// port into `apps/elitea-web` must pass the whole concatenation.
	//
	// # A body that names no skills at all
	//
	// The route used to answer 201 for `{applications: [...]}` alone, and a
	// current export's version entries now carry skill references. A client that
	// forwards the applications and drops the document's top-level `skills`
	// array therefore asks for skills it did not send. That fork IS incomplete,
	// so it still answers 207 and still reports — the whole point of #611 is that
	// a lost attachment is never silent. What it must not do is describe the
	// cause as though the file were broken, so `bodyNamesSkills` below separates
	// "you sent no skills" from "the skill you sent could not be linked".
	importedSkills := map[string]importedSkill{}
	_, bodyNamesSkills := body["skills"]
	// The destination project, resolved ONCE for the skills and for the agents.
	// `owner_id` on `skills` and on `applications` is the OWNING PROJECT (#533),
	// and both come from the same immutable path segment.
	destinationOwnerID, destinationOwnerErr := tenantOwnerID(projectID)
	for skillPosition, raw := range toAnySlice(body["skills"]) {
		// The position in the concatenation the wizard resolves against: the
		// applications it sent, followed by the skills it sent.
		skillErrorIndex := len(apps) + skillPosition
		skill, isMap := raw.(map[string]any)
		if !isMap {
			errorSkills = append(errorSkills, map[string]any{
				"index": skillErrorIndex, "name": "",
				"msg": fmt.Sprintf(
					"Fork function has been failed: skills entry %d is not a JSON object", skillPosition),
			})
			continue
		}
		skillName, _ := skill["name"].(string)
		if skillName == "" {
			skillName = fmt.Sprintf("skills entry %d", skillPosition)
		}
		if len(apps) == 0 && forkSkillIsFromProject(skill, projectID) {
			errorSkills = append(errorSkills, map[string]any{
				"index": skillErrorIndex, "name": skillName,
				"msg": "Fork function has been failed: " + forkStandaloneSkillRefusal,
			})
			continue
		}
		if destinationOwnerErr != nil {
			errorSkills = append(errorSkills, map[string]any{
				"index": skillErrorIndex, "name": skillName,
				"msg": "Fork function has been failed: " + destinationOwnerErr.Error(),
			})
			continue
		}
		created, err := h.importSkill(ctx, h.pool, s, destinationOwnerID, userID, skill)
		// A skill can be written and still fail, because the row is inserted
		// before its versions are. It is then reported and registered rather
		// than dropped, for the reason the import states at phase 0.
		if !created.id.IsZero() {
			if importUUID, _ := skill["import_uuid"].(string); importUUID != "" {
				importedSkills[importUUID] = created
			}
			resultSkills = append(resultSkills, map[string]any{
				"id": created.id.String(), "name": skillName,
			})
		}
		if err != nil {
			slog.ErrorContext(ctx, "fork: skill import failed",
				"schema", s, "name", skillName, "skill_id", created.id, "error", err)
			message := "Fork function has been failed: unable to fork skill " + skillName + ": " + err.Error()
			if !created.id.IsZero() {
				message = fmt.Sprintf(
					"Fork function has been failed: skill %s was written and is incomplete: %s",
					created.id, err.Error())
			}
			errorSkills = append(errorSkills, map[string]any{
				"index": skillErrorIndex, "name": skillName, "msg": message,
			})
		}
	}

	// #918, the copy — before the agents, because the version links below
	// resolve against the ids it records.
	//
	// TWO kinds of entry share this array, and only one of them belongs here:
	//
	//   - a real toolkit (github, mcp, custom, ...). Its row is copied into
	//     the destination project and the version links point at the copy.
	//   - a `type: "application"` entry, which is not a toolkit at all but a
	//     SUB-AGENT stand-in. The export emits one for every agent-as-tool
	//     reference, and the agent it names travels in the same document's
	//     `applications` array. Copying it would write a second tool row whose
	//     `settings.application_id` still names the SOURCE project's agent, so
	//     the forked copy would carry a sub-agent reference pointing out of its
	//     own project. The import resolves those through `import_uuid` against
	//     the agents it just wrote; the fork has no such resolution step, so it
	//     skips them and says so rather than writing a broken link.
	//
	// `entity_type` on the link rows is toolrelation.EntityType (`agent`),
	// as on every other writer. The import and the fork used to write
	// `'application'`, and the run-time projections (the turn and version
	// reads in internal/db/queries/agent_chat.sql) select only `agent` rows,
	// so a forked or imported agent listed its toolkits and ran without them
	// (#3349). Tenant migration 0259 rewrote the rows written that way.
	forkToolkitIDs := map[string]objectids.ToolkitID{}
	forkedToolkitByID := map[objectids.ToolkitID]map[string]any{}
	// The import_uuids of the `type: "application"` entries — the sub-agent
	// stand-ins the copy loop skips. A version reference to one of them is a
	// reference the `applications` array already carries, so the link loop must
	// stay silent about it rather than report a lost toolkit.
	subAgentToolkitUUIDs := map[string]bool{}
	// Whether the CALLER sent a toolkits array at all. Same separation the
	// skills half makes: "you sent no toolkits" is a different statement from
	// "the toolkit you sent could not be linked", and a client that forwards
	// the applications and drops the document's `toolkits` key must not be told
	// its file is broken.
	_, forkBodyNamesToolkits := body["toolkits"]
	for toolkitPosition, raw := range toAnySlice(body["toolkits"]) {
		toolkit, isMap := raw.(map[string]any)
		if !isMap {
			errorToolkits = append(errorToolkits, map[string]any{
				"index": len(apps) + toolkitPosition, "name": "",
				"msg": fmt.Sprintf("Fork function has been failed: toolkits entry %d is not a JSON object", toolkitPosition),
			})
			continue
		}
		toolkitName, _ := toolkit["name"].(string)
		toolkitType := forkToolkitType(toolkit)
		importUUID, _ := toolkit["import_uuid"].(string)
		if toolkitType == forkSubAgentToolkitType {
			// Not an error: the reference travels with the agent instead.
			if importUUID != "" {
				subAgentToolkitUUIDs[importUUID] = true
			}
			continue
		}
		if destinationOwnerErr != nil {
			errorToolkits = append(errorToolkits, map[string]any{
				"index": len(apps) + toolkitPosition, "name": toolkitName,
				"msg": "Fork function has been failed: " + destinationOwnerErr.Error(),
			})
			continue
		}
		settings, hasSettings := toolkit["settings"].(map[string]any)
		if !hasSettings {
			if rawSettings, present := toolkit["settings"]; present && rawSettings != nil {
				errorToolkits = append(errorToolkits, map[string]any{
					"index": len(apps) + toolkitPosition, "name": toolkitName,
					"msg": "Fork function has been failed: settings must be a JSON object",
				})
				continue
			}
			settings = map[string]any{}
		}
		settings, unbound := forkedToolkitSettings(settings)
		settingsJSON, settingsErr := importedJSONEncode("settings", settings)
		if settingsErr != nil {
			errorToolkits = append(errorToolkits, map[string]any{
				"index": len(apps) + toolkitPosition, "name": toolkitName,
				"msg": "Fork function has been failed: " + settingsErr.Error(),
			})
			continue
		}
		toolkitDesc, _ := toolkit["description"].(string)
		toolkitName, toolkitDesc = entitylimits.Truncate(toolkitName, entitylimits.MaxNameLength), entitylimits.Truncate(toolkitDesc, entitylimits.MaxDescriptionLength)
		_ = settingsJSON // encodable; the insert seals an MCP toolkit's header values first (#4088)
		toolID, err := h.insertImportedToolkit(ctx, h.pool, s, projectID, toolkitName, toolkitType, settings,
			destinationOwnerID.ID(), userID.ID(), toolkitDesc, importedDiscoveryOff(toolkit))
		if err != nil {
			slog.ErrorContext(ctx, "fork: toolkit insert failed",
				"schema", s, "name", toolkitName, "error", err)
			errorToolkits = append(errorToolkits, map[string]any{
				"index": len(apps) + toolkitPosition, "name": toolkitName,
				"msg": "Fork function has been failed: " + err.Error(),
			})
			continue
		}
		if importUUID != "" {
			forkToolkitIDs[importUUID] = toolID
		}
		forkedToolkitByID[toolID] = map[string]any{
			"id": toolID.String(), "name": toolkitName, "type": toolkitType,
		}
		forked := map[string]any{"id": toolID.String(), "name": toolkitName, "type": toolkitType}
		if len(unbound) > 0 {
			forked["needs_connection"] = true
			forked["dropped_settings"] = unbound
		}
		resultToolkits = append(resultToolkits, forked)
	}

	for entityIdx, appRaw := range apps {
		app, ok := appRaw.(map[string]any)
		if !ok {
			errorAgents = append(errorAgents, map[string]any{
				"index": entityIdx, "name": "",
				"msg": "Fork function has been failed: the entry is not a JSON object",
			})
			continue
		}
		name, _ := app["name"].(string)
		desc, _ := app["description"].(string)
		// An old export may carry text over the entity limits (issue 1968): cut, never fail.
		name, desc = entitylimits.Truncate(name, entitylimits.MaxNameLength), entitylimits.Truncate(desc, entitylimits.MaxDescriptionLength)

		forkVersions, _ := app["versions"].([]any)
		if err := importedVersionsRefusal(forkVersions); err != nil {
			errorAgents = append(errorAgents, map[string]any{
				"index": entityIdx, "name": name,
				"msg": "Fork function has been failed: " + err.Error(),
			})
			continue
		}

		if destinationOwnerErr != nil {
			errorAgents = append(errorAgents, map[string]any{
				"index": entityIdx, "name": name,
				"msg": "Fork function has been failed: " + destinationOwnerErr.Error(),
			})
			continue
		}
		// `applications.owner_id` is the DESTINATION PROJECT (#533). This
		// statement wrote the caller user id, and the same route reads the
		// SOURCE row's owner_id back as `parent_project_id` below. One column
		// held both kinds of number in one request.
		var appID objectids.ApplicationID
		err := h.pool.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.applications (name, description, owner_id, created_at, updated_at)
			VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, s),
			name, desc, destinationOwnerID.ID()).Scan(&appID)
		if err != nil {
			slog.ErrorContext(ctx, "fork: application insert failed", "schema", s, "name", name, "error", err)
			errorAgents = append(errorAgents, map[string]any{
				"index": entityIdx, "name": name,
				"msg": "Fork function has been failed: " + err.Error(),
			})
			continue
		}

		versions, _ := app["versions"].([]any)
		var createdVersionID objectids.ApplicationVersionID
		var versionDetails map[string]any
		createdVersions := make([]map[string]any, 0)

		for _, vRaw := range versions {
			v, ok := vRaw.(map[string]any)
			if !ok {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: a version entry is not a JSON object",
				})
				continue
			}
			vName, _ := v["name"].(string)
			if vName == "" {
				vName = "latest"
			}
			agentType, _ := v["agent_type"].(string)
			if stored, ok := storedAgentType(agentType); ok {
				agentType = stored
			}
			instructions, _ := v["instructions"].(string)
			welcomeMsg, _ := v["welcome_message"].(string)
			llmSettings, hasLLM := v["llm_settings"].(map[string]any)
			if !hasLLM {
				if raw, present := v["llm_settings"]; present && raw != nil {
					errorAgents = append(errorAgents, map[string]any{
						"index": entityIdx, "name": name,
						"msg": "Fork function has been failed: unable to fork version " + vName + ": llm_settings must be a JSON object",
					})
					continue
				}
				llmSettings = map[string]any{}
			}
			// Override model_project_id to target project
			llmSettings["model_project_id"] = projectID

			llmJSON, err := importedJSONEncode("llm_settings", llmSettings)
			if err != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}
			startersJSON, err := importedJSONArray(v, "conversation_starters")
			if err != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}

			// The avatar pack, with its files copied into this project and its
			// URLs (and meta.icon_meta's) rewritten to them (#1853). Before
			// meta is copied below, because it rewrites v["meta"] in place.
			avatarPackJSON, err := h.carriedAvatarPack(ctx, v, projectID)
			if err != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}

			// Build meta with fork info
			metaIn, hasMeta := v["meta"].(map[string]any)
			if !hasMeta {
				if raw, present := v["meta"]; present && raw != nil {
					errorAgents = append(errorAgents, map[string]any{
						"index": entityIdx, "name": name,
						"msg": "Fork function has been failed: unable to fork version " + vName + ": meta must be a JSON object",
					})
					continue
				}
				metaIn = map[string]any{}
			}
			forkMeta := map[string]any{}
			for k, mv := range metaIn {
				forkMeta[k] = mv
			}
			// #3751: a fork keeps no Code sandbox switch this install cannot serve.
			internaltools.DropUnavailable(forkMeta)
			keepready.Drop(forkMeta)
			// Set parent info
			sourceAppID, _ := app["id"].(string)
			sourceOwnerID, _ := app["owner_id"].(string)
			forkMeta["parent_entity_id"] = sourceAppID
			forkMeta["parent_project_id"] = sourceOwnerID
			forkMeta["parent_author_id"] = userID.String()
			// A fork of a published version records which listing version it
			// came from, so an upstream update has a base to diff against
			// (ADR-0051 decision 3). A fork of anything else has no such version.
			var originListing objectids.ListingID
			var originVersion objectids.ObjectID
			var originDigest [32]byte
			if sourceVersion, isGUID := objectids.Param[objectids.ObjectID](fmt.Sprint(v["id"])); isGUID {
				if match, found, lookupErr := marketplace.LookupByCatalogueVersion(ctx, h.pool, marketplace.KindAgent, sourceVersion); lookupErr == nil && found {
					originListing, originVersion, originDigest = match.ListingID, sourceVersion, match.Digest
					forkMeta[marketplace.MetaOriginKind] = marketplace.OriginForked
					forkMeta[marketplace.MetaOriginListingID] = match.ListingID.String()
					forkMeta[marketplace.MetaOriginVersionID] = sourceVersion.String()
					forkMeta[marketplace.MetaOriginDigest] = hex.EncodeToString(match.Digest[:])
					forkMeta[marketplace.MetaOriginVersionName] = match.VersionName
					forkMeta[marketplace.MetaOriginListingName] = match.ListingName
				}
			}
			if _, hasIcon := forkMeta["icon_meta"]; !hasIcon {
				forkMeta["icon_meta"] = map[string]any{}
			}
			if _, hasStep := forkMeta["step_limit"]; !hasStep {
				forkMeta["step_limit"] = nil
			}

			metaJSON, err := importedJSONEncode("meta", forkMeta)
			if err != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}
			soulJSON, err := importedSoul(v)
			if err != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}
			pipelineSettingsJSON, err := importedLayout(v)
			if err != nil {
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}

			var vID objectids.ApplicationVersionID
			// The bare `continue` this replaces dropped the version and told
			// nobody. The application row was already written, so a fork whose
			// every version failed answered 201 and produced an agent with no
			// version at all.
			if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
				INSERT INTO %s.application_versions (application_id, name, status, agent_type, instructions, welcome_message, llm_settings, conversation_starters, author_id, meta, pipeline_settings, soul, avatar_pack, created_at)
				VALUES ($1, $2, 'draft', $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9::jsonb, $12::jsonb, $10::jsonb, $11::jsonb, now() AT TIME ZONE 'UTC') RETURNING id`, s),
				appID, vName, agentType, instructions, welcomeMsg, llmJSON, startersJSON, userID.ID(), metaJSON, soulJSON, avatarPackJSON, pipelineSettingsJSON).Scan(&vID); err != nil {
				slog.ErrorContext(ctx, "fork: application version insert failed",
					"schema", s, "application_id", appID, "version_name", vName, "error", err)
				errorAgents = append(errorAgents, map[string]any{
					"index": entityIdx, "name": name,
					"msg": "Fork function has been failed: unable to fork version " + vName + ": " + err.Error(),
				})
				continue
			}
			createdVersionID = vID
			if originListing.Valid() {
				if err := marketplace.RecordInstall(ctx, h.pool, marketplace.Install{
					ProjectID: forkProject, EntityKind: marketplace.KindAgent, EntityID: objectids.ObjectID(appID),
					ListingID: originListing, VersionID: originVersion, Digest: originDigest,
					Mode: marketplace.ModeFork, ToolsOn: true, InstalledBy: userID.ID(),
				}); err != nil {
					slog.WarnContext(ctx, "fork: the marketplace record failed", "application_id", appID, "error", err)
				}
			}

			// Insert variables. A variable is a value the agent needs to run,
			// and these two statements were written `_, _ = h.pool.Exec(...)`
			// under the words "best-effort insert". A lost variable left a fork
			// that answers 201 and an agent that fails on its first turn.
			if vars, ok := v["variables"].([]any); ok {
				for _, varRaw := range vars {
					varMap, _ := varRaw.(map[string]any)
					if varMap == nil {
						continue
					}
					varName, _ := varMap["name"].(string)
					varValue, _ := varMap["value"].(string)
					if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
						INSERT INTO %s.application_variables (application_version_id, name, value, created_at) VALUES ($1, $2, $3, now() AT TIME ZONE 'UTC')`, s),
						vID, varName, varValue); err != nil {
						slog.ErrorContext(ctx, "fork: application variable insert failed",
							"schema", s, "version_id", vID, "variable", varName, "error", err)
						errorAgents = append(errorAgents, map[string]any{
							"index": entityIdx, "name": name,
							"msg": "Fork function has been failed: unable to fork variable " + varName + ": " + err.Error(),
						})
					}
				}
			}

			// Insert tags
			if tagsList, ok := v["tags"].([]any); ok {
				for _, tagRaw := range tagsList {
					tagMap, _ := tagRaw.(map[string]any)
					if tagMap == nil {
						continue
					}
					tagName, _ := tagMap["name"].(string)
					tagDataJSON, err := importedJSONValue(tagMap, "data", "{}")
					if err != nil {
						errorAgents = append(errorAgents, map[string]any{
							"index": entityIdx, "name": name,
							"msg": "Fork function has been failed: unable to fork tag " + tagName + ": " + err.Error(),
						})
						continue
					}
					var tagID objectids.ObjectID
					// Upsert tag
					if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
						INSERT INTO %s.tags (name, data) VALUES ($1, $2::jsonb)
						ON CONFLICT (name) DO UPDATE SET data = EXCLUDED.data
						RETURNING id`, s), tagName, tagDataJSON).Scan(&tagID); err != nil {
						slog.ErrorContext(ctx, "fork: tag upsert failed",
							"schema", s, "version_id", vID, "tag", tagName, "error", err)
						errorAgents = append(errorAgents, map[string]any{
							"index": entityIdx, "name": name,
							"msg": "Fork function has been failed: unable to fork tag " + tagName + ": " + err.Error(),
						})
						continue
					}
					if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
						INSERT INTO %s.application_version_tag_association (version_id, tag_id) VALUES ($1, $2)
						ON CONFLICT DO NOTHING`, s), vID, tagID); err != nil {
						slog.ErrorContext(ctx, "fork: tag association insert failed",
							"schema", s, "version_id", vID, "tag", tagName, "error", err)
						errorAgents = append(errorAgents, map[string]any{
							"index": entityIdx, "name": name,
							"msg": "Fork function has been failed: unable to fork tag " + tagName + ": " + err.Error(),
						})
					}
				}
			}

			// #918 — attach the toolkits this version references, against the
			// copies made above. A reference whose `import_uuid` names no
			// copied toolkit is reported on the agent's own index rather than
			// dropped: that is the shape of the defect itself, a fork that
			// answered 201 with an empty `tools` array.
			//
			// A `type: "application"` entry is deliberately absent from
			// `forkToolkitIDs` (see the copy loop), and its reference is
			// therefore skipped in SILENCE — the sub-agent it stands for is
			// carried by the document's own `applications` array, so reporting
			// it would name a loss that did not happen.
			versionToolResults := make([]any, 0)
			for _, toolRaw := range toAnySlice(v["tools"]) {
				toolRef, isMap := toolRaw.(map[string]any)
				if !isMap {
					continue
				}
				refUUID, _ := toolRef["import_uuid"].(string)
				if refUUID == "" {
					continue
				}
				toolID, copied := forkToolkitIDs[refUUID]
				if !copied {
					if !forkBodyNamesToolkits {
						continue
					}
					if subAgentToolkitUUIDs[refUUID] {
						continue
					}
					errorToolkits = append(errorToolkits, map[string]any{
						"index": entityIdx, "name": name,
						"msg": "Fork function has been failed: unable to link toolkit " + refUUID +
							" of version " + vName + ": it is not among the forked toolkits",
					})
					continue
				}
				selectedJSON, selErr := importedJSONValue(toolRef, "selected_tools", "[]")
				if selErr != nil {
					errorToolkits = append(errorToolkits, map[string]any{
						"index": entityIdx, "name": name,
						"msg": "Fork function has been failed: unable to link toolkit " + refUUID + ": " + selErr.Error(),
					})
					continue
				}
				if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
					INSERT INTO %s.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at)
					VALUES ($1, $2, $3, $4, $5::jsonb, $6, now() AT TIME ZONE 'UTC')`, s),
					vID, appID, toolrelation.EntityType, toolID, selectedJSON, importedKeepReady(toolRef)); err != nil {
					slog.ErrorContext(ctx, "fork: tool link insert failed",
						"schema", s, "version_id", vID, "tool_id", toolID, "error", err)
					errorToolkits = append(errorToolkits, map[string]any{
						"index": entityIdx, "name": name,
						"msg": "Fork function has been failed: unable to link toolkit " + toolID.String() + ": " + err.Error(),
					})
					continue
				}
				versionToolResults = append(versionToolResults, forkedToolkitByID[toolID])
			}

			// Attach the skills this version references. Every reference that
			// cannot be attached is reported, on the agent's own index, so a
			// fork that came back with fewer skills than the file says so.
			skillReferences := versionSkillReferences(v)
			switch {
			case len(skillReferences) > 0 && !bodyNamesSkills:
				// One message for the version, naming the cause, rather than one
				// per reference saying each skill "is not among the imported
				// skills" — which reads as a broken file and is not.
				errorSkills = append(errorSkills, map[string]any{
					"index": entityIdx, "name": name,
					"msg": fmt.Sprintf("Fork function has been failed: the request carries no skills array, "+
						"so the %d skills of version %s were not forked", len(skillReferences), vName),
				})
			default:
				for _, message := range h.attachImportedSkills(ctx, h.pool, s, vID, skillReferences, importedSkills) {
					errorSkills = append(errorSkills, map[string]any{
						"index": entityIdx, "name": name,
						"msg": "Fork function has been failed: " + message,
					})
				}
			}

			createdVersions = append(createdVersions, map[string]any{
				"id":             vID.String(),
				"application_id": appID.String(),
				"name":           vName,
				"status":         "draft",
			})

			// Build version_details response
			var starters any
			_ = json.Unmarshal([]byte(startersJSON), &starters) // already marshaled above; can't fail

			// Rebuild variables list for response
			respVars := make([]map[string]any, 0)
			if vars, ok := v["variables"].([]any); ok {
				for _, varRaw := range vars {
					if varMap, ok := varRaw.(map[string]any); ok {
						respVars = append(respVars, map[string]any{"name": varMap["name"], "value": varMap["value"]})
					}
				}
			}

			// Rebuild tags list for response
			respTags := make([]map[string]any, 0)
			if tagsList, ok := v["tags"].([]any); ok {
				for _, tagRaw := range tagsList {
					if tagMap, ok := tagRaw.(map[string]any); ok {
						respTags = append(respTags, map[string]any{"name": tagMap["name"], "data": tagMap["data"]})
					}
				}
			}

			versionDetails = map[string]any{
				"id":                    vID.String(),
				"application_id":        appID.String(),
				"name":                  vName,
				"status":                "draft",
				"author_id":             userID.String(),
				"agent_type":            agentType,
				"instructions":          instructions,
				"welcome_message":       welcomeMsg,
				"llm_settings":          llmSettings,
				"conversation_starters": starters,
				"meta":                  forkMeta,
				"is_forked":             true,
				"variables":             respVars,
				"tags":                  respTags,
				// #918 — the toolkits this fork actually attached, named the
				// way the import's own link phase names them. It was the
				// literal `[]any{}`, which was true only because the fork
				// copied no toolkit.
				"tools": versionToolResults,
			}
		}

		// #916 — an entry that named no version content AT ALL (an absent or
		// empty `versions` array — the shape an unrecognised `entity` value
		// takes, since nothing above ever refuses the TYPE itself) used to fall
		// through to a "successful" fork anyway: the just-inserted `applications`
		// row survived with `version_details: null, versions: []`, a broken
		// shell no version ever populated. `/import_wizard` refuses the
		// identical shape outright (IMP-05) for "carrying nothing an agent can
		// be made of"; this is that same refusal, and the orphaned row is
		// rolled back rather than left behind for a 201/207 caller to clean up.
		//
		// Deliberately keyed on the SOURCE `versions` array being empty, not on
		// `createdVersions` — a `versions` array that named real content whose
		// insert failed already reports its OWN per-version error above, and
		// must not also get this second, generic one (`TestForkReportsAFailedVersionInsert`).
		if len(versions) == 0 {
			if _, delErr := h.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.applications WHERE id = $1`, s), appID); delErr != nil {
				slog.ErrorContext(ctx, "fork: rollback of a versionless application failed", "schema", s, "app_id", appID, "error", delErr)
			}
			errorAgents = append(errorAgents, map[string]any{
				"index": entityIdx, "name": name,
				"msg": "Fork function has been failed: entity carries no version content to fork",
			})
			continue
		}

		agentResult := map[string]any{
			"id":              appID.String(),
			"name":            name,
			"description":     desc,
			"owner_id":        projectID,
			"webhook_secret":  nil,
			"versions":        createdVersions,
			"version_details": versionDetails,
		}
		if !createdVersionID.IsZero() {
			agentResult["version_id"] = createdVersionID.String()
		}
		resultAgents = append(resultAgents, agentResult)
	}

	// The status rule the import already uses, for the same reason and for the
	// same reader: 400 when nothing was forked, 207 when part of it was, 201
	// when all of it was. The wizard reads a 2xx body and a 400 body through
	// the same branch, so an error entry reaches the user either way.
	forkStatus := http.StatusCreated
	if len(errorAgents)+len(errorSkills)+len(errorToolkits) > 0 {
		if len(resultAgents)+len(resultSkills) == 0 {
			forkStatus = http.StatusBadRequest
		} else {
			forkStatus = http.StatusMultiStatus
		}
	}

	writeJSON(w, forkStatus, map[string]any{
		// #918 — the toolkits channel carries what the fork copied. It was
		// documented here as "always empty" because the fork wrote no toolkit
		// at all; it writes them now.
		"result": importChannels(resultAgents, resultToolkits, resultSkills),
		"errors": importChannels(errorAgents, errorToolkits, errorSkills),
	})
}

func (h *Handler) ExportImportGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// A handler with no pool cannot read anything. It answered
	// 200 {"ok": true}, which is a document with no `applications` key at all,
	// and the export button saved it as the agent's backup file (#505).
	if h.pool == nil {
		slog.ErrorContext(ctx, "export: "+exportReadFailed, "reason", "the handler holds no database pool")
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
		return
	}

	projectID := chi.URLParam(r, "projectID")
	entityID := chi.URLParam(r, "entityID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	// entityID is a row id, and it leaves this handler again in the
	// Content-Disposition filename of the `as_file` and markdown branches.
	// Refuse anything that is not a plain decimal id HERE, so caller text
	// never reaches a response header at all. The answer is the 404 this
	// handler already gave such an id: the query binds entityID against an
	// integer column, so a non-numeric one raised a driver error that the
	// read below reported as "application not found". The status is
	// unchanged; only the point of refusal moves.
	// An id that is not a GUID names no application.
	entity, known := objectids.Param[objectids.ApplicationID](entityID)
	if !known {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "application not found"})
		return
	}

	var name, desc string
	var ownerID objectids.ProjectID
	var sharedID *objectids.ApplicationID
	var sharedOwnerID *objectids.ProjectID
	var storedKey *string
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT name, COALESCE(description, ''), owner_id, shared_id, shared_owner_id, to_jsonb(applications) ->> 'key'
		FROM %s.applications WHERE id = $1 AND COALESCE(meta ->> 'system', '') = ''`, s), entity).Scan(&name, &desc, &ownerID, &sharedID, &sharedOwnerID, &storedKey)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "application not found"})
		return
	}

	// Determine app type from its versions. A lost read used to leave
	// hasPipeline false under a comment that called that safe. It is not: the
	// file then says a pipeline is an agent, and the import that reads the file
	// builds the wrong kind of entity.
	appType := "agent"
	var hasPipeline bool
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS(SELECT 1 FROM %s.application_versions WHERE application_id = $1 AND agent_type = 'pipeline')`, s),
		entity).Scan(&hasPipeline); err != nil {
		slog.ErrorContext(ctx, "export: "+exportReadFailed,
			"schema", s, "application_id", entityID, "read", "application type", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
		return
	}
	if hasPipeline {
		appType = "pipeline"
	}

	// The toolkits, and the versions with their tools, variables and tags. Each
	// read used to run under `if err == nil`, drop a row it could not scan, and
	// never read rows.Err() — the three-part pattern #439 repaired elsewhere.
	// An export that lost a version answered 200 and served the rest, so the
	// operator kept a backup file with a version missing from it.
	toolkits, toolkitMap, err := h.exportedToolkits(ctx, s, entity)
	if err != nil {
		slog.ErrorContext(ctx, "export: "+exportReadFailed,
			"schema", s, "application_id", entityID, "read", "toolkits", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
		return
	}
	versions, err := h.exportedVersions(ctx, projectID, s, entity, toolkitMap)
	if err != nil {
		slog.ErrorContext(ctx, "export: "+exportReadFailed,
			"schema", s, "application_id", entityID, "read", "versions", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
		return
	}

	isFork := strings.EqualFold(r.URL.Query().Get("fork"), "true")
	// An export that names versions keeps those versions, fork or not.
	// Without fork the ids used to be ignored, so Export of the open version
	// wrote every version, and a team's export could not pin each member to
	// its team version (issue 3010). A value that names no numeric id
	// (`follow_version_ids=`) asks for nothing and keeps every version.
	followed := followedVersionIDs(r.URL.Query()["follow_version_ids"])
	switch {
	case isFork:
		// The version the caller named, else the newest (#1993).
		kept, found := forkVersions(versions, followed)
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "version not found"})
			return
		}
		versions = kept
	case len(followed) > 0:
		kept, found := namedVersions(versions, followed)
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "version not found"})
			return
		}
		versions = kept
	}
	// The document carries the toolkits of the versions it carries. They were
	// read for EVERY version, so a fork of one version also got the toolkits and
	// a second copy of the sub-agents of the others (#4334).
	toolkits = toolkitsOfVersions(toolkits, versions)

	appExport := map[string]any{
		"id":          entityID,
		"name":        name,
		"description": desc,
		"type":        appType,
		"import_uuid": entity.String(),
		"versions":    versions,
	}
	// ADR-0070: the stable key of the agent. An agent that has none is
	// written with the key its name gives, marked as derived, so the file can
	// be applied to bind it. A fork carries no key: it is a copy.
	if !isFork {
		if storedKey != nil && *storedKey != "" {
			appExport["key"] = *storedKey
		} else {
			appExport["key"] = derivedAgentKey(name)
			appExport["key_derived"] = true
		}
	}
	applications := []map[string]any{appExport}

	// #3464: the agents and pipelines the exported versions use as tools
	// travel in the same document, each once, with every application toolkit
	// naming its entry by import key (export_nested.go). Not on a fork: the
	// client forks each nested agent from its own fork document.
	if !isFork {
		applications, toolkits, err = h.exportedApplicationClosure(ctx, projectID, s, entity, appExport, toolkits, len(followed) > 0)
		if errors.Is(err, errExportClosureTooLarge) {
			httperr.Write(w, r, slog.Default(), http.StatusUnprocessableEntity, faults.New(faults.AgentExportTooLarge, err))
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "export: "+exportReadFailed,
				"schema", s, "application_id", entityID, "read", "nested applications", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
			return
		}
	}

	// AFTER the fork branch and the nested walk, so the skills the document
	// carries are the skills the versions the document carries are attached
	// to. It also rewrites each version reference to name its skill by
	// `import_uuid` — see the skill section of export_import.go.
	skills, err := h.exportedSkills(ctx, s, allExportedVersions(applications))
	if err != nil {
		slog.ErrorContext(ctx, "export: "+exportReadFailed,
			"schema", s, "application_id", entityID, "read", "skills", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
		return
	}
	// The agent's evaluation datasets with their cases (issue 3137). Not on
	// a fork: a fork copies a published agent, whose datasets belong to the
	// project that authored them.
	if !isFork {
		evaluation, err := h.exportedEvaluation(ctx, s, entity)
		if err != nil {
			slog.ErrorContext(ctx, "export: "+exportReadFailed,
				"schema", s, "application_id", entityID, "read", "evaluation datasets", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": exportReadFailed})
			return
		}
		if evaluation != nil {
			appExport["evaluation"] = evaluation
		}
	}
	if isFork {
		appExport["owner_id"] = ownerID.String()
		appExport["original_exported"] = true
		if sharedID != nil {
			appExport["shared_id"] = sharedID.String()
		} else {
			appExport["shared_id"] = nil
		}
		if sharedOwnerID != nil {
			appExport["shared_owner_id"] = sharedOwnerID.String()
		} else {
			appExport["shared_owner_id"] = nil
		}
	}

	result := map[string]any{
		"ok":           true,
		"applications": applications,
		"toolkits":     toolkits,
	}
	// Omitted when the agent has no skills, the way the legacy omits it
	// (export_import.py:210-211). The import wizard turns EVERY top-level array
	// into a row the user selects, so an empty one would show a "skills" group
	// with nothing in it.
	if len(skills) > 0 {
		result["skills"] = skills
	}

	// `format=md` renders the SAME document as markdown — one file per version,
	// zipped when there is more than one, nested agents and pipelines included.
	// See export_markdown.go.
	//
	// Checked before `as_file`, which the markdown branch does not honour: it
	// always sends a Content-Disposition, because a markdown export is a FILE
	// by construction — that is what the client asks for and what the legacy
	// sent.
	if strings.EqualFold(r.URL.Query().Get("format"), "md") {
		// An agent whose nested files the web import would refuse is refused
		// here, with the same code as the closure cap.
		if files, _, err := markdownFilesFor(result); err == nil && nestedExportTooLarge(result, files) {
			httperr.Write(w, r, slog.Default(), http.StatusUnprocessableEntity, faults.New(faults.AgentExportTooLarge, errExportClosureTooLarge))
			return
		}
		if strings.EqualFold(r.URL.Query().Get("include_nested"), "false") {
			// The file of this agent alone; the others stay in the index so
			// that `nested_agents` still names them.
			rooted := make(map[string]any, len(result)+1)
			for key, value := range result {
				rooted[key] = value
			}
			rooted[markdownRootOnlyKey] = true
			result = rooted
		}
		writeMarkdownExport(w, entityID, result)
		return
	}

	if strings.EqualFold(r.URL.Query().Get("as_file"), "true") {
		w.Header().Set("Content-Type", "application/json")
		// entityID reaches this header from the URL, so it is caller text. Send
		// it through the same helper the markdown export uses: it replaces the
		// quote, the backslash and every control character, so the value cannot
		// leave the quoted filename. `path.Base` drops a path the caller built
		// out of separators. The markdown branch above did both and this one
		// did neither (CodeQL go/reflected-xss, alerts 100 and 101, which name
		// this parameter as the source).
		w.Header().Set("Content-Disposition", contentDispositionAttachment(
			fmt.Sprintf("elitea_export_%s.json", entityID)))
		w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
		_ = json.NewEncoder(w).Encode(result) // response writer; connection already committed
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) ExportConverter(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body) // body is optional; ignore decode errors
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "converted": body})
}

func (h *Handler) UpdateNotification(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// An id that is not a GUID is the zero id: it matches no notification, like a
	// GUID nobody has.
	single := chi.URLParam(r, "notificationID") != ""
	notificationID, _ := objectids.Param[objectids.NotificationID](chi.URLParam(r, "notificationID"))
	ctx := r.Context()

	user, ok := auth.UserFromContext(ctx)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	// A project id that is not a GUID matches no notification, like a GUID no
	// project has.
	project, known := objectids.Param[objectids.ProjectID](projectID)
	switch r.Method {
	case http.MethodPut:
		if single {
			_, _ = h.pool.Exec(ctx, `UPDATE centry.notifications SET is_seen = true WHERE id = $1 AND user_id = $2`, notificationID, user.ID)
		} else if known {
			_, _ = h.pool.Exec(ctx, `UPDATE centry.notifications SET is_seen = true WHERE (project_id = $1 OR project_id IS NULL) AND user_id = $2`, project, user.ID)
		}
	case http.MethodDelete:
		if single {
			_, _ = h.pool.Exec(ctx, `DELETE FROM centry.notifications WHERE id = $1 AND user_id = $2`, notificationID, user.ID)
		} else if known {
			_, _ = h.pool.Exec(ctx, `DELETE FROM centry.notifications WHERE (project_id = $1 OR project_id IS NULL) AND user_id = $2`, project, user.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// projectIconKeyPrefix separates project icons from the application icons
// UploadIcon writes, inside the one `icons` bucket both share.
//
// A shared bucket, not a bucket of their own, because the ONLY route that
// serves stored icons back to a browser is
// `GET /icons/{projectID}/{filename}` (DownloadIcon, mounted unauthenticated
// at router.go:806 — a browser <img src> carries no Authorization header), and
// that route reads `iconBucket`. An icon written anywhere else would be stored
// and then unreachable, which is the exact failure S20b was written to fix.
// The `{filename}` parameter is one path segment, so the separation cannot be
// a key directory either — it is a filename prefix.
const projectIconKeyPrefix = "pi_"

// iconStorageUnavailable answers the one condition all three project-icon
// routes share: no object store is composed, so there is nowhere to put a
// file, nothing to list and nothing to delete.
//
// 501 rather than 500 for the analytics reason
// (internal/api/v2/analytics/handler.go:64-78): a store that was never
// configured is a property of the deployment, identical for every retry.
func iconStorageUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotImplemented, map[string]any{
		"error": "project icon storage is not available on this deployment",
		"code":  "icon_storage_not_configured",
		"detail": "uploaded project icons need an object store " +
			"(STORAGE_BACKEND / STORAGE_CONTAINER)",
	})
}

// ListProjectIcons returns the icons this project has actually uploaded.
//
// It used to return a hardcoded empty page, so the icon picker's "uploaded"
// grid was permanently empty however many icons had been uploaded — and the
// grid gave no sign that it had never looked.
//
// The response key is `rows`, not the `items` the stub used: `rows`/`total` is
// the shape the caller unwraps
// (apps/elitea-web/src/entities/project/api/projectContextApi.ts,
// fetchProjectIcons via unwrapListPage) and the shape the legacy project_icon
// listing answers.
func (h *Handler) ListProjectIcons(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	if h.store == nil {
		iconStorageUnavailable(w)
		return
	}

	bucket, err := storage.NewBucketRef(projectID, iconBucket)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project"})
		return
	}

	page, err := h.store.List(r.Context(), storage.ListQuery{
		Bucket:    bucket,
		KeyPrefix: projectIconKeyPrefix,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "list project icons", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "failed to list project icons",
			"code":  "icon_list_failed",
		})
		return
	}

	names := make([]string, 0, len(page.Objects))
	for _, object := range page.Objects {
		names = append(names, object.Key)
	}
	// social/rpc/icons.py:get_icons_list sorts by name BEFORE it slices, so the
	// page a caller asks for is stable between two calls. An unsorted listing
	// makes `skip` meaningless: the second page may repeat or drop a row
	// depending on the order the backend happened to answer in.
	sort.Strings(names)

	rows := make([]map[string]any, 0, len(names))
	for _, name := range names {
		rows = append(rows, map[string]any{
			"name": name,
			"url":  fmt.Sprintf("/icons/%s/%s", projectID, name),
		})
	}
	// `skip` and `limit` were accepted and DISCARDED. The picker sends both
	// (apps/elitea-web fetchProjectIcons sends limit=200&skip=0) and the legacy
	// runtime honours both, so a project with more icons than one page could never
	// reach the rest of them: every request answered page one and called it the
	// whole set. `total` stays the count of every icon, not of the page —
	// get_icons_list computes it before the slice, and a client paging on it
	// needs the full figure.
	skip := safeIntOr(r.URL.Query().Get("skip"), 0)
	limit := safeIntOr(r.URL.Query().Get("limit"), defaultProjectIconPageSize)
	writeJSON(w, http.StatusOK, map[string]any{
		"rows":  pageOfIconRows(rows, skip, limit),
		"total": len(rows),
	})
}

// CreateProjectIcon stores the uploaded file.
//
// It used to parse the multipart form, DISCARD it, and answer 200 with a
// fabricated `/app/project_icon/{projectID}/{name}` URL that nothing served
// and nothing had ever written to — the upload reported success, the picker
// then listed nothing, and no error appeared anywhere.
//
// The stored name is generated rather than taken from the upload, exactly as
// UploadIcon does: the name becomes a path segment of a public,
// unauthenticated URL and the key of a stored object, and the extension
// allowlist in safeIconExtension is what keeps DownloadIcon from serving
// attacker-chosen content types from the app's own origin (see the comment on
// allowedIconExtensions).
func (h *Handler) CreateProjectIcon(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	_ = r.ParseMultipartForm(512 * 1024) // ignore parse errors; FormFile reports them
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "a file part is required",
			"code":  "missing_file",
		})
		return
	}
	defer func() { _ = file.Close() }()

	if h.store == nil {
		iconStorageUnavailable(w)
		return
	}

	// project_icon.py measures the upload and refuses it over MAX_FILE_SIZE_KB.
	// This route had NO cap: ParseMultipartForm's argument is a memory budget,
	// not a limit, and its error was discarded, so an arbitrarily large file was
	// streamed straight into the store under a permission a project editor
	// holds.
	if header.Size > maxProjectIconBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": fmt.Sprintf("File size exceeds %d KB", maxProjectIconBytes/1024),
			"code":  "icon_too_large",
		})
		return
	}

	name := projectIconKeyPrefix + generateID() + safeIconExtension(header.Filename)
	ref, err := storage.NewObjectRef(projectID, iconBucket, name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project"})
		return
	}

	contentType := mime.TypeByExtension(safeIconExtension(header.Filename))
	// LimitReader, not the declared header.Size: that number is what the
	// multipart part CLAIMS, and the cap has to hold against a part that lies.
	// The extra byte is what makes an over-cap body detectable instead of
	// silently truncated into storage.
	limited := io.LimitReader(file, maxProjectIconBytes+1)
	info, err := h.store.Put(r.Context(), ref, limited, storage.PutOptions{
		ContentType:   contentType,
		ContentLength: -1,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "create project icon", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "failed to save project icon",
			"code":  "icon_write_failed",
		})
		return
	}
	if info.Size > maxProjectIconBytes {
		if deleteErr := h.store.Delete(r.Context(), ref); deleteErr != nil {
			slog.ErrorContext(r.Context(), "remove oversized project icon", "error", deleteErr)
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": fmt.Sprintf("File size exceeds %d KB", maxProjectIconBytes/1024),
			"code":  "icon_too_large",
		})
		return
	}

	// The full icon_meta object, not the two keys this route used to answer.
	// social_save_image returns five, the project-info PUT stores whatever the
	// picker hands back, and the settings dialog shows the two sizes — so a
	// two-key response made the dialog render blanks and stored an icon_meta
	// that no longer described the file.
	width := clampProjectIconDimension(safeIntOr(r.FormValue("width"), defaultIconDimension))
	height := clampProjectIconDimension(safeIntOr(r.FormValue("height"), defaultIconDimension))
	writeJSON(w, http.StatusOK, map[string]any{
		"name":                name,
		"url":                 fmt.Sprintf("/icons/%s/%s", projectID, name),
		"size":                fmt.Sprintf("%dx%d", width, height),
		"initial_file_size":   sizeofFmt(header.Size),
		"resulting_file_size": sizeofFmt(info.Size),
	})
}

// maxProjectIconBytes is project_icon.py's MAX_FILE_SIZE_KB (512), in bytes.
const maxProjectIconBytes = 512 * 1024

// maxProjectIconDimension is project_icon.py's MAX_DIMENSION. It is 512, NOT
// the 64 the skill and agent icons use — a project icon is rendered larger.
const maxProjectIconDimension = 512

// defaultIconDimension is the box every icon route falls back to when the form
// names none, in the legacy runtime and here.
const defaultIconDimension = 64

// defaultProjectIconPageSize is project_icon.py's `limit` default.
const defaultProjectIconPageSize = 200

// clampProjectIconDimension is project_icon.py's min(int(...), MAX_DIMENSION)
// with the lower bound the skill route already applies: a zero or negative box
// is not a box.
func clampProjectIconDimension(value int) int {
	if value < 1 {
		return 1
	}
	if value > maxProjectIconDimension {
		return maxProjectIconDimension
	}
	return value
}

// DeleteProjectIcon removes the stored object.
//
// It used to answer 204 and do nothing at all, so a deleted icon reappeared on
// the next listing.
//
// A 204 for an object that was already absent is deliberate — Delete is
// documented idempotent — but a store that could not be reached is reported,
// because "gone" and "we could not tell" are different answers.
func (h *Handler) DeleteProjectIcon(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	name := chi.URLParam(r, "name")

	if h.store == nil {
		iconStorageUnavailable(w)
		return
	}
	if !validIconPathSegment(name) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid icon name"})
		return
	}

	ref, err := storage.NewObjectRef(projectID, iconBucket, name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project"})
		return
	}
	if err := h.store.Delete(r.Context(), ref); err != nil {
		slog.ErrorContext(r.Context(), "delete project icon", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": "failed to delete project icon",
			"code":  "icon_delete_failed",
		})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validateMCPProxyURL(rawURL string) (*url.URL, error) {
	return mcpregistry.ValidateEndpointURL(rawURL)
}

func sameMCPProxyOrigin(first, second *url.URL) bool {
	return mcpoauth.SameOrigin(first, second)
}

// defaultMCPEgressClient serves a Handler built without NewHandler. It refuses
// every internal destination, like NewHandler's default.
var defaultMCPEgressClient = &http.Client{Transport: webhook.NewDestinationGuard(egress.SurfaceMCP, nil).Transport()}

func (h *Handler) doMCPProxyRequest(req *http.Request) (*http.Response, error) {
	return h.doMCPProxyRequestWith(h.httpClient, req)
}

func (h *Handler) doMCPProxyRequestWith(client *http.Client, req *http.Request) (*http.Response, error) {
	if client == nil {
		client = defaultMCPEgressClient
	}

	origin := req.URL
	safeClient := *client
	inheritedRedirectPolicy := client.CheckRedirect
	safeClient.CheckRedirect = func(redirected *http.Request, via []*http.Request) error {
		validated, err := validateMCPProxyURL(redirected.URL.String())
		if err != nil || !sameMCPProxyOrigin(origin, validated) {
			return fmt.Errorf("MCP endpoint redirect is not allowed")
		}
		if inheritedRedirectPolicy != nil {
			return inheritedRedirectPolicy(redirected, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		return nil
	}
	return safeClient.Do(req)
}

func (h *Handler) MCPOAuthProxy(w http.ResponseWriter, r *http.Request) {
	h.mcpOAuthProxy(w, r)
}

func (h *Handler) MCPDCRProxy(w http.ResponseWriter, r *http.Request) {
	h.mcpDCRProxy(w, r)
}

// MCPSyncTools discovers the tools of a remote MCP server and records them.
//
// NOTE(#126): it used to forward to an injected MCPToolSyncer, whose only
// implementation was the prototype indexersvc Redis RPC client. That client was
// never assigned in any composition root, so this endpoint always answered 503
// — the injection seam was decoration on an unconditional failure.
//
// Issue 335 gives it a real backend. The discovery is an outbound HTTP exchange
// with the MCP server named in the body, over the streamable-HTTP transport,
// through the same validated sender the OAuth and DCR proxies in this file
// already use. The legacy runtime reaches the same servers through a task node
// that imports the Python SDK; the protocol on the wire is the same.
//
// The result is also WRITTEN to `elitea_mcp.registered_servers`, which is what
// `GET /elitea_core/tools_list/{projectID}` reads. That write is the reason the
// listing endpoint can stop answering 501: this is the registration path, so
// there is no second source of the same data.
//
// The response shape is the legacy `McpSyncToolsResponseModel`, flat rather
// than wrapped in `{"result": …}`. The web client accepts either
// (`useGetRemoteMcpTools.ts:192` reads `response.result ?? response`), and flat
// is the truthful one here: the legacy runtime nests because the value arrives
// from an asynchronous task, and this path has no task.
func (h *Handler) MCPSyncTools(w http.ResponseWriter, r *http.Request) {
	// Gated BEFORE the body is decoded, so a disabled deployment answers the
	// same 403 to a well-formed request and a malformed one. Deciding after the
	// decode would let a caller distinguish the two and learn that the route
	// exists and parses MCP payloads.
	if !h.requireMCPEnabled(w, r) {
		return
	}

	var body struct {
		URL         string                       `json:"url"`
		Headers     map[string]string            `json:"headers"`
		Timeout     int                          `json:"timeout"`
		ToolkitType string                       `json:"toolkit_type"`
		MCPTokens   map[string]mcpDiscoveryToken `json:"mcp_tokens"`
	}
	if !decodeMCPProxyRequest(w, r, &body) {
		return
	}
	// The caller's own headers name project secrets as a saved toolkit does
	// (`{{secret.NAME}}`, #4088): resolved here, before the pre-built
	// catalogue fills what the caller left empty.
	shownURL := body.URL
	if !h.resolveMCPSyncMarks(w, r, body.ToolkitType, &body.URL, &body.Headers) {
		return
	}
	headers, ok := h.resolveMCPSyncHeaders(w, r, chi.URLParam(r, "projectID"), body.URL, body.Headers)
	if !ok {
		return
	}
	body.Headers = headers

	// `ssl_verify` is read from the body by the legacy runtime and honoured. It is
	// ignored here, and TLS verification always applies: AGENTS.md makes
	// verification mandatory outside an explicitly isolated test. A caller that
	// needs a private certificate authority configures the service trust bundle
	// (WithHTTPClient), which is auditable, rather than switching verification
	// off per request, which is not.
	// A pre-built MCP toolkit leaves the platform to supply the endpoint and the
	// credentials, which is what the legacy `resolve_mcp_prebuilt_settings` does
	// from its plugin configuration. The catalogue is a table here (shared
	// migration 0094); the resolution fills only fields the caller left empty,
	// so a toolkit that carries its own URL still wins.
	urlOverride := false
	if mcpregistry.IsPrebuiltToolkitType(body.ToolkitType) {
		callerURL := strings.TrimSpace(body.URL)
		callerSuppliedHeaders := len(body.Headers) > 0
		resolved, err := h.resolvePrebuiltSettings(r.Context(), map[string]any{
			"url":     body.URL,
			"headers": headersAsAny(body.Headers),
			"timeout": body.Timeout,
		}, body.ToolkitType)
		if err != nil {
			// An unreadable catalogue is not an uncatalogued toolkit. Proceeding
			// would open the connection without the credentials the operator
			// configured, and the remote server's 401 would name none of this.
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"success": false,
				"error":   "the pre-built MCP catalogue could not be read",
			})
			return
		}
		body.URL = stringSetting(resolved, "url", body.URL)
		body.Headers = headerSettings(resolved, body.Headers)
		// A caller URL that is not the catalogue entry's is a different
		// server: the connector catalogue judges it as a custom MCP URL.
		if callerURL != "" {
			catalogueURL, err := h.prebuiltURLFor(r.Context(), body.ToolkitType)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"success": false,
					"error":   "the pre-built MCP catalogue could not be read",
				})
				return
			}
			urlOverride = prebuiltURLOverride(catalogueURL, callerURL)
		}
		body.Timeout = intSetting(resolved, "timeout", body.Timeout)
		// The catalogue's headers are the operator's credentials for the
		// catalogue's server. A caller that keeps its own URL must not receive
		// them at another origin: the agent runtime always dials the catalogue
		// URL, so only Load Tools could send them elsewhere.
		if !callerSuppliedHeaders && callerURL != "" && len(body.Headers) > 0 {
			catalogueURL, err := h.prebuiltURLFor(r.Context(), body.ToolkitType)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"success": false,
					"error":   "the pre-built MCP catalogue could not be read",
				})
				return
			}
			if !mcpCatalogueOriginMatches(catalogueURL, callerURL) {
				body.Headers = nil
			}
		}
	}

	if strings.TrimSpace(body.URL) == "" {
		// Still empty: either the toolkit is not a pre-built one, or no
		// catalogue entry defines it. The URL must be supplied rather than
		// invented, and the message names the catalogue so an operator who
		// expected it to be filled knows where to look.
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error": "url is required: no pre-built MCP catalogue entry supplies one for this " +
				"toolkit type",
		})
		return
	}
	endpoint, err := validateMCPProxyURL(body.URL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid_mcp_url"})
		return
	}

	// An answer names the address as the caller sent it, not a saved value
	// that took the place of a mark in it.
	if !toolkitexport.IsWithheld(shownURL) {
		shownURL = endpoint.String()
	}

	timeout := time.Duration(body.Timeout) * time.Second
	if timeout <= 0 || timeout > mcpSyncMaxTimeout {
		timeout = mcpSyncDefaultTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	tools, err := mcpregistry.NewDiscoverer(h.doMCPProxyRequest).
		Discover(ctx, endpoint.String(), mcpDiscoveryHeaders(body.Headers, body.MCPTokens, endpoint.String(), body.ToolkitType))
	if err != nil {
		if metadata, authErr := h.mcpDiscoveryAuthorization(ctx, endpoint, err); authErr == nil {
			metadata["server_url"] = shownURL
			if resource, ok := metadata["resource_metadata"].(map[string]any); ok {
				resource["resource"] = shownURL
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "requires_authorization": true, "response_metadata": metadata})
			return
		}
		// The stated cause is the remote server's, not this service's, so it is
		// reported as a failed discovery rather than a fault here. The web
		// client renders `error` directly, so it names what to fix: a host
		// that does not resolve, a refused connection, a wrong path, a retired
		// `/sse` endpoint (#6688; issue 3954).
		writeJSON(w, http.StatusOK, map[string]any{
			"success":    false,
			"error":      mcpDiscoveryFailureMessage(err, timeout),
			"server_url": shownURL,
		})
		return
	}

	// The connector catalogue (ADR-0044 decision 1): an unapproved server's
	// tools are a preview for the request form and are not stored; an
	// approved custom server answers only its pinned tools.
	projectParam := chi.URLParam(r, "projectID")
	connector, err := h.mcpDiscoveryDecision(ctx, projectParam, body.ToolkitType, endpoint.String(), urlOverride)
	if err != nil {
		slog.ErrorContext(ctx, "mcp_sync_tools: connector catalogue read failed", "project_id", projectParam, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"success": false,
			"error":   "the connector catalogue could not be read",
		})
		return
	}
	var hiddenTools []string
	if connector.pinsOnly {
		tools, hiddenTools = connectorapproval.FilterTools(connector.pins, tools)
	}
	if connector.approvalRequired {
		target := connector.target
		if toolkitexport.IsWithheld(shownURL) {
			target = toolkitexport.ShownAddress(target)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":                     true,
			"tools":                       tools,
			"count":                       len(tools),
			"server_url":                  shownURL,
			"connector_approval_required": true,
			"connector_target_kind":       string(connector.kind),
			"connector_target":            target,
		})
		return
	}

	// The registration is stored under the toolkit type, because that is the
	// name a worker matches a toolkit against: the SDK looks the toolkit's
	// `type` up among the server names that `tools_list` returns
	// (`elitea_sdk/runtime/toolkits/tools.py:_mcp_tools`). A discovery with no
	// toolkit type is a preview for the toolkit editor — nothing would ever
	// match it — so it is answered but not stored.
	projectID, validProject := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if serverName := strings.TrimSpace(body.ToolkitType); serverName != "" && validProject && h.pool != nil {
		registration := mcpregistry.Registration{
			ProjectID: projectID,
			Name:      serverName,
			ServerURL: endpoint.String(),
			Tools:     tools,
		}
		if err := mcpregistry.NewStore(h.pool).Save(ctx, registration); err != nil {
			// The discovery succeeded and the caller asked for the tools. A
			// failed write must not withhold them; it costs the caller the
			// listing, not this answer.
			slog.ErrorContext(ctx, "mcp_sync_tools: store registration failed",
				"project_id", projectID, "server", serverName, "err", err)
		}
	}

	answer := map[string]any{
		"success":    true,
		"tools":      tools,
		"count":      len(tools),
		"server_url": shownURL,
	}
	if len(hiddenTools) > 0 {
		answer["hidden_tools"] = hiddenTools
	}
	writeJSON(w, http.StatusOK, answer)
}

// mcpSyncDefaultTimeout and mcpSyncMaxTimeout bound the outbound discovery.
// The legacy runtime defaults the synchronous form to 120 seconds; the ceiling
// stops a caller-supplied value from holding a request open indefinitely.
const (
	mcpSyncDefaultTimeout = 120 * time.Second
	mcpSyncMaxTimeout     = 300 * time.Second
)

func (h *Handler) SupportConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}

var defaultAgentCategories = []string{
	"Business Analyst",
	"Quality Assurance",
	"Development",
	"DevOps",
	"Project Management",
	"Knowledge & Documentation",
	"Elitea",
	"Epam",
	"Other",
}

func (h *Handler) AgentCategories(w http.ResponseWriter, r *http.Request) {
	// The taxonomy is global and the project in the path is read for nothing: a
	// number, a GUID nobody has and a project all get the same answer (ADR-0068).
	ctx := r.Context()

	// Merge defaults with admin-configured extras from guardrails config
	seen := make(map[string]bool)
	categories := make([]map[string]any, 0, len(defaultAgentCategories))
	for _, name := range defaultAgentCategories {
		seen[name] = true
		categories = append(categories, map[string]any{"name": name, "is_default": true})
	}

	// Extras from the admin Features page, which is where an operator can
	// actually author them.
	//
	// This handler used to read a `publishing_guardrail` row from the PROJECT's
	// own `configuration` table. The setting is not per project: the reference
	// authors it once, globally, and no surface in this platform writes a
	// per-project row. That read could only ever miss, so it is gone.
	for _, name := range h.extraAgentCategories(ctx) {
		if !seen[name] {
			seen[name] = true
			categories = append(categories, map[string]any{"name": name, "is_default": false})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"categories": categories, "total": len(categories)})
}

func (h *Handler) Permissions(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok || h.permissionResolver == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	resolution, err := h.permissionResolver.ResolvePermissions(
		r.Context(),
		user,
		auth.PermissionModeDefault,
		chi.URLParam(r, "projectID"),
	)
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	result := make([]map[string]any, 0, len(resolution.Permissions))
	for _, permission := range resolution.Permissions {
		result = append(result, map[string]any{"name": permission, "enabled": true})
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) Pin(w http.ResponseWriter, r *http.Request) {
	pins := repos.NewCurrentSocialPinsRepository(h.pool)
	if err := pins.Pin(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "entityType"), chi.URLParam(r, "entityID")); err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) Unpin(w http.ResponseWriter, r *http.Request) {
	pins := repos.NewCurrentSocialPinsRepository(h.pool)
	if err := pins.Unpin(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "entityType"), chi.URLParam(r, "entityID")); err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// AuditTraces and AuditTraceHeatmap used to live here as stubs — empty arrays,
// request discarded, database untouched. Unit A14 implemented them for real,
// together with the two audit reads that had no route at all; see audit.go.

// ProjectUserActivity was a third stub of the same shape — `{"rows":[],"total":0}`
// with `_ *http.Request` and no route — and is now implemented for real in
// project_activity.go.

// `RegisterDescriptor` and `ServiceDescriptors` — the admin Service Descriptors
// page's three endpoints — moved to service_descriptors.go when unit A14 ported
// that page. Both were stubs: the listing answered 200 with three hardcoded rows
// naming legacy runtime plugins in a shape the client does not read, and the registration
// answered `{"ok": true}` to a body it discarded, from no route at all.

// --- Collections ---

func (h *Handler) CreateCollection(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	user, _ := auth.UserFromContext(r.Context())
	// An id that is not a user GUID is refused below.
	userID, _ := objectids.ParseUserID(user.ID)

	// `prompt_collections.owner_id` is the PROJECT and `author_id` is the USER
	// (#533). The legacy runtime set both in one statement:
	// `data["owner_id"], data["author_id"] = project_id, author_id`
	// (elitea_core/api/v2/collections.py:105). This statement bound both
	// columns to the SAME placeholder — `VALUES ($1, $2, $3, $3, ...)` — so
	// every collection claimed that a user was its owning project.
	ownerID, ownerErr := tenantOwnerID(projectID)
	if ownerErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project id"})
		return
	}
	authorID, authorErr := ownership.NewUserID(userID)
	if authorErr != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "an authenticated principal is required"})
		return
	}

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	name, _ := body["name"].(string)
	desc, _ := body["description"].(string)

	var id int
	err := h.pool.QueryRow(ctx, createCollectionInsertSQL(s),
		name, desc, ownerID.ID(), authorID.ID()).Scan(&id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":          id,
		"name":        name,
		"description": desc,
	})
}

func (h *Handler) ListCollections(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	rows, err := h.pool.Query(ctx, fmt.Sprintf(
		`SELECT id, name, COALESCE(description, '') FROM %s.prompt_collections ORDER BY name`, s))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []any{}, "total": 0})
		return
	}
	defer rows.Close()

	var items []map[string]any
	for rows.Next() {
		var id int
		var name, desc string
		if rows.Scan(&id, &name, &desc) != nil {
			continue
		}
		items = append(items, map[string]any{"id": id, "name": name, "description": desc})
	}
	if items == nil {
		items = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": items, "total": len(items)})
}

func (h *Handler) GetCollection(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	collectionID := chi.URLParam(r, "collectionID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	var id int
	var name, desc string
	var appsJSON, datasourcesJSON []byte
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT id, name, COALESCE(description, ''),
			   COALESCE(applications::text, '[]')::bytea,
			   COALESCE(datasources::text, '[]')::bytea
		FROM %s.prompt_collections WHERE id = $1`, s), collectionID).Scan(
		&id, &name, &desc, &appsJSON, &datasourcesJSON)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "collection not found"})
		return
	}

	var appEntities, dsEntities []any
	_ = json.Unmarshal(appsJSON, &appEntities)       // DB jsonb column; malformed means empty list
	_ = json.Unmarshal(datasourcesJSON, &dsEntities) // DB jsonb column; malformed means empty list

	// Separate applications vs pipelines
	var apps, pipelines []map[string]any
	for _, e := range appEntities {
		em, ok := e.(map[string]any)
		if !ok {
			continue
		}
		entityID := em["id"]
		if entityID == nil {
			entityID = em["entity_id"]
		}
		// An entry that does not name an application by its GUID names nothing.
		entityText, _ := entityID.(string)
		entity, named := objectids.Param[objectids.ApplicationID](entityText)
		if !named {
			continue
		}
		var isPipeline bool
		_ = h.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT EXISTS(SELECT 1 FROM %s.application_versions WHERE application_id = $1 AND agent_type = 'pipeline')`, s), entity).Scan(&isPipeline) // failure leaves isPipeline=false
		item := map[string]any{"id": entity.String()}
		if isPipeline {
			pipelines = append(pipelines, item)
		} else {
			apps = append(apps, item)
		}
	}
	if apps == nil {
		apps = []map[string]any{}
	}
	if pipelines == nil {
		pipelines = []map[string]any{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":           id,
		"name":         name,
		"description":  desc,
		"applications": map[string]any{"rows": apps, "total": len(apps)},
		"pipelines":    map[string]any{"rows": pipelines, "total": len(pipelines)},
	})
}

func (h *Handler) PatchCollection(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	collectionID := chi.URLParam(r, "collectionID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	operation, _ := body["operation"].(string)

	// Find the entity payload — keys like "application", "pipeline", "toolkit", etc.
	var entityRef map[string]any
	for k, v := range body {
		if k == "operation" {
			continue
		}
		if m, ok := v.(map[string]any); ok {
			entityRef = m
			break
		}
	}

	if entityRef == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "entity reference required"})
		return
	}

	// Get entity ID
	entityText, _ := entityRef["id"].(string)
	entityID, named := objectids.Param[objectids.ApplicationID](entityText)
	if !named {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "entity reference required"})
		return
	}

	// Read current applications JSON
	var appsJSON []byte
	err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(applications::text, '[]')::bytea FROM %s.prompt_collections WHERE id = $1`, s), collectionID).Scan(&appsJSON)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "collection not found"})
		return
	}

	var apps []map[string]any
	_ = json.Unmarshal(appsJSON, &apps) // DB jsonb column; malformed means empty list

	switch operation {
	case "add":
		// Add entity to list (avoiding duplicates)
		found := false
		for _, a := range apps {
			if aid, ok := a["id"].(string); ok && aid == entityID.String() {
				found = true
				break
			}
		}
		if !found {
			apps = append(apps, map[string]any{"id": entityID, "owner_id": entityRef["owner_id"]})
		}
	case "remove":
		kept := apps[:0]
		for _, a := range apps {
			if aid, ok := a["id"].(string); ok && aid == entityID.String() {
				continue
			}
			kept = append(kept, a)
		}
		apps = kept
	}

	updatedJSON, _ := json.Marshal(apps)
	_, _ = h.pool.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.prompt_collections SET applications = $1::jsonb WHERE id = $2`, s), string(updatedJSON), collectionID) // best-effort update

	writeJSON(w, http.StatusOK, map[string]any{
		"id":           collectionID,
		"applications": apps,
	})
}

func (h *Handler) DeleteCollection(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	collectionID := chi.URLParam(r, "collectionID")
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	ctx := r.Context()

	tag, err := h.pool.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.prompt_collections WHERE id = $1`, s), collectionID)
	if err != nil || tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "collection not found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // response writer; connection already committed
}
