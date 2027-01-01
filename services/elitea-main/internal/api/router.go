package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	appmailer "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/emailsettings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/cors"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentidentity/eliteanative"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/adminui"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/codingconsent"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/health"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	scimapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/scim"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	v2adminconsole "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminassistant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	v2agentheartbeat "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentheartbeat"
	v2agentidentity "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentidentity"
	v2agentlifecycle "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentlifecycle"
	v2agentmedia "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmediaapi"
	v2agentmemory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmemory"
	v2agentmonitoring "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmonitoring"
	v2agentproposals "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentproposals"
	v2agentreleases "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentreleases"
	v2agentteams "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentteams"
	v2agentworkforce "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentworkforce"
	v2analytics "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/analytics"
	v2apps "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	v2applicationskills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applicationskills"
	v2artifacts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/artifacts"
	v2auditchain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auditchain"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	v2branding "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/branding"
	v2budgets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/budgets"
	v2canvaspresence "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/canvaspresence"
	v2chattemplates "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/chattemplates"
	v2configs "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	v2connectorrequests "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/connectorrequests"
	v2contextmgr "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/contextmgr"
	v2contextviews "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/contextviews"
	v2convs "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	v2conversationskills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversationskills"
	v2credentialconsent "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialconsent"
	v2credentialgovernance "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialgovernance"
	v2credentialgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialgrants"
	v2credentialprobe "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialprobe"
	v2credentialreferences "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialreferences"
	v2credentialreview "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/credentialreview"
	v2dbactions "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/dbactions"
	v2deepwiki "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	v2delegationgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/delegationgrants"
	desktopopsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopops"
	v2discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discovery"
	v2discoveryclearances "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discoveryclearances"
	v2drafts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/drafts"
	v2core "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	v2entitlements "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entitlements"
	v2entityfolders "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entityfolders"
	v2evaluation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	v2events "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/events"
	v2folders "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	v2httpactions "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/httpactions"
	v2indextypes "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indextypes"
	v2inventory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	v2itemdiscovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/itemdiscovery"
	v2mandateattachments "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mandateattachments"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	v2memories "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/memories"
	v2messagetraces "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/messagetraces"
	v2microsoftlogin "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/microsoftlogin"
	v2microsoftapps "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/microsoftoauthapps"
	v2moderation "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/moderation"
	v2openapidocs "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/openapidocs"
	v2pipelinetriggers "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	v2predict "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
	v2projectauditexport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectauditexport"
	v2projectbackups "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectbackups"
	v2projectchatdiscovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectchatdiscovery"
	v2projectcloudexecutor "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectcloudexecutor"
	v2projectinfo "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectinfo"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	v2promptcontextreads "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/promptcontextreads"
	v2releasegates "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/releasegates"
	v2retention "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/retention"
	v2runcaps "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/runcaps"
	v2runevidence "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/runevidence"
	v2safety "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/safety"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	v2securitycontent "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/securitycontent"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/sharedchat"
	v2skillpublish "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skillpublish"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	v2skilltrust "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skilltrust"
	v2social "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	v2support "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/supportassistant"
	v2tags "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/tags"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	toolkitrun "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkitrun"
	v2toolkits "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	v2tracing "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/tracing"
	v2workeregress "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/workeregress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/webedge"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/webhook"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/artifactbootstrap"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/cleanupjournal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conversationactivity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/nativepolicy"
	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/patexpiry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcleanup"
	discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"
	handoffapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	platformauth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/buildinfo"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	agentteamsdomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentteams"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	entitlementsdomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/governedmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/identityproviders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/reqscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit/accessevent"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	signalresponse "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/assistantguard"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// AuthDeps preserves the current-main grouped dependency contract while the
// parity composition continues to accept the established flat fields.
type AuthDeps struct {
	Validator          apimw.TokenValidator
	PrincipalValidator apimw.PrincipalValidator
	// FormSessions reads the Form plane's session cookie (apimw.AuthConfig).
	FormSessions   apimw.FormSessionAuthenticator
	SessionHandler *v2auth.SessionHandler
	OIDCHandler    *v2auth.OIDCHandler
	SAMLHandler    *v2auth.SAMLHandler
	SessionSecret  string
	// SessionSecretPrevious verify (never sign) a legacy session cookie
	// signed before the sso_session key rotated (internal/keys, issue 2972).
	SessionSecretPrevious []string
	// SessionStore validates the server-side browser session an
	// `elitea_session` cookie names (migrations/shared/0117). It reaches every
	// apimw.AuthConfig this file builds, and it must: a group that dropped it
	// would read a server-side identifier with the legacy HMAC reader and
	// refuse every browser holding one.
	SessionStore apimw.BrowserSessionValidator
	// RejectLegacySessionCookies ends the pre-0117 signed-cookie window.
	RejectLegacySessionCookies bool
}

// NOTE(#126): IndexerDeps and its six fields — Predictor, LLMService,
// ChatService, PipelineRunner, ToolTester, MCPSyncer — used to live here. They
// were projections onto internal/infra/indexersvc, a prototype Redis RPC client
// that published raw JSON to the `elitea_rpc` channel the legacy indexer serves
// through arbiter's gzip+pickle codec, so every call was silently dropped.
// Nothing ever assigned them outside tests, so the twelve routes they gated
// 404'd in every deployment.
//
// They are gone rather than fixed because the replacement transport already
// ships: runtimecomposition + the runtime command bus (NATS JetStream) +
// services/elitea-worker-python, and
// elitea-docs' spec-transport-implementation.mdx lists indexersvc/rpc.go under
// "Delete after bounded dispatch/control/output adapters land". They landed.
//
// The capabilities those routes were the last visible trace of are recorded so
// they are not lost with the code: #192 (inbound webhook pipeline trigger),
// #193 (scheduled pipeline execution), #93 (chat dispatch/streaming migration),
// #194 (AI draft generation, tool testing and MCP tool sync have no backend).

type RouterConfig struct {
	// WebUpstream turns elitea-main into the browser edge (ELITEA_WEB_UPSTREAM;
	// see internal/api/webedge): /app and /docs are relayed to elitea-web.
	// Compose sets it, and so does the chart whenever it renders elitea-web.
	// Nil when nothing serves the SPA next to this process.
	WebUpstream *url.URL
	// AccessRefusals receives the access refusals of the request path (the
	// permission gate's access.authz_denied and the role policy's
	// access.escalation_refused, ADR-0058 E2.6a and E2.9): it is put on
	// every request's context (internal/accesssignal). Nil sends none.
	AccessRefusals accesssignal.Sink
	// AccessRefusalClientKey resolves the client key an access refusal
	// signal records, through the deployment's trusted proxy list (the
	// limiters' resolver). Nil records no address.
	AccessRefusalClientKey accesssignal.ClientKeyFunc

	Auth               AuthDeps
	AuthValidator      apimw.TokenValidator
	PrincipalValidator apimw.PrincipalValidator
	SessionHandler     *v2auth.SessionHandler
	OIDCHandler        *v2auth.OIDCHandler
	SAMLHandler        *v2auth.SAMLHandler
	HealthDeps         health.Deps
	Pool               *pgxpool.Pool
	// TenantOwnerPool connects as the database OWNER role (DATABASE_OWNER_URL,
	// issue 2965). Only the project provisioner takes it, for the tenant
	// schema DDL; TestOnlyTheProvisionerReachesTheOwnerPool keeps it there.
	// (cmd/elitea-main also hands the same pool to the retention store for
	// the admin_audit policy row, issue 3579; the gate lists that too.)
	// Nil runs that DDL on Pool, as a single-role install does.
	TenantOwnerPool *pgxpool.Pool
	// MaintenanceState reads the maintenance window in place of the
	// platform_settings rows of Pool, for the maintenance gate, the
	// platform_settings flag read and GET /admin/maintenance alike, on every
	// request and uncached. Nil,
	// which the service always leaves it (only its self-check command of the
	// upgrade sets it, on a router that never listens), reads Pool. It is the seam the
	// administration surface helper (internal/api/adminsurface) opens a
	// window through, because its pool reaches no database.
	MaintenanceState func(context.Context) (platformconfig.Maintenance, error)
	// BrandPackPath is the brand pack's file layer (BRAND_PACK_PATH, read in
	// cmd/elitea-main/brand_pack_config.go). Empty means no file layer. Used
	// only when Branding is nil.
	BrandPackPath string
	// Branding is the resolver main.go builds once and shares with the login
	// page (ADR-0024 WP5), so the bootstrap route, the admin surface and the
	// login page can never disagree about the brand. Nil builds one here
	// from BrandPackPath and Pool — the shape every test uses.
	Branding *v2branding.Resolver
	// DeploymentKind is published in the discovery document (ADR-0025
	// decision 1): "saas" or "self_hosted", read from ELITEA_DEPLOYMENT_KIND
	// in cmd/elitea-main/deployment_kind_config.go. Empty means self_hosted.
	DeploymentKind string
	// PublicOrigin is the deployment's public origin
	// (publicorigin.Normalize(DEPLOYMENT_URL)). The discovery document and
	// /api/v2/branding/pack.json make their URLs absolute against it. Empty
	// derives the origin from each request and marks the response Vary.
	PublicOrigin string
	// FreshSignIn and FreshSessions let the person of a critical plan sign in again
	// on its page and approve it (ADR-0064 section 5, issue 3836). Without them
	// the approval routes answer 503.
	FreshSignIn   *freshauth.Service
	FreshSessions func(*http.Request) []string
	// NativeAuth and ClientPolicy feed the discovery document (ADR-0025
	// WP2/WP4). Nil means `native_auth: null` and the default public policy.
	// Keep them nil INTERFACES: a typed nil pointer here would be called.
	NativeAuth   v2discovery.NativeAuthSource
	ClientPolicy v2discovery.ClientPolicySource
	// NativeClients and NativeStore are the native authorization server
	// (ADR-0025 WP2): the effective client registry (file layer + DB layer)
	// and its PostgreSQL store. Both nil mounts no native route at all; the
	// discovery document then says `native_auth: null`. main.go builds both
	// whenever a pool exists, so the routes are mounted and answer 404 until
	// a client is registered.
	NativeClients *nativeauth.Registry
	NativeStore   *nativeauth.Store
	// PlanSlots seals the secrets that wait for the steps of an agent's plan
	// (ADR-0064 section 6). Nil without a vault master key: a plan that needs a
	// secret is then refused.
	PlanSlots *slots.Vault
	// AdminAssistant is filled with the executor of the admin assistant's tool
	// calls when the router mounts the administration MCP endpoint: the
	// platform listener serves them over gRPC with the same tools (ADR-0064
	// section 4). Nil: no listener asks.
	AdminAssistant *adminmcp.AssistantSlot
	// NativeSecureCookies selects the `__Host-` binder cookie
	// (COOKIE_SECURE != "false").
	NativeSecureCookies bool
	// SharedChatInsecureCookie drops Secure from the shared conversation
	// unlock cookie (COOKIE_SECURE == "false", development only; #3597).
	// Named for the exception so the zero value is the safe one: a router
	// built without it sets a Secure cookie.
	SharedChatInsecureCookie bool
	// NativeTokenDecorator adds fields to every native token response. Nil
	// uses the native client policy's: `client_policy` (WP4).
	NativeTokenDecorator nativeapi.TokenResponseDecorator
	// NativePolicy is the one cached reader of the `native_client_policy`
	// section (ADR-0025 WP4), shared by discovery, the token response, the
	// 426 gate and the admin save that invalidates it. Nil builds one here
	// from Pool and NativeClients — the shape every test uses.
	NativePolicy *nativepolicy.Service
	// ClientTelemetrySink receives every client error report that POST
	// /api/v2/telemetry/client accepted, after the server scrubber (ADR-0058
	// E9.1b). Nil accepts and forgets them; the collector forwarder and the
	// recent window are E9.1c.
	ClientTelemetrySink v2telemetry.Sink
	// ClientHealth reads the aggregates of the client telemetry recent
	// window for GET /api/v2/console/security_signals/client_health (ADR-0058
	// E9.12, issue 2704). Nil answers 503.
	ClientHealth v2telemetry.HealthStore
	// CSPSignals is the request-path signal buffer that the public CSP
	// report route offers each report's device.csp_violation signal to,
	// on its pre-authentication budget (ADR-0058 E9.9a). Nil reads and
	// counts reports and stores no signal.
	CSPSignals v2telemetry.SignalBuffer
	// EvidenceReferenceKeys verify the evidence reference tokens of the
	// resolve routes (ADR-0058 E7.1b): the signing keys of the signal key
	// set. Nil refuses every reference.
	EvidenceReferenceKeys securitysignal.ReferenceKeySource
	// ChainLinkKeys are the checkpoint public keys that verify a chain
	// re-anchor (ADR-0058 E4.15b) in the audit chain verify route and the
	// run step verify route. Nil holds none: a re-anchored break is still
	// reported.
	ChainLinkKeys chainlink.KeySource
	// EvidenceReadSignals is the request-path signal buffer that each
	// accepted central evidence read offers its access.evidence_read signal
	// to (E7.1b). Nil raises none; the read is still audited.
	EvidenceReadSignals v2runevidence.SignalBuffer
	// SessionPolicyCache and RunCapsCache are the per-replica caches of the
	// session_policy and run_caps sections; an admin save drops them. Nil
	// leaves the cache TTL as the only refresh.
	SessionPolicyCache admin.SectionInvalidator
	RunCapsCache       admin.SectionInvalidator
	// DelegationCache is the per-replica cache of the delegation section
	// (ADR-0044 decision 3); an admin save drops it. Nil leaves the cache
	// TTL as the only refresh.
	DelegationCache admin.SectionInvalidator
	// ApprovalPolicyCache is the per-replica cache of the approval_policy
	// section (ADR-0041 decision 5); an admin save drops it. Nil leaves the
	// cache TTL as the only refresh.
	ApprovalPolicyCache admin.SectionInvalidator
	// ContentControlsCache is the per-replica cache of the content controls
	// (ADR-0043 decisions 3 and 4): the ai_disclosure and platform_preamble
	// sections and the approval policy's rule tiers. An admin save drops it.
	// Nil leaves the cache TTL as the only refresh.
	ContentControlsCache admin.SectionInvalidator
	// SecuritySignalOverridesCache is the per-replica cache of the security
	// signal severity overrides (ADR-0058 decision 8) that ingest applies; a
	// security_signals save drops it. Nil leaves the cache TTL as the only
	// refresh.
	SecuritySignalOverridesCache admin.SectionInvalidator
	// SecuritySignalEraser erases a deleted user's security signals in the
	// account delete's transaction (ADR-0058 E0.7d1). Nil erases nothing;
	// the composition root always sets it.
	SecuritySignalEraser admin.SignalEraser
	// AgentToolsCache is the per-replica cache of the agents section
	// (ADR-0050 decision 3); an admin save drops it. Nil leaves the cache
	// TTL as the only refresh.
	AgentToolsCache admin.SectionInvalidator
	// NativeAccess resolves the client of a native bearer token for the 426
	// gate when the principal came from the edge's forwarded identity (which
	// carries no client id). Nil skips that fallback.
	NativeAccess *nativeauth.AccessValidator
	// Mailer is outbound e-mail (ADR-0024 WP7): invitations, moderation
	// notices, the Branding page's test message. Nil means none is sent and
	// every invite reports invitation_delivered: false.
	Mailer *appmailer.Composer
	// EmailSettings resolves the mail transport per send: the admin E-mail
	// page's rows laid over the environment defaults (gap G7). main.go builds
	// one and shares it with the Mailer above, so the page that says a relay
	// is configured and the composer that dials it cannot disagree. Nil builds
	// one here over Pool with an EMPTY environment layer — the shape every
	// test uses, where there is no process environment to inherit.
	EmailSettings *emailsettings.Resolver
	// BrandingPackages exports and imports the branding package (ADR-0024
	// decision 9). Nil means the package routes answer 503; the router does
	// not build one because the previews it renders belong to main.go's
	// composition (the login template and the mail composer).
	BrandingPackages admin.BrandingPackages
	// AuditRecorder overrides the Pool-backed `centry.audit_events` writer
	// mounted on the /api/v2 group. Tests inject one to assert WHICH events a
	// request produces without a live database; production leaves it unset and
	// gets audit.NewPostgresRecorder(Pool). A nil Pool and a nil field together
	// mean the audit middleware is not mounted at all.
	AuditRecorder audit.Recorder
	// SCIMAccessTokenTTL is the lifetime of an access token the SCIM token
	// endpoint issues. Zero selects scimclient.DefaultAccessTokenTTL (1h).
	// cmd/elitea-main reads it from ELITEA_SCIM_ACCESS_TOKEN_TTL.
	SCIMAccessTokenTTL time.Duration
	// SCIMClientAddresses resolves the real caller address for the SCIM token
	// endpoint's failure limiter, from the trusted proxy CIDRs. Nil means no
	// address is known; see internal/api/scim/token.go for that behaviour.
	SCIMClientAddresses *scimapi.ClientAddressResolver
	// ArtifactPermissionResolver overrides the legacyrbac.NewPostgresResolver
	// built from Pool for the artifact routes only (S11) — tests inject a
	// resolver here to control RBAC outcomes without a live database. Every
	// other route keeps using the Pool-backed resolver regardless of this
	// field.
	ArtifactPermissionResolver platformauth.PermissionResolver
	// ProjectAccessQuerier overrides the Pool-backed membership query that
	// apimw.RequireProjectAccess runs for the /elitea_core project-scoped
	// routes (#302) — tests inject one here to control the membership answer
	// without a live database. With a nil Pool the middleware can only answer
	// 503, which proves nothing about cross-tenant refusal. Production leaves
	// this unset and keeps the Pool-backed query.
	ProjectAccessQuerier apimw.ProjectAccessQuerier
	// ProjectPermissionResolver overrides the legacyrbac.NewPostgresResolver
	// built from Pool for the /elitea_core per-route permission gates (#302,
	// #313) — tests inject one here to control which permissions a caller
	// resolves without a live database. With a nil Pool the resolver can only
	// answer denied, so every route would 403 and a test could not tell a
	// working gate from a broken one. Production leaves this unset and keeps
	// the Pool-backed resolver.
	ProjectPermissionResolver platformauth.PermissionResolver
	// PermissionResolver overrides legacyrbac.NewPostgresResolver(Pool) for
	// EVERY route: the gates, the sub-routers and the handlers that resolve a
	// permission themselves. It exists for the administration surface helper
	// (internal/api/adminsurface), which drives every mounted route with a
	// recording resolver. Production leaves it unset. Two tests in
	// cmd/elitea-main hold that: TestBinaryDoesNotLinkTheRecordingResolver
	// (no binary links the helper) and
	// TestNoProductionCodeOverridesThePermissionResolver (no non-test code
	// sets this field). The two narrower overrides above still win for their
	// routes.
	PermissionResolver RouterPermissionResolver
	// ArtifactHandler overrides newArtifactHandler's Pool/ObjectStore-backed
	// construction (S11) — newArtifactHandler always builds real
	// Postgres-backed repositories from Pool with no injection seam, so a
	// router-level test proving a genuine 2xx through the full auth/RBAC/
	// handler chain (as opposed to just "reached past the stub") has no
	// other way to supply a working fake Repository/ObjectStore pair.
	ArtifactHandler *v2artifacts.Handler
	AppsRepo        applications.Repository
	// ToolkitArgumentSchemas supplies GET /elitea_core/toolkits/prompt_lib/
	// {projectID} with the per-tool argument schemas from the digest-pinned SDK
	// snapshot. It is injected rather than constructed here because the snapshot
	// is owned by internal/runtimecomposition, which imports this layer.
	// Unassigned, the endpoint serves settings schemas with no argument schemas
	// and every tool form in the web client renders empty.
	ToolkitArgumentSchemas v2toolkits.ToolkitArgumentSchemaSource
	// ToolkitCatalogue supplies the same endpoint with the SETTINGS schema and
	// the METADATA of every built-in SDK toolkit type. Unassigned, the endpoint
	// serves only the eight hand-written types, and the create page's chooser
	// offers seven tiles against the reference deployment's sixty.
	ToolkitCatalogue v2toolkits.ToolkitCatalogueSource
	// ToolkitWorkerCapability decides which of those types this deployment can
	// run. Unassigned, every catalogued type is offered — the honest answer
	// when nothing has said which worker image is deployed.
	ToolkitWorkerCapability v2toolkits.ToolkitCapabilitySource
	// MemoryOnVectorStore: memory toolkits keep their data in elitea-vector
	// (the Rust indexing runtime), so their type schema carries the
	// memory_scope setting.
	MemoryOnVectorStore bool
	// ImageGenerationModel is the deployment's image model (#1969), from
	// ELITEA_IMAGE_GENERATION_MODEL, the value the worker reads too.
	ImageGenerationModel string
	// ProjectImageModels names the image model a project of its own runs the
	// image_generation tool on (issue 4233). It backs the project_id of GET
	// /elitea_core/runtime_capabilities. Nil answers with the deployment's
	// model only.
	ProjectImageModels v2toolkits.ProjectImageModelSource
	// ProjectWebSearch says whether a project can run a web search, for the
	// Web search module's switch (`web_search` of the same answer). Nil: the
	// module reads unavailable.
	ProjectWebSearch v2toolkits.ProjectWebSearchSource
	// AllowProjectOwnLLMs is the deployment's project-own-LLM policy
	// (ELITEA_ALLOW_PROJECT_OWN_LLMS), served by GET
	// /elitea_core/runtime_capabilities as allow_project_own_llms. Nil leaves
	// the field out: the deployment states no policy.
	AllowProjectOwnLLMs *bool
	// CodeSandboxLanguages are the languages the deployment's code sandbox
	// serves, from ELITEA_CODE_SANDBOX_LANGUAGES (the chart sets it from the
	// worker's sandboxRuntimes). Any entry makes the pyodide internal tool
	// available.
	CodeSandboxLanguages []string
	// WorkerImplementation is the plain "python"/"rust" worker name (#865,
	// #866) — the same value runtimecomposition.WorkerImplementationFromEnv
	// derived to build ToolkitWorkerCapability above, restated here because
	// this package cannot import runtimecomposition (see ToolkitArgumentSchemas'
	// comment). It backs GET /elitea_core/runtime_capabilities. Empty leaves
	// the endpoint reporting worker: "" rather than guessing.
	WorkerImplementation string
	// ToolkitSettingsDefinitions supplies the same endpoint with the "$defs"
	// block each type's settings properties reference. It is injected for the
	// same reason as ToolkitArgumentSchemas: the implementation joins two
	// digest-pinned snapshots owned by internal/runtimecomposition.
	// Unassigned, the endpoint serves no "$defs", and the web client's toolkit
	// credential picker and index schedule credential select stay unreachable.
	ToolkitSettingsDefinitions v2toolkits.ToolkitSettingsDefinitionSource
	// ToolkitSettingsValidator resolves a toolkit's credential references before
	// POST /elitea_core/tools/prompt_lib/{projectID} and PUT/PATCH
	// /elitea_core/tool/prompt_lib/{projectID}/{toolkitID} persist them. It is
	// injected for the same reason as the two sources above: the resolver is
	// composed in internal/runtimecomposition, which imports this layer.
	//
	// LEFT NIL, BOTH ROUTES BEHAVE EXACTLY AS THEY DID BEFORE — a toolkit can be
	// saved naming a credential that lives in another project or nowhere at all,
	// and the reference is first read at chat time, where it kills the turn. The
	// composition root supplies it only where the Configurations runtime exists
	// (ELITEA_CONFIGURATIONS_ENABLED), so a default Helm install still takes the
	// nil path; see cmd/elitea-main/main.go.
	ToolkitSettingsValidator v2toolkits.ToolkitSettingsValidator
	// DelegatedAuthToolkitSettings resolves one actor-visible toolkit through
	// the same claim-mode configuration and vault graph as worker execution.
	// Nil keeps caller-supplied and DCR OAuth clients available, but stored
	// credential fallback fails closed instead of reading raw tenant JSON.
	DelegatedAuthToolkitSettings v2core.DelegatedAuthToolkitSettingsResolver
	// ToolkitRegistry enumerates built-in toolkit types and their tools for
	// `GET /console/plugin_config_suggestions/console/{key}`, which is what
	// populates the guardrail fields' pickers on the admin Configuration page.
	// It is the same digest-pinned snapshot as ToolkitArgumentSchemas, declared
	// separately because it answers a different question and because a handler
	// should not be handed a schema source in order to ask for a name list.
	// Unassigned, the two toolkit suggestion sources answer 501 with a reason
	// rather than an empty list.
	ToolkitRegistry admin.ToolkitRegistrySource
	SkillsRepo      v2skills.Repository
	FoldersRepo     v2folders.Repository
	// EntityFoldersRepo backs the shared project folders of the Agents,
	// Pipelines, Skills, Toolkits and MCPs lists (issue 2048).
	EntityFoldersRepo v2entityfolders.Repository
	// ConversationSkillsRepo backs the skills pinned to a conversation (ADR-0050
	// amendment 1, skills epic 2169 story S3). SkillTrustRepo backs a project's
	// trust in the text of skills written in other projects (ADR-0051
	// amendment 1, A1.6).
	ConversationSkillsRepo v2conversationskills.Repository
	// DiscoveryClearancesRepo backs the list of what a person allowed in one chat
	// for the tools that the model found itself (ADR-0080). Nil leaves the two
	// routes out.
	DiscoveryClearancesRepo v2discoveryclearances.Repository
	SkillTrustRepo          v2skilltrust.Repository
	// DelegationGrants backs the delegation grants of a project's composition
	// edges (ADR-0044 amendment 1, delegation epic 2156 story S2b).
	DelegationGrants v2delegationgrants.Service
	// DelegationGoverned reports whether the governed profile is on (the
	// credential governance admission): a grant proposed while it is on is
	// governed and approved through its change request. Nil means never.
	DelegationGoverned func(context.Context) bool
	// DelegationMigrationEnabled starts the one-time migration of the
	// existing compositions to pending delegation grants in the background
	// (epic 2156 story S6). The production composition sets it; a test
	// router with no real database leaves it off.
	DelegationMigrationEnabled bool
	// MemoriesRepo backs persistent, cross-conversation personal memory
	// (#870) — Settings > Memory's CRUD. Its recall INTO a chat turn is a
	// separate dependency, wired straight into
	// agentexecutionapp.CurrentApplicationStartService.WithMemories at
	// composition (internal/runtimecomposition/composition.go), not through
	// this HTTP router config.
	MemoriesRepo  v2memories.Repository
	TagsRepo      v2tags.Repository
	AnalyticsRepo v2analytics.Repository
	ConvsRepo     v2convs.Repository
	// SharedChatStore and SharedChatTranscript back "share a conversation by
	// link" (internal/api/v2/sharedchat). Two fields for one feature because
	// they have different tenancies — one central link table, one per-project
	// transcript read — and because the anonymous routes must be registrable
	// with the transcript reader absent, so a deployment that has not wired it
	// refuses rather than serving a half-built view.
	SharedChatStore      sharedchat.Store
	SharedChatTranscript sharedchat.TranscriptStore
	WebhookRepo          webhook.Repository
	// EventSource is the project SSE stream's transport — the live-update
	// NATS bus (internal/infra/natsbus). nil means the deployment has no
	// live-update plane and /events/prompt_lib/{projectID} is not registered.
	EventSource v2events.EventSource
	// CredentialChanges announces a committed change of a provider
	// credential row or a project vault to the LLM gateway's credential
	// cache (issue #3515). nil (no live-update plane) announces nothing, and
	// the gateway's cache TTL applies.
	CredentialChanges credentialchange.Notifier
	// ConversationActivity publishes the conversation activity frames
	// (client contract 1.12) on the live-update plane: here, the read frame
	// markConversationRead sends to the reader's other devices. nil (no
	// live-update plane) sends none.
	ConversationActivity *conversationactivity.Notifier
	// CanvasPresence is canvas presence's cross-replica wiring (roster store
	// plus the bus the roster is published on). The zero value serves the
	// route on the in-process roster; it is not a registration gate.
	CanvasPresence v2canvaspresence.Backend
	// DomainEvents is #876's second half: the ONE domain-events Publisher
	// every producer below (conversation create, artifact upload, agent
	// publish/unpublish, moderation decision, pipeline run admission) emits
	// through, which fans out — via the webhook Dispatcher composed as its
	// Sink in cmd/elitea-main/main.go — to every registered webhook
	// subscribed to that event. Its Bus is always events.NoopBus: domain
	// events never reach the project SSE stream (newDomainEventsPublisher).
	//
	// main.go builds this UNCONDITIONALLY, never leaving it nil: even with
	// no webhook repository it is a Publisher over
	// events.NoopBus with zero sinks, so every `.WithEvents(cfg.DomainEvents)`
	// call below can pass it straight through with no nil check — passing a
	// nil *events.Publisher through an interface-typed Option parameter
	// would box a typed nil into a non-nil interface (the #86 trap this
	// service's own NewPlatformHandler documents), which is what "never
	// leave it nil" avoids needing a second guard against.
	DomainEvents *events.Publisher
	// WebhookDeliveries and WebhookDispatcher back the two new delivery-log
	// routes (GET .../deliveries, POST .../deliveries/{id}/redeliver). Both
	// nil-gated the same way WebhookRepo already is: absent, the two routes
	// simply are not composed via webhook.WithDispatcher and the handler's
	// own nil check answers 404 instead of dispatching.
	WebhookDeliveries webhook.DeliveryRepository
	WebhookDispatcher *webhook.Dispatcher
	// WebhookDestinationGuard is the SSRF check (internal/api/webhook/ssrf.go)
	// every Create and Update runs against `url`. main.go builds it
	// unconditionally (parsed from ELITEA_WEBHOOK_EGRESS_ALLOWLIST, empty is
	// a valid "refuse all private destinations" allowlist), so this is nil
	// only in a test composing RouterConfig by hand — and Handler answers
	// 400 on both routes when it is nil, never a pass-through. See
	// webhook.Handler's destinationGuard field for why that direction is
	// fail-closed unlike WebhookDispatcher's own nil-gated degrade above.
	WebhookDestinationGuard *webhook.DestinationGuard
	// HTTPActionRules and HTTPActionGuard back /httpactions/prompt_lib/{projectID}
	// (internal/api/v2/httpactions). The routes are always mounted and gated:
	// a nil repository answers 503, and a nil guard refuses every write, since
	// an origin the guard has not checked must never be stored. main.go builds
	// the guard from ELITEA_HTTP_ACTION_EGRESS_ALLOWLIST.
	HTTPActionRules v2httpactions.Repository
	HTTPActionGuard *egress.Guard
	// DBActionRules and DBActionGuard back /dbactions/prompt_lib/{projectID}
	// (internal/api/v2/dbactions). Mounted unconditionally and gated: a nil
	// repository answers 503, and a nil guard refuses every write. main.go
	// builds the guard from ELITEA_DB_EGRESS_ALLOWLIST.
	DBActionRules v2dbactions.Repository
	DBActionGuard *egress.Guard
	// MCPAuthorizationEgressGuard is the SSRF guard of the MCP OAuth and DCR
	// proxies (eliteacore/mcp_oauth_egress.go). main.go builds it from
	// ELITEA_MCP_OAUTH_EGRESS_ALLOWLIST. Nil does NOT disable the guard: the
	// router then builds one with an empty allowlist, which refuses every
	// private, loopback and link-local destination. A viewer may call these
	// proxies (#6885), so they are never composed unguarded.
	MCPAuthorizationEgressGuard *webhook.DestinationGuard
	// EvalDimensionsRepo backs the Agent Evaluation DIMENSION LIBRARY — the
	// first and, for now, only slice of that feature. Unassigned, the four
	// routes are not registered at all, which answers 404: a stubbed 200 with
	// an empty list would be indistinguishable, in the browser, from a working
	// library that happens to be empty.
	EvalDimensionsRepo v2evaluation.Repository
	// EvalDatasetsRepo and EvalRunsRepo back Agent Evaluation SLICE 2 — the
	// dataset, the run and the read-only scorecard. Unassigned, the thirteen
	// routes below are not registered at all, for the reason the dimension
	// four give: a stubbed 200 with an empty list is indistinguishable, in the
	// browser, from a working feature with no data.
	EvalDatasetsRepo v2evaluation.DatasetRepository
	EvalRunsRepo     v2evaluation.RunRepository
	// EvalOrchestrator executes runs. It may be nil while the repositories are
	// not: a deployment with no LLM plane still stores and lists runs, and a
	// `created` row that nothing executes is visibly stuck rather than
	// invisibly absent. The run START route reports the row it wrote either
	// way, so a queued run is never claimed to be running.
	EvalOrchestrator v2evaluation.Enqueuer
	// EvalSuitesRepo holds the evaluation suites (run settings and limits,
	// issue 2013). Unassigned, the suite routes are not registered and a run
	// start cannot name a suite.
	EvalSuitesRepo v2evaluation.SuiteRepository
	// EvalHumanScoresRepo stores the human scores of runs (issue 2008). It is
	// the run repository's own implementation in production. Unassigned, the
	// two human score routes are not registered.
	EvalHumanScoresRepo v2evaluation.HumanScoreRepository
	// ReleaseGate is the evaluation release gate (ADR-0040 decision 4). Nil
	// leaves its four routes registered, answering 503.
	ReleaseGate *releasegate.Gate
	// SuspensionChanged is the kill switch gate's invalidation
	// (safety.Gate.Notify). Agent lifecycle governance calls it after a
	// recertification resumed a certification suspension. Nil: the
	// gate's snapshot age applies.
	SuspensionChanged func(id objectids.ObjectID)
	// SuspensionState is the kill switch's state, for the capability answer
	// of Auto-discovery: a stopped agent is not something to find. Nil knows
	// no stop.
	SuspensionState dbrepos.SuspensionChecker
	// DiscoveryToolkits says which toolkits a chat may find, for the same
	// answer. Nil: none.
	DiscoveryToolkits *chatdiscoveryapp.ToolkitRules
	// CatalogueGoverned is the process's credential governance profile
	// (ADR-0039): when governed, the connector catalogue (ADR-0044 decision
	// 1, #1501) is approved_only whatever the platform section says.
	CatalogueGoverned bool
	// CredentialReview and PermissionTrimming serve the credential
	// inventory and the permission trimming report (ADR-0044 decision 5,
	// #1501). Nil leaves their six routes registered, answering 503.
	CredentialReview   *dbrepos.CredentialReview
	PermissionTrimming *dbrepos.PermissionTrimming
	// OnProjectProvisioner, when set, is called once with the one shared project
	// provisioner, after it is built. The process uses it to start the
	// project-deletion reconciler (#1211) over the same provisioner the routes
	// delete with, instead of building a second one (see newProjectProvisioner). It is
	// not called when the composition has no pool and so no provisioner.
	OnProjectProvisioner func(*projectprovisioning.Provisioner)
	// OnProjectBackups, when set, is called once with the runner of project
	// backups and restores (issue 3920), after it is built. The process starts
	// it only when background work may start. It is not called without a pool
	// and an object store.
	OnProjectBackups func(*projectbackup.Runner)
	// ProjectCleanupContext is the context whose end means the process is
	// shutting down. A project delete's cleanup continues in the background after
	// the request has answered, and stops with this context, releasing its
	// journal lease without counting an attempt. Nil: never cancelled.
	ProjectCleanupContext context.Context
	// ApplicationData are the application engines (DeepWiki, Inventory) whose
	// platform gRPC service this process calls to delete a project's data when
	// the project is deprovisioned (one cleanup-journal step each) and a
	// toolkit's data when the toolkit is deleted (#1243, #1244). Composed from
	// ELITEA_<APP>_PLATFORM_GRPC_TARGET beside each facade; an application that
	// is not listed keeps its data, and the composition root logs which are
	// wired. See application_data.go.
	ApplicationData []ApplicationDataClient
	// ProjectVectorData deletes a project's vectors in elitea-vector when the
	// project is deprovisioned (ADR-0031 decision 4: DropProject, every
	// source): one cleanup-journal step, `vector_data`. Composed from
	// ELITEA_VECTOR_GRPC_TARGET (infra/vectorclient); unassigned, a deleted
	// project's vectors stay in Qdrant, and the composition root logs that
	// under the Rust indexing runtime. Separate from ApplicationData because
	// a TOOLKIT's vectors do not go through the toolkit journal: the row-first
	// toolkit delete tombstones the toolkit's index_registry rows in its own
	// transaction and the registry's tombstone sweeper deletes each index's
	// namespace (v2/toolkits/toolkit_data.go), so elitea-vector needs no
	// per-toolkit remover here.
	ProjectVectorData projectprovisioning.ApplicationDataRemover
	// WorkspaceStore purges a deleted project's workspace segments from the
	// store the workspace writer uses, default or dedicated (#3853): the
	// `workspace_store` cleanup-journal step. Unassigned, a delete leaves that
	// step pending for a project that holds segment objects.
	WorkspaceStore projectprovisioning.WorkspaceStorePurger
	// RunStepsExportSinks and RunStepsExportGrace are the run_steps export the
	// step retention pass reads (auditexport.Config.RunStepsSinks and
	// ExpiryGrace). The delete of a project keeps the content of a run that an
	// enabled sink has not received, the way the retention pass does.
	RunStepsExportSinks []string
	RunStepsExportGrace time.Duration
	// MemoryData pays a memory toolkit's cleanup (the toolkit's namespace in
	// elitea-vector) and a user's personal-memory cleanup; MemoryDataRecorded
	// says whether a toolkit delete decided here owes the vector store a
	// call (the deployment keeps memories there: the Rust indexing runtime).
	// Both zero leave memories alone.
	MemoryData         MemoryData
	MemoryDataRecorded bool
	// ProjectVectorDataRecorded says whether a delete decided on this replica
	// RECORDS the vector step on the journal row: true under the Rust indexing
	// runtime, whose toolkit indexes live in elitea-vector, WITH OR WITHOUT a
	// client (without one the step is recorded and left pending for a replica
	// that has it). False (the Python runtime) with ProjectVectorData set makes
	// the client drain-only: it runs the step rows other replicas recorded and
	// records none itself.
	ProjectVectorDataRecorded bool
	// ProjectVectorCleanupAbandoned is the operator's
	// ELITEA_VECTOR_CLEANUP_ABANDON=true: the deployment abandoned the vector
	// store, so a pending vector step is closed with
	// projectprovisioning.NoteVectorCleanupAbandoned instead of waiting for a
	// client that never comes. No replica closes one on its own configuration
	// (application_data.go). Ignored when ProjectVectorData is set; the
	// composition root refuses that pair at boot.
	ProjectVectorCleanupAbandoned bool
	// LegacyVectorDatabases drops a deleted project's legacy PgVector database
	// and role (projectprovisioning/legacy_vector_database.go), composed from
	// ELITEA_LEGACY_PGVECTOR_ADMIN_URL; LegacyVectorDatabasesRetired is
	// ELITEA_LEGACY_PGVECTOR_RETIRED=true. With neither, a delete whose
	// project shows a legacy database keeps its journal row open.
	LegacyVectorDatabases        projectprovisioning.LegacyVectorDatabases
	LegacyVectorDatabasesRetired bool
	// OnToolkitCleanupJournal, when set, is called once with the toolkit
	// cleanup journal the toolkit handler enqueues into (#1244), after it is
	// built. The process uses it to start the toolkit-deletion reconciler over
	// the same journal, as OnProjectProvisioner does for projects. It is not
	// called when the composition has no pool and so no journal.
	OnToolkitCleanupJournal func(*toolkitcleanup.Journal)
	// ProjectDeleteBudget is how long DELETE of a project waits for the slow
	// cleanup before it answers 202 (zero: v2projects.DefaultDeleteBudget).
	ProjectDeleteBudget time.Duration
	// PlatformModelDefaults is the platform default model service (#6826). It
	// backs /api/v2/console/gateway/default_model, the default_usage count a
	// platform-model delete reads, the release of stored defaults after a
	// model delete, and the seed that gives a new project the platform
	// default. It is built from the Configurations runtime in main.go.
	// Unassigned, the admin routes answer 503 and nothing is seeded; every
	// project still reads the platform default through the catalogue.
	PlatformModelDefaults PlatformModelDefaults
	// AgentImportModels is the model catalogue an agent or team import pins
	// each imported agent's model against (issue 3143): the model the file
	// names when this install holds it, else the project's default, and the
	// answer says which. Unassigned, an import stores the file's model
	// settings as they came. Built from the Configurations runtime in main.go.
	AgentImportModels v2core.ImportModelCatalog
	AdminUI           *adminui.Config
	// ObjectStore is the new S3/Azure/GCS-compatible backend (see
	// docs/plans/storage-migration-plan.md). S8 reads it for the bucket-plane
	// DELETE cascade, but only inside newProductionRouter — it is
	// not on any production request path until S11 mounts the new artifact
	// routes there.
	ObjectStore storage.ObjectStore
	// ArtifactImageHosts are the object store's public hosts
	// (storage.PublicImageHosts), which the platform settings route adds to
	// the markdown image host list in allowlist mode (ADR-0058 E3.13).
	ArtifactImageHosts []string
	BudgetAlertStore   *gateway.BudgetAlertStore
	// GatewayStatus reads elitea-llm-gateway's `GET /governance/status` for the
	// admin LLM Proxy section — the only surface that can tell an operator that
	// a saved governance row was REJECTED, is INERT, or that the enforced
	// snapshot is STALE.
	//
	// Typed as the interface so tests substitute a fake. Leave it nil on a
	// deployment with no gateway address: the handler reports "not configured"
	// as a state, and assigning a nil *gateway.GatewayStatusClient into it
	// instead would produce a non-nil interface holding a nil pointer, which
	// defeats that check and calls a method on a nil receiver (#86).
	GatewayStatus gateway.StatusReader
	SessionSecret string
	// SessionSecretPrevious verify (never sign) a session cookie and a shared
	// chat unlock grant signed before the sso_session key rotated.
	SessionSecretPrevious []string
	// PublishValidationKeys keys the skill pre-publish validation token (the
	// key registry's publish_validation purpose). Nil gives a per-process key.
	PublishValidationKeys         *keys.Purpose
	RuntimeRoutes                 RuntimeRoutes
	ProductionAuth                *ProductionAuthRoutes
	ProductionRuntime             *ProductionRuntimeRoutes
	CurrentProjectInfo            *v2projectinfo.CurrentProjectInfoRoute
	CurrentIndexTypes             *v2indextypes.CurrentIndexTypesRoute
	AttachmentExtensions          []string                           // discovery's accepted_extensions (client contract 1.1); empty = the web default list
	AttachmentExtractionWarmer    v2convs.AttachmentExtractionWarmer // upload-time extraction warm-up (issue 1062); nil = the first turn extracts
	CurrentApplicationSkills      *v2applicationskills.CurrentApplicationSkillsRoute
	CurrentPromptContextReads     *v2promptcontextreads.CurrentRoutes
	CurrentProjectList            *v2projects.CurrentProjectListRoute
	CurrentSocialAuthors          *v2social.CurrentAuthorsRoute
	CurrentSocialAvatar           *v2social.CurrentAvatarRoute
	CurrentConfigurationAvailable http.Handler
	CurrentConfigurationRead      http.Handler
	CurrentConfigurationTypes     http.Handler
	InternalConfigurationTools    *v2configs.CurrentConfigurationToolHandler
	CurrentConfigurationMutation  http.Handler
	CurrentIndexStart             http.Handler
	// DeepWiki is the facade in front of the DeepWiki provider service
	// (ADR-0022 P2). Nil whenever ELITEA_DEEPWIKI_ENABLED is off, which is
	// every deployment that does not run the provider — the paths are then not
	// registered at all rather than registered and refusing.
	DeepWiki *v2deepwiki.Route

	// Inventory is the facade in front of the Inventory provider service —
	// the second provider, mounted through the same shared packages.
	Inventory                       *v2inventory.Route
	CurrentAgentStart               http.Handler
	CurrentOrchestratorCapabilities http.Handler
	// SupportAssistantStart is the agent-execution use case the support
	// assistant's predict route delegates to — the SAME use case
	// CurrentAgentStart's route drives, not a second one. Left nil, the predict
	// route answers 503 and the rest of the support surface still works
	// (history stays readable), which is the honest degrade for a deployment
	// that runs no agent execution.
	SupportAssistantStart v2support.StartUseCase
	// ConsoleAssistantCancel is the chat's stop use case; the console assistant's
	// start route stops a run whose turn could not be bound with it. Nil leaves
	// such a run to end on its own (it has no grant).
	ConsoleAssistantCancel adminassistant.CancelUseCase
	// ConsoleAssistantModels is the model catalogue the console assistant checks
	// its model against before a turn; without it no turn starts.
	ConsoleAssistantModels adminassistant.ModelCatalog
	// MCPAgentStart is the agent-execution use case the MCP server's
	// `tools/call` drives — again the SAME use case CurrentAgentStart's route
	// and the support assistant drive, for the same reason. Left nil (which is
	// what `runtime.enabled` off produces), `tools/call` answers the unchanged
	// v2mcp.ToolExecutionUnavailableReason and `tools/list` is unaffected.
	MCPAgentStart v2mcp.AgentStartUseCase
	// MCPToolkitExecute is the durable direct read-tool seam. Nil keeps toolkit
	// discovery available and makes calls fail closed with an honest MCP result.
	MCPToolkitExecute v2mcp.ToolkitExecuteReadUseCase
	// MCPToolkitRun is the toolkit half of `tools/call` (#616). Nil keeps the
	// refusal ToolkitExecutionUnavailableReason, which is the honest answer on
	// a deployment with no worker.
	MCPToolkitRun v2mcp.ToolkitRunUseCase
	// ToolkitToolRun runs one toolkit tool synchronously (#340). Nil keeps the
	// `503 indexer service not available` both test routes have always given.
	ToolkitToolRun   toolkitrun.UseCase
	ToolkitDiscovery discovery.UseCase
	// PipelineTriggers serves the two UNATTENDED ways to start a pipeline —
	// the inbound signed trigger (issue 192) and the cron schedule (issue 193).
	//
	// It is built at the composition root rather than here, because the SAME
	// handler is also registered as the platform scheduler's
	// `pipeline.schedule.scan.v1` job. Two handlers over one table would be two
	// chances for the HTTP half and the tick to disagree on a dependency — a
	// tick wired without the permission resolver would refuse every scheduled
	// run while the settings tab kept working, and nothing would report it.
	//
	// Left nil, none of the seven routes is registered at all. That is
	// deliberate and is not a silent 200: an unregistered route answers the
	// group's own 404, while a registered route with no runtime behind it is
	// the "answers 200, nothing is wired" defect this repository keeps
	// rediscovering.
	PipelineTriggers    *v2pipelinetriggers.Handler
	CurrentNodeRecovery http.Handler
	// CurrentExecutionInterrupts serves the per-interrupt HITL list/decision
	// API. It is composed whenever the agent runtime is (no separate flag).
	CurrentExecutionInterrupts http.Handler
	// CurrentExternalWaits serves the waiting card's list, Check now and
	// Continue now (ADR-0045 Amendment 1, A1.8). Nil where waits are not
	// composed, so the routes are absent.
	CurrentExternalWaits http.Handler
	CurrentAgentCancel   http.Handler
	// CurrentAgentSteering serves the steering queue of a running chat turn
	// (client contract 1.27). Composed beside CurrentAgentCancel.
	CurrentAgentSteering http.Handler
	// CurrentLocalTurns serves startLocalTurn and commitLocalTurn, the
	// desktop local turn operations (ADR-0029 decision 5c, client contract
	// 1.5). Composed in cmd/elitea-main wherever a database is configured;
	// it needs no runtime, because no worker runs a local turn.
	CurrentLocalTurns http.Handler
	// CurrentWorkspaceHandoff serves the desktop ⇄ cloud handoff and the
	// workspace store's desktop routes (ADR-0034 decision 14, client contract
	// 1.8). Composed in cmd/elitea-main wherever a database and an object
	// store are configured; nil registers none of its routes.
	CurrentWorkspaceHandoff http.Handler
	// CloudExecutorStorageEncryption is the handoff's startup answer for
	// storage encryption at rest ("confirmed", "attested", "refused"), shown
	// on the admin cloud_executor section. Empty when not composed.
	CloudExecutorStorageEncryption string
	// CurrentResolvedVersion serves resolveApplicationVersion (ADR-0029
	// decision 5a, client contract 1.6). Composed in cmd/elitea-main wherever
	// a database is configured; it answers 501 where no agent plane is.
	CurrentResolvedVersion http.Handler
	// CurrentRemoteToolkit serves executeRemoteToolkitTool (ADR-0029
	// decision 5b, client contract 1.6) over the toolkit.call_tool.v1 use
	// case. Composed wherever a database is configured; 501 where no toolkit
	// worker is.
	CurrentRemoteToolkit http.Handler
	// CurrentChildTurns serves startLocalChildTurn and readLocalChildTurn
	// (issue 1239): a desktop local turn's nested agent run as a cloud
	// child. Composed wherever a database is configured; 501 where no agent
	// plane is.
	CurrentChildTurns http.Handler
	// PlatformMCPTools is the bridge CurrentRemoteToolkit runs a platform MCP
	// server's tool through (issue 1231); the router binds it to the MCP
	// server it builds (mountMCPServerRoutes). Nil when not composed.
	PlatformMCPTools *desktopopsapi.PlatformToolBridge
	// GovernedProviderToolkits receives the toolkit row and type catalogue
	// reads the provider bridge makes for a governed run (#4015, ADR-0039
	// A1.6), behind the run token's AudienceProviderTools. It is handed to
	// the bridge alone and never mounted here. Nil composes none, and the
	// bridge then refuses governed calls.
	GovernedProviderToolkits *GovernedProviderToolkits
	// CurrentApplicationTask serves the legacy application_task path (issue
	// 254 P2): GET polls the run bound to a response message, DELETE stops
	// it through the SAME use case CurrentAgentCancel runs.
	CurrentApplicationTask http.Handler
	CurrentIndexCancel     http.Handler
	CurrentIndexMeta       http.Handler
	CurrentIndexMetaDelete http.Handler
	// CurrentIndexConfiguration is the SAVE half of the index editor's
	// "Save" / "Save & Reindex" split: it persists one index's configuration
	// without starting a run.
	CurrentIndexConfiguration  http.Handler
	CurrentIndexScheduleUpdate http.Handler
	CurrentIndexScheduleDelete http.Handler
	CurrentNotifications       http.Handler
	// CurrentNotificationStore is the same actor-scoped store behind
	// CurrentNotifications. Internal MCP receives this exact instance so its
	// three notification operations cannot drift from the REST/UI projection.
	CurrentNotificationStore  notificationapp.Store
	CurrentNotificationEvents http.Handler
	// BrowserSessionView is the cloud browser view WebSocket (ADR-0049
	// decision 6, #1597), already wrapped in the group's authentication.
	BrowserSessionView http.Handler
	// CurrentNotificationPush serves web push: push_config and the caller's
	// push_subscriptions (ADR-0045 decision 6).
	CurrentNotificationPush http.Handler
	CurrentModelCatalog     http.Handler
	CurrentModelDefault     http.Handler
	LLMProxy                http.Handler
	LLMProjectResolver      apimw.PersonalProjectResolver
	// GatewayProxy is the /llm surface over elitea-llm-gateway (llmproxy.Proxy,
	// gRPC over mutual TLS; BF0.9c, #1359). When non-nil, it is mounted at /llm with Auth+Project middleware
	// in the production router.
	GatewayProxy           http.Handler
	GatewayProjectResolver apimw.PersonalProjectResolver
	// RunTokens authenticates a governed run's run token (#1461) on /llm
	// (audience runtoken.AudienceModelGateway) and on the five artifact
	// routes the worker's ArtifactObjectService calls reach, in the token's
	// own project (runtoken.AudienceArtifacts). Every other route refuses
	// that token with 403 whether or not this is set; nil leaves those
	// groups refusing it too, which is the state of a deployment that issues
	// none.
	RunTokens apimw.RunTokenValidator
	// MCPInternalOBO verifies eio1. internal OBO run tokens exclusively on the
	// internal MCP route group (/app/{projectID}/mcp*).
	MCPInternalOBO apimw.InternalOBOValidator
	// ConfigConnectionChecker performs the real, minimal provider round trip
	// backing /configurations/check_connection(s) (#319). nil leaves those
	// routes reporting an honest "not available" failure rather than the
	// previous unconditional-success stub.
	ConfigConnectionChecker v2configs.ConnectionChecker
	// ConfigProviderAdmission decides configuration.status_ok for a row the
	// compatibility write routes store (#457). nil leaves every written row at
	// the column default, false, which the LLM gateway refuses.
	ConfigProviderAdmission v2configs.ProviderAdmission
	// ConfigStoredResolver resolves a STORED row's references and hidden
	// secrets, so /check_stored_connection(s) can test a saved credential
	// without the client resending its api_key. nil leaves those two routes
	// reporting an honest "not available" failure; it never checks the stored
	// {{secret.NAME}} reference as though it were the key.
	ConfigStoredResolver v2configs.StoredConfigurationResolver
	// PredictCompleter performs the blocking LLM turn behind
	// POST /elitea_core/predict_llm/prompt_lib/{projectID} (#194).
	//
	// It does NOT gate the route: the route is registered unconditionally and
	// a nil completer answers 503 naming LLM_GATEWAY_URL. That is the whole
	// lesson of #126 — a capability gated on a dependency the composition root
	// never assigns is a 404 nobody can tell from a typo.
	PredictCompleter v2predict.Completer
	// ImageGateway generates avatar stills and loops (ADR-0050 decision 6,
	// issue 1619) through /llm/v1/images/generations and /images/edits. The
	// routes are registered unconditionally; nil answers 503 naming
	// LLM_GATEWAY_URL, for the reason PredictCompleter states.
	ImageGateway llmproxy.Gateway
	// ConsoleRoles reads the administration roles the console capability
	// document names (ADR-0059 R3.1a). Nil reads them from Pool; a test
	// router with an unconnected pool sets a reader of its own.
	ConsoleRoles v2adminconsole.RoleReader
	// PostureInitialGlobalAdmins is the identity.initial_global_admins list
	// main applies at first sign-in (the document's, or the environment's on
	// a single-sign-on-only deployment). The access posture warns while it
	// is configured and a global administrator exists (ADR-0059 R2.14a).
	PostureInitialGlobalAdmins []string
	// PostureBreakGlass is the start-time configuration the break-glass
	// posture checks read (ADR-0059 R2.14b): the sign-in planes, the trusted
	// proxy list, the sealed network range and the notice webhook. The
	// router adds the readers of the break_glass section and the Mailer.
	PostureBreakGlass adminaccess.BreakGlassPostureSources
	// PosturePlaintextCredentials counts the AI provider credential rows that
	// hold a secret in plain text, per project (issue 3719). Nil leaves the
	// posture check saying it did not look.
	PosturePlaintextCredentials func(context.Context) ([]adminaccess.PlaintextCredentialCount, error)
	// ObjectEncryptionOn says whether ELITEA_OBJECT_ENCRYPTION is on, for the
	// access posture (ADR-0063). Nil: the posture does not say.
	ObjectEncryptionOn func() bool
	// SealedCredentials reads the sealed credential list of the console
	// (ADR-0059 R2.17). Nil reads it from Pool; a test router with an
	// unconnected pool sets a lister of its own.
	SealedCredentials v2adminconsole.SealedCredentialLister
	// ElevationRequests runs the elevation request routes (ADR-0059 R2.2b).
	// Nil writes to the ledger in Pool; a test router with an unconnected
	// pool sets a store of its own.
	ElevationRequests v2adminconsole.ElevationStore
	// ElevationReviews runs the review routes (ADR-0059 R2.9a). Nil reads
	// and writes Pool.
	ElevationReviews v2adminconsole.ReviewStore
	// BreakGlassSettings reads the break_glass section for the elevation
	// request routes. Nil reads it from Pool.
	BreakGlassSettings v2adminconsole.BreakGlassSettingsReader
	// ElevationStart are the controls of the routes that start an elevation
	// (ADR-0059 R2.2c, R2.7b; elevation_start_controls.go). A route that
	// starts one is mounted only when none is missing.
	ElevationStart ElevationStartControls
	// SealedSignIn composes the sealed break-glass sign-in page (ADR-0059
	// R2.7b, sealed_signin.go); nil mounts no page. It is mounted only when
	// ElevationStart is complete.
	SealedSignIn *SealedSignInComposition
	// ConsoleElevations reads the caller's active elevation for the
	// capability document. Nil reads the elevation ledger in Pool (story
	// R3.10a, issue 2541); with no Pool either, it answers none.
	ConsoleElevations v2adminconsole.ElevationReader
	// ElevationStarts runs the start and the end of an elevation (R2.2c).
	// Nil writes to the ledger in Pool with ElevationStart's writers.
	ElevationStarts v2adminconsole.ElevationStartStore
	// AgentIdentityAdmin serves the agent identity binding and mandate admin
	// API (ADR-0039, issue 1112). The composition root sets it only with
	// the credential governance flag on; nil mounts none of
	// its routes, so they answer like any unknown path.
	AgentIdentityAdmin *v2agentidentity.Handler
	// CredentialGovernanceAdmin serves the runtime mode of credential
	// governance (ADR-0039 Amendment 2). Set only with the flag on; nil mounts
	// none of its routes, so they answer like any unknown path.
	CredentialGovernanceAdmin *v2credentialgovernance.Handler
	// CredentialGrantsAdmin serves the credential use grant admin API
	// (ADR-0039, issue 1116). The composition root sets it only with the
	// credential governance flag on; nil mounts none of its routes, so they
	// answer like any unknown path.
	CredentialGrantsAdmin *v2credentialgrants.Handler
	// AgentMonitoring serves project monitoring of agents (ADR-0040 Amendment
	// 1): the watch list and the project's consent. Nil leaves the routes
	// unmounted (404). The handler holds no chat reader.
	AgentMonitoring *v2agentmonitoring.Handler
	// ProjectBackups, when set, serves the routes of project backup and restore
	// (issue 3920) in place of the handler that the router composes from the pool
	// and the object store. A test that only walks the route table sets it.
	ProjectBackups *v2projectbackups.Handler
	// ExternalAgentIdentityAdmin serves the external agent identity admin
	// API (ADR-0039, issue 1151). Set, like AgentIdentityAdmin, only with the
	// credential governance flag on; nil mounts none of its routes.
	ExternalAgentIdentityAdmin *v2agentidentity.ExternalHandler
	// ExecutionSuspensions serves the kill switch (ADR-0041 decision 1,
	// issue 1493): the admin console's suspend/resume of every scope and the
	// project admin's suspend/resume of one agent or the project. The
	// composition root builds it over the same gate the runtime admission
	// checks. The routes are always mounted; nil answers 503 on each.
	ExecutionSuspensions *v2safety.Handler
	// AuditChain serves the audit export chain state and the re-anchor
	// (ADR-0058 E4.15a, issue 2571). The routes are always mounted; nil
	// answers 503 on each.
	AuditChain *v2auditchain.Handler
	// AuditExportSinks serves the administrator export sink routes
	// (ADR-0058 E4.3b, issue 2662). The routes are always mounted; nil
	// answers 503 sink_store_unavailable on each.
	AuditExportSinks admin.AuditExportSinks
	// ProjectAuditExportSinks serves a project's own export sinks (ADR-0058
	// E4.13a, issue 2400). The routes are always mounted; nil answers 503
	// sink_store_unavailable on each.
	ProjectAuditExportSinks v2projectauditexport.Sinks
	// SecuritySignalStore is the store behind the security signal read API
	// (ADR-0058 E5.2a, issue 2404). nil reads the ledger through Pool (the
	// production composition); tests set a fake. With neither, the routes
	// answer 503.
	SecuritySignalStore v2security.Store
	// SecuritySignalFeed is the live-update bus the security signal live
	// feed reads (ADR-0058 E5.12, issue 2414): the subject
	// elitea.events.security.signals. Nil (the live-update plane is off)
	// answers 503 on the stream route; the list still reads.
	SecuritySignalFeed v2security.FeedSource
	// SecuritySignalFeedHealth tells the stream route whether this replica's
	// feed failed to publish recently (issue 3760); nil reports healthy.
	SecuritySignalFeedHealth *securitysignal.FeedHealth
	// SecuritySignalNotifier is the notification delivery engine of the
	// security signal routes (ADR-0058 E5.6b, issue 2671), for the
	// operator's run-now. nil answers 503 there.
	SecuritySignalNotifier v2security.NotificationRunner
	// SecuritySignalPosture reads the security signal posture (ADR-0058
	// E5.18, issue 2678). Nil answers 503.
	SecuritySignalPosture v2security.PostureReader
	// SecuritySignalRules is the service of the security signal rules API
	// (ADR-0058 E5.13a): the evaluator's rules and their overrides. Nil
	// answers 503.
	SecuritySignalRules v2security.RuleService
	// SecuritySignalResponses is the response engine of the security
	// signal rules (ADR-0058 E5.14a #2416, E5.14b #2676): the manual
	// throttle_user action and the responses' list and early end. Nil
	// answers 503 there.
	SecuritySignalResponses *signalresponse.Engine
	// SuspensionService is the kill switch service behind it. The Marketplace
	// yank uses it to suspend the agents that hold a yanked version when a
	// platform administrator asks (ADR-0051 decision 4). nil leaves the yank
	// without suspension.
	SuspensionService *safetyapp.Service
	// MandateAttachments serves the routes that attach a mandate to a
	// pipeline schedule, pipeline trigger or index schedule (ADR-0039, issue
	// 1122). Set only with the credential governance flag on; nil mounts
	// none of its routes.
	MandateAttachments *v2mandateattachments.Handler
	// AgentHeartbeatMandates checks the mandate an owner attaches to an
	// agent's heartbeat (ADR-0050 decision 2). Nil with credential
	// governance off: then a mandate attach is refused.
	AgentHeartbeatMandates *runmandate.Service
	// CredentialReferencesAdmin serves the credential reference lifecycle,
	// toolkit attachment and agent toolkit binding routes (ADR-0039, issue
	// 1124). Set only with the credential governance flag on; nil mounts
	// none of its routes.
	CredentialReferencesAdmin *v2credentialreferences.Handler
	// RetentionAdmin serves the admin Data retention and Legal holds routes
	// (ADR-0042 decision 4, issue 1495). nil mounts none of them.
	RetentionAdmin *v2retention.Handler
	// AgentAssertionWellKnown serves the Elitea-native agent assertion JWKS
	// and issuer metadata (ADR-0039, issue 1153). The composition root sets
	// it only with the credential governance flag on and at least one
	// relying party configured; nil mounts neither route, so both answer
	// 404. It holds public keys only: no route signs.
	AgentAssertionWellKnown *eliteanative.WellKnown
	// CredentialProbe serves the credential probe (ADR-0039, issue 1120).
	// Set only with the credential governance flag on; nil mounts no route.
	CredentialProbe *v2credentialprobe.Handler
	// CredentialConsent serves the provider OAuth consent flow (ADR-0039,
	// issue 1121). Set only with the credential governance flag on and at
	// least one provider OAuth application configured; nil mounts no route.
	CredentialConsent *v2credentialconsent.Handler
	// GovernedMCPInbound makes the MCP endpoint an OAuth protected resource
	// (ADR-0039, issue 1123): the RFC 9728 metadata route, the
	// resource_metadata challenge on a 401 and audience-checked inbound
	// tokens. Set only with the credential governance flag on and an
	// inbound issuer configured; nil leaves the MCP routes, their
	// authentication and their responses unchanged, and mounts no metadata.
	GovernedMCPInbound *v2mcp.GovernedInbound
	// RemoteAgentMCPInbound verifies the delegation assertions of remote
	// agents on the MCP routes and holds the governed agent invocation
	// policy (ADR-0044 decision 4, #1501). nil changes nothing.
	RemoteAgentMCPInbound *v2mcp.RemoteAgentInbound
	// GovernedMCPOutbound serves the Client ID Metadata Document remote MCP
	// authorization servers fetch (issue 1123). Set only with the flag on
	// and governed MCP OAuth composed; nil mounts no route.
	GovernedMCPOutbound *governedmcp.Service
}

type RuntimeRoutes struct {
	Validation      http.Handler
	ExecutionEvents http.Handler
}

const (
	runtimeValidationPath = "/configurations/validation/{projectID}/{configurationRevisionID}"
	runtimeEventsPath     = "/executions/{projectID}/{executionID}/events"
)

// notImplementedArtifact is the S7 placeholder for every new artifact route
// this stage registers but does not yet implement — S8, S9, and S15 each
// replace it at their own paths. It returns the same typed error envelope
// (components/schemas/Error in api/openapi/v2.yaml) real artifact handlers
// use for every other error response, rather than a bare 501.
func notImplementedArtifact(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	_, _ = w.Write([]byte(`{"error":{"code":"NotImplemented","message":"pending S8/S9"}}`))
}

// adminEvalRunCanceller adapts the evaluation repository to
// admin.EvalRunCanceller: the same CancelRun, with the updated row dropped.
//
// The adapter exists so the admin package holds no dependency on the
// evaluation model for a value it never reads — and so the admin Tasks page's
// cancel and the evaluation page's own cancel remain ONE implementation.
type adminEvalRunCanceller struct {
	runs *dbrepos.EvalRunsRepo
}

func (c adminEvalRunCanceller) CancelRun(ctx context.Context, projectID, runID string) error {
	_, err := c.runs.CancelRun(ctx, projectID, runID)
	return err
}

// artifactRepoAdapter satisfies v2artifacts.Repository by embedding both S6
// repositories — they share no method names, so Go's method promotion does
// the rest. Neither constructor accepts a nil pool without erroring, unlike
// most other prototype-router dependencies, so newArtifactHandler below
// builds this only when cfg.Pool and cfg.ObjectStore are both set.
type artifactRepoAdapter struct {
	*dbrepos.ArtifactBucketsRepository
	*dbrepos.ArtifactObjectsRepository
	*dbrepos.ArtifactTransferGrantsRepository
	*dbrepos.ArtifactBucketPermissionsRepository
}

// newArtifactHandler builds the S6/S1-backed artifacts.Handler when
// cfg.Pool and cfg.ObjectStore are both available. ok is false when either
// is unset or repository construction fails, in which case every artifact
// route stays on notImplementedArtifact — the same placeholder S7
// registered for all of them, so a router built without database/storage
// config (as most tests do) keeps behaving exactly as it did before S8/S9.
func newArtifactHandler(cfg RouterConfig) (h *v2artifacts.Handler, ok bool) {
	if cfg.Pool == nil || cfg.ObjectStore == nil {
		return nil, false
	}
	bucketsRepo, err := dbrepos.NewArtifactBucketsRepository(cfg.Pool)
	if err != nil {
		return nil, false
	}
	objectsRepo, err := dbrepos.NewArtifactObjectsRepository(cfg.Pool)
	if err != nil {
		return nil, false
	}
	grantsRepo, err := dbrepos.NewArtifactTransferGrantsRepository(cfg.Pool)
	if err != nil {
		return nil, false
	}
	permissionsRepo, err := dbrepos.NewArtifactBucketPermissionsRepository(cfg.Pool)
	if err != nil {
		return nil, false
	}
	handler := v2artifacts.NewHandler(
		artifactRepoAdapter{bucketsRepo, objectsRepo, grantsRepo, permissionsRepo},
		cfg.ObjectStore,
	).WithEvents(cfg.DomainEvents)
	// A turn's Office host names its claim; the system-bucket rule verifies it.
	if claims, err := storage.NewPostgresContentRepository(cfg.Pool); err == nil {
		handler = handler.WithRuntimeClaims(artifactRuntimeClaims{claims})
	}
	return handler, true
}

// artifactRuntimeClaims adapts the content repository's public claim check to
// the artifacts package's resolver (it cannot import storage's types back).
type artifactRuntimeClaims struct {
	repository *storage.PostgresContentRepository
}

func (a artifactRuntimeClaims) ResolveRuntimeClaim(
	ctx context.Context,
	claim v2artifacts.RuntimeClaim,
) (v2artifacts.RuntimeClaimScope, error) {
	scope, err := a.repository.ResolvePublicRuntimeClaim(
		ctx, claim.ExecutionID, claim.Generation, claim.ClaimID, claim.FenceToken,
	)
	if errors.Is(err, storage.ErrContentUnauthorized) {
		return v2artifacts.RuntimeClaimScope{}, v2artifacts.ErrRuntimeClaimRefused
	}
	if err != nil {
		return v2artifacts.RuntimeClaimScope{}, err
	}
	return v2artifacts.RuntimeClaimScope{
		ProjectID: scope.ProjectID, ActorID: scope.ActorID, ConversationID: scope.ConversationID,
	}, nil
}

// bucketBootstrapRepoAdapter satisfies artifactbootstrap.Repository the same
// way artifactRepoAdapter satisfies the artifacts one: the two S6 repositories
// share no method names, so promotion supplies the union.
type bucketBootstrapRepoAdapter struct {
	*dbrepos.ArtifactBucketsRepository
	*dbrepos.ArtifactObjectsRepository
}

// supportProjectProvisioner adapts the project-create pipeline to the narrow
// interface internal/api/v2/supportassistant declares.
//
// The narrowing is the point: the support assistant may create ONE project,
// named by a constant, owned by the platform system identity, with default
// limits. It cannot choose plugins, quotas or admin roles, because nothing about
// bootstrapping a support project should be able to.
type supportProjectProvisioner struct {
	provisioner *projectprovisioning.Provisioner
}

func (p supportProjectProvisioner) Provision(
	ctx context.Context, request v2support.ProvisionRequest,
) (objectids.ProjectID, error) {
	result, err := p.provisioner.Provision(ctx, projectprovisioning.Request{
		Name:    request.Name,
		OwnerID: request.OwnerID,
		// `elitea_core` is what the reference asks for
		// (`projects_create_project(plugins=['elitea_core'])`), and it is the
		// plugin list every chat-bearing project carries.
		Plugins:     []string{"elitea_core"},
		AdminEmails: []string{request.AdminEmail},
		AdminRoles:  []string{"admin"},
		Limits:      projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		return objectids.ProjectID{}, err
	}
	return result.ProjectID, nil
}

// PlatformModelDefaults is what the router needs from the platform default
// model service: the admin and delete surface, and the provisioning seed.
type PlatformModelDefaults interface {
	v2configs.ModelDefaultsManager
	projectprovisioning.ProjectDefaultModelSeeder
}

// newProjectProvisioner builds the project-create pipeline (#333).
//
// ok is false without a pool, in which case the create route answers 503 rather
// than provisioning half a tenant. The bucket bootstrapper is separate and
// optional: a deployment with no object store still creates projects, it just
// creates them without artifact buckets — which is the state EVERY project is
// in today, so its absence cannot be a regression.
func newProjectProvisioner(cfg RouterConfig, auditRecorder audit.Recorder) (*projectprovisioning.Provisioner, bool) {
	if cfg.Pool == nil {
		return nil, false
	}
	// The secrets vault (#373). Not conditional: a project provisioned without
	// one cannot show its model catalogue, so the provisioner refuses to run
	// without this dependency rather than creating projects that look complete
	// and have no model picker. The handler is constructed here rather than
	// shared with the one mountSecretsRoutes builds because that one is built
	// inside the route tree; both read the same tables under the same
	// SECRETS_MASTER_KEY rule.
	options := []projectprovisioning.Option{
		projectprovisioning.WithProjectVault(v2secrets.NewHandler(cfg.Pool,
			v2secrets.WithCredentialChanges(cfg.CredentialChanges))),
		// A project delete removes the vault in its own transaction; the
		// provisioner announces it after the commit (issue #3515).
		projectprovisioning.WithCredentialChanges(cfg.CredentialChanges),
	}
	if cfg.ProjectCleanupContext != nil {
		options = append(options, projectprovisioning.WithLifecycleContext(cfg.ProjectCleanupContext))
	}
	// The platform default model seed (#6826) is optional too: a project
	// created without it reads the platform default at request time.
	if cfg.PlatformModelDefaults != nil {
		options = append(options, projectprovisioning.WithDefaultModelSeeder(cfg.PlatformModelDefaults))
	}
	// The application engines (#1243, #1244): one cleanup-journal step per
	// wired engine. Optional in the same sense as the vector store — a
	// deployment without an engine has no data there to delete.
	options = append(options, applicationDataOptions(cfg.ApplicationData)...)
	// elitea-vector (ADR-0031 decision 4): the project's vectors, every
	// source, one journal step. Optional like the engines; recorded by every
	// replica that indexes into the store, client or not (projectprovisioning/
	// application_data.go explains the shapes and the abandon switch).
	switch {
	case cfg.ProjectVectorData != nil && cfg.ProjectVectorDataRecorded:
		options = append(options, projectprovisioning.WithApplicationData(vectorclient.App, cfg.ProjectVectorData))
	case cfg.ProjectVectorData != nil:
		options = append(options, projectprovisioning.WithApplicationDataDrain(vectorclient.App, cfg.ProjectVectorData))
	case cfg.ProjectVectorDataRecorded:
		options = append(options, projectprovisioning.WithApplicationDataRecorded(vectorclient.App))
	}
	if cfg.ProjectVectorCleanupAbandoned {
		options = append(options, projectprovisioning.WithVectorCleanupAbandoned())
	}
	// The legacy PgVector database of a deleted project: dropped where an
	// admin URL is configured, closed where the operator retired the server,
	// and kept open (logged) where neither is set and the project had one.
	if cfg.LegacyVectorDatabases != nil {
		options = append(options, projectprovisioning.WithLegacyVectorDatabases(cfg.LegacyVectorDatabases))
	}
	if cfg.LegacyVectorDatabasesRetired {
		options = append(options, projectprovisioning.WithLegacyVectorDatabasesRetired())
	}
	if cfg.WorkspaceStore != nil {
		options = append(options, projectprovisioning.WithWorkspaceStore(cfg.WorkspaceStore))
	}
	if cfg.ObjectStore != nil {
		// The objects that no bucket row names (#4516).
		if purger, purgerErr := newProjectContentPurger(cfg); purgerErr == nil {
			options = append(options, projectprovisioning.WithProjectContent(purger))
		}
		bucketsRepo, bucketsErr := dbrepos.NewArtifactBucketsRepository(cfg.Pool)
		objectsRepo, objectsErr := dbrepos.NewArtifactObjectsRepository(cfg.Pool)
		if bucketsErr == nil && objectsErr == nil {
			options = append(options, projectprovisioning.WithArtifactBuckets(
				artifactbootstrap.NewBootstrapper(
					bucketBootstrapRepoAdapter{bucketsRepo, objectsRepo},
					cfg.ObjectStore,
				),
			))
		}
	}
	if cfg.TenantOwnerPool != nil {
		// The owner operations are audited through the app-pool recorder:
		// the owner pool runs the tenant DDL and nothing else.
		options = append(options, projectprovisioning.WithTenantOwner(
			cfg.TenantOwnerPool, migrate.New(cfg.TenantOwnerPool, platformmigrations.Files), auditRecorder))
	}
	// The destruction of the project keys, the last step of a delete whose project
	// had keys (ADR-0063, issue 4522). A delete of a project without keys never
	// reaches it.
	if shredder, shredErr := objectkeys.NewShredder(cfg.Pool, keyShredEvidence{store: cfg.ObjectStore, recorder: auditRecorder}, objectkeys.DefaultTTL); shredErr == nil {
		options = append(options, projectprovisioning.WithKeyShredder(shredder))
	}
	return projectprovisioning.New(
		cfg.Pool,
		migrate.New(cfg.Pool, platformmigrations.Files),
		nil,
		options...,
	), true
}

// Permission strings from the existing configuration.artifacts.artifacts
// catalog (S11). edit is easy to miss — the legacy runtime uses it for retention and pin
// changes (PATCH), distinct from create (uploads, bucket/grant creation) and
// delete (DELETE, :batchDelete).
const (
	artifactPermissionView   = "configuration.artifacts.artifacts.view"
	artifactPermissionCreate = "configuration.artifacts.artifacts.create"
	artifactPermissionEdit   = "configuration.artifacts.artifacts.edit"
	artifactPermissionDelete = "configuration.artifacts.artifacts.delete"
	// The per-bucket ACL routes. legacy/plugins/artifacts declares these two
	// on api/v2/bucket_permissions.py (:36 for the GET, :69 and :123 for the
	// writes) — DISTINCT strings from the four above, because in the legacy
	// runtime the access list lives inside an s3_api_credentials row. Shared
	// migration 0118 grants them.
	artifactPermissionACLView = "configuration.artifacts.s3_credentials.view"
	artifactPermissionACLEdit = "configuration.artifacts.s3_credentials.edit"
)

// ArtifactDeps is mountArtifactRoutes' dependency bundle. Handler nil means
// every route falls back to notImplementedArtifact — the same degrade S7-S10
// already rely on — while Authenticate/Resolver still gate every request, so
// auth/RBAC enforcement never depends on the storage backend being wired.
type ArtifactDeps struct {
	Handler      *v2artifacts.Handler
	Authenticate func(http.Handler) http.Handler
	Resolver     platformauth.PermissionResolver
	// Gates are the API group's post-authentication gates (Maintenance, then
	// the minimum client version), applied directly after Authenticate as
	// the group applies them. Nil applies none.
	Gates []func(http.Handler) http.Handler
	// RunTokenAuthenticate is Authenticate that also admits a governed
	// run's run token in its own project (#1461). It wraps ONLY the five
	// routes the worker's ArtifactObjectService calls reach (the first group
	// below); nil uses Authenticate there too.
	RunTokenAuthenticate func(http.Handler) http.Handler
}

// chainArtifactMiss is the artifact subrouter's 404 and 405: authentication
// and the API group's gates, then the miss answer.
func chainArtifactMiss(authenticate func(http.Handler) http.Handler, gates []func(http.Handler) http.Handler, miss http.Handler) http.HandlerFunc {
	for i := len(gates) - 1; i >= 0; i-- {
		miss = gates[i](miss)
	}
	return authenticate(miss).ServeHTTP
}

// artifactMethods are the methods artifactMethodNotAllowed probes for Allow.
var artifactMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
	http.MethodPatch, http.MethodDelete, http.MethodOptions,
}

// artifactMethodNotAllowed is chi's own 405 (an Allow header naming the
// methods the path serves, an empty body), rebuilt because a custom 405
// handler is not handed chi's method list.
func artifactMethodNotAllowed(routes chi.Routes) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if rctx := chi.RouteContext(r.Context()); rctx != nil && rctx.RoutePath != "" {
			path = rctx.RoutePath
		}
		for _, method := range artifactMethods {
			if routes.Match(chi.NewRouteContext(), method, path) {
				w.Header().Add("Allow", method)
			}
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// runTokenScope admits a governed run's run token (#1461) on one route group
// for audience, or nil when no validator is composed (the group then refuses
// the token with 403, as every other group does).
func runTokenScope(validator apimw.RunTokenValidator, audience string, project func(*http.Request) string) *apimw.RunTokenScope {
	if validator == nil {
		return nil
	}
	return &apimw.RunTokenScope{Audience: audience, Validator: validator, Project: project}
}

// artifactRouteProject is the project an artifact route names: its
// {projectID} path parameter.
func artifactRouteProject(r *http.Request) string { return chi.URLParam(r, "projectID") }

// mountArtifactRoutes registers all 24 artifact routes (13 from S7, plus
// S16's 3 native-multipart continuation routes, plus the 5 S3-shaped ones
// the Python SDK speaks: list, download, upload, delete, stat) on r, wrapped in
// deps.Authenticate and per-route RBAC (S11). Called once, from
// newProductionRouter, so the oapiserver conformance suite and production
// see an identical route shape. Deliberately NOT nested inside the /api/v2
// group: that group compresses JSON responses, which would buffer and encode
// every downloaded object rather than streaming it (S12). Everything ELSE the
// group applies is applied here too — NoStore in front of authentication and
// deps.Gates behind it — so leaving the group costs only the compression.
func mountArtifactRoutes(r chi.Router, deps ArtifactDeps) {
	view := apimw.RequireResolvedPermissions(deps.Resolver, platformauth.PermissionModeDefault, artifactPermissionView)
	aclView := apimw.RequireResolvedPermissions(deps.Resolver, platformauth.PermissionModeDefault, artifactPermissionACLView)
	aclEdit := apimw.RequireResolvedPermissions(deps.Resolver, platformauth.PermissionModeDefault, artifactPermissionACLEdit)
	aclListScope := apimw.ResolvedPermissionFlag(deps.Resolver, platformauth.PermissionModeDefault,
		v2artifacts.WithFullACLView, artifactPermissionACLEdit)
	create := apimw.RequireResolvedPermissions(deps.Resolver, platformauth.PermissionModeDefault, artifactPermissionCreate)
	edit := apimw.RequireResolvedPermissions(deps.Resolver, platformauth.PermissionModeDefault, artifactPermissionEdit)
	del := apimw.RequireResolvedPermissions(deps.Resolver, platformauth.PermissionModeDefault, artifactPermissionDelete)

	// The S3-shaped routes below name their project in a QUERY parameter
	// rather than a path segment, so RequireResolvedPermissions (whose
	// extractor reads the {projectID} PATH param, and which fails closed —
	// gating nothing — when there is none) cannot express their gate. Each
	// tier below is deliberately the same resolver, mode and permission
	// string as its path-based counterpart above; only the extractor differs,
	// so the S3 representation cannot be a softer way in than the native
	// route it mirrors.
	byQueryProject := func(permission string) func(http.Handler) http.Handler {
		return apimw.RequireResolvedPermissionsForProject(
			deps.Resolver,
			platformauth.PermissionModeDefault,
			apimw.ProjectIDFromQuery("project_id"),
			permission,
		)
	}
	viewByQueryProject := byQueryProject(artifactPermissionView)
	// PUT is gated on `create`, the same tier as the native POST upload it
	// mirrors — not `edit`. An S3 PUT both creates and replaces, but so does
	// the native upload (?overwrite=true), which S11 maps to create; adding
	// edit here would let an edit-only principal create objects it cannot
	// create natively, because RequireResolvedPermissionsForProject takes the
	// INTERSECTION of the required set (any-of, see hasIntersection in
	// middleware/rbac.go) — listing two permissions widens the gate, it does
	// not narrow it.
	createByQueryProject := byQueryProject(artifactPermissionCreate)
	deleteByQueryProject := byQueryProject(artifactPermissionDelete)

	listBuckets, createBucket, getBucket, updateBucket, deleteBucket := notImplementedArtifact, notImplementedArtifact, notImplementedArtifact, notImplementedArtifact, notImplementedArtifact
	listObjects, uploadObject, batchDeleteObjects, downloadObject, statObject, deleteObject := notImplementedArtifact, notImplementedArtifact, notImplementedArtifact, notImplementedArtifact, notImplementedArtifact, notImplementedArtifact
	moveObject := notImplementedArtifact
	createTransferGrant, commitTransferGrant := notImplementedArtifact, notImplementedArtifact
	presignUploadPart, completeMultipartUpload, abortMultipartUpload := notImplementedArtifact, notImplementedArtifact, notImplementedArtifact
	listObjectsS3, downloadObjectS3 := notImplementedArtifact, notImplementedArtifact
	uploadObjectS3, deleteObjectS3, statObjectS3 := notImplementedArtifact, notImplementedArtifact, notImplementedArtifact
	listBucketPermissions, setBucketPermissions, deleteBucketPermission := notImplementedArtifact, notImplementedArtifact, notImplementedArtifact
	if deps.Handler != nil {
		listBuckets, createBucket, getBucket, updateBucket, deleteBucket =
			deps.Handler.ListBuckets, deps.Handler.CreateBucket, deps.Handler.GetBucket, deps.Handler.UpdateBucket, deps.Handler.DeleteBucket
		listObjects, uploadObject, batchDeleteObjects, downloadObject, statObject, deleteObject =
			deps.Handler.ListObjects, deps.Handler.UploadObject, deps.Handler.BatchDeleteObjects, deps.Handler.DownloadObject, deps.Handler.StatObject, deps.Handler.DeleteObject
		moveObject = deps.Handler.MoveObject
		createTransferGrant, commitTransferGrant = deps.Handler.CreateTransferGrant, deps.Handler.CommitTransferGrant
		presignUploadPart, completeMultipartUpload, abortMultipartUpload =
			deps.Handler.PresignUploadPart, deps.Handler.CompleteMultipartUpload, deps.Handler.AbortMultipartUpload
		listObjectsS3, downloadObjectS3 = deps.Handler.ListObjectsS3, deps.Handler.DownloadObjectS3
		uploadObjectS3, deleteObjectS3, statObjectS3 =
			deps.Handler.UploadObjectS3, deps.Handler.DeleteObjectS3, deps.Handler.StatObjectS3
		listBucketPermissions, setBucketPermissions, deleteBucketPermission =
			deps.Handler.ListBucketPermissions, deps.Handler.SetBucketPermissions, deps.Handler.DeleteBucketPermission
	}

	runTokenAuthenticate := deps.RunTokenAuthenticate
	if runTokenAuthenticate == nil {
		runTokenAuthenticate = deps.Authenticate
	}
	// authenticated applies one authentication and then the API group's
	// gates, in the group's order.
	authenticated := func(r chi.Router, authenticate func(http.Handler) http.Handler) {
		r.Use(authenticate)
		for _, gate := range deps.Gates {
			r.Use(gate)
		}
	}
	// The root router's miss answer, captured before the artifact subrouter
	// declares its own: a path under /api/v2/artifacts that matches no route
	// is still authenticated first (401 without a credential, then 404), as
	// it was when one authentication wrapped the whole subrouter.
	var notFound http.Handler = http.HandlerFunc(http.NotFound)
	if mux, ok := r.(interface{ NotFoundHandler() http.HandlerFunc }); ok {
		notFound = mux.NotFoundHandler()
	}

	r.Group(func(r chi.Router) {
		// NoStore never replaces a value a handler chose. Object downloads
		// state their own ("private, no-store", artifacts streamObject);
		// every other artifact answer gets the group's no-store from here.
		r.Use(apimw.NoStore)
		r.Route("/api/v2/artifacts", func(r chi.Router) {
			r.NotFound(chainArtifactMiss(deps.Authenticate, deps.Gates, notFound))
			// A known path asked with a method it does not serve is
			// authenticated and gated first too (401, then 426 or 503, then
			// 405), as under one authentication.
			r.MethodNotAllowed(chainArtifactMiss(deps.Authenticate, deps.Gates, artifactMethodNotAllowed(r)))

			// The worker's routes (#1461). These five, and no other route,
			// are the ones elitea-main's ArtifactObjectService calls reach
			// for the worker (internal/transport/artifactgrpc: CreateBucket,
			// ListObjects, PutObject, GetObject, Stat), so they are the only
			// artifact routes a governed run's run token is admitted on, and
			// only in its own project. Every other artifact route refuses
			// the token with 403.
			r.Group(func(r chi.Router) {
				authenticated(r, runTokenAuthenticate)
				r.With(create).Post("/buckets/{projectID}", createBucket)
				r.With(view).Get("/objects/{projectID}/{bucket}", listObjects)
				r.With(create).Post("/objects/{projectID}/{bucket}", uploadObject)
				r.With(view).Get("/objects/{projectID}/{bucket}/*", downloadObject)
				r.With(view).Head("/objects/{projectID}/{bucket}/*", statObject)
			})

			// Every other artifact route: a user's credential only.
			r.Group(func(r chi.Router) {
				authenticated(r, deps.Authenticate)
				// Bucket plane — S8.
				r.With(view).Get("/buckets/{projectID}", listBuckets)
				r.With(view).Get("/buckets/{projectID}/{bucket}", getBucket)
				r.With(edit).Patch("/buckets/{projectID}/{bucket}", updateBucket)
				r.With(del).Delete("/buckets/{projectID}/{bucket}", deleteBucket)

				// Object plane — S9. The three key-bearing routes use a
				// trailing chi wildcard, not the spec's literal {key} — see
				// S7/S9 for why.
				r.With(del).Post("/objects/{projectID}/{bucket}:batchDelete", batchDeleteObjects)
				// Rename/move (#2015): writes the new key (create) and removes
				// the old one (delete), so it needs both.
				r.With(create).With(del).Post("/objects/{projectID}/{bucket}:move", moveObject)
				r.With(del).Delete("/objects/{projectID}/{bucket}/*", deleteObject)

				// The SDK's by-filepath object read (#978), an ALIAS of the
				// download above and nothing else: same handler, same `view`
				// tier, same per-bucket access list, same content type by
				// extension.
				//
				// The SDK builds this URL itself —
				// `{base}/api/v2/artifacts/artifact/default/{project_id}` +
				// `/{bucket}/{key}` (elitea-sdk runtime/clients/client.py:126,
				// :1235) — and it is the ONLY way a toolkit turns a
				// `/{bucket}/{filename}` tool argument into bytes
				// (`download_artifact_by_filepath` →
				// `ArtifactClient.get_raw_content_by_filepath`). Nothing served
				// it here, so every qTest `upload_attachment_to_test_run` and
				// `add_file_to_test_case` answered "Resource not found" for a
				// valid path as loudly as for a typo.
				//
				// `default` is the legacy MODE segment the SDK still sends. It is
				// a literal here for the reason the bucket-permission routes give
				// above: this surface resolves PermissionModeDefault
				// unconditionally, so the segment names nothing the router reads
				// — but it is in the URL the SDK sends, so it has to be matched.
				//
				// The response is raw bytes: `download_artifact` returns
				// `data.content` and every caller treats it as the file, so a
				// JSON envelope here would reach the toolkit as the file's
				// contents.
				r.With(view).Get("/artifact/default/{projectID}/{bucket}/*", downloadObject)

				// Transfer grants — S15. create for both: grant creation is
				// explicitly create per S11; commit is the write half of the same
				// grant lifecycle and the plan does not distinguish it.
				r.With(create).Post("/grants/{projectID}/{bucket}", createTransferGrant)
				r.With(create).Post("/grants/{projectID}/{grantID}:commit", commitTransferGrant)

				// Native multipart upload continuation — S16. Same permission
				// tier as the grant routes above: a part presign, a complete, and
				// an abort are all steps of the same create-time write lifecycle
				// CreateTransferGrant started, not a distinct RBAC category the
				// plan introduces.
				r.With(create).Post("/grants/{projectID}/{grantID}/parts/{partNumber}", presignUploadPart)
				r.With(create).Post("/grants/{projectID}/{grantID}:completeMultipart", completeMultipartUpload)
				r.With(create).Post("/grants/{projectID}/{grantID}:abortMultipart", abortMultipartUpload)

				// Per-bucket access lists — the legacy `bucket_permissions`
				// resource module. The MODE segment legacy carries
				// (`/bucket_permissions/default/{pid}`) is dropped here, as it is
				// on every other artifact route above: this surface resolves
				// PermissionModeDefault unconditionally, so a mode in the path
				// would name something the router does not read.
				//
				// The GET stays at the `.view` tier, because a member needs their
				// own row to know what a bucket allows them. The full list is for
				// a caller who may EDIT it (#6725): aclListScope marks that
				// caller, and the handler answers everyone else their own row.
				r.With(aclView, aclListScope).Get("/bucket_permissions/{projectID}", listBucketPermissions)
				r.With(aclEdit).Put("/bucket_permissions/{projectID}", setBucketPermissions)
				r.With(aclEdit).Delete("/bucket_permissions/{projectID}", deleteBucketPermission)
			})
		})
	})

	r.Group(func(r chi.Router) {
		r.Use(apimw.NoStore)
		authenticated(r, deps.Authenticate)

		// S3-shaped bucket listing and object read — the two calls the SDK's
		// artifact toolkit actually performs, and therefore the ones an index
		// run depends on: it lists the bucket, then downloads every listed
		// key (elitea-sdk runtime/tools/artifact.py, _base_loader then
		// _extend_data).
		//
		// It is mounted at the ROOT, not under /api/v2, because that is
		// where the request arrives: the worker's platform_origin is
		// validated to carry no path (elitea-worker-python
		// config.py:187-199), the SDK appends "/artifacts/s3" to it with no
		// api_v2_path (elitea-sdk client.py:115 — note every sibling URL on
		// the lines above it DOES include /api/v2, so the omission is the
		// contract, not an oversight), and the public origin serves the
		// path verbatim. Mounting this under /api/v2 would reproduce the
		// original defect: a 404 the SDK swallows into an empty listing,
		// leaving an index run green having indexed nothing.
		//
		// The project is a query parameter here, so this is the one
		// artifact route RequireResolvedPermissions (which reads the
		// {projectID} PATH param) cannot gate; viewByQueryProject applies
		// the identical resolver/mode/permission through the query
		// extractor instead. Nothing else about the authorization differs.
		r.With(viewByQueryProject).Get("/artifacts/s3/{bucket}", listObjectsS3)
		// The object read. A trailing wildcard, not a single {key} segment:
		// the SDK quotes the key with safe='/' (client.py:1176), so a nested
		// key arrives as literal path segments. Same `view` tier as the
		// listing and as the native download route — reading an object's
		// bytes is the same act as reading its metadata.
		r.With(viewByQueryProject).Get("/artifacts/s3/{bucket}/*", downloadObjectS3)

		// The object write verbs, on the same wildcard-key path as the read.
		// They complete the surface the SDK speaks: upload_artifact_s3 PUTs
		// raw bytes, delete_artifact_s3 DELETEs, head_artifact_s3 HEADs for
		// existence (elitea-sdk client.py:1123, :1186, :1206).
		//
		// The permission tiers mirror the native object plane exactly —
		// upload is `create`, delete is `delete`, and an existence check is
		// `view` because it reveals only what the native HEAD (statObject)
		// already reveals at the same tier. A write authorized by `view`
		// would make this surface strictly weaker than /api/v2.
		r.With(createByQueryProject).Put("/artifacts/s3/{bucket}/*", uploadObjectS3)
		r.With(deleteByQueryProject).Delete("/artifacts/s3/{bucket}/*", deleteObjectS3)
		r.With(viewByQueryProject).Head("/artifacts/s3/{bucket}/*", statObjectS3)
	})
}

// mountMCPServerRoutes registers the MCP server endpoints (issue 252 P2/P3) —
// the streamable-HTTP surface external MCP clients speak to.
//
//	GET|POST /app/{projectID}/mcp
//	GET|POST /app/{projectID}/mcp/{category}
//	GET|POST /app/{projectID}/mcp/{entity}/{entityVersionID}
//
// Mounted on its own Auth-wrapped subrouter for the same reason the artifact
// routes are: these paths live outside /api/v2 (the legacy runtime serves them
// from the app blueprint, and the internal-toolkit URLs written into existing
// projects hardcode `/app/{project_id}/mcp/...`), so they cannot inherit the
// /api/v2 group's middleware, and they must not inherit its JSON compression.
//
// RequireProjectAccess is unconditional here. The endpoint reads one tenant's
// agents and toolkits by name, and authentication alone would let any
// authenticated PAT holder enumerate the tool inventory of a project they have
// nothing to do with. There is no client to regress, because these routes are
// new in this change — the same argument the skill-publishing block makes above.
//
// The two path variants are registered separately rather than as one wildcard
// because chi will not match a bare `/app/{projectID}/mcp` against a `/*`
// pattern; the handler reads the tail with chi.URLParam(r, "*"), which is empty
// for the first pair.
func mountMCPServerRoutes(
	r chi.Router,
	pool *pgxpool.Pool,
	permissions platformauth.PermissionResolver,
	authenticate func(http.Handler) http.Handler,
	agentStart v2mcp.AgentStartUseCase,
	toolkitExecute v2mcp.ToolkitExecuteReadUseCase,
	toolkitHandler *v2toolkits.Handler,
	configurationsHandler *v2configs.Handler,
	coreHandler *v2core.Handler,
	secretsHandler *v2secrets.Handler,
	notificationStore notificationapp.Store,
	toolkitArgumentSchemas v2mcp.ToolkitArgumentSchemaSource,
	toolkitRun v2mcp.ToolkitRunUseCase,
	personalProjects personalproject.AsyncEnsurer,
	typedConfigurations *v2configs.CurrentConfigurationToolHandler,
	draftHandler *v2drafts.Handler,
	toolkitDiscovery discovery.UseCase,
	conversationHandler *v2convs.Handler,
	folderHandler *v2folders.Handler,
	platformTools *desktopopsapi.PlatformToolBridge,
	governed *v2mcp.GovernedInbound,
	nativeProjectMCP func(context.Context) bool,
	remoteAgents *v2mcp.RemoteAgentInbound,
	clientVersion func(http.Handler) http.Handler,
	skillsRepo v2skills.Repository,
) {
	// The resolver ASKS for the personal project it could not find, for the
	// reason stated at `withPersonalProjects`: an MCP client authenticates
	// with a personal access token and never calls `/social/author`, so this
	// was one more reader that answered "no personal project" forever.
	resolver := apimw.NewDBPersonalProjectResolver(pool)
	if personalProjects != nil {
		resolver = resolver.WithPersonalProjectEnsurer(personalProjects)
	}
	handler := v2mcp.NewHandlerWithToolkitRuns(
		pool, resolver, agentStart, toolkitRun,
		// The router's one resolver, so RouterConfig.PermissionResolver
		// reaches this mount like every other.
		permissions,
		v2mcp.WithInternalChatTools(conversationHandler, folderHandler),
		v2mcp.WithInternalChatRuntime(conversationHandler, typedConfigurations),
		v2mcp.WithInternalToolkitHandler(toolkitHandler),
		v2mcp.WithInternalConfigurationHandler(configurationsHandler, typedConfigurations),
		v2mcp.WithInternalProjectContextHandler(coreHandler),
		v2mcp.WithInternalDraftHandler(draftHandler),
		v2mcp.WithInternalSecretHandler(secretsHandler),
		v2mcp.WithInternalSkillsRepo(skillsRepo),
		v2mcp.WithInternalNotificationStore(notificationStore),
		v2mcp.WithToolkitArgumentSchemas(toolkitArgumentSchemas),
		v2mcp.WithToolkitExecuteRead(toolkitExecute),
		v2mcp.WithResumeCursorCodec(mcpResponseCursorCodec()),
		v2mcp.WithToolkitDiscovery(toolkitDiscovery),
		v2mcp.WithRemoteAgents(remoteAgents),
	)
	// The desktop's executeRemoteToolkitTool runs a platform MCP server's
	// tool through THIS handler's dispatch, so a local turn and a cloud turn
	// reach the same operations under the same permission checks.
	platformTools.Bind(platformToolAdapter{handler: handler})
	// Governed (issue 1123): the resource server runs in front of the
	// platform authentication; with it nil nothing changes.
	// With the native issuer open for the project MCP route (the coding
	// resources are on and the issuer is native) the route serves that one
	// issuer: external tokens get the same refusal as an unknown token. Which
	// of the two is read at every request: the issuer is a setting.
	if governed != nil {
		native, external := authenticate, governed.Wrap(authenticate)
		authenticate = func(next http.Handler) http.Handler {
			nativeChain, externalChain := native(next), external(next)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if nativeProjectMCP != nil && nativeProjectMCP(r.Context()) {
					nativeChain.ServeHTTP(w, r)
					return
				}
				externalChain.ServeHTTP(w, r)
			})
		}
	}
	r.Group(func(r chi.Router) {
		r.Use(authenticate)
		// The minimum client version of the /api/v2 group (ADR-0025 WP4): a
		// native client that is too old gets the same 426 here (#4299). Only a
		// native bearer that states its version is judged, so a personal
		// access token and the worker's run credential pass as before. The
		// maintenance gate is NOT mounted: it would also refuse the internal
		// tool calls of runs that are already in progress.
		r.Use(clientVersion)
		r.Use(apimw.RequireProjectAccess(pool))
		if remoteAgents != nil {
			// After authentication: an assertion is bound to the
			// credential that presents it.
			r.Use(remoteAgents.Middleware)
		}
		r.Get("/app/{projectID}/mcp", handler.Endpoint)
		r.Post("/app/{projectID}/mcp", handler.Endpoint)
		r.Get("/app/{projectID}/mcp/*", handler.Endpoint)
		r.Post("/app/{projectID}/mcp/*", handler.Endpoint)
	})
}

// platformToolAdapter serves desktopops.PlatformToolCaller from the MCP
// server's in-process entry (v2mcp.Handler.CallPlatformTool).
type platformToolAdapter struct{ handler *v2mcp.Handler }

func (a platformToolAdapter) CallPlatformTool(r *http.Request, call desktopopsapi.PlatformToolCall) (desktopopsapi.PlatformToolResult, error) {
	outcome, err := a.handler.CallPlatformTool(r, call.ProjectID, call.ToolkitType, call.ToolName, call.Arguments)
	if err != nil {
		return desktopopsapi.PlatformToolResult{}, err
	}
	return desktopopsapi.PlatformToolResult{
		Disabled: outcome.Disabled, Unknown: outcome.Unknown, Available: outcome.Available,
		IsError: outcome.IsError, Text: outcome.Text,
	}, nil
}

// PlatformTools serves desktopops.PlatformToolLister: the resolved
// definition names a platform MCP server's tools from the same listing the
// endpoint serves.
func (a platformToolAdapter) PlatformTools(ctx context.Context, projectID objectids.ProjectID, toolkitType string) ([]storage.ClientPlatformTool, error) {
	listed, err := a.handler.PlatformTools(ctx, projectID, toolkitType)
	if err != nil {
		return nil, err
	}
	tools := make([]storage.ClientPlatformTool, 0, len(listed))
	for _, tool := range listed {
		tools = append(tools, storage.ClientPlatformTool{Name: tool.Name, Description: tool.Description})
	}
	return tools, nil
}

// newToolkitHandler builds the one toolkit handler shared by REST and the
// fixed internal MCP category. Sharing the instance is the contract: a toolkit
// created through MCP must cross the same dynamic-schema secret sealing,
// credential validation and live guardrail checks as one created in the UI.
func newToolkitHandler(
	cfg RouterConfig,
	prebuiltMCPStore *mcpregistry.PrebuiltStore,
	journal *toolkitcleanup.Journal,
	connectorGate *connectorapproval.Gate,
	chatDiscovery *chatdiscoveryapp.Gate,
) *v2toolkits.Handler {
	options := []v2toolkits.Option{
		v2toolkits.WithConnectorGate(connectorGate),
		v2toolkits.WithArgumentSchemas(cfg.ToolkitArgumentSchemas),
		v2toolkits.WithDiscovery(cfg.ToolkitDiscovery),
		v2toolkits.WithSettingsDefinitions(cfg.ToolkitSettingsDefinitions),
		v2toolkits.WithTypePolicy(toolkitcatalogue.NewStore(cfg.Pool)),
	}
	if cfg.ToolkitCatalogue != nil {
		options = append(options, v2toolkits.WithCatalogue(cfg.ToolkitCatalogue))
	}
	if cfg.ToolkitToolRun != nil {
		options = append(options, v2toolkits.WithToolRuns(cfg.ToolkitToolRun))
	}
	if cfg.ToolkitWorkerCapability != nil {
		options = append(options, v2toolkits.WithWorkerCapability(cfg.ToolkitWorkerCapability))
	}
	options = append(options, v2toolkits.WithMemoryOnVectorStore(cfg.MemoryOnVectorStore))
	if cfg.Pool != nil {
		// Who an Inventory toolkit's automatic refresh runs as: the person who
		// saved it, recorded by the server (issue 4213).
		if grants, err := dbrepos.NewInventoryRefreshRepository(cfg.Pool); err == nil {
			options = append(options, v2toolkits.WithInventoryRefreshGrants(refreshapp.Recorder{Store: grants}))
		}
	}
	if cfg.WorkerImplementation != "" {
		options = append(options, v2toolkits.WithWorkerImplementation(cfg.WorkerImplementation))
	}
	options = append(options, v2toolkits.WithImageGenerationModel(cfg.ImageGenerationModel))
	if cfg.ProjectImageModels != nil {
		options = append(options, v2toolkits.WithProjectImageModels(cfg.ProjectImageModels))
	}
	if cfg.ProjectWebSearch != nil {
		options = append(options, v2toolkits.WithProjectWebSearch(cfg.ProjectWebSearch))
	}
	if cfg.AllowProjectOwnLLMs != nil {
		options = append(options, v2toolkits.WithAllowProjectOwnLLMs(*cfg.AllowProjectOwnLLMs))
	}
	options = append(options, v2toolkits.WithCodeSandbox(cfg.CodeSandboxLanguages))
	if cfg.Pool != nil {
		// Whether the chat's Auto-discovery is available for the project
		// (ADR-0080): the installation, the project's switch, and whether the
		// project has anything to find.
		if chatDiscovery != nil {
			options = append(options, v2toolkits.WithChatDiscovery(chatDiscovery))
		}
	}
	if cfg.Pool != nil {
		// The save-time thinking rule (ADR-0038) reads the catalogue the
		// agent editor and the chat participants read.
		if reasoningModels, err := dbrepos.NewCurrentModelsRepository(cfg.Pool); err == nil {
			options = append(options, v2toolkits.WithReasoningModels(chatDefaults{models: reasoningModels}))
		}
		options = append(options,
			v2toolkits.WithDynamicTypeSchemas(prebuiltMCPStore),
			v2toolkits.WithSecretSealer(configurationSecretSealer(cfg.Pool)),
		)
	}
	if cfg.ToolkitSettingsValidator != nil {
		options = append(options, v2toolkits.WithSettingsValidator(cfg.ToolkitSettingsValidator))
	}
	if guardrailPolicies, err := platformconfig.NewGuardrailPolicyAdapter(cfg.Pool); err == nil {
		options = append(options, v2toolkits.WithGuardrails(guardrailPolicies))
	}
	// The toolkit cleanup journal (#1244): a toolkit delete is row-first, and
	// the engine-side deletion an Inventory toolkit owes is recorded in the
	// row's own transaction and performed by the reconciler the process starts
	// over the same journal (OnToolkitCleanupJournal). See application_data.go.
	if journal != nil {
		options = append(options, v2toolkits.WithToolkitCleanupJournal(journal))
	}
	return v2toolkits.NewHandler(cfg.Pool, options...)
}

// newProductionRouter is the single route composition NewRouter builds. It
// carries the broad legacy-parity registration map alongside
// mountReviewedProductionRoutes (called at the end, below) because that is
// what cmd/elitea-main/main.go's composition root has always assembled: most
// of the routes registered here have not been assigned an exact legacy route
// policy, but real deployments need them anyway (#243).
func newProductionRouter(cfg RouterConfig) chi.Router {
	if cfg.AuthValidator == nil {
		cfg.AuthValidator = cfg.Auth.Validator
	}
	if cfg.PrincipalValidator == nil {
		cfg.PrincipalValidator = cfg.Auth.PrincipalValidator
	}
	if cfg.SessionHandler == nil {
		cfg.SessionHandler = cfg.Auth.SessionHandler
	}
	if cfg.OIDCHandler == nil {
		cfg.OIDCHandler = cfg.Auth.OIDCHandler
	}
	if cfg.SAMLHandler == nil {
		cfg.SAMLHandler = cfg.Auth.SAMLHandler
	}
	// The one authentication configuration every user-facing mount of this
	// router uses. Each Auth below is built from it, never from its own
	// literal: a literal that missed SessionSecret or SessionStore was the
	// 401 re-auth loop class. A route group that also admits a governed
	// run's run token adds only its RunTokens scope (withRunTokens).
	baseAuth := apimw.AuthConfig{
		Validator:                  cfg.AuthValidator,
		PrincipalValidator:         cfg.PrincipalValidator,
		FormSessions:               cfg.Auth.FormSessions,
		SessionSecret:              cfg.SessionSecret,
		SessionSecretPrevious:      cfg.SessionSecretPrevious,
		SessionStore:               cfg.Auth.SessionStore,
		RejectLegacySessionCookies: cfg.Auth.RejectLegacySessionCookies,
	}
	withRunTokens := func(scope *apimw.RunTokenScope) apimw.AuthConfig {
		config := baseAuth
		config.RunTokens = scope
		return config
	}
	// The two coding resources read the tokens of an `mcp` sign-in, each on
	// its own route group and nowhere else (coding_resources.go). Whether a
	// resource is open is the coding_clients section, read at every request;
	// closed by default.
	withProjectMCPTokens := func(config apimw.AuthConfig) apimw.AuthConfig {
		config.Resources = codingResourceTokens(nativeauth.ResourceProjectMCP, cfg.Pool,
			cfg.NativeClients, cfg.PublicOrigin)
		return config
	}
	withModelTokens := func(config apimw.AuthConfig) apimw.AuthConfig {
		config.Resources = codingResourceTokens(nativeauth.ResourceModel, cfg.Pool,
			cfg.NativeClients, cfg.PublicOrigin)
		return config
	}
	withInternalOBO := func(validator apimw.InternalOBOValidator) apimw.AuthConfig {
		config := baseAuth
		if validator != nil {
			config.InternalOBO = &apimw.InternalOBOScope{
				Validator: validator,
				Project:   artifactRouteProject,
			}
		}
		return config
	}

	// The audit-trail recorder, built before the provisioner, which records
	// its owner operations through it (issue 2965). Built from the same pool
	// the audit READS use, for the reason stated at newProjectProvisioner: a
	// write path and a read path on two different pools can disagree about which database holds the
	// rows, and the Audit Trail would then be empty for a reason no log line
	// names. `NewPostgresRecorder(nil, …)` returns a typed nil, which
	// apimw.Audit recognises and answers by not mounting itself at all.
	auditRecorder := cfg.AuditRecorder
	if auditRecorder == nil {
		auditRecorder = audit.NewPostgresRecorder(cfg.Pool, nil)
	}

	// The project-create pipeline, built ONCE and shared by every mount that
	// needs it: the projects route, the support assistant, and the two readers
	// of "the caller's personal project" below.
	//
	// It used to be built per call site. Three Provisioner values over one
	// pool, each with its own vault handler and bootstrappers, is the shape the
	// configurations handler in this file already warns about — "Building two
	// would let the write path and the read path disagree about which pool they
	// are on" — and an option added at one site and not the others would give
	// them three different behaviours for no visible reason.
	//
	// BELOW the defaulting above, not before it. It reads cfg.Pool and
	// cfg.ObjectStore, neither of which that block
	// fills in today — but the block is where such a line WOULD go, and a
	// provisioner built from an unresolved field answers `ok = false`, which
	// switches project creation, the support assistant and personal-project
	// provisioning off together and reports nothing.
	projectProvisioner, projectProvisionerOK := newProjectProvisioner(cfg, auditRecorder)
	if projectProvisionerOK && cfg.OnProjectProvisioner != nil {
		cfg.OnProjectProvisioner(projectProvisioner)
	}
	// The personal-project ensurer over that one provisioner. Nil when the
	// composition has no pool, which every consumer tolerates.
	var personalProjects *personalproject.Ensurer
	if projectProvisionerOK {
		if ensurer, err := personalproject.NewEnsurer(cfg.Pool, projectProvisioner); err == nil {
			personalProjects = ensurer
		}
	}
	if cfg.SessionSecret == "" {
		cfg.SessionSecret = cfg.Auth.SessionSecret
		cfg.SessionSecretPrevious = cfg.Auth.SessionSecretPrevious
	}

	// THE PERSONAL PROJECT IS ASKED FOR AT SIGN-IN, not only when a screen
	// happens to read it.
	//
	// `GET /social/author` and the `/llm` project resolver already ask, and
	// both are lazy: a new user whose first screen calls neither is left with
	// no personal project and parks on `/onboarding`. A login is the one
	// moment every account passes through exactly once, so both federation
	// planes ask here as well. The call is idempotent and off the request
	// path, so a login that follows a hundred others costs two reads.
	//
	// It is attached HERE and not in cmd/elitea-main/main.go because the one
	// shared *personalproject.Ensurer is built in this file, from the one
	// project provisioner. A second ensurer composed in main.go would be a
	// second provisioner, which is the shape newProjectProvisioner warns about.
	if personalProjects != nil {
		cfg.OIDCHandler.WithPersonalProjectEnsurer(personalProjects)
		cfg.SAMLHandler.WithPersonalProjectEnsurer(personalProjects)
		cfg.Auth.OIDCHandler.WithPersonalProjectEnsurer(personalProjects)
		cfg.Auth.SAMLHandler.WithPersonalProjectEnsurer(personalProjects)
	}

	r := chi.NewRouter()
	// No inbound request header is an identity (#1359). Every name an edge,
	// elitea-main or the LLM gateway ever read as one is deleted here, FIRST,
	// before any route runs and before the relay to elitea-web below, so
	// neither elitea-main nor the web container depends on an edge to strip
	// them. See StripClientIdentityHeaders for the one deliberate exception.
	// tests/deployedge TestWebRelayCarriesNoClientIdentity holds the order.
	r.Use(apimw.StripClientIdentityHeaders)
	// The admin assistant's grant credential (ADR-0064 section 4) is accepted
	// by two internal gRPC methods and by no HTTP route: a request that carries
	// one, in any header, cookie or query value, is refused before any route,
	// the browser edge and the web relay included.
	r.Use(assistantguard.Middleware(slog.Default()))
	// HSTS in front of the browser edge, so the `/` redirect and the web
	// container's documents carry it too. A no-op unless the public origin is
	// https (apimw.StrictTransportSecurity).
	r.Use(apimw.StrictTransportSecurity(cfg.PublicOrigin))
	// The browser edge goes next, so the web container's answers leave the
	// API's response middleware untouched (internal/api/webedge). A no-op when
	// WebUpstream is nil.
	r.Use(webedge.Middleware(cfg.WebUpstream))
	// Resolved through a local so the override decides only the authorization
	// answer, never which routes register (see coreResolver below).
	var permissionResolver RouterPermissionResolver = legacyrbac.NewPostgresResolver(cfg.Pool)
	if override := cfg.PermissionResolver; override != nil {
		permissionResolver = override
	}

	r.Use(exceptAgentSignIn(cors.Handler(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"*"},
		ExposedHeaders:   []string{"Content-Length", "X-Elitea-Support-Ref"},
		AllowCredentials: false,
		MaxAge:           300,
	})))
	r.Use(apimw.RequestID)
	// The support reference a person quotes (FU-299): generated here, never
	// taken from the client's X-Request-Id.
	r.Use(apimw.SupportRef)
	// Response headers that stop a browser reading an API body as a document.
	// Mounted here, in front of every route, because the per-handler copies
	// covered only the routes somebody remembered (see the middleware doc).
	r.Use(apimw.SecurityHeaders)
	// Keep the raw socket peer available to any trust-aware proxy resolver.
	// Generic RealIP processing before authentication would make X-Real-IP and
	// X-Forwarded-For caller-controlled trust inputs. Public HTTP callers
	// start a new root span via OtelMiddleware (their traceparent is at most a
	// link) until authentication continues a signed-in caller's trace (ADR-0058
	// section 11 / E8.1); authenticated internal mTLS hops (such as modelgrpc)
	// attach WithTrustedTraceContext explicitly.
	r.Use(apimw.OtelMiddleware)
	r.Use(apimw.Recover)
	// What this request looks up once, its gates reuse (internal/reqscope):
	// the route its path reaches, and, in a read-only request, the user and
	// the permissions it has just read. Nothing in it outlives the request.
	r.Use(reqscope.Middleware)
	// The sink of the access refusal signals, before any gate runs.
	r.Use(accesssignal.Middleware(cfg.AccessRefusals, cfg.AccessRefusalClientKey))

	r.Mount("/", health.RoutesWithDeps(cfg.HealthDeps))

	// The pack is resolved from three layers (ADR-0024): the product default
	// under the BRAND_PACK_PATH file under the admin-authored `branding`
	// section, read through cfg.Pool and cached briefly. Built here, before
	// the browser-auth routes, because the single sign-on sign-in page renders
	// the brand too. The bootstrap route and the admin routes below share it.
	brandingResolver := cfg.Branding
	if brandingResolver == nil {
		brandingResolver = v2branding.NewResolver(v2branding.ResolverConfig{
			PackPath: cfg.BrandPackPath,
			Pool:     cfg.Pool,
		})
	}

	// Browser-facing OIDC session lifecycle. Legacy form authentication is not
	// mounted because auth_core__user has no password credential columns; the
	// previous prototype queried columns that do not exist in the legacy schema.
	//
	// The routes are under `/auth/`; see auth_paths.go.
	if cfg.SessionHandler != nil {
		// The security notice under the form (ADR-0058 E0.13) is read from
		// the security_signals section; without a pool it is the default.
		chooser := newSSOChooser(cfg.OIDCHandler, cfg.SAMLHandler, brandingResolver,
			platformconfig.NewSecurityDisclosureReader(cfg.Pool))
		mountSSOBrowserRoutes(r, ssoPaths, cfg.SessionHandler, cfg.OIDCHandler, cfg.SAMLHandler, chooser)
	}

	// Static file serving for application icons (root level, as the legacy
	// runtime served them)
	iconDir := os.Getenv("ICON_DATA_DIR")
	if iconDir == "" {
		iconDir = "/data/static/application_icon"
	}
	toolIconDir := os.Getenv("TOOL_ICON_DATA_DIR")
	if toolIconDir == "" {
		toolIconDir = "/data/static/elitea_static-main/tool_icons"
	}
	r.Handle("/app/application_icon/*", http.StripPrefix("/app/application_icon/", http.FileServer(http.Dir(iconDir))))
	r.Handle("/app/application_tool_icon/*", http.StripPrefix("/app/application_tool_icon/", http.FileServer(http.Dir(toolIconDir))))

	// S20b: serves what coreHandler.UploadIcon (mounted further below, S9
	// object-store-backed) writes — public/unauthenticated for the same
	// reason as the two routes above: a browser <img src="..."> carries no
	// Authorization header.
	r.Get("/icons/{projectID}/{filename}", v2core.DownloadIcon(cfg.ObjectStore))
	// Agent avatar pack media (ADR-0050 decision 6): public for the same
	// reason as /icons. Content-addressed under the project's agent-media
	// bucket; every object passed agentmedia.Inspect before it was stored.
	// Under /api/ so every edge already forwards it, like brand assets.
	r.Get(v2agentmedia.DownloadPath, v2agentmedia.Download(cfg.ObjectStore))
	r.Head(v2agentmedia.DownloadPath, v2agentmedia.Download(cfg.ObjectStore))
	// Social avatar: serves what CurrentSocialAvatar's upload handler writes,
	// public/unauthenticated for the same reason as /icons above.
	r.Get(v2social.CurrentAvatarDownloadPath, v2social.DownloadAvatar(cfg.ObjectStore))
	// The UI loads branding before a browser session exists, so this exact
	// static bootstrap route must remain public in both current-main and PoV.
	//
	// brandingResolver is built above the browser-auth routes. The admin
	// routes below invalidate the same resolver on a save.
	brandingHandler := v2branding.NewHandler(v2branding.Config{
		Resolver:     brandingResolver,
		PublicOrigin: cfg.PublicOrigin,
	})
	// A nil *Composer must stay a nil INTERFACE for the With* options to
	// recognise "no mailer"; a typed nil inside the interface would pass
	// their check and panic on first use.
	var (
		adminMailer    admin.Mailer
		inviteMailer   v2core.InviteMailer
		decisionMailer v2moderation.DecisionMailer
	)
	if cfg.Mailer != nil {
		adminMailer, inviteMailer, decisionMailer = cfg.Mailer, cfg.Mailer, cfg.Mailer
	}
	brandingPackages := cfg.BrandingPackages
	r.Get("/api/v2/branding/bootstrap.js", brandingHandler.Bootstrap)
	r.Head("/api/v2/branding/bootstrap.js", brandingHandler.Bootstrap)
	// The same resolved pack as JSON, with absolute references, for clients
	// that are not a browser on this origin (ADR-0025 decision 2). Public for
	// the same reason as the bootstrap script: it is the brand a sign-in
	// screen renders, before any credential exists.
	r.Get(v2branding.PackJSONPath, brandingHandler.PackJSON)
	r.Head(v2branding.PackJSONPath, brandingHandler.PackJSON)
	// The discovery document (ADR-0025 decision 1): what a client given only
	// this deployment's origin needs before it signs in. Root-mounted under
	// /.well-known/ (RFC 8615), above the Auth group like the routes around
	// it, and forwarded by every browser edge as an exact path.
	//
	// The native authorization server (ADR-0025 WP2) is mounted first, because
	// the discovery document reports its endpoints. Its five routes are
	// root-mounted siblings of /api/v2 like the bootstrap script, so the
	// group's JSON 401 never reaches the two browser pages; `continue` and
	// `decision` authenticate with the SAME credential set the group uses,
	// through apimw.BrowserSignInRequired. Each route answers 404 while no
	// client is registered.
	nativeDiscovery := cfg.NativeAuth
	nativePolicy := cfg.NativePolicy
	if nativePolicy == nil {
		var registered nativepolicy.Clients
		if cfg.NativeClients != nil {
			registered = cfg.NativeClients
		}
		nativePolicy = nativepolicy.New(cfg.Pool, registered)
	}
	nativeTokenDecorator := cfg.NativeTokenDecorator
	if nativeTokenDecorator == nil {
		nativeTokenDecorator = nativePolicy.Decorate
	}
	clientPolicySource := cfg.ClientPolicy
	if clientPolicySource == nil {
		clientPolicySource = nativePolicyDiscovery{policy: nativePolicy}
	}
	// Main's own route table for the client telemetry route's request
	// breadcrumbs: bound to the composed router before it is returned.
	telemetryRoutes := v2telemetry.NewRouteTable()
	// The per-address limit keys on the one caller-address resolver every
	// plane shares (SCIM, native sign-in, the sign-on limiter; its name is
	// historical), built from the platform's trusted proxy CIDRs. Without
	// them it resolves nothing and only the per-user limit applies:
	// RemoteAddr behind an undeclared proxy is the proxy, and keying on it
	// would put every user behind one shared bucket.
	var telemetryAddresses v2telemetry.ClientAddresses
	if cfg.SCIMClientAddresses != nil {
		telemetryAddresses = cfg.SCIMClientAddresses
	}
	// The content security policy report route (ADR-0058 E9.9a): public,
	// root-mounted beside the branding bootstrap, because a browser posts a
	// report without credentials. It always answers 204, reads at most
	// 8 KiB, and offers each valid report's signal to the buffer's
	// pre-authentication budget, keyed by the trusted-proxy client key.
	r.Post("/api/v2"+v2telemetry.CSPPath, v2telemetry.NewCSP(v2telemetry.CSPConfig{
		Signals:   cfg.CSPSignals,
		ClientKey: cfg.AccessRefusalClientKey,
	}).Report)
	var nativeHandler *nativeapi.Handler
	if cfg.NativeClients != nil && cfg.NativeStore != nil {
		var nativeAddresses nativeapi.ClientAddresses
		if cfg.SCIMClientAddresses != nil {
			nativeAddresses = cfg.SCIMClientAddresses
		}
		nativeHandler = nativeapi.New(nativeapi.Config{
			Registry:      cfg.NativeClients,
			Store:         cfg.NativeStore,
			PublicOrigin:  cfg.PublicOrigin,
			Pages:         browserauth.NewNativePages(brandingResolver),
			Authenticate:  apimw.Auth(baseAuth),
			Addresses:     nativeAddresses,
			Audit:         auditRecorder,
			SecureCookies: cfg.NativeSecureCookies,
			Decorate:      nativeTokenDecorator,
			// The same rule the API group's ClientVersion gate applies.
			MinimumClientVersion: nativePolicy.MinimumFor,
			FormApprovalRefused:  nativeFormApprovalRefused(cfg.Pool),
			Consent:              codingconsent.New(adminMCPConsent(permissionResolver), cfg.Pool),
			CodingConsentMaxAge:  func(ctx context.Context) time.Duration { return codingclients.Settings(ctx).ConsentMaxAge },
			MetadataDocuments:    clientMetadataDocuments(),

			Permissions:            permissionResolver,
			RecordAgentClientSaved: signalconfig.RecordAgentClientSavedTx,
		})
		r.Group(func(r chi.Router) {
			r.Use(apimw.NoStore)
			nativeHandler.Mount(r)
		})
		if nativeDiscovery == nil {
			nativeDiscovery = nativeHandler
		}
	}
	discoveryHandler := v2discovery.NewHandler(v2discovery.Config{
		ServerVersion:  buildinfo.Version,
		DeploymentKind: cfg.DeploymentKind,
		PublicOrigin:   cfg.PublicOrigin,
		Brand:          brandingResolver,
		NativeAuth:     nativeDiscovery,
		ClientPolicy:   clientPolicySource,
		Attachments:    discoveryAttachmentPolicy(v2convs.CurrentAttachmentLimits(cfg.AttachmentExtensions)),
	})
	r.Get(v2discovery.Path, discoveryHandler.ServeHTTP)
	r.Head(v2discovery.Path, discoveryHandler.ServeHTTP)
	// The agent assertion issuer's public documents (issue 1153). Public
	// for the same reason as discovery: a relying party fetches them with
	// no credential, and they carry public keys and URLs only.
	if cfg.AgentAssertionWellKnown != nil {
		r.Get(eliteanative.JWKSPath, cfg.AgentAssertionWellKnown.ServeJWKS)
		r.Get(eliteanative.MetadataPath, cfg.AgentAssertionWellKnown.ServeMetadata)
	}
	// Governed MCP (issue 1123): the MCP endpoint's RFC 9728 metadata and
	// Main's Client ID Metadata Document. Public for the same reason: an
	// MCP client or a remote authorization server reads them before it
	// holds any credential, and they carry URLs only.
	// The documents of the project MCP server and the model endpoint, and
	// the authorization server's, are mounted with them (coding_discovery.go).
	codingDiscovery := newCodingDiscovery(cfg)
	mountCodingDiscovery(r, cfg, codingDiscovery)
	if cfg.GovernedMCPOutbound != nil {
		r.Get(governedmcp.ClientMetadataPath, cfg.GovernedMCPOutbound.ServeClientMetadata)
	}
	// Uploaded brand assets (ADR-0024 decision 3): public for the same
	// reason as /icons — <img src>, <link rel="icon"> and @font-face fetches
	// carry no credential. Content-addressed and immutable; the route
	// applies the icon route's hardening to every object it serves.
	brandingAssets := v2branding.NewAssetStore(cfg.ObjectStore)
	r.Get(v2branding.AssetPathPrefix+"{kind}/{file}", brandingAssets.Download)
	r.Head(v2branding.AssetPathPrefix+"{kind}/{file}", brandingAssets.Download)

	// Share a conversation by link — the ANONYMOUS half.
	//
	// It is registered HERE, on the root mux, for one reason: everything below
	// `r.Group(...)`/`r.Use(apimw.Auth(...))` is authenticated, and these two
	// routes must not be. This is the same placement /icons, the social avatar
	// download and the branding bootstrap already use — a route mounted above
	// the Auth group, not a bypass threaded through it. There is deliberately
	// no "skip auth for this path" branch inside the middleware: a path-matching
	// exemption is a second, weaker copy of the routing table, and the first
	// time the two disagree the exemption wins.
	//
	// The paths carry their full /api/v2 prefix because they are siblings of
	// the /api/v2 subrouter rather than children of it. Chi allows that (the
	// branding bootstrap above does the same), and it is what keeps the URL the
	// SPA already speaks.
	mountSharedChatAnonymousRoutes(r, cfg)

	// The INBOUND pipeline trigger — issue 192.
	//
	// Registered HERE, on the root mux, for exactly the reason the two routes
	// above are: everything below `r.Group(...)`/`r.Use(apimw.Auth(...))` is
	// authenticated, and this route must not be. Its only credential is the
	// per-pipeline secret, compared in constant time against a digest stored
	// beside the row; see internal/api/v2/pipelinetriggers for the four
	// authorization rules and for why nothing the caller sends selects a
	// tenant.
	//
	// It carries its full /api/v2 prefix because it is a SIBLING of the
	// /api/v2 subrouter rather than a child of it, which is what keeps the URL
	// an external system was given stable.
	if cfg.PipelineTriggers != nil {
		// The ADDRESS OF A LEGACY TRIGGER ended with the GUID switch
		// (ADR-0069, issue 4561). Every shape of it, with any method, gets
		// the one refusal of the hooks route and nothing else: no lookup, no
		// hint, no redirect, and never the web app.
		r.HandleFunc(v2pipelinetriggers.OldAddressRoot, cfg.PipelineTriggers.OldAddress)
		r.HandleFunc(v2pipelinetriggers.OldAddressPath, cfg.PipelineTriggers.OldAddress)
		// The inbound WEBHOOK (ADR-0069): the same mount and the same rule,
		// but the address is the id of the webhook alone. It names no project;
		// the directory says which one (webhook_inbound.go). The provider
		// suffix is a second registration here too, for the reason above.
		r.Post(v2pipelinetriggers.WebhookPath, cfg.PipelineTriggers.Webhook)
		r.Post(v2pipelinetriggers.WebhookProviderPath, cfg.PipelineTriggers.Webhook)
	}

	// Served API docs (S251): the legacy shared plugin's openapi/swagger-ui
	// routes had no Go counterpart at all — public/unauthenticated like the
	// branding bootstrap above, since API documentation predates any session.
	openapiDocsHandler := v2openapidocs.NewHandler()
	r.Get("/api/openapi.yaml", openapiDocsHandler.Spec)
	r.Get("/api/openapi.json", openapiDocsHandler.SpecJSON)
	r.Get("/api/docs", openapiDocsHandler.UI)
	r.Get(v2openapidocs.DocsScriptPath, openapiDocsHandler.Script)

	// Admin UI SPA — serves the admin panel with server-side config injection
	if cfg.AdminUI != nil {
		adminUIHandler := adminui.NewHandler(*cfg.AdminUI)
		r.Mount(cfg.AdminUI.BasePath, adminUIHandler.Routes())
	}

	// Strip doubled /api/v2/api/v2/... prefix caused by admin_ui RTK Query
	// baseUrl + explicit V2_BASE prefix in projectsApi/configurationApi/serviceDescriptorsApi
	r.HandleFunc("/api/v2/api/v2/*", func(w http.ResponseWriter, req *http.Request) {
		req.URL.Path = strings.TrimPrefix(req.URL.Path, "/api/v2")
		req.URL.RawPath = ""
		r.ServeHTTP(w, req)
	})

	// Artifacts (S11): mounted here, outside the /api/v2 group below, on its
	// own Auth-wrapped subrouter so it never inherits that group's JSON
	// compression.
	artifactResolver := cfg.ArtifactPermissionResolver
	if artifactResolver == nil {
		artifactResolver = permissionResolver
	}

	// projectPermission gates one route on the named legacy permission,
	// resolved in DEFAULT mode against the {projectID} path segment.
	//
	// It is declared HERE, above every group that uses it, rather than inside
	// /elitea_core where #302 first wrote it. /notifications, /context_manager
	// and the /admin project listings are SIBLINGS of that group, not children,
	// so a helper local to it could not reach them — and each of those groups
	// names {projectID} in every path and then reads that project's rows.
	//
	// cfg.ProjectPermissionResolver overrides the live resolver for the route
	// tests, exactly as cfg.ArtifactPermissionResolver does above. Production
	// leaves it unset and gets permissionResolver. It is resolved through a
	// local for the reason the /elitea_core note gives:
	// TestNilGatedRouterFieldsAreWiredOrDeclared reads this file as TEXT and
	// treats a nil-comparison against a config field as a gate that decides
	// REGISTRATION. These two decide only the authorization answer; the same
	// routes register either way.
	coreResolver := cfg.ProjectPermissionResolver
	if coreResolver == nil {
		coreResolver = permissionResolver
	}
	projectPermission := func(permission string) func(http.Handler) http.Handler {
		return apimw.RequireResolvedPermissions(
			coreResolver, platformauth.PermissionModeDefault, permission)
	}
	// Who may follow a security signal detail's evidence reference
	// (ADR-0058 E5.4b): runs.evidence.read on the surface of the detail,
	// the gate of that surface's resolve route.
	centralEvidenceRead := v2security.HoldsCentral(apimw.HoldsPermissionIn(permissionResolver,
		platformauth.PermissionModeAdministration, v2security.PermissionEvidenceRead))
	projectEvidenceRead := v2security.HoldsInProject(apimw.HoldsPermissionIn(coreResolver,
		platformauth.PermissionModeDefault, v2security.PermissionEvidenceRead))
	// requireAnalyticsEnabled gates the `/analytics*` HTTP surface on the same
	// `analytics_enabled` platform_config flag the admin Features page's
	// Analytics section writes (config_schemas.go's analyticsSection) and
	// GET /elitea_core/platform_settings/… reads for the Settings > Analytics
	// tab (eliteacore/platform_flags.go's analyticsFlags).
	//
	// This is the server-side half of that switch, in the shape of
	// eliteacore's requireMCPEnabled: hiding the tab alone would leave every
	// one of these routes open to a client that kept a URL and never asked the
	// UI. A load error is read as ENABLED, the same permissive direction every
	// other flag read in platformconfig takes — a database hiccup here must
	// not silently take Analytics offline for every deployment.
	requireAnalyticsEnabled := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			values, err := platformconfig.Load(r.Context(), cfg.Pool, platformconfig.SectionAnalytics)
			enabled := true
			if err == nil {
				enabled = values.Bool(platformconfig.KeyAnalyticsEnabled, true)
			}
			if !enabled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"Analytics is disabled on this deployment"}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	// The configurations handler, built ONCE and mounted twice: on
	// /api/v2/configurations for the project-scoped compatibility surface, and
	// on /api/v2/console/gateway/providers for the platform-wide provider surface
	// (internal/api/v2/configurations/global_providers.go).
	//
	// One construction, so the vault sealer, the provider admission and the
	// public project id cannot differ between the two. A second NewHandler is
	// how one surface acquires a vault the other lacks and starts storing
	// api_keys in plaintext rows every tenant can read.
	//
	// `WithPublicProjectID` had NO caller before this, and its own doc comment
	// said so: the list response's `shared` block — the one that shows a project
	// which platform credentials it may use — was empty in every default
	// install, because the option was applied only inside a feature-flagged
	// branch. It resolves from the same helper the Project middleware uses, so
	// the two cannot disagree about which schema holds the shared rows.
	// The Microsoft Default app registry (ADR-0057 decision 5, shared migration
	// 0255): the credential check resolves a credential's `oauth_app_id` through
	// it, and the admin routes and the credential form's offers read the same
	// store and resolver, composed once here. Both are nil without a database or
	// the vault master key: the check then refuses an app reference, the admin
	// routes answer 503 and the form offers only Custom app.
	microsoftStore, microsoftResolver := microsoftAppRegistry(cfg.Pool)
	configurationOptions := []v2configs.Option{}
	if microsoftResolver != nil {
		configurationOptions = append(configurationOptions, v2configs.WithMicrosoftApps(microsoftResolver))
	}
	configurationsHandler := v2configs.NewHandler(
		cfg.Pool,
		append([]v2configs.Option{
			v2configs.WithPermissionResolver(coreResolver),
			v2configs.WithConnectionChecker(cfg.ConfigConnectionChecker),
			v2configs.WithProviderAdmission(cfg.ConfigProviderAdmission),
			v2configs.WithStoredConfigurationResolver(cfg.ConfigStoredResolver),
			v2configs.WithSecretSealer(configurationSecretSealer(cfg.Pool)),
			v2configs.WithPublicProjectID(apimw.PublicProjectID()),
			v2configs.WithOAuthDiscoveryGuard(mcpAuthorizationEgressGuard(cfg)),
			v2configs.WithModelDefaults(cfg.PlatformModelDefaults),
			v2configs.WithCredentialChanges(cfg.CredentialChanges),
		}, configurationOptions...)...,
	)
	// The Microsoft sign-in (ADR-0057 decision 6, shared migration 0257). The
	// callback is the one https redirect URI an Entra app registers, for web,
	// desktop and mobile. It is PUBLIC by design: on desktop and mobile it runs
	// in the system browser, which holds no session, and on web in a popup that
	// may belong to a victim. It attaches nothing to anyone: it parks the result
	// as a handoff, and only the person who started the sign-in can redeem it
	// over the authenticated routes below. Without the database, the vault master
	// key or an https public origin the handler answers 503.
	microsoftLogin := microsoftLoginHandler(cfg, microsoftLoginService(cfg, configurationsHandler, microsoftResolver))
	r.Group(func(r chi.Router) {
		r.Use(apimw.NoStore)
		r.Get(v2microsoftlogin.CallbackPath, microsoftLogin.Callback)
	})
	artifactHandler := cfg.ArtifactHandler
	if artifactHandler == nil {
		artifactHandler, _ = newArtifactHandler(cfg)
	}
	// Declared at function scope (not inside the "Conversations" block below,
	// where it used to live) so the Support Assistant mount can reuse this
	// EXACT instance for its own attachment routes (issue #625 item 2) —
	// the same object store, the same attachment metadata tables, the same
	// AddAttachments code, not a second implementation of any of them.
	var convHandler *v2convs.Handler
	authenticate := apimw.Auth(baseAuth)
	// The API group's post-authentication gates, built ONCE and applied to
	// every /api/v2 surface that authenticates a user: the group below, the
	// artifact routes, and the root-mounted reviewed routes
	// (mountReviewedProductionRoutes), which carry their own Auth. One
	// maintenance gate means one cached switch, so a window opens and closes
	// on every surface at the same moment.
	//
	// Maintenance, immediately AFTER authentication and before anything
	// that does work. The ordering is load-bearing. It has to be after Auth,
	// because the only caller it admits is one whose administration
	// permissions can be resolved, and that needs a principal on the
	// context. It has to be above everything that does work, so a refused
	// request reaches no handler.
	//
	// The minimum client version (ADR-0025 WP4), directly AFTER Maintenance:
	// a 503 ("come back later") is the truer answer during a window than a
	// 426 ("upgrade"). After Auth, because only a caller authenticated by a
	// NATIVE access token is gated (coordinator decision 13); PAT and cookie
	// callers pass whatever they send.
	var nativeClientForToken func(context.Context, string) (string, bool, error)
	if cfg.NativeAccess != nil {
		nativeClientForToken = cfg.NativeAccess.ClientID
	}
	// The routes an administration-mode gate decides, which a holder of a
	// narrow administration permission keeps during a maintenance window
	// (ADR-0059 R0.4b). Marked from the finished router, at the end of this
	// function.
	administrationRoutes := &administrationGatedRoutes{}
	// The token rule of the action table (ADR-0059 R1.2b,
	// token_critical_actions.go): below Audit, so a refusal is recorded, and
	// above the route gates. Marked from the finished router with the routes
	// above.
	tokenRule := &tokenCriticalActions{resolver: permissionResolver}
	// What an elevation cannot do (ADR-0059 R2.8a,
	// elevation_restrictions.go): below the token rule, in the same place
	// and for the same reasons, and marked from the same finished router.
	// A critical action it admits is announced in the transaction of the
	// change (R2.8b), with the security audit appender of the access events.
	elevationRule := &elevationRestrictions{resolver: permissionResolver, announcer: &adminaccess.CriticalAnnouncer{
		Appender: accessevent.DefaultAppender("elitea-main/admin"), Now: time.Now,
	}}
	// The reason of a dangerous action (ADR-0059 R3.8a,
	// middleware/reason.go): below the elevation rule, in the same place and
	// for the same reasons, and marked from the same finished router.
	// The sealed break-glass sign-in page (ADR-0059 R2.7b): behind the same
	// controls as every route that starts an elevation.
	mountSealedSignIn(r, cfg, elevationRule)
	reasonRule := apimw.NewReasonCheck(reasonCallerCheck(permissionResolver))
	// Recent authentication for a critical action (ADR-0059 R4.1,
	// critical_action_reauth.go): below the elevation rule and above the
	// reason check, in the same place and for the same reasons, and marked
	// from the same finished router.
	reauthRule := &criticalActionReauth{}
	clientVersionGate := apimw.ClientVersion(apimw.ClientVersionConfig{
		MinimumFor:           nativePolicy.MinimumFor,
		NativeClientForToken: nativeClientForToken,
	})
	apiGates := []func(http.Handler) http.Handler{
		apimw.Maintenance(apimw.MaintenanceConfig{
			Pool:                cfg.Pool,
			State:               cfg.MaintenanceState,
			Resolver:            permissionResolver,
			AdministrationRoute: administrationRoutes.decides,
		}),
		clientVersionGate,
	}
	// A system application (the evaluation code scorer, issue 4128) is nobody's
	// to reach by id: every route that names an application or one of its
	// versions answers 404 for it, as for an id that does not exist. After
	// authentication and the project membership gate, so a non-member is
	// refused as before and reads nothing of the tenant.
	if cfg.Pool != nil {
		// Read through a local, as the project gate below does: this decides
		// the answer, never which routes are registered.
		systemAccessQuerier := cfg.ProjectAccessQuerier
		systemAccess := apimw.RequireProjectAccess(cfg.Pool)
		if systemAccessQuerier != nil {
			systemAccess = apimw.RequireProjectAccessWith(systemAccessQuerier)
		}
		apiGates = append(apiGates, apimw.RefuseSystemApplications(r, dbrepos.NewSystemApplications(cfg.Pool), systemAccess))
	}
	mountArtifactRoutes(r, ArtifactDeps{
		Handler:      artifactHandler,
		Authenticate: authenticate,
		Resolver:     artifactResolver,
		Gates:        apiGates,
		// The worker's five artifact routes also admit a governed run's
		// run token, in the project the route names only (#1461).
		RunTokenAuthenticate: apimw.Auth(withRunTokens(runTokenScope(cfg.RunTokens, runtoken.AudienceArtifacts, artifactRouteProject))),
	})
	// The plans agents make: written by the MCP endpoint, confirmed and applied on
	// the plan pages of the console (/console/plans/{planID} below).
	var adminPlans *plans.Service
	if cfg.NativeClients != nil && cfg.NativeStore != nil {
		adminPlans = mountAdminMCP(r, cfg, auditRecorder, clientVersionGate, permissionResolver, brandProductName(brandingResolver))
	}
	// Construct these collaborators before either route family is mounted.
	// The REST toolkit surface, the internal MCP toolkit builder and the MCP
	// admin/runtime paths must all read the same durable catalogue.
	prebuiltMCPStore := mcpregistry.NewPrebuiltStore(cfg.Pool)
	// One cleanup journal serves the toolkit handler (a toolkit delete), the
	// user-deleting handlers (a user's personal memories) and SCIM (a group
	// withdrawal), and the process's reconciler drains it.
	var cleanupJournal *toolkitcleanup.Journal
	var memoryUserJournal cleanupjournal.MemoryUserJournal
	if cfg.Pool != nil {
		cleanupJournal = newToolkitCleanupJournal(cfg)
		memoryUserJournal = cleanupJournal
		if cfg.OnToolkitCleanupJournal != nil {
			cfg.OnToolkitCleanupJournal(cleanupJournal)
		}
	}
	// The connector catalogue gate and the approval queue (ADR-0044
	// decision 1, #1501). Without a pool both stay nil: the gate is open and
	// the request routes answer 503.
	connectorGate, connectorRequests, err := dbrepos.ComposeConnectorGate(cfg.Pool, cfg.CatalogueGoverned)
	if err != nil {
		slog.Error("connector catalogue: compose the gate", "err", err)
	}
	// One Auto-discovery gate for the capability answer, the project switch and
	// the item switches, so an item switch forgets the answer this process
	// gave (ADR-0080).
	chatDiscoveryGate := newChatDiscoveryGate(cfg.Pool, cfg.SuspensionState, cfg.DiscoveryToolkits)
	var itemDiscoveryFlush v2itemdiscovery.Flusher
	if chatDiscoveryGate != nil {
		itemDiscoveryFlush = chatDiscoveryGate
	}
	itemDiscovery := v2itemdiscovery.NewHandler(cfg.Pool, auditRecorder, itemDiscoveryFlush)
	toolkitHandler := newToolkitHandler(cfg, prebuiltMCPStore, cleanupJournal, connectorGate, chatDiscoveryGate)
	// The governed provider bridge's two toolkit reads (#4015): bound, not
	// mounted. The scope names the run token's provider-tools audience and
	// the path's project, so the token reads only its own project here.
	cfg.GovernedProviderToolkits.bind(governedProviderToolkitRoutes(
		withRunTokens(runTokenScope(cfg.RunTokens, runtoken.AudienceProviderTools, artifactRouteProject)),
		projectPermission, toolkitHandler))
	// The platform MCP vault and eliteacore handler are constructed here rather
	// than inside /api/v2 because both REST and the root-mounted internal MCP
	// server consume them. One instance keeps project-context validation and
	// prebuilt-MCP catalogue behavior identical on both transports.
	prebuiltMCPVault := v2secrets.NewHandler(
		cfg.Pool,
		v2secrets.WithPlatformDefaultSecretPolicy(cfg.Pool),
		v2secrets.WithPermissionResolver(permissionResolver),
		v2secrets.WithCredentialChanges(cfg.CredentialChanges),
	)
	// Agent releases (ADR-0040 decision 2): publish records one, unpublish
	// withdraws them, and the release routes below read and roll back.
	// NewAgentReleases fails only without a pool; the store then stays nil
	// and the release routes answer 503.
	var agentReleases *dbrepos.AgentReleases
	if cfg.Pool != nil {
		agentReleases, _ = dbrepos.NewAgentReleases(cfg.Pool)
	}
	// Agent lifecycle governance (ADR-0040 decisions 1, 3, 5 and 6): the
	// publish route asks it whether the agent's tier allows a direct
	// publish, and a change request's final approval publishes through
	// the publish handler. Without a pool the store stays nil and the
	// lifecycle routes answer 503.
	var agentLifecycle *dbrepos.AgentLifecycle
	if cfg.Pool != nil {
		var lifecycleGate agentlifecycle.ReleaseGate = agentlifecycle.NoGate{}
		if cfg.ReleaseGate != nil {
			lifecycleGate = releasegate.LifecycleGate{Gate: cfg.ReleaseGate}
		}
		agentLifecycle, _ = dbrepos.ComposeAgentLifecycle(cfg.Pool, lifecycleGate, cfg.SuspensionChanged)
	}
	// Delegation grants of composition edges (ADR-0044 amendment 1): the grant
	// store records a governed grant's change request through the lifecycle
	// store, and the lifecycle store's final approval approves the grant
	// through it. The attach path proposes grants in its own transaction.
	// Without a pool the routes and the attach hook are absent.
	delegationService := cfg.DelegationGrants
	var delegationHook v2core.DelegationGrantHook
	// importDelegations is the delegation use case the team import's setup
	// step proposes and approves grants through; nil leaves the grants to
	// the sync that runs after a save.
	var importDelegations v2core.ImportDelegations
	// driftTrigger asks for a drift check of a project after a write that can
	// change a callee agent (story S4); nil without the grant store.
	var driftTrigger func(projectID objectids.ProjectID, actorID objectids.UserID)
	var delegationReview admin.DelegationReviewSource
	if delegation := composeDelegationGrants(cfg, agentLifecycle, permissionResolver); delegation != nil {
		delegationHook = delegation.store
		delegationReview = adminDelegationReview{queue: delegation.store, scan: delegation.edges}
		driftTrigger = func(projectID objectids.ProjectID, actorID objectids.UserID) {
			delegation.trigger.ProjectChangedBy(projectID, actorID)
		}
		if cfg.DelegationMigrationEnabled {
			delegation.startMigration()
		}
		if delegationService == nil {
			delegationService = delegation.service
		}
		importDelegations = delegation.service
	}
	// Run step records (ADR-0042, #1499): without a pool the store stays
	// nil and the routes answer 503; without an object store the stored
	// content of a step answers 503 while its record still reads.
	// The blocked notice settings of this replica's notices route (ADR-0058
	// E6.1b): one cache, read by the route and dropped by a security_signals
	// save (admin.WithSecurityNoticeCache).
	securityNotice := platformconfig.NewSecurityNoticeReader(cfg.Pool)
	var runEvidence *v2runevidence.Handler
	var evidenceReferences *v2runevidence.ReferenceHandler
	{
		var steps *dbrepos.RunSteps
		if cfg.Pool != nil {
			steps, _ = dbrepos.ComposeRunSteps(cfg.Pool)
			// A re-anchored run chain verifies from its link (ADR-0058 E4.15b).
			steps = steps.WithChainLinkKeys(cfg.ChainLinkKeys)
		}
		var content runevidence.ContentStore
		if cfg.ObjectStore != nil {
			if objects, err := storage.NewRunEvidenceContent(cfg.ObjectStore); err == nil {
				content = objects
			}
		}
		// The blocked notices read the security_signals section (ADR-0058 E6.1b).
		runEvidence = v2runevidence.NewHandler(steps, content,
			v2runevidence.WithNoticeSettings(securityNotice))
		evidenceReferences = newEvidenceReferenceHandler(cfg, steps, content, permissionResolver, coreResolver)
	}
	// The run caps (ADR-0041 decision 3), built once: the version save, the
	// two import routes and the override route below share them.
	runCaps := newRunCapsServices(cfg.Pool, cfg.RunCapsCache)
	// Tells a user another user added to a chat or a project (issues 3706,
	// 3707): the conversations, project-invite and bulk-invite routes.
	var membershipNotifier *dbrepos.MembershipNotificationRepo
	if cfg.Pool != nil {
		membershipNotifier = dbrepos.NewMembershipNotificationRepo(cfg.Pool)
	}
	coreHandler := v2core.NewHandler(
		cfg.Pool,
		v2core.WithRunCapsChecker(runCaps.checker),
		v2core.WithReleases(agentReleases),
		v2core.WithPublishGovernor(agentLifecycle),
		v2core.WithListingSuspender(v2core.NewListingSuspender(cfg.SuspensionService)),
		v2core.WithMemoryUserJournal(memoryUserJournal),
		v2core.WithPermissionResolver(permissionResolver),
		v2core.WithForkCreatePermissions(func(r *http.Request, permission string) (bool, error) {
			return apimw.HoldsResolvedPermission(coreResolver, platformauth.PermissionModeDefault, permission)(r)
		}, os.Getenv("FEATURE_FLAG_TOOLKIT_PROJECT_ACCESS") != "false"),
		v2core.WithMaintenanceState(cfg.MaintenanceState),
		v2core.WithObjectStore(cfg.ObjectStore),
		v2core.WithInviteMailer(inviteMailer),
		v2core.WithMembershipNotifier(membershipNotifier),
		v2core.WithPrebuiltMCPCatalogue(prebuiltMCPStore, prebuiltMCPVault),
		v2core.WithMCPHeaderSecrets(mcpHeaderSecrets(prebuiltMCPVault, cfg.Pool != nil)),
		v2core.WithImportSecretSealer(configurationSecretSealer(cfg.Pool)),
		v2core.WithToolkitSettingsExporter(toolkitHandler),
		v2core.WithToolkitTypeChecker(toolkitHandler),
		v2core.WithDelegatedAuthToolkitSettingsResolver(cfg.DelegatedAuthToolkitSettings),
		v2core.WithMCPDCRClients(mcpOAuthClientStore(cfg.Pool)),
		v2core.WithMCPDelegatedTokens(mcpOAuthTokenStore(cfg.Pool)),
		v2core.WithMCPAuthorizationEgressGuard(mcpAuthorizationEgressGuard(cfg)),
		v2core.WithMCPEgressGuard(mcpEgressGuard()),
		v2core.WithCostBudgets(cfg.GatewayStatus != nil),
		v2core.WithArtifactImageHosts(cfg.ArtifactImageHosts),
		v2core.WithEvents(cfg.DomainEvents),
		v2core.WithPublishAIValidation(publishAIValidator(cfg.PredictCompleter)),
		v2core.WithConnectorGate(connectorGate),
		v2core.WithWorkforceManagerCheck(apimw.HoldsPermissionIn(coreResolver, platformauth.PermissionModeDefault, v2agentworkforce.ManagePermission)),
		v2core.WithDelegationGrants(delegationHook),
		v2core.WithImportModelCatalog(cfg.AgentImportModels),
		v2core.WithChainLinkKeys(cfg.ChainLinkKeys),
		// Issue 3721: the version validator's toolkit_errors use the toolkit
		// page's own credential check, from the one configurations handler.
		v2core.WithToolkitCredentialChecker(configurationsHandler),
	)
	// The setup step of a team import (issue 4113). Each part is composed only
	// when it exists: a typed nil would read as a composed part.
	if importDelegations != nil {
		v2core.WithImportDelegations(importDelegations)(coreHandler)
	}
	if agentLifecycle != nil {
		v2core.WithImportTierSetter(agentLifecycle)(coreHandler)
	}
	v2core.WithImportToolkitSettings(cfg.ToolkitSettingsDefinitions, cfg.ToolkitSettingsValidator)(coreHandler)
	// The plan and apply of an agent file limit meta.memory.write auto to the
	// agent's tier as the version save does. A nil gate stays out of the
	// interface: a typed nil would read as a gate.
	if gate := newMemoryAutoGate(cfg.Pool); gate != nil {
		v2core.WithMemoryAutoGate(gate)(coreHandler)
	}
	// The import judges a toolkit's type as a save does (#4510): a handler
	// without that rule would import what the toolkits API refuses.
	if !coreHandler.ToolkitTypeCheckerWired() {
		panic("api: the import toolkit type checker is not wired")
	}
	agentLifecycle.ComposePublisher(candidatePublisher{Handler: coreHandler})
	// An approved upgrade or upstream merge is applied by the handler that owns
	// the tenant schema (ADR-0051 decision 4).
	agentLifecycle.ComposeMarketplaceApplier(coreHandler)

	// The MCP server (issue 252). Outside the /api/v2 group for the reasons in
	// mountMCPServerRoutes.
	draftHandler := v2drafts.NewHandler(cfg.PredictCompleter,
		v2drafts.WithAppsRepo(cfg.AppsRepo),
		v2drafts.WithApplicationVersions(cfg.AppsRepo),
		v2drafts.WithSecretNames(prebuiltMCPVault),
		v2drafts.WithCompositionCheck(func(ctx context.Context, projectID string, appID objectids.ApplicationID, versionID objectids.ApplicationVersionID, instructions string) error {
			if cfg.Pool == nil {
				return nil
			}
			return dbrepos.CheckDraftComposition(ctx, cfg.Pool, projectID, appID, versionID, instructions)
		}),
		v2drafts.WithSkillsRepo(cfg.SkillsRepo),
		v2drafts.WithSkillVersions(cfg.SkillsRepo),
		v2drafts.WithPermissions(coreResolver),
		v2drafts.WithToolkitsRepo(v2toolkits.NewPostgresRepository(cfg.Pool)),
		v2drafts.WithAgentVersions(cfg.EvalRunsRepo))
	var folderHandler *v2folders.Handler
	if cfg.FoldersRepo != nil {
		folderHandler = v2folders.NewHandler(cfg.FoldersRepo).WithPool(cfg.Pool)
	}
	if cfg.ConvsRepo != nil {
		models, _ := dbrepos.NewCurrentModelsRepository(cfg.Pool)
		defaults := chatDefaults{vault: prebuiltMCPVault, models: models}
		convHandler = v2convs.NewHandler(cfg.ConvsRepo).
			WithPool(cfg.Pool).
			WithObjectStore(cfg.ObjectStore).
			WithAttachmentStore(newAttachmentStore(cfg.Pool)).
			WithUserContextDefaults(newUserContextDefaults(cfg.Pool)).
			WithContextManagementGate(defaults).
			WithReasoningModels(defaults).
			WithEvents(cfg.DomainEvents).
			WithReadEvents(cfg.ConversationActivity).
			WithAttachmentExtractionWarmer(cfg.AttachmentExtractionWarmer).
			WithNamer(conversationNamer(cfg.PredictCompleter))
		if cfg.Pool != nil {
			convHandler.WithParticipantCandidates(dbrepos.NewParticipantCandidatesRepo(cfg.Pool))
			convHandler.WithMembershipNotifier(membershipNotifier)
		}
		// A refused or narrowed delegation's notice is served with what this
		// viewer may do about it (#2161). A nil reviewer serves it unstamped.
		if reviewer := composeDelegationReviewer(cfg, permissionResolver); reviewer != nil {
			convHandler.WithDelegationReviewer(reviewer)
		}
	}
	mountMCPServerRoutes(
		r, cfg.Pool, permissionResolver, challengeAround(codingDiscovery.Challenge(nativeauth.ResourceProjectMCP), apimw.Auth(withProjectMCPTokens(withInternalOBO(cfg.MCPInternalOBO)))), cfg.MCPAgentStart, cfg.MCPToolkitExecute,
		toolkitHandler, configurationsHandler, coreHandler, prebuiltMCPVault, cfg.CurrentNotificationStore,
		cfg.ToolkitArgumentSchemas, cfg.MCPToolkitRun, personalProjects,
		cfg.InternalConfigurationTools, draftHandler, cfg.ToolkitDiscovery, convHandler, folderHandler,
		cfg.PlatformMCPTools, cfg.GovernedMCPInbound,
		func(ctx context.Context) bool { return codingclients.Settings(ctx).Open(nativeauth.ResourceProjectMCP) },
		cfg.RemoteAgentMCPInbound,
		clientVersionGate,
		cfg.SkillsRepo,
	)

	// SCIM 2.0 provisioning (shared migrations 0096, 0098, 0134).
	//
	// The base URL an operator pastes into their identity provider is
	// `https://<host>/api/v2/scim/v2`, and the OAuth 2.0 token endpoint is
	// `https://<host>/api/v2/scim/oauth/token`.
	//
	// This group sits OUTSIDE the `/api/v2` group below, and that is the point.
	// That group's Auth middleware resolves a USER from a session or a personal
	// access token. A SCIM request runs as a SCIM CLIENT (internal/scimclient):
	// scimapi.Authenticate admits a client credential and refuses a personal
	// access token and a browser session. Until shared migration 0135 the tree
	// was mounted inside that group behind `admin.auth.users`, which tied every
	// identity provider to one person's personal access token.
	//
	// chi matches the longer static prefix first, so `/api/v2/scim/...` reaches
	// this group and never the `/api/v2` catch-all, as `/api/v2/artifacts` does.
	//
	// AUDIT sits BELOW authentication on the SCIM tree, and records only
	// successful issues on the token endpoint. Both are deliberate: the two
	// routes are reachable without a session, and an audit middleware above
	// the credential check would let any anonymous caller write a row to
	// `centry.audit_events` per request. An authenticated SCIM change is
	// recorded with the actor `scim:<client name>`, because a client has no
	// user id.
	//
	// MAINTENANCE MODE is NOT mounted, and this is a decision, not an
	// omission: it admits only callers whose administration permissions
	// resolve, and a SCIM client has none. A push during a maintenance window
	// is therefore answered as on any other day. The SCIM documentation
	// (apps/elitea-docs/src/content/docs/console/authentication.mdx) and
	// the Helm values comment say so; an operator who must freeze the
	// directory pauses provisioning in the identity provider.
	var (
		scimCredentials scimapi.Credentials
		scimTokenIssuer scimapi.TokenIssuer
		scimClientStore admin.SCIMClientStore
	)
	// Interface variables stay nil without a pool. A typed nil *Store in an
	// interface would pass the nil checks and panic on the first request.
	if cfg.Pool != nil {
		store := scimclient.NewStore(cfg.Pool, cfg.SCIMAccessTokenTTL)
		scimCredentials, scimTokenIssuer, scimClientStore = store, store, store
	}
	// The caller-address resolver for the token endpoint's failure limiter.
	// cmd/elitea-main builds it from the deployment's trusted proxy CIDRs on
	// every authentication plane. A nil resolver is valid: the endpoint then
	// verifies every secret before it throttles (internal/api/scim/token.go).
	var scimClientAddresses scimapi.ClientAddresses
	if cfg.SCIMClientAddresses != nil {
		scimClientAddresses = cfg.SCIMClientAddresses
	}
	// The entitlement export (ADR-0044 decision 5, #1501): the read-only
	// SCIM tree at /api/v2/scim/v2/entitlements and the admin CSV/JSON at
	// /api/v2/console/entitlements read the same store. Interface variables
	// stay nil without a pool so both answer 503 rather than panic.
	var (
		scimEntitlements   scimapi.EntitlementSource
		adminEntitlements  v2entitlements.Store
		adminAccessReview  v2entitlements.AccessReviewStore
		entitlementClients scimapi.EntitlementClientAllowlist
	)
	if cfg.Pool != nil {
		store := dbrepos.NewEntitlements(cfg.Pool)
		scimEntitlements, adminEntitlements, adminAccessReview = store, store, store
		// The SCIM tree is opt-in per client: the `entitlement_export`
		// section lists who may read it, read on every request.
		pool := cfg.Pool
		entitlementClients = func(ctx context.Context) ([]objectids.ScimClientID, error) {
			settings, err := platformconfig.LoadEntitlementExportSettings(ctx, pool)
			return settings.SCIMClientIDs, err
		}
	}
	r.Group(func(r chi.Router) {
		r.Use(apimw.NoStore)
		r.With(apimw.Audit(successfulOnlyRecorder(auditRecorder))).
			Method(http.MethodPost, scimapi.TokenPath, scimapi.NewTokenHandler(scimTokenIssuer, scimClientAddresses))
		r.With(
			scimapi.Authenticate(scimCredentials),
			apimw.Audit(auditRecorder),
			scimapi.AnnotateAuditActor,
		).Mount(scimapi.BasePath, scimapi.NewHandler(scimdirectory.NewStore(cfg.Pool).WithMemoryUserJournal(memoryUserJournal)).
			WithEntitlements(scimEntitlements).WithEntitlementClients(entitlementClients).Routes())
	})

	// This group holds the whole JSON API — the `/api/v2` route below is its
	// only member. Compression sits at the top of it, so every handler in the
	// group writes plain JSON and only the outermost layer encodes it.
	r.Group(func(r chi.Router) {
		r.Use(compressJSONResponses())
		// A browser must not keep a copy of an API answer. Nothing here said
		// so, and WebKit reads "nothing" as "decide for yourself" — it served
		// a reloaded page the previous answer for seconds. The middleware's
		// own doc carries the measurement. Handlers that serve something
		// genuinely cacheable still set their own value.
		//
		// It sits ABOVE Auth, not inside the /api/v2 route: the 401, the
		// maintenance 503 and the 426 are per-caller answers too, and the
		// root-mounted reviewed routes (production_router.go) apply it at the
		// same position — in front of their own Auth — so every /api/v2
		// answer carries the directive whichever composition served it.
		r.Use(apimw.NoStore)
		r.Use(apimw.Auth(baseAuth))

		// Maintenance, then the minimum client version, directly after
		// authentication: apiGates (built above, where the ordering is
		// explained) — the same instances the artifact and reviewed routes
		// apply.
		for _, gate := range apiGates {
			r.Use(gate)
		}

		// The audit-trail emitter for `centry.audit_events` — the producer the
		// admin Audit Trail page never had (internal/api/middleware/audit.go
		// carries the four decisions: level, scope, failure policy, retention).
		//
		// Placed here, and this is the only correct place in this chain:
		//
		//   - BELOW Auth, so the row carries the principal. Above it, the
		//     handler's context — where the principal lives — is invisible,
		//     because a context flows down and never back up.
		//   - ABOVE the per-route RBAC gates, so a caller refused a permission
		//     (403) is recorded rather than silently disappearing — which is
		//     the question an audit trail is most often opened to answer.
		r.Use(apimw.Audit(auditRecorder))
		r.Use(tokenRule.middleware)
		r.Use(elevationRule.middleware)
		r.Use(reauthRule.middleware)
		r.Use(reasonRule.Middleware)
		// A write that can change what a callee agent holds asks for the drift
		// check of its delegation grants (ADR-0044 amendment 1, A1.2 rule 3).
		// Below Audit so it sees the final status; it never changes a response.
		r.Use(apimw.DelegationDriftBy(driftTrigger))

		r.Route("/api/v2", func(r chi.Router) {
			// THE GROUP'S OWN "no such route" ANSWER (F3).
			//
			// Auth runs ABOVE this subrouter, so a path nobody registered is
			// already authenticated by the time chi looks for it. That
			// ordering is the contract: an unknown path answers 404 to a
			// caller with a credential and 401 only to one without. A retired
			// path that answers 401 to a logged-in browser is read by the SPA
			// as an expired session, and it opens a fresh OIDC round-trip on
			// every visit to the page that still calls it.
			//
			// What was missing is the BODY. chi's default fallback writes
			// `404 page not found` as text/plain, so the one answer a client
			// cannot parse is the answer it gets for a route that moved. These
			// two make the group's misses typed, like every other error it
			// returns, and chi propagates them into the subrouters mounted
			// below that declare none of their own.
			r.NotFound(func(w http.ResponseWriter, r *http.Request) {
				apierr.WriteStatus(w, http.StatusNotFound, "not found")
			})
			r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
				apierr.WriteStatus(w, http.StatusMethodNotAllowed, "method not allowed")
			})

			mountRuntimeRoutes(r, cfg.RuntimeRoutes)

			// The PRE-BUILT MCP server catalogue (shared migration 0094) and
			// the platform vault its client secrets are sealed into.
			//
			// One store and one vault seam, built once and given to BOTH the
			// admin surface that writes the catalogue and the eliteacore
			// handlers that read it. Building two would let the write path and
			// the read path disagree about which pool they are on — the shape
			// of #128, where a route answered while its backing was never
			// composed.
			//
			// v2secrets.NewHandler is used as the vault here for the same reason
			// projectprovisioning uses it: it is the one type in this service
			// that can open and write a centry vault.
			// The TYPED identity provider definitions (shared migration 0095) —
			// the real surface behind the Configuration page's "Authentication"
			// section. It shares the vault above rather than opening a second
			// one, for the reason stated there: two vault handlers on two pools
			// is how a write path and a read path come to disagree about which
			// database holds the credential.
			identityProviderStore := identityproviders.NewStore(cfg.Pool)

			// The toolkit TYPE availability policy (shared migration 0114) —
			// the store behind `Admin › Toolkits` AND behind the served
			// catalogue's project filter. ONE store for both, so the page and
			// the catalogue cannot disagree about which types a project gets.
			toolkitTypePolicyStore := toolkitcatalogue.NewStore(cfg.Pool)

			// Outbound e-mail settings (gap G7). The SAME vault handler again,
			// for the reason stated above: the SMTP password is sealed into the
			// hidden bucket, and a second handler on a second pool is how the
			// page that seals it and the resolver that reads it come to
			// disagree about which vault holds it.
			emailResolver := cfg.EmailSettings
			if emailResolver == nil {
				emailResolver = emailsettings.NewResolver(
					emailsettings.NewStore(cfg.Pool, prebuiltMCPVault), emailsettings.Settings{}, "")
			}
			// === Auth endpoints ===
			//
			// The token route signs nothing (issue 2961): a new token is v2,
			// and a legacy token is never signed again for display.
			authOptions := []v2auth.Option{
				v2auth.WithPermissionResolver(permissionResolver),
			}
			// The native device registry (ADR-0025 WP3): a user's own
			// devices, with any credential the group accepts. Static
			// routes, so they win over the /auth mount below; 404 while no
			// native client is registered (coordinator decision 4).
			if nativeHandler != nil {
				r.With(nativeHandler.RegisteredOnly).
					Get("/auth/native/devices", nativeHandler.ListDevices)
				r.With(nativeHandler.RegisteredOnly).
					Delete("/auth/native/devices/{deviceID}", nativeHandler.RevokeDevice)
				// The desktop assembler key (ADR-0058 E9.10a): the device's
				// own native session only, never a PAT or a browser.
				r.With(nativeHandler.RegisteredOnly).
					Put("/auth/native/devices/{deviceID}/assembler_key", nativeHandler.RegisterAssemblerKey)
				r.With(nativeHandler.RegisteredOnly).
					Get("/auth/native/devices/{deviceID}/assembler_key", nativeHandler.GetAssemblerKey)
			}
			r.Mount("/auth", v2auth.NewHandler(cfg.Pool, authOptions...).Routes())

			// Client error reports (ADR-0058 §12, E9.1b): any credential that
			// names a client kind (a browser session, a native device
			// session), refused for every other credential and for a kind
			// whose client_telemetry policy is forbidden. The policy is the
			// cached native client policy's, so an admin save applies at
			// once.
			r.Post(v2telemetry.Path, v2telemetry.New(v2telemetry.Config{
				Policy: func(ctx context.Context) (platformconfig.ClientTelemetryPolicy, error) {
					policy, err := nativePolicy.Policy(ctx)
					return policy.Telemetry, err
				},
				Sink:      cfg.ClientTelemetrySink,
				Routes:    telemetryRoutes,
				Addresses: telemetryAddresses,
			}).Report)

			// Project monitoring of agents (ADR-0040 Amendment 1, issue 4129).
			// Each route resolves the caller's permissions in the {projectID}
			// project (default mode): read for admin and editor, manage and
			// consent for admin only; a viewer and a non-member are refused
			// before the handler. The consent route also refuses any caller
			// that is not a browser session.
			if cfg.AgentMonitoring != nil {
				cfg.AgentMonitoring.Mount(r, func(permission string) func(http.Handler) http.Handler {
					return apimw.RequireResolvedPermissions(permissionResolver, platformauth.PermissionModeDefault, permission)
				})
			}

			// Project backup and restore (issue 3920). Every route is gated by one
			// of three project permissions that only the project role admin holds;
			// a restore into a new project also needs the console's create-project
			// right, checked in the handler.
			backups := cfg.ProjectBackups
			if backups == nil {
				backups = composeProjectBackups(cfg, coreHandler, projectProvisioner, projectProvisionerOK, permissionResolver, configurationsHandler)
			}
			if backups != nil {
				backups.Mount(r, func(permission string) func(http.Handler) http.Handler {
					return apimw.RequireResolvedPermissions(permissionResolver, platformauth.PermissionModeDefault, permission)
				})
			}

			// === Projects endpoints ===
			//
			// The resolver is passed into the handler rather than wrapped around
			// the mount: the three group WRITES are gated per route inside
			// `Routes()`, because chi cannot carry a per-route gate across a
			// Mount boundary and the project LIST must stay open to any member.
			projectOptions := []v2projects.Option{
				v2projects.WithPermissionResolver(permissionResolver),
			}
			if projectProvisionerOK {
				projectOptions = append(projectOptions, v2projects.WithProvisioner(projectProvisioner),
					v2projects.WithDeleteBudget(cfg.ProjectDeleteBudget))
			}
			// Credential use grants (ADR-0039, issue 1116). Mounted only with
			// the governance flag on. Each route resolves the caller's
			// permissions in the {projectID} project (default mode), so a
			// non-member is refused before the handler and the path project
			// is the grant's tenant. No role holds the five
			// models.credentials.governed.* permissions by default. Listing
			// needs manage OR approve; approval (which also reactivates a
			// suspended grant) needs approve; propose, suspend and revoke need
			// manage. Registered before the /projects mount: a param route
			// wins over the mount's catch-all, and other /projects paths fall
			// through to it.
			if cfg.CredentialGrantsAdmin != nil {
				grants := cfg.CredentialGrantsAdmin
				grantsManage := apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault, credentialgrant.PermissionManage)
				grantsApprove := apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault, credentialgrant.PermissionApprove)
				grantsRead := apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					credentialgrant.PermissionManage, credentialgrant.PermissionApprove)
				r.With(grantsRead).Get("/projects/{projectID}/credential_grants", grants.List)
				// The toolkits of the project by name, for the grant form (issue
				// 4133). The same gate as the list: whoever may read the grants
				// here may choose the toolkit of one.
				r.With(grantsRead).Get("/projects/{projectID}/credential_grants/toolkits", grants.ToolkitsOf)
				r.With(grantsManage).Post("/projects/{projectID}/credential_grants", grants.Propose)
				r.With(grantsApprove).Post("/projects/{projectID}/credential_grants/{id}:approve", grants.Approve)
				r.With(grantsManage).Post("/projects/{projectID}/credential_grants/{id}:suspend", grants.Suspend)
				r.With(grantsManage).Post("/projects/{projectID}/credential_grants/{id}:revoke", grants.Revoke)
			}
			// Credential probe (ADR-0039, issue 1120): needs
			// models.credentials.governed.probe in {projectID}; the handler
			// also needs an active grant listing the probe capability.
			if cfg.CredentialProbe != nil {
				probeGate := apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault, credentialgrant.PermissionProbe)
				r.With(probeGate).Post("/projects/{projectID}/credential_references/{id}:probe", cfg.CredentialProbe.Probe)
			}
			// A project's own export sinks (ADR-0058 E4.13a, issue 2400):
			// behind models.project_settings.edit resolved in the path
			// project, the project admin's. The service refuses every write
			// and test while security_signals.project_sinks_enabled is off and
			// scopes every read to the project. Mounted unconditionally: a
			// handler without the service answers 503 sink_store_unavailable.
			// Registered before the /projects mount, as above.
			{
				sinks := v2projectauditexport.NewHandler(cfg.ProjectAuditExportSinks)
				edit := projectPermission(v2configs.ProjectSettingsEditPermission)
				r.With(edit).Get(v2projectauditexport.SinksPath, sinks.List)
				r.With(edit).Post(v2projectauditexport.SinksPath, sinks.Create)
				r.With(edit).Get(v2projectauditexport.SinkPath, sinks.Get)
				r.With(edit).Put(v2projectauditexport.SinkPath, sinks.Update)
				r.With(edit).Delete(v2projectauditexport.SinkPath, sinks.Delete)
				r.With(edit).Post(v2projectauditexport.SinkTestPath, sinks.Test)
				r.With(edit).Get(v2projectauditexport.SettingsPath, sinks.Settings)
			}
			r.Mount("/projects", v2projects.NewHandler(cfg.Pool, projectOptions...).Routes())

			// Provider OAuth consent (ADR-0039 decision 3, issue 1121). Start
			// needs models.credentials.governed.use in the body's project_id;
			// the callback resolves the same permission in the project the
			// state is bound to before it exchanges the code. The callback is
			// a browser redirect, so it authenticates with the session.
			if cfg.CredentialConsent != nil {
				consent := cfg.CredentialConsent
				consentGate := apimw.RequireResolvedPermissionsForProject(
					permissionResolver, platformauth.PermissionModeDefault,
					v2credentialconsent.StartProject, credentialgrant.PermissionUse)
				r.With(v2credentialconsent.DecodeStart, consentGate).
					Post("/credential_consent/{provider}:start", consent.Start)
				r.Get("/credential_consent/{provider}:callback",
					consent.Callback(permissionResolver, platformauth.PermissionModeDefault))
			}

			// === Admin endpoints ===
			//
			// The Tasks page's job store and its evaluation-run cancel. Both
			// are built here rather than inside the handler for the reason
			// every other store is: a nil pool means the option is skipped and
			// the routes answer 503, instead of the handler discovering it has
			// no database at request time.
			var backgroundJobsStore *dbrepos.AdminBackgroundJobsRepository
			if cfg.Pool != nil {
				if store, err := dbrepos.NewAdminBackgroundJobsRepository(cfg.Pool); err == nil {
					backgroundJobsStore = store
				}
			}
			// The personal-access-token expiry producer behind the same page's
			// run-now route (#940 A3). Built on the same rule: a nil pool
			// leaves the option off and the route answers 503, rather than 200
			// with nothing produced — which would read as "nobody was due".
			var patExpiryNotifier *patexpiry.Notifier
			if cfg.Pool != nil {
				// Both halves (#940 A3, ADR-0059 R3.15b), as the scheduled sweep.
				if notifier, err := dbrepos.NewPATNotifier(cfg.Pool); err == nil {
					patExpiryNotifier = notifier
				}
			}
			adminOptions := []admin.Option{}
			if patExpiryNotifier != nil {
				adminOptions = append(adminOptions, admin.WithPATExpiryNotifier(patExpiryNotifier))
			}
			if backgroundJobsStore != nil {
				adminOptions = append(adminOptions,
					admin.WithBackgroundJobs(backgroundJobsStore),
					// The SAME repository method the evaluation API's own
					// cancel route calls, adapted only to drop the row this
					// page does not read — see admin.EvalRunCanceller.
					admin.WithEvalRunCancel(adminEvalRunCanceller{
						runs: dbrepos.NewEvalRunsRepo(cfg.Pool),
					}),
				)
			}
			if cfg.Pool != nil {
				adminOptions = append(adminOptions,
					admin.WithPlatformRoutines(routines.NewStore(cfg.Pool)))
			}
			// A save that leaves approvals.webhook_grants off ends every webhook
			// grant (ADR-0069 decision 14). The handler is the one that does it.
			if cfg.PipelineTriggers != nil {
				adminOptions = append(adminOptions, admin.WithWebhookGrantLapser(cfg.PipelineTriggers))
			}
			// The Microsoft Default app registry, composed with the credential
			// handler above: the admin routes below and the project-facing
			// offers route read the same store and resolver.
			if microsoftStore != nil {
				adminOptions = append(adminOptions,
					admin.WithMicrosoftApps(microsoftStore, microsoftMetadataClient(cfg), cfg.PublicOrigin))
			}
			adminHandler := admin.NewHandler(
				cfg.Pool,
				append([]admin.Option{
					admin.WithMemoryUserJournal(memoryUserJournal),
					admin.WithSignalEraser(cfg.SecuritySignalEraser),
					// A deleted person leaves every security signal
					// notification route (ADR-0058 E5.6a, shared 0338).
					admin.WithRouteRecipientEraser(notify.RecipientEraser{}),
					admin.WithPermissionResolver(permissionResolver),
					admin.WithMaintenanceState(cfg.MaintenanceState),
					admin.WithToolkitRegistry(cfg.ToolkitRegistry),
					admin.WithPrebuiltMCPCatalogue(prebuiltMCPStore, prebuiltMCPVault),
					admin.WithIdentityProviders(identityProviderStore, prebuiltMCPVault),
					admin.WithBranding(brandingResolver),
					// A save of the native_client_policy or client_telemetry
					// section drops the one cached policy discovery, the token
					// response and the 426 gate read.
					admin.WithNativeClientPolicy(nativePolicy),
					admin.WithSessionPolicyCache(cfg.SessionPolicyCache),
					admin.WithRunCapsCache(cfg.RunCapsCache),
					admin.WithDelegationCache(cfg.DelegationCache),
					admin.WithDelegationReview(delegationReview),
					admin.WithApprovalPolicyCache(cfg.ApprovalPolicyCache),
					admin.WithContentControlsCache(cfg.ContentControlsCache),
					admin.WithSecuritySignalOverridesCache(cfg.SecuritySignalOverridesCache),
					admin.WithSecurityNoticeCache(securityNotice),
					admin.WithAgentToolsCache(cfg.AgentToolsCache),
					admin.WithBrandingAssets(brandingAssets),
					admin.WithMailer(adminMailer),
					admin.WithMembershipNotifier(membershipNotifier),
					admin.WithEmailSettings(emailResolver.Store(), emailResolver),
					admin.WithBrandingPackages(brandingPackages),
					// The same store the SCIM tree writes through. One store, so
					// the screen and a group push can never disagree about which
					// project a binding names.
					admin.WithSCIMGroupBindings(scimdirectory.NewStore(cfg.Pool).WithMemoryUserJournal(memoryUserJournal)),
					// The SCIM client credentials, the same store the SCIM tree
					// authenticates against.
					admin.WithSCIMClients(scimClientStore),
					// The toolkit type policy the served catalogue also reads.
					admin.WithToolkitTypePolicy(toolkitTypePolicyStore),
					admin.WithToolkitTargetReport(connectorGate, toolkitTargetReportSource(cfg.Pool)),
					admin.WithCloudExecutorEncryption(cfg.CloudExecutorStorageEncryption),
					admin.WithAuditExportSinks(cfg.AuditExportSinks),
				}, adminOptions...)...,
			)
			// Project requests (#871) reuse the SAME provisioner and personal-
			// project ensurer the projects route and login-time provisioning
			// use, built once above (newProjectProvisioner's own doc comment:
			// a second Provisioner is the shape #920/whatever-comes-next would
			// be). Both Options no-op on a nil argument, so a deployment with
			// no pool composes a Handler exactly as before — approving a
			// Project Request then answers 502 and filing one answers 503,
			// rather than either being silently wired to nothing.
			moderationOptions := []v2moderation.Option{
				v2moderation.WithMailer(decisionMailer),
				// moderation.request.decided (#876's second half) — covers
				// BOTH an ordinary app request and a Project Request (#871),
				// since AdministrationRequestUpdate is the one decision path
				// both flow through.
				v2moderation.WithEvents(cfg.DomainEvents),
			}
			if projectProvisionerOK {
				moderationOptions = append(moderationOptions, v2moderation.WithProjectProvisioner(projectProvisioner))
			}
			// `personalProjects` is a concrete `*personalproject.Ensurer`, not
			// an interface, so this nil check is a real pointer comparison —
			// wrapping a nil one straight into the Option's interface
			// parameter would build a NON-nil interface holding a nil pointer
			// (the typed-nil trap this codebase has shipped before), which
			// `h.personalProjects == nil` in project_requests.go would then
			// fail to catch.
			if personalProjects != nil {
				moderationOptions = append(moderationOptions, v2moderation.WithPersonalProjectEnsurer(personalProjects))
			}
			moderationHandler := v2moderation.NewHandler(cfg.Pool, moderationOptions...)
			// The admin panel's surface. Every route below is gated on the same
			// legacy permission its Python counterpart declares in
			// legacy/plugins/admin/api/v2/, resolved from the database in
			// `administration` mode. The admin SPA's
			// `window.admin_ui_config.permissions` is PRESENTATION state and is
			// never consulted here.
			//
			// Unit A14 gated the auth_users WRITES only and left that listing —
			// and the whole plugin-config/runtime block — open, to avoid a
			// behaviour change with blast radius outside that unit: no
			// deployment bootstrapped by elitea-migrate had a single
			// administration-mode role, so gating a read would have turned
			// "the admin panel works" into "403 for everyone". That is fixed at
			// the source — migrations/shared/0060_admin_central_rbac.sql seeds
			// the administration roles and their grants, and
			// internal/infra/db/migrations/001_initial.sql seeds them on a fresh
			// database — so the remaining reads are gated to match the legacy
			// runtime too.
			//
			// Read this as the parity table it is. `mode` in the URL does NOT
			// select the permission mode: legacy reached these handlers only
			// through its `administration` AdminAPI, so the resolution mode is
			// always `administration`.
			central := func(permissions ...string) func(http.Handler) http.Handler {
				return apimw.RequireCentralPermissions(
					permissionResolver, platformauth.PermissionModeAdministration,
					permissions...,
				)
			}
			// auth_users.py, user_suspend.py
			requireAdminUsers := central(adminaccess.AdminAuthUsers)
			// Maintenance, system info, e-mail, background jobs, the prebuilt
			// MCP catalogue and the identity providers declared
			// ["runtime.plugins"], and now accept a narrow name beside it
			// (below). Plugin config has its own gate (R0.5).
			//
			// The narrow names of ADR-0059 decision 2 for the low-risk
			// platform subjects (R0.4a). Each gate accepts the narrow name OR
			// runtime.plugins, so a holder of the legacy name sees no change
			// (testdata/admin_platform_legacy.golden).
			requireEmail := central(adminaccess.PlatformEmailManage)
			requireOperationsView := central(adminaccess.PlatformOperationsView)
			requireOperationsManage := central(adminaccess.PlatformOperationsManage)
			requireMCPCatalogue := central(adminaccess.MCPCatalogueManage)
			requireMaintenance := central(adminaccess.PlatformMaintenanceManage)
			// moderation_status.py / moderation_statuses.py. The queue itself is
			// registered further down, next to the three other moderation routes
			// this unit added, so all four read as one surface.
			requireModeration := central(adminaccess.AdminModeration)
			// The admin PROJECTS surface. projects.py declares
			// `projects.projects.projects.view` and project_suspend.py declares
			// `projects.projects.projects.edit`.
			//
			// The listing is gated rather than open: a project row names the
			// project, its owner and its admins across every tenant, so the
			// listing itself is the sensitive part. The same argument applies
			// verbatim to the admin USER listing, which was left open only
			// because it predated the migration that makes any of this
			// resolvable.
			requireProjectsView := central(adminaccess.ProjectsProjectsView)
			requireProjectsEdit := central(adminaccess.ProjectsProjectsEdit)
			// Identity, split by action (ADR-0059 R0.4c). Reads accept
			// identity.sso.view beside the legacy name. A write route accepts
			// identity.sso.settings.manage beside the legacy name, and the
			// trust name too: the handler then refuses a TRUST action (create,
			// delete, turn on or off, a trust field, a secret, a re-bind, a
			// SCIM client create, rotate or delete) unless the caller holds
			// identity.sso.trust.manage or admin.auth.users.super_admin
			// (identity_trust.go). The trust refusal is written there, with its
			// code and audit action, not as a bare 403 here. A binding write
			// still meets the role rule of #2555 whatever name opened it.
			// testdata/admin_identity_legacy.golden pins the legacy answers.
			requireIdentityProvidersView := central(adminaccess.IdentitySSOView)
			requireIdentityProvidersEdit := central(adminaccess.IdentitySSOSettingsManage,
				adminaccess.IdentitySSOTrustManage)
			requireSCIMClientsView := central(adminaccess.IdentitySSOView, adminaccess.AdminAuthUsers)
			requireSCIMClientsEdit := central(adminaccess.IdentitySSOSettingsManage,
				adminaccess.IdentitySSOTrustManage, adminaccess.AdminAuthUsers)
			requireSCIMBindingsView := central(adminaccess.IdentitySSOView, admin.UserProjectPermissionsViewPermission)
			requireSCIMBindingsEdit := central(adminaccess.IdentitySSOSettingsManage, admin.UserProjectPermissionsEditPermission)

			// The SCIM 2.0 tree is NOT mounted here. It authenticates a SCIM
			// client, not a user, so it sits outside this group's Auth
			// middleware; see the group above the `/api/v2` group.

			// The signal detail under a neutral address (epic 4671). The same
			// handler and the same gate as the console's route below, so the
			// answer and the permission are equal; native apps use this one, and
			// their address does not move with the console. It is outside the
			// audited prefix: a read writes no audit row there either.
			r.With(central(v2security.PermissionView)).Get(v2security.ClientDetailPath,
				securitySignalHandler(cfg, centralEvidenceRead, projectEvidenceRead).AdminDetail)

			r.Route(consoleaddr.APIGroup, func(r chi.Router) {
				// Admin panel endpoints (administration mode, no projectID)
				//
				// The two `prompt_lib` routes stay open ON PURPOSE. They are the
				// help-center's version/resource lookup, reached in the legacy
				// runtime through `PromptLibAPI`, whose `get()` carries NO
				// check_api decorator at all (system_info.py,
				// plugin_config_values.py) — unlike the `AdminAPI` siblings one
				// line below. chi matches a static segment ahead of a `{param}`,
				// so these keep winning over `/system_info/{mode}` and
				// `/plugin_config_values/{mode}/{plugin}`.
				r.Get("/system_info/prompt_lib", adminHandler.SystemInfo)
				// The Help Center's own read (unit A14). The legacy runtime
				// exposes exactly ONE config section to non-administrators —
				// `_PUBLIC_SECTIONS = {"resources"}` in
				// legacy/plugins/admin/api/v2/plugin_config_values.py — and this
				// route is restricted the same way, by being a route rather than
				// a `{section}` parameter a caller could substitute. It now
				// serves that section; it used to return chat and upload limits,
				// which is why every Help Center card said "No links configured".
				r.Get("/plugin_config_values/prompt_lib/resources", adminHandler.PromptLibResourcesValues)

				r.With(requireOperationsView).Get("/system_info/{mode}", adminHandler.SystemInfo)
				// Before this gate any authenticated session could read the
				// global user list — id, name, email, last_login, suspended and
				// administration role for every row of auth_core__user.
				r.With(requireAdminUsers).Get("/auth_users/{mode}", adminHandler.AuthUsers)
				r.With(requireAdminUsers).Post("/auth_users/{mode}", adminHandler.AuthUsersAction)
				r.With(requireAdminUsers).Put("/user_suspend/{mode}/{userID}", adminHandler.UserSuspend)
				// The Access reads (ADR-0059 R0.10b): who holds which
				// administration role, and the grant history. A security
				// auditor reads them through access.roles.view without the
				// user directory above, which stays on admin.auth.users; the
				// names it narrows open them too. Later Access reads
				// (posture, tokens) share the /access/ prefix.
				requireAccessRolesView := central(adminaccess.AccessRolesView,
					adminaccess.AdminAuthUsers, adminaccess.ModesUsers)
				r.With(requireAccessRolesView).Get("/access/roles", adminHandler.AccessRoles)
				// Which narrow role would cover a person's recent actions
				// (ADR-0059 R3.16, issue 2620). It reads that person's audit
				// rows, so it needs the audit trail permission too: both gates
				// apply. It assigns nothing.
				var suggestions v2adminconsole.SuggestionReader
				if cfg.Pool != nil {
					suggestions = v2adminconsole.NewPostgresSuggestions(cfg.Pool)
				}
				v2adminconsole.NewSuggestionHandler(suggestions).Register(r,
					requireAccessRolesView, central(adminaccess.ModelsAdminAuditTrailView))
				// The Audit Trail's event-type vocabulary (ADR-0058 E10.8,
				// issue 3646): the type filter's options. Behind the
				// trail's own permission; it reads no table.
				r.With(central(adminaccess.ModelsAdminAuditTrailView)).
					Get("/audit/event_types", v2core.AuditEventTypes)
				// The access history (R0.10b, R3.17): role changes, elevations
				// and central overrides in one list, from the registered
				// sources. The elevation reason text only for a standing
				// holder of access.breakglass.review.
				historySettings := cfg.BreakGlassSettings
				var historyHolds v2adminconsole.StandingPermissionReader
				if cfg.Pool != nil {
					pool := cfg.Pool
					if historySettings == nil {
						historySettings = func(ctx context.Context) (platformconfig.BreakGlassSettings, error) {
							return platformconfig.LoadBreakGlassSettings(ctx, pool)
						}
					}
					historyHolds = func(ctx context.Context, userID objectids.UserID, permission string) (bool, error) {
						return adminaccess.HoldsStandingPermission(ctx, pool, userID, permission)
					}
				}
				v2adminconsole.NewHistoryHandler(
					v2adminconsole.NewPostgresHistorySources(cfg.Pool, historySettings), historyHolds).
					Register(r, requireAccessRolesView)
				// The tokens with administration access, with their owners
				// (ADR-0059 R1.3a): no secret, no digest.
				r.With(requireAccessRolesView).Get("/access/tokens", adminHandler.AccessTokens)
				// The custom roles that still hold a legacy name, with the
				// narrow set that replaces it (ADR-0059 R4.5), and the early
				// replacement: a matrix edit, behind the matrix gate, under
				// the rules of the matrix (#2555, R0.8a).
				r.With(requireAccessRolesView).Get(admin.LegacyPermissionsPath, adminHandler.AccessLegacyPermissions)
				r.With(central(adminaccess.ConfigurationRolesPermissionsEdit)).
					Post(admin.LegacyPermissionReplacePath, adminHandler.AccessLegacyPermissionReplace)
				// The sealed credential list (ADR-0059 R2.17): metadata only,
				// never a selector, a verifier or a digest, for a holder of
				// access.breakglass.manage. The action table refuses it to an
				// elevation and to any token. Issue and revoke stay operator
				// commands; there is no route for either.
				sealedCredentials := cfg.SealedCredentials
				if sealedCredentials == nil && cfg.Pool != nil {
					sealedCredentials = v2adminconsole.NewPostgresSealedCredentials(cfg.Pool,
						accessevent.DefaultAppender("elitea-main/admin"))
				}
				v2adminconsole.NewSealedCredentialsHandler(sealedCredentials).
					Register(r, central(adminaccess.AccessBreakglassManage))
				// The elevation requests (ADR-0059 R2.2b): request, approve,
				// deny, the caller's own request, the approval queue and the
				// history, and the start and the end (R2.2c). Only a browser
				// session of the kind session or form reaches the gates: a
				// token, a native session, a run token and a sealed session
				// answer 403 before any permission is read. The action table
				// refuses the writes to an elevation and every route to a
				// token.
				elevationRequests := cfg.ElevationRequests
				breakGlassSettings := cfg.BreakGlassSettings
				elevationRoles := cfg.ConsoleRoles
				if cfg.Pool != nil {
					pool := cfg.Pool
					if elevationRequests == nil {
						elevationRequests = v2adminconsole.NewPostgresElevations(pool,
							accessevent.DefaultAppender("elitea-main/admin"))
					}
					if breakGlassSettings == nil {
						breakGlassSettings = func(ctx context.Context) (platformconfig.BreakGlassSettings, error) {
							return platformconfig.LoadBreakGlassSettings(ctx, pool)
						}
					}
					if elevationRoles == nil {
						elevationRoles = v2adminconsole.NewPostgresRoles(pool)
					}
				}
				elevationsHandler := v2adminconsole.NewElevationsHandler(elevationRequests, breakGlassSettings, elevationRoles)
				// The start and the end (ADR-0059 R2.2c): mounted only when
				// every control of an elevation is composed
				// (elevation_start_controls.go). Otherwise no route starts
				// one, and the boot log says what is missing.
				if missing := elevationStartMissing(cfg.ElevationStart, elevationRule); len(missing) == 0 {
					elevationStarts := cfg.ElevationStarts
					if elevationStarts == nil && cfg.Pool != nil {
						elevationStarts = v2adminconsole.NewPostgresElevationStarts(cfg.Pool,
							cfg.ElevationStart.Events, cfg.ElevationStart.Notices)
					}
					if elevationStarts != nil {
						elevationsHandler.WithStarts(elevationStarts, cfg.ElevationStart.ProvisionalGrants)
					}
				} else {
					slog.Warn("break-glass: the elevation start route is not mounted; a control is missing",
						"missing", missing)
				}
				// The page of a plan an agent made (ADR-0064 section 5): a browser
				// session only, the caller's own plans only.
				adminPlanPages(adminPlans, permissionResolver, cfg.FreshSignIn, cfg.FreshSessions).Register(r)
				// The console assistant's panel (ADR-0064 section 4): a browser
				// session only; the panel, the turns and the plans it makes are
				// the caller's own.
				adminAssistantPanel(cfg, permissionResolver, auditRecorder).Register(r)
				elevationsHandler.Register(r, v2adminconsole.ElevationGates{
					Request: central(adminaccess.AccessBreakglassRequest),
					Approve: central(adminaccess.AccessBreakglassApprove),
					History: requireAccessRolesView,
					// The caller's own review queue (issue 3191): a
					// reviewer reads it without a list permission.
					Queue: central(adminaccess.AccessRolesView, adminaccess.AdminAuthUsers,
						adminaccess.ModesUsers, adminaccess.AccessBreakglassReview),
					End: central(adminaccess.AccessBreakglassRequest, adminaccess.AccessBreakglassApprove),
				})
				// The review after use (ADR-0059 R2.9a): the review and its
				// attestation behind access.breakglass.review, the revert list
				// behind access.breakglass.manage. Only a browser session
				// reaches a gate.
				reviewStore := cfg.ElevationReviews
				if reviewStore == nil && cfg.Pool != nil {
					reviewStore = v2adminconsole.NewPostgresReviews(cfg.Pool, accessevent.DefaultAppender("elitea-main/admin"))
				}
				v2adminconsole.NewReviewsHandler(reviewStore).Register(r, v2adminconsole.ReviewGates{
					Review: central(adminaccess.AccessBreakglassReview),
					Manage: central(adminaccess.AccessBreakglassManage),
				})
				// The acknowledgement of an elevation nobody independent
				// could review (ADR-0059 R2.9c): a standing global
				// administrator; the action row's `deny` keeps an elevation
				// from supplying the permission. A store that writes no
				// acknowledgement leaves the route answering 503.
				acknowledgeStore, _ := reviewStore.(v2adminconsole.AcknowledgeStore)
				v2adminconsole.NewAcknowledgeHandler(acknowledgeStore).
					Register(r, central(adminaccess.SuperAdminPermission))
				// The access posture (ADR-0059 R2.14a): what is wrong with the
				// roles and tokens, and what is only worth knowing, behind the
				// gate of the other Access reads. A scoped token that holds
				// access.roles.view reads it.
				postureSources := adminaccess.PostureSources{
					InitialGlobalAdmins:  append([]string(nil), cfg.PostureInitialGlobalAdmins...),
					BreakGlass:           cfg.PostureBreakGlass,
					PlaintextCredentials: cfg.PosturePlaintextCredentials,
					ReservedBucketNames:  encstore.ReservedBucketNames(),
					ReservedBucketPrefix: encstore.ReservedBucketPrefix,
				}
				if cfg.ObjectEncryptionOn != nil {
					postureSources.ObjectEncryption = cfg.ObjectEncryptionOn
				}
				if mailer := cfg.Mailer; mailer != nil && postureSources.BreakGlass.MailerConfigured == nil {
					postureSources.BreakGlass.MailerConfigured = mailer.Configured
				}
				if cfg.Pool != nil {
					pool := cfg.Pool
					postureSources.DB = pool
					postureSources.GlobalAdministratorExists = func(ctx context.Context) (bool, error) {
						return identityrepo.GlobalAdministratorExists(ctx, pool)
					}
					if postureSources.BreakGlass.Approval == nil {
						postureSources.BreakGlass.Approval = func(ctx context.Context, now time.Time) (adminaccess.BreakGlassApproval, error) {
							policy, err := platformconfig.LoadBreakGlassPolicy(ctx, pool, now)
							return policy.PostureApproval(), err
						}
					}
				}
				v2adminconsole.NewPostureHandler(postureSources).Register(r, requireAccessRolesView)
				// What each administration role can do, as areas, and whether
				// the caller may hand it out (ADR-0059 R3.9a): role names only,
				// behind the gate of the other Access reads.
				var roleDefinitions v2adminconsole.RoleDefinitionReader
				if cfg.Pool != nil {
					roleDefinitions = v2adminconsole.NewPostgresRoles(cfg.Pool)
				}
				v2adminconsole.NewRoleDefinitionsHandler(permissionResolver, roleDefinitions).
					Register(r, requireAccessRolesView)
				// The MODES registry and the GLOBAL invite (#255). Both are
				// legacy `AdminAPI`-only surfaces — `mode_handlers` names
				// `administration` and nothing else — so the segment is STATIC
				// and another mode 404s rather than reaching a handler that
				// would have to guess what it meant. Both declare
				// `["modes.users"]` in their check_api decorators.
				//
				// `/modes/console` writes auth_core__user_role, the same
				// table `/auth_users` set_admin_role writes, so it carries the
				// same super_admin escalation guard — otherwise it would be a
				// second, unguarded route to the platform's highest role.
				requireModeUsers := central(adminaccess.ModesUsers)
				r.With(requireModeUsers).Get("/modes/console", adminHandler.Modes)
				r.With(requireModeUsers).Post("/modes/console", adminHandler.ModesAssign)
				r.With(requireModeUsers).Delete("/modes/console", adminHandler.ModesRemove)
				r.With(requireModeUsers).Post("/user_invite/console", adminHandler.UserInvite)
				// The CROSS-PROJECT bulk membership invite (issue 247,
				// internal/api/v2/admin/invites_bulk.go). The legacy runtime served this as
				// two console pages — legacy/plugins/admin/api/v2/
				// invites_bulkusers.py and invites_bulkprojects.py — and each
				// declares its OWN permission rather than the project-membership
				// one. Both strings gate this route, ANY-of, so an operator who
				// held either page holds the one route that replaces both.
				// Shared migration 0121 grants them; without it the route would
				// answer 403 on a clean database, which is the class
				// router_permission_grant_gate_test.go exists to catch.
				//
				// The mode segment is STATIC. The legacy `mode_handlers` names
				// `administration` and nothing else on both modules, so another
				// mode 404s rather than reaching a handler that would have to
				// guess what it meant.
				r.With(apimw.RequireCentralPermissions(
					permissionResolver, platformauth.PermissionModeAdministration,
					admin.BulkInviteUsersPermission, admin.BulkInviteProjectsPermission,
				)).Post("/invites_bulk/console", adminHandler.BulkInviteMembers)
				// The personal/team project permission editor (#255) — the
				// matrix every ORDINARY project gets, as opposed to the named
				// scopes `/permissions/{scope}/{mode}` edits. Gated on the
				// permissions user_project_permissions.py declares, resolved
				// centrally: it writes across every personal (or every shared)
				// project at once, and the operator doing that is a member of
				// none of them.
				r.With(central(admin.UserProjectPermissionsViewPermission)).
					Get("/user_project_permissions/console", adminHandler.UserProjectPermissions)
				r.With(central(admin.UserProjectPermissionsEditPermission)).
					Put("/user_project_permissions/console", adminHandler.UserProjectPermissionsSave)
				// The dedicated SCIM client credentials (shared migration 0135).
				// Gated on `admin.auth.users`, the permission the SCIM tree
				// itself required before 0134, or the identity names of ADR-0059
				// R0.4c (the read on identity.sso.view, the writes on
				// identity.sso.settings.manage). The create, the rotate and the
				// delete are trust actions the handler refuses without a trust
				// name: a SCIM client creates and deactivates accounts.
				// internal/api/v2/admin/scim_clients.go states why a weaker
				// gate would be an escalation. A secret is returned once, by the
				// create and the rotate.
				r.With(requireSCIMClientsView).
					Get("/scim_clients/console", adminHandler.SCIMClientList)
				r.With(requireSCIMClientsEdit).
					Post("/scim_clients/console", adminHandler.SCIMClientCreate)
				r.With(requireSCIMClientsEdit).
					Post("/scim_clients/console/{id}/rotate", adminHandler.SCIMClientRotate)
				r.With(requireSCIMClientsEdit).
					Post("/scim_clients/console/{id}/revoke", adminHandler.SCIMClientRevoke)
				r.With(requireSCIMClientsEdit).
					Delete("/scim_clients/console/{id}", adminHandler.SCIMClientDelete)
				// The SCIM group bindings (shared migration 0098): which
				// identity provider group grants which role on which project.
				//
				// Gated on the SAME pair as the editor above, and deliberately
				// so. Authoring a binding is authorising a directory to put
				// people into a project with a role, which is exactly what
				// `configuration.roles.user_project_permissions` governs. Since
				// ADR-0059 R0.4c the reads also accept identity.sso.view and the
				// writes identity.sso.settings.manage; the role rule of #2555
				// (guardBindingWrite) still refuses a binding to a role the
				// caller does not hold in that project, whatever name opened the
				// route.
				//
				// The mode segment is static `administration`: a binding is a
				// deployment fact with no project-scoped view, so another mode
				// 404s rather than being answered under a scope that does not
				// apply.
				r.With(requireSCIMBindingsView).
					Get("/scim_group_bindings/console", adminHandler.SCIMGroupBindingList)
				// The roles a project REALLY has, for the binding editor's role
				// control. `/console/roles/{mode}/{projectID}` answers a hardcoded
				// admin/editor/viewer for a project with no role rows, which
				// would make this control offer a role the save then refuses.
				//
				// A static segment ahead of `{id}`: chi matches the literal
				// first, so this cannot shadow the binding routes below.
				r.With(requireSCIMBindingsView).
					Get("/scim_group_bindings/console/project_roles/{projectID}",
						adminHandler.SCIMGroupBindingProjectRoles)
				// The administration roles a binding may give, and whether the
				// caller may write such a binding (ADR-0059 R4.4b, issue
				// 2622), for the editor's target control. Role names only.
				r.With(requireSCIMBindingsView).
					Get(admin.SCIMGroupBindingAdministrationRolesPath, adminHandler.SCIMGroupBindingAdministrationRoles)
				r.With(requireSCIMBindingsEdit).
					Post("/scim_group_bindings/console", adminHandler.SCIMGroupBindingCreate)
				r.With(requireSCIMBindingsEdit).
					Put("/scim_group_bindings/console/{id}", adminHandler.SCIMGroupBindingSave)
				r.With(requireSCIMBindingsEdit).
					Delete("/scim_group_bindings/console/{id}", adminHandler.SCIMGroupBindingDelete)
				// The admin Roles page. Before it, only the GET existed —
				// ungated, ignoring {scope}, and listing only already-granted
				// permissions. See internal/api/v2/admin/roles.go.
				//
				// Gated on the permissions the legacy originals declare
				// (`configuration.roles.permissions.view` / `.edit`,
				// legacy/plugins/admin/api/v2/permissions.py), resolved from
				// auth_core__user_role per request. The read is gated too: this
				// matrix is the deployment's authorisation model, and knowing
				// which role holds which privilege is itself sensitive.
				requireRolesView := central(adminaccess.ConfigurationRolesPermissionsView)
				requireRolesEdit := central(adminaccess.ConfigurationRolesPermissionsEdit)
				r.With(requireRolesView).Get("/permissions/{scope}/{mode}", adminHandler.AdminPermissions)
				r.With(requireRolesEdit).Put("/permissions/{scope}/{mode}", adminHandler.AdminPermissionsSave)
				r.With(requireRolesEdit).Post("/permissions/{scope}/{mode}", adminHandler.AdminPermissionsSync)
				r.With(requireProjectsView).Get("/projects/{mode}", adminHandler.Projects)
				// `ProjectSuspend` existed in the admin package before this unit
				// but was mounted on NO route — dead code with no caller. It is
				// the only project WRITE this unit implements: create and delete
				// are multi-system provisioning pipelines (tenant schema, object
				// storage, vault, RabbitMQ, InfluxDB, a system user and its
				// token — legacy/plugins/projects/utils/project_steps.py) and
				// are rendered unavailable in the UI rather than guessed at here.
				r.With(requireProjectsEdit).
					Put("/project_suspend/{mode}/{projectID}", adminHandler.ProjectSuspend)
				// A project's own Send to cloud switch, for any project, from
				// the admin Projects page (ADR-0034 decision 11). The same
				// handler serves the project settings page's route under
				// /elitea_core, gated there on the project's own permissions;
				// here the gates are the projects surface's.
				adminCloudExecutor := newProjectCloudExecutorHandler(cfg.Pool)
				r.With(requireProjectsView).Get(v2projectcloudexecutor.AdminPath, adminCloudExecutor.Get)
				r.With(requireProjectsEdit).Put(v2projectcloudexecutor.AdminPath, adminCloudExecutor.Put)
				// The three Configuration routes admit runtime.plugins or any
				// narrow name a section declares, computed from the sections
				// (ADR-0059 R0.5, v2/admin/config_section_access.go); the
				// handler then decides per section, and the schema list and
				// the suggestions are filtered to the sections the caller can
				// read.
				requireConfiguration := adminHandler.RequireConfigurationAccess
				r.With(requireConfiguration).Get("/plugin_config_schemas/{mode}", adminHandler.PluginConfigSchemas)
				// The admin Configuration page's read and write (unit A14).
				// The `{mode}` pair they replace answered 200 for EVERY section:
				// the GET with the schema's defaults for all of them at once
				// (ignoring the segment), the PUT with an empty object and a
				// success flag, without decoding its request body.
				//
				// `administration` is a STATIC segment, so chi's trie prefers it
				// and a static segment binds no `{mode}` parameter — the trap
				// #207's test caught. These handlers state their mode rather
				// than sniffing it from the URL. The section is decided INSIDE
				// the handler, on its narrow permission or on runtime.plugins
				// and its `required_permission`, because that permission
				// depends on the section and route middleware cannot see it.
				//
				// The legacy runtime registers no handler for any other mode on
				// this path except `prompt_lib`/resources above, so there is
				// deliberately no `{mode}` fallback: another mode 404s rather
				// than being answered with something plausible.
				r.With(requireConfiguration).
					Get("/plugin_config_values/console/{plugin}", adminHandler.AdministrationPluginConfigValues)
				r.With(requireConfiguration).
					Put("/plugin_config_values/console/{plugin}", adminHandler.AdministrationPluginConfigValuesSave)
				// The PRE-BUILT MCP server catalogue — the real surface behind
				// the Configuration page's "MCP Servers" section, which stays
				// unavailable because its rows are plaintext and a catalogue
				// entry carries a client secret (config_schemas.go).
				//
				// The permission is `mcp.catalogue.manage` (ADR-0059 R0.4a, one
				// name for read and edit) or the SAME `runtime.plugins` the
				// section it replaces already required, so an operator who
				// could edit that section can still edit the catalogue.
				//
				// The mode segment is static `administration`: the catalogue is
				// platform-wide and there is no project-scoped view of it, so
				// another mode 404s rather than being answered with the same
				// rows under a scope that does not apply to them.
				r.With(requireMCPCatalogue).
					Get("/mcp_prebuilt_servers/console", adminHandler.PrebuiltMCPList)
				r.With(requireMCPCatalogue).
					Put("/mcp_prebuilt_servers/console/{key}", adminHandler.PrebuiltMCPSave)
				r.With(requireMCPCatalogue).
					Delete("/mcp_prebuilt_servers/console/{key}", adminHandler.PrebuiltMCPDelete)
				// The TYPED identity provider definitions — the real surface
				// behind the Configuration page's "Authentication" section,
				// which stays unavailable because its rows are plaintext and a
				// provider carries a client secret (config_schemas.go).
				//
				// The permission is the SAME `runtime.plugins` that section
				// already required, or since ADR-0059 R0.4c identity.sso.view
				// (the read) and identity.sso.settings.manage (the writes). A
				// save that changes a trust field, the delete and the re-bind
				// are trust actions the handler refuses without
				// identity.sso.trust.manage or super_admin.
				//
				// The mode segment is static `administration`: federation is a
				// deployment fact with no project-scoped view, so another mode
				// 404s rather than being answered under a scope that does not
				// apply.
				// The native client registry (ADR-0025 WP2). One permission
				// guards both native admin surfaces (coordinator decision 6);
				// shared 0141 grants it. Mounted whenever the native server
				// is, registered or not: these routes are how the first
				// client is registered.
				if nativeHandler != nil {
					requireNativeClients := central(adminaccess.ConfigurationNativeClients)
					r.With(requireNativeClients).
						Get("/native_clients/console", nativeHandler.AdminList)
					r.With(requireNativeClients).
						Put("/native_clients/console/{clientID}", nativeHandler.AdminSave)
					r.With(requireNativeClients).
						Delete("/native_clients/console/{clientID}", nativeHandler.AdminDelete)
					// Every user's devices (ADR-0025 WP3), gated like user
					// suspension and SCIM clients: whoever may suspend an
					// account may cut off its devices.
					r.With(requireAdminUsers).
						Get("/native_devices/console", nativeHandler.AdminListDevices)
					r.With(requireAdminUsers).
						Delete("/native_devices/console/{deviceID}", nativeHandler.AdminRevokeDevice)
				}
				r.With(requireIdentityProvidersView).
					Get("/identity_providers/console", adminHandler.IdentityProviderList)
				r.With(requireIdentityProvidersEdit).
					Put("/identity_providers/console/{key}", adminHandler.IdentityProviderSave)
				r.With(requireIdentityProvidersEdit).
					Delete("/identity_providers/console/{key}", adminHandler.IdentityProviderDelete)
				// Moves the accounts linked under an old issuer onto the
				// provider's current one (issue 2558). The handler also
				// requires a trust name, as it does for a trust-field save and
				// for the delete above.
				r.With(requireIdentityProvidersEdit).
					Post("/identity_providers/console/{key}/rebind", adminHandler.IdentityProviderRebind)
				// The Microsoft Default app registry (ADR-0057 decisions 5 and
				// 11; epic 2254 story S1b). Its own permission, granted to
				// super_admin and admin by shared migration 0255: an app's
				// client secret is a credential, and registering one decides
				// which Entra client signs users in to Microsoft for every
				// project. `settings` is a static segment, which chi prefers
				// over {id}. Mounted unconditionally: a Handler without the
				// store answers 503.
				{
					requireMicrosoftApps := central(adminaccess.ConfigurationMicrosoftApps)
					r.With(requireMicrosoftApps).Get("/microsoft_oauth_apps", adminHandler.MicrosoftAppsList)
					r.With(requireMicrosoftApps).Post("/microsoft_oauth_apps", adminHandler.MicrosoftAppsCreate)
					r.With(requireMicrosoftApps).Put("/microsoft_oauth_apps/settings", adminHandler.MicrosoftAppsSettings)
					r.With(requireMicrosoftApps).Put("/microsoft_oauth_apps/{id}", adminHandler.MicrosoftAppsUpdate)
					r.With(requireMicrosoftApps).Post("/microsoft_oauth_apps/{id}/disable", adminHandler.MicrosoftAppsDisable)
					r.With(requireMicrosoftApps).Post("/microsoft_oauth_apps/{id}/enable", adminHandler.MicrosoftAppsEnable)
					r.With(requireMicrosoftApps).Post("/microsoft_oauth_apps/{id}/test", adminHandler.MicrosoftAppsTest)
				}
				// The TOOLKIT TYPE catalogue policy — `Admin › Toolkits`
				// (shared migration 0114). Five routes: the listing, one
				// decision, the two per-project exception verbs, and a bulk
				// apply.
				//
				// ITS OWN PERMISSION, and not `runtime.plugins` above. That
				// grant already reaches the guardrails deny-list editor, which
				// stops a toolkit type WORKING. This surface decides what the
				// product OFFERS, and to which projects, which is a different
				// authority: an operator trusted to edit a plugin's
				// configuration values is not automatically the operator who
				// decides which clients may build a Salesforce toolkit. The two
				// must be separately grantable, and a reuse cannot be undone
				// later without breaking every deployment that relied on it.
				// Shared migration 0114 grants the string, so the grant gate in
				// router_permission_grant_gate_test.go stays green.
				//
				// The mode segment is static `administration`: the catalogue
				// decision is a platform fact and there is no project-scoped
				// view of it. The per-project EXCEPTION is a path parameter on
				// the two grant routes, which is a different thing from a
				// project-scoped copy of the whole surface.
				//
				// `bulk` is a POST on a STATIC segment, and chi's trie prefers
				// it over `{type}`. It is a POST rather than a second PUT
				// because it is not idempotent in the useful sense: it reports
				// which types landed, and a partial result is a real outcome
				// this surface returns rather than hides.
				requireToolkitCatalogue := central(admin.ToolkitTypeManagePermission)
				r.With(requireToolkitCatalogue).
					Get("/toolkit_types/console", adminHandler.ToolkitTypeList)
				// The report to read before `toolkit_target_scope` is turned on.
				// It is read with the permission of the agent rules page that
				// holds the setting: its view or its manage permission.
				r.With(central(adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage)).
					Get("/toolkit_target_report", adminHandler.ToolkitTargetReport)
				r.With(requireToolkitCatalogue).
					Post("/toolkit_types/console/bulk", adminHandler.ToolkitTypeBulk)
				r.With(requireToolkitCatalogue).
					Put("/toolkit_types/console/{type}", adminHandler.ToolkitTypeSave)
				r.With(requireToolkitCatalogue).
					Put("/toolkit_types/console/{type}/projects/{projectID}",
						adminHandler.ToolkitTypeGrantSave)
				r.With(requireToolkitCatalogue).
					Delete("/toolkit_types/console/{type}/projects/{projectID}",
						adminHandler.ToolkitTypeGrantDelete)
				// The brand pack's database layer (ADR-0024 decision 5). Its own
				// permission, granted by shared migration 0109: a rebrand
				// changes what every user sees, and `runtime.plugins` is
				// already the widest configuration grant on this page.
				requireBranding := central(adminaccess.ConfigurationBranding)
				r.With(requireBranding).Get("/branding/console", adminHandler.BrandingRead)
				r.With(requireBranding).Put("/branding/console", adminHandler.BrandingSave)
				r.With(requireBranding).Delete("/branding/console", adminHandler.BrandingReset)
				r.With(requireBranding).Post("/branding/assets/{kind}", adminHandler.BrandingAssetUpload)
				r.With(requireBranding).Post("/branding/test_email/console", adminHandler.BrandingTestEmail)
				// OUTBOUND E-MAIL — the real surface behind the Configuration
				// page's "E-mail" section, which stays unavailable because its
				// rows are plaintext and the SMTP password is a credential
				// (config_schemas.go).
				//
				// The permission is `platform.email.manage` (ADR-0059 R0.4a:
				// read and edit the settings, send a test; there is no view
				// half) or the SAME `runtime.plugins` that section already
				// required, so an operator who could edit it can still
				// configure the relay.
				//
				// The mode segment is static `administration`: a mail relay is
				// a deployment fact with no project-scoped view, so another
				// mode 404s rather than being answered under a scope that does
				// not apply.
				//
				// The test route is a SECOND test-mail route beside the
				// branding one above, deliberately: they differ in permission,
				// not in behaviour, and an operator who may configure the relay
				// must be able to verify it without also holding the grant that
				// lets them re-brand the product.
				r.With(requireEmail).Get("/email/console", adminHandler.EmailSettingsRead)
				r.With(requireEmail).Put("/email/console", adminHandler.EmailSettingsSave)
				r.With(requireEmail).Post("/email/test/console", adminHandler.EmailTestSend)
				// The branding package (ADR-0024 decision 9): export, import
				// with a dry run, and the kept versions for rollback.
				r.With(requireBranding).Get("/branding/package/console", adminHandler.BrandingPackageExport)
				r.With(requireBranding).Post("/branding/package/console", adminHandler.BrandingPackageImport)
				r.With(requireBranding).Get("/branding/package/console/versions", adminHandler.BrandingPackageVersions)
				r.With(requireBranding).Post("/branding/package/console/versions/{digest}/restore", adminHandler.BrandingPackageRestore)
				r.With(requireConfiguration).Get("/plugin_config_suggestions/{mode}/{key}", adminHandler.PluginConfigSuggestions)
				// `/moderation_statuses/…` is NOT registered here. #209 gated the
				// stub that used to sit on this line; this unit replaced the stub
				// with a real handler, registered below on a static
				// `administration` segment. Re-adding a `{mode}` route here would
				// resurrect the stub for every other mode — and since legacy
				// reaches this surface only through its `administration` AdminAPI,
				// the only thing that would answer is a constant nobody asked for.
				// platform.maintenance.manage or runtime.plugins (ADR-0059
				// R0.4b). The window itself is authored in the Maintenance
				// section of Configuration; the PUT answers 405.
				r.With(requireMaintenance).Get("/maintenance/{mode}", adminHandler.Maintenance)
				r.With(requireMaintenance).Put("/maintenance/{mode}", adminHandler.Maintenance)
				// Admin › Tasks — the platform's own background jobs, read
				// from this platform's tables.
				//
				// Gated in administration mode on `platform.operations.view`
				// (the read) and `platform.operations.manage` (a cancel, the
				// notice run), each beside `runtime.plugins`, the permission
				// the admin Tasks page has always declared (ADR-0059 R0.4a).
				//
				// A STATIC `administration` segment, not `{mode}`: a mode
				// variable would name a resolution this router does not
				// perform — the same argument the moderation routes below make.
				r.With(requireOperationsView).Get("/background_jobs/console", adminHandler.BackgroundJobs)
				r.With(requireOperationsManage).Post(
					"/background_jobs/console/{kind}/{jobID}:cancel",
					adminHandler.CancelBackgroundJob,
				)
				// Run the personal-access-token expiry notice pass now
				// (#940 A3). Same surface, same operations.manage gate, and
				// the same producer the scheduler runs — see
				// admin/pat_expiry_notices.go for why an operator needs it and
				// why it must not be a second implementation.
				//
				// One static segment, so it cannot collide with the
				// `{kind}/{jobID}:cancel` route above: that pattern is two
				// segments, this is one.
				r.With(requireOperationsManage).Post(
					"/background_jobs/console/pat_expiry_notices:run",
					adminHandler.RunPATExpiryNotices,
				)
				// Run the security signal notification pass now (ADR-0058
				// E5.6b, issue 2671): the same gate and surface, and the same
				// RunOnce the dispatcher's loop runs.
				r.With(requireOperationsManage).Post(
					v2security.RunNotificationsPath,
					v2security.NewNotificationsRunHandler(cfg.SecuritySignalNotifier).Run,
				)

				// Admin › Schedules — the recurring routines the platform runs
				// (#1369). Gated on the permission pair the screen has always
				// declared; static `administration` segment as above.
				r.With(central(adminaccess.ConfigurationSchedulingSchedulesView)).
					Get("/platform_routines/console", adminHandler.PlatformRoutines)
				r.With(central(adminaccess.ConfigurationSchedulingSchedulesEdit)).
					Put("/platform_routines/console/{id}", adminHandler.UpdatePlatformRoutine)

				// Data retention and legal holds (ADR-0042 decision 4, issue
				// 1495). Shared 0195 grants both permissions to super_admin
				// and admin. Writes are audited by the /api/v2/console/ surface
				// and annotated by the handler.
				if cfg.RetentionAdmin != nil {
					retentionAdmin := cfg.RetentionAdmin
					retentionManage := central(v2retention.PermissionRetentionManage)
					holdManage := central(v2retention.PermissionLegalHoldManage)
					r.With(retentionManage).Get("/retention/policies", retentionAdmin.ListPolicies)
					r.With(retentionManage).Put("/retention/policies/{dataClass}", retentionAdmin.SetPlatformPolicy)
					r.With(retentionManage).Put("/retention/policies/{dataClass}/projects/{projectID}", retentionAdmin.SetProjectOverride)
					r.With(retentionManage).Delete("/retention/policies/{dataClass}/projects/{projectID}", retentionAdmin.DeleteProjectOverride)
					r.With(holdManage).Get("/legal_holds", retentionAdmin.ListHolds)
					r.With(holdManage).Post("/legal_holds", retentionAdmin.CreateHold)
					r.With(holdManage).Post("/legal_holds/{id}/release", retentionAdmin.ReleaseHold)
				}

				// The hosts runs reached and were refused (ADR-0044 decision 2,
				// issue 1490), to seed a worker egress allowlist. Either name of
				// the agent governance pair (ADR-0059 R0.15: the manage half
				// saves the section these hosts seed, so it reads them too).
				// Unconditional: no pool answers 503.
				r.With(central(adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage)).
					Get("/worker_egress/hosts", newWorkerEgressHostsHandler(cfg.Pool).Hosts)

				// Agent identity bindings and mandates (ADR-0039, issue 1112).
				// Mounted only with the governance flag on. Shared 0181 grants
				// the four permissions. Listing needs manage OR approve, so an
				// approver can see what waits; approval (which also reactivates a
				// suspended record) needs approve; propose, suspend and revoke
				// need manage. `{id}:verb` is one chi segment: the param stops at
				// the colon.
				if cfg.AgentIdentityAdmin != nil {
					agentIdentities := cfg.AgentIdentityAdmin
					bindingsManage := central(v2agentidentity.PermissionBindingsManage)
					bindingsApprove := central(v2agentidentity.PermissionBindingsApprove)
					bindingsRead := apimw.RequireCentralPermissions(
						permissionResolver, platformauth.PermissionModeAdministration,
						v2agentidentity.PermissionBindingsManage, v2agentidentity.PermissionBindingsApprove,
					)
					mandatesManage := central(v2agentidentity.PermissionMandatesManage)
					mandatesApprove := central(v2agentidentity.PermissionMandatesApprove)
					mandatesRead := apimw.RequireCentralPermissions(
						permissionResolver, platformauth.PermissionModeAdministration,
						v2agentidentity.PermissionMandatesManage, v2agentidentity.PermissionMandatesApprove,
					)
					choicesRead := apimw.RequireCentralPermissions(
						permissionResolver, platformauth.PermissionModeAdministration,
						v2agentidentity.PermissionBindingsManage, v2agentidentity.PermissionBindingsApprove,
						v2agentidentity.PermissionMandatesManage, v2agentidentity.PermissionMandatesApprove,
					)
					r.With(bindingsRead).Get("/agent_identities", agentIdentities.ListBindings)
					r.With(bindingsRead).Get("/agent_identities/definition_digest", agentIdentities.DefinitionDigestOf)
					// The pickers of the identity, grant and mandate forms (issue
					// 4133): projects, the agents of one project and the versions
					// of one agent, by name. Any of the four read permissions of
					// those pages opens it; it returns names and ids only.
					r.With(choicesRead).Get("/agent_identities/choices", agentIdentities.ChoicesOf)
					r.With(bindingsManage).Post("/agent_identities", agentIdentities.CreateBinding)
					r.With(bindingsApprove).Post("/agent_identities/{id}:approve", agentIdentities.ApproveBinding)
					r.With(bindingsManage).Post("/agent_identities/{id}:suspend", agentIdentities.SuspendBinding)
					r.With(bindingsManage).Post("/agent_identities/{id}:revoke", agentIdentities.RevokeBinding)
					// #1462: a re-pin is a new proposal; :approve re-activates it.
					r.With(bindingsManage).Post("/agent_identities/{id}:repin", agentIdentities.RepinBinding)
					r.With(mandatesRead).Get("/mandates", agentIdentities.ListMandates)
					r.With(mandatesManage).Post("/mandates", agentIdentities.CreateMandate)
					r.With(mandatesApprove).Post("/mandates/{id}:approve", agentIdentities.ApproveMandate)
					r.With(mandatesManage).Post("/mandates/{id}:suspend", agentIdentities.SuspendMandate)
					r.With(mandatesManage).Post("/mandates/{id}:revoke", agentIdentities.RevokeMandate)
				}

				// The runtime mode of credential governance (ADR-0039
				// Amendment 2). Mounted only with the flag on. Reading takes
				// manage OR approve; proposing and cancelling take manage;
				// confirming and declining take approve, from another person
				// (the service and the table's CHECK enforce it). The action
				// table says `token: never`: a personal access token and an
				// admin MCP session are refused before these run.
				if cfg.CredentialGovernanceAdmin != nil {
					governance := cfg.CredentialGovernanceAdmin
					modeManage := central(v2credentialgovernance.PermissionModeManage)
					modeApprove := central(v2credentialgovernance.PermissionModeApprove)
					modeRead := apimw.RequireCentralPermissions(
						permissionResolver, platformauth.PermissionModeAdministration,
						v2credentialgovernance.PermissionModeManage, v2credentialgovernance.PermissionModeApprove,
					)
					r.With(modeRead).Get("/credential_governance", governance.GetState)
					r.With(modeRead).Get("/credential_governance/preflight", governance.GetPreflight)
					r.With(modeRead).Get("/credential_governance/changes", governance.ListChanges)
					r.With(modeRead).Get("/credential_governance/would_deny", governance.ListWouldDeny)
					r.With(modeManage).Post("/credential_governance/changes", governance.Propose)
					r.With(modeApprove).Post("/credential_governance/changes/{id}:confirm", governance.Confirm)
					r.With(modeApprove).Post("/credential_governance/changes/{id}:decline", governance.Decline)
					r.With(modeManage).Post("/credential_governance/changes/{id}:cancel", governance.Cancel)
				}

				// Mandate attachments of unattended runs (ADR-0039, issue
				// 1122). Mounted only with the governance flag on. Attaching
				// names the authority an unattended run acts under, so it takes
				// the permission that issues and revokes mandates. The target
				// is read from the path; the handler checks the mandate is in
				// that tenant project.
				if cfg.MandateAttachments != nil {
					attachments := cfg.MandateAttachments
					attachManage := central(v2agentidentity.PermissionMandatesManage)
					r.Route("/mandate_attachments", func(r chi.Router) {
						r.Use(attachManage)
						r.Put("/pipeline_schedules/{projectID}/{versionID}", attachments.AttachPipelineSchedule)
						r.Delete("/pipeline_schedules/{projectID}/{versionID}", attachments.DetachPipelineSchedule)
						r.Put("/index_schedules/{projectID}/{toolkitID}/{indexName}", attachments.AttachIndexSchedule)
						r.Delete("/index_schedules/{projectID}/{toolkitID}/{indexName}", attachments.DetachIndexSchedule)
					})
				}

				// Credential references and agent toolkit bindings (ADR-0039,
				// issue 1124). Mounted only with the governance flag on. They
				// reuse the binding permissions of shared 0181: activating a
				// reference, like approving a binding, makes governed use
				// possible, so it needs approve, and the stager can never be
				// the activator (the store and the 0193 CHECK enforce it).
				// Listing needs manage OR approve; creating a staged reference
				// from scratch (#1482), retire, attach, detach, the toolkit pin
				// and a secret rotation (#1505) need manage; the rotation's
				// :activate needs approve from another operator.
				if cfg.CredentialReferencesAdmin != nil {
					references := cfg.CredentialReferencesAdmin
					referencesManage := central(v2agentidentity.PermissionBindingsManage)
					referencesApprove := central(v2agentidentity.PermissionBindingsApprove)
					referencesRead := apimw.RequireCentralPermissions(
						permissionResolver, platformauth.PermissionModeAdministration,
						v2agentidentity.PermissionBindingsManage, v2agentidentity.PermissionBindingsApprove,
					)
					r.With(referencesRead).Get("/credential_references", references.List)
					r.With(referencesManage).Post("/credential_references", references.Create)
					r.With(referencesRead).Get("/credential_references/{id}", references.Get)
					r.With(referencesApprove).Post("/credential_references/{id}:activate", references.Activate)
					r.With(referencesManage).Post("/credential_references/{id}:retire", references.Retire)
					r.With(referencesManage).Post("/credential_references/{id}:rotate", references.Rotate)
					r.With(referencesManage).Post("/credential_references/{id}:cancel_rotation", references.CancelRotation)
					r.With(referencesManage).Post("/credential_references/{id}:attach", references.Attach)
					r.With(referencesManage).Post("/credential_references/{id}:detach", references.Detach)
					r.With(referencesManage).Put("/agent_identities/{id}/toolkits/{toolkitID}", references.PinToolkit)
					r.With(referencesManage).Delete("/agent_identities/{id}/toolkits/{toolkitID}", references.UnpinToolkit)
				}

				// External agent identities (ADR-0039, issue 1151). Mounted
				// only with the governance flag on. Shared 0186 grants
				// `models.agent_identity.external.manage`; every route needs it,
				// and activation also needs the binding approval permission of
				// shared 0181, because it makes approved bindings usable.
				if cfg.ExternalAgentIdentityAdmin != nil {
					externalIdentities := cfg.ExternalAgentIdentityAdmin
					externalManage := central(v2agentidentity.PermissionExternalManage)
					externalApprove := central(v2agentidentity.PermissionBindingsApprove)
					r.With(externalManage).Get("/external_agent_identities", externalIdentities.ListExternalIdentities)
					r.With(externalManage).Post("/external_agent_identities", externalIdentities.CreateExternalIdentity)
					// The reconcile loop's open drift findings (issue 1154).
					r.With(externalManage).Get("/external_agent_identities/drift", externalIdentities.ListDriftFindings)
					r.With(externalManage).Post("/external_agent_identities/{id}:provision", externalIdentities.ProvisionExternalIdentity)
					r.With(externalManage, externalApprove).Post("/external_agent_identities/{id}:activate", externalIdentities.ActivateExternalIdentity)
					r.With(externalManage).Post("/external_agent_identities/{id}:suspend", externalIdentities.SuspendExternalIdentity)
					r.With(externalManage).Post("/external_agent_identities/{id}:resume", externalIdentities.ResumeExternalIdentity)
					r.With(externalManage).Post("/external_agent_identities/{id}:retire", externalIdentities.RetireExternalIdentity)
				}

				// The kill switch (ADR-0041 decision 1, issue 1493): every
				// scope, behind safety.suspend in the administration mode
				// (shared 0194). The platform scope also needs the typed
				// "STOP" in the body. Mounted unconditionally: a nil handler
				// answers 503, so a composition without it fails visibly.
				{
					suspensions := cfg.ExecutionSuspensions
					suspend := central(safetyPermission)
					r.With(suspend).Get(v2safety.AdminPath, suspensions.AdminList)
					r.With(suspend).Post(v2safety.AdminPath, suspensions.AdminCreate)
					r.With(suspend).Post(v2safety.AdminResumePath, suspensions.AdminResume)
				}

				// The security signal read API, central surface (ADR-0058
				// E5.2a, issue 2404): every project and the platform
				// partition, behind security.signals.view in the
				// administration mode (shared 0327). Reads: no audit row, no
				// elevation action entry (decision 8 rule 7 denies only
				// manage, export and reidentify actions).
				{
					signals := securitySignalHandler(cfg, centralEvidenceRead, projectEvidenceRead)
					view := central(v2security.PermissionView)
					r.With(view).Get(v2security.AdminListPath, signals.AdminList)
					r.With(view).Get(v2security.AdminDetailPath, signals.AdminDetail)
					// The overview's counts and the notice reference lookup
					// (E5.2b, issue 2668), on the same gate.
					r.With(view).Get(v2security.AdminAggregatePath, signals.AdminAggregate)
					r.With(view).Get(v2security.AdminReferencePath, signals.AdminReference)
					// The live feed (E5.12, issue 2414): security.signals.view
					// OR security.signals.project.view in some project, decided
					// in the handler before the stream starts; each frame is
					// relayed only to a viewer who may see its project.
					r.Get(v2security.StreamPath, securitySignalStream(cfg, permissionResolver, coreResolver).Serve)
					// An evidence reference that a signal carries (ADR-0058
					// E7.1b): runs.evidence.read in the administration mode,
					// and the handler checks the caller's view of the
					// signal, a reason code, and audits each read. Bound to
					// a signal: no run or step id is taken from the request.
					r.With(central(adminaccess.RunsEvidenceRead)).
						Post(v2runevidence.CentralReferencePath, evidenceReferences.ResolveCentral)
					// The posture card's entries (E5.18, issue 2678), on the
					// same gate; a source that cannot be read gives no entry.
					r.With(view).Get(v2security.AdminPosturePath,
						v2security.NewPostureHandler(cfg.SecuritySignalPosture).AdminPosture)
					// The Client health card's aggregates (ADR-0058 E9.12, issue
					// 2704), on the same gate: counts over the client telemetry
					// recent window and each kind's policy, with no user id,
					// email or message text.
					r.With(view).Get(v2telemetry.HealthPath, v2telemetry.NewHealth(v2telemetry.HealthConfig{
						Store: cfg.ClientHealth,
						Policy: func(ctx context.Context) (platformconfig.ClientTelemetryPolicy, error) {
							policy, err := nativePolicy.Policy(ctx)
							return policy.Telemetry, err
						},
					}).Serve)
					// The rules API (ADR-0058 E5.13a, issue 2415): the list
					// behind security.signals.view, the update and the reset
					// behind security.signals.manage (`deny` under an
					// elevation, the action table). No delete route exists.
					// A nil service answers 503.
					v2security.NewRulesHandler(cfg.SecuritySignalRules).
						MountAdmin(r, view, central(v2security.PermissionManage))
					// The notification routes (ADR-0058 E5.6d, issue 2673):
					// the reads behind security.signals.view, the writes
					// behind security.signals.manage (`deny` under an
					// elevation). No pool answers 503.
					// A reader sees how many named users a route reaches,
					// not who: the ids need security.signals.manage.
					v2security.NewRoutesHandler(securitySignalRoutes(cfg), v2security.HoldsCentral(apimw.HoldsPermissionIn(
						permissionResolver, platformauth.PermissionModeAdministration, v2security.PermissionManage))).
						MountAdmin(r, view, central(v2security.PermissionManage))
					// The triage (ADR-0058 E5.5a, issue 2407): the review
					// and the response actions behind security.signals.review
					// (`flag` under an elevation, the action table);
					// suspend_agent also needs safety.suspend, checked in the
					// handler, and suspends through the kill switch service.
					// throttle_user (E5.14a, issue 2416) also needs
					// llm.policy.manage, the narrow permission that writes a
					// rate_limit governance entry (ADR-0059 decision 2).
					v2security.NewReviewHandler(securitySignalReviewStore(cfg), cfg.SuspensionService,
						v2security.HoldsCentral(apimw.HoldsPermissionIn(permissionResolver,
							platformauth.PermissionModeAdministration, safetyPermission))).
						WithThrottle(cfg.SecuritySignalResponses, v2security.HoldsCentral(apimw.HoldsPermissionIn(
							permissionResolver, platformauth.PermissionModeAdministration, adminaccess.LLMPolicyManage))).
						MountAdmin(r, central(v2security.PermissionReview))
					// The responses' list and early end (E5.14a, E5.14b),
					// behind security.signals.review.
					v2security.NewResponsesHandler(securitySignalResponses(cfg)).
						MountAdmin(r, central(v2security.PermissionReview))
					// Re-identification of a pseudonym with a stated reason
					// (ADR-0058 E7.3, issue 2431): security.signals.reidentify
					// in the administration mode, which no built-in role
					// holds; `deny` under an elevation (the action table).
					// The handler audits each attempt before it answers.
					r.With(central(v2security.PermissionReidentify)).
						Post(v2security.AdminReidentifyPath, securitySignalReidentify(cfg).Reidentify)
				}

				// The audit export chains (ADR-0058 section 6, E4.15a, issue
				// 2571): the breaks, and the re-anchor that acknowledges one.
				// Behind security.signals.manage in the administration mode;
				// a re-anchor is a detection-weakening change and has an
				// elevation action entry that denies it to an elevation.
				// Mounted unconditionally: a nil handler answers 503.
				{
					manage := central(adminaccess.SecuritySignalsManage)
					r.With(manage).Get(v2auditchain.StatePath, cfg.AuditChain.State)
					r.With(manage).Post(v2auditchain.ReanchorPath, cfg.AuditChain.Reanchor)
				}
				// The administrator export sinks (ADR-0058 section 6, E4.3b,
				// issue 2662): the records, Send test event, the backfill and
				// the settings, behind security.export.manage in the
				// administration mode. Every write is `deny` under an
				// elevation (action_rows.go). Mounted unconditionally: a
				// Handler without the services answers 503
				// sink_store_unavailable.
				{
					exportManage := central(adminaccess.SecurityExportManage)
					r.With(exportManage).Get(admin.AuditExportSinksPath, adminHandler.AuditExportSinksList)
					r.With(exportManage).Post(admin.AuditExportSinksPath, adminHandler.AuditExportSinkCreate)
					r.With(exportManage).Get(admin.AuditExportSinkPath, adminHandler.AuditExportSinkGet)
					r.With(exportManage).Put(admin.AuditExportSinkPath, adminHandler.AuditExportSinkUpdate)
					r.With(exportManage).Delete(admin.AuditExportSinkPath, adminHandler.AuditExportSinkDelete)
					r.With(exportManage).Post(admin.AuditExportSinkTestPath, adminHandler.AuditExportSinkTest)
					r.With(exportManage).Post(admin.AuditExportSinkBackfillPath, adminHandler.AuditExportSinkBackfill)
					// The re-drive of a sink's dead letters (E4.16, issue 2572).
					r.With(exportManage).Post(admin.AuditExportSinkRedrivePath, adminHandler.AuditExportSinkRedrive)
					r.With(exportManage).Get(admin.AuditExportSettingsPath, adminHandler.AuditExportSinkSettings)
				}

				// The cross-project agent registry (ADR-0040 decision 1),
				// JSON or CSV, behind configuration.governance like the
				// Agent Lifecycle section, or either name of the agent
				// governance pair (ADR-0059 R0.15).
				r.With(central(adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage)).
					Get(v2agentlifecycle.AdminRegistryPath, v2agentlifecycle.NewHandler(agentLifecycle, nil).AdminRegistry)

				// The delegations that await review (ADR-0044 Amendment 1,
				// A1.3; epic 2156 story S6): the queue the migration of
				// existing compositions left, per project, and the scan that
				// writes the grants it missed. Behind the permission of the
				// Delegation section it explains, or the agent governance pair
				// (ADR-0059 R0.15): the list reads with either name, the scan
				// writes with agents.governance.manage only. Mounted
				// unconditionally: a handler without the grant store answers
				// 503.
				r.With(central(adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage)).
					Get("/delegation_review", adminHandler.DelegationReviewList)
				r.With(central(adminaccess.AgentsGovernanceManage)).
					Post("/delegation_review/scan", adminHandler.DelegationReviewScan)

				// The connector approval queue (ADR-0044 decision 1, #1501):
				// every request, approve and reject, behind connector.approve
				// in the administration mode (shared 0207). Mounted
				// unconditionally: a nil store answers 503.
				{
					connectors := v2connectorrequests.NewHandler(connectorRequests, connectorGate)
					approve := central(connectorapproval.ApprovePermission)
					r.With(approve).Get(v2connectorrequests.AdminRequestsPath, connectors.AdminList)
					r.With(approve).Get(v2connectorrequests.AdminRequestPath, connectors.AdminGet)
					r.With(approve).Post(v2connectorrequests.AdminApprovePath, connectors.Approve)
					r.With(approve).Post(v2connectorrequests.AdminRejectPath, connectors.Reject)
					// The on-ramp to approved_only: the connectors in use
					// that no approved request covers, and requests for them.
					r.With(approve).Get(v2connectorrequests.AdminInventoryPath, connectors.AdminInventory)
					r.With(approve).Post(v2connectorrequests.AdminInventoryRequestsPath, connectors.CreateInventoryRequests)
				}

				// The console capability document (ADR-0059 R3.1a): the
				// areas and items the caller can open, their roles and their
				// elevation. Not gated: a caller with no administration
				// permission gets 200 with no area. The handler resolves
				// the caller's set with the call the gates above make.
				//
				// Marked as an administration route so that, during a
				// maintenance window, a holder of any administration
				// permission still reads the document of the console the
				// window leaves open to them; anybody else meets the
				// window. The document grants nothing, so the mark opens
				// no other route.
				consoleRoles := cfg.ConsoleRoles
				if consoleRoles == nil && cfg.Pool != nil {
					consoleRoles = v2adminconsole.NewPostgresRoles(cfg.Pool)
				}
				// The elevation of the caller's session, from the ledger
				// (R3.10a): the banner counts down from it.
				consoleElevations := cfg.ConsoleElevations
				if consoleElevations == nil && cfg.Pool != nil {
					consoleElevations = v2adminconsole.NewPostgresElevationReader(cfg.Pool)
				}
				v2adminconsole.NewHandler(permissionResolver, consoleRoles, consoleElevations).
					WithAssistantAvailability(adminAssistantPanel(cfg, permissionResolver, auditRecorder).Available).
					Register(r, apimw.MarkAdministrationRoute)

				// The entitlement export (ADR-0044 decision 5, #1501): who
				// holds which role on which project and agent, and which
				// governance capabilities each carries. CSV (streamed) or
				// JSON pages, behind entitlements.export (shared 0209).
				r.With(central(entitlementsdomain.ExportPermission)).
					Get(v2entitlements.AdminPath, v2entitlements.NewHandler(adminEntitlements).Export)
				// The access review export (ADR-0059 R4.3): the role holders,
				// the grant history, the tokens with administration access
				// and the elevations of a period, in a file. The security
				// auditor runs it through access.roles.view, the gate of the
				// Access reads it puts in a file; entitlements.export opens it
				// too. Every run is audited.
				r.With(central(adminaccess.AccessRolesView, adminaccess.AdminAuthUsers, adminaccess.ModesUsers,
					entitlementsdomain.ExportPermission)).
					Get(v2entitlements.AccessReviewPath, v2entitlements.NewAccessReviewHandler(adminAccessReview).Export)

				// The credential inventory and the cross-project permission
				// trimming report (ADR-0044 decision 5): reads behind
				// credentials.inventory.read, a revoke or a removal behind
				// credentials.inventory.manage. Under the audited
				// /api/v2/console/ prefix; each change also appends a
				// security audit event.
				{
					review := v2credentialreview.NewHandler(cfg.CredentialReview, cfg.PermissionTrimming, nil)
					r.With(central(v2credentialreview.ReadPermission)).
						Get(v2credentialreview.InventoryPath, review.Inventory)
					r.With(central(v2credentialreview.ManagePermission)).
						Post(v2credentialreview.InventoryRevokePath, review.Revoke)
					r.With(central(v2credentialreview.ReadPermission)).
						Get(v2credentialreview.AdminTrimmingPath, review.AdminTrimming)
					r.With(central(v2credentialreview.ManagePermission)).
						Post(v2credentialreview.AdminTrimmingRemove, review.AdminRemove)
				}

				// Regular app admin endpoints (with projectID)
				//
				// #130: POST/PUT/DELETE used to be mounted onto coreHandler.Users
				// as well. That handler does no method branching — every verb ran
				// the listing SELECT and answered 200 with the member list — so
				// Invite / Edit role / Remove all reported success and wrote
				// nothing. They now reach real handlers, each gated on the same
				// legacy permission its Python counterpart declares
				// (legacy/plugins/admin/api/v2/users.py).
				// The member LISTING was the last write-free route in this block
				// with no gate at all, and it is the one that discloses the most:
				// coreHandler.Users joins auth_core__project_user_role for the
				// named project and answers with every member's EMAIL, name and
				// roles. Any authenticated principal, a PAT holder included,
				// could enumerate any project's membership by editing the
				// {projectID} segment. Its own three writes beside it have been
				// gated since #130.
				//
				// The legacy runtime declares `configuration.users.users.view` on the same
				// handler (legacy/plugins/admin/api/v2/users.py, API.get), which
				// is the string the /elitea_core fallback copy of this route
				// already carries.
				//
				// TWO REGISTRATIONS, BECAUSE THE MODE DIFFERS — the same split
				// the create and edit writes below needed, for the same reason.
				// Read them together.
				//
				//   `{mode}` resolves in DEFAULT mode. It serves the project
				//   settings Members page, which the web app calls as
				//   `/console/users/default/{projectID}`. legacyrbac answers a
				//   default-mode gate purely from the caller's membership OF
				//   THAT PROJECT, which is what this page means.
				//
				//   `administration` is a STATIC segment resolved CENTRALLY. It
				//   serves the admin panel's project member dialog and activity
				//   drawer, which call `/console/users/console/{projectID}`
				//   (apps/elitea-web/src/pages/admin/api/adminProjectsApi.ts).
				//   An operator acting on projects they are not a member of
				//   scores zero in default mode, so the default-mode gate alone
				//   would answer 403 to every legitimate caller of that dialog.
				//
				// The static registration is REQUIRED, not decorative: chi falls
				// through to the `{mode}` route for a method the static node does
				// not carry, so without a static GET here the admin panel's read
				// would land on the default-mode gate and break.
				//
				// migrations/shared/0085 grants the administration-mode holders.
				// The default-mode ones are already 0068's.
				//
				// The two default-mode reads take `projectPermission`, not the
				// inline RequireResolvedPermissions the three writes below use.
				// The two are the same middleware over the same resolver in
				// production — cfg.ProjectPermissionResolver is unset there —
				// but the helper is the one a route test can inject, and a gate
				// with no injectable resolver can be proved only in the refusing
				// direction. Without the admitting direction, a gate that
				// refuses EVERY caller reads as a pass.
				r.With(projectPermission("configuration.users.users.view")).
					Get("/users/{mode}/{projectID}", coreHandler.Users)
				// The administration member routes accept projects.members.manage
				// beside each legacy configuration.users.users.* name (ADR-0059
				// R0.6a); a holder of the legacy names sees no change
				// (testdata/central_project_admin_legacy.golden).
				r.With(central(adminaccess.ProjectsMembersManage, adminaccess.ConfigurationUsersUsersView)).
					Get("/users/console/{projectID}", coreHandler.Users)
				r.With(apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					"configuration.users.users.create",
				)).Post("/users/{mode}/{projectID}", coreHandler.UsersCreate)
				r.With(apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					"configuration.users.users.edit",
				)).Put("/users/{mode}/{projectID}", coreHandler.UsersUpdate)
				r.With(apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					"configuration.users.users.delete",
				)).Delete("/users/{mode}/{projectID}", coreHandler.UsersDelete)
				// The same invite/edit-role writes in ADMINISTRATION mode — what
				// the admin Projects page's "Manage project member" dialog calls
				// (unit A14). Registered as STATIC segments so chi's trie prefers
				// them over the `{mode}` routes above, leaving those untouched.
				//
				// They are separate registrations because the GATE differs, not
				// the handler. The `{mode}` routes resolve
				// `configuration.users.users.*` in DEFAULT mode, which
				// `legacyrbac.PostgresResolver` answers purely from the caller's
				// membership OF THAT PROJECT — so a global administrator who is
				// not a member of the project scores zero permissions and is
				// refused, and the admin panel's whole purpose is acting on
				// projects one is not in. Legacy gates the same handler on the
				// same permission resolved in administration mode
				// (legacy/plugins/admin/api/v2/users.py maps BOTH modes to the
				// same body, and its `recommended_roles` names `administration`).
				//
				// THEY TAKE THE `Administration…` HANDLERS, not the `{mode}`
				// ones. A static segment binds no URL parameter, so the shared
				// handler's `chi.URLParam(r, "mode")` was empty on every one of
				// these requests and the dialog's submit answered
				// `404 {"error":"unknown mode"}`. The GET above never showed it,
				// because Handler.Users reads no mode. See the header of
				// internal/api/v2/eliteacore/users_write.go.
				//
				// The DELETE is the central removal of ADR-0059 R0.6a: the update
				// refuses an empty role set, and the `{mode}` DELETE above needs a
				// membership of the project. A static segment, like the other two,
				// so chi prefers it over `{mode}`. Every write here is under the
				// no-escalation rule of eliteacore/users_write_policy.go, and one
				// into a project the caller is not a member of marks its audit
				// record central_override.
				r.With(central(adminaccess.ProjectsMembersManage, adminaccess.ConfigurationUsersUsersCreate)).
					Post("/users/console/{projectID}", coreHandler.AdministrationUsersCreate)
				r.With(central(adminaccess.ProjectsMembersManage, adminaccess.ConfigurationUsersUsersEdit)).
					Put("/users/console/{projectID}", coreHandler.AdministrationUsersUpdate)
				r.With(central(adminaccess.ProjectsMembersManage, adminaccess.ConfigurationUsersUsersDelete)).
					Delete("/users/console/{projectID}", coreHandler.AdministrationUsersDelete)
				// The project ROLE listing, gated the same way and for the same
				// reason as the member listing above: `coreHandler.Roles` reads
				// auth_core__project_role for the named project, legacy
				// declares `configuration.roles.roles.view` on the same handler
				// (legacy/plugins/admin/api/v2/roles.py, ProjectAPI.get), and
				// two callers reach it in two modes — the project settings page
				// as `/console/roles/default/{projectID}` and the admin panel's
				// member dialog as `/console/roles/console/{projectID}`
				// (apps/elitea-web/src/pages/admin/ProjectMemberDialog.tsx).
				//
				// The two role listings do NOT get the same holders. The legacy
				// matrix gives the administration-mode viewer
				// `configuration.roles.roles.view` and withholds
				// `configuration.users.users.view` from that same role. 0085
				// transcribes that difference rather than levelling it.
				r.With(projectPermission("configuration.roles.roles.view")).
					Get("/roles/{mode}/{projectID}", coreHandler.Roles)
				r.With(central(adminaccess.ConfigurationRolesRolesView)).
					Get("/roles/console/{projectID}", coreHandler.Roles)

				// Role DEFINITIONS — create, rename, delete (gap G9).
				//
				// The two GETs above LIST roles. Nothing could add one, rename
				// one, or take one away, while the original
				// legacy/plugins/admin/api/v2/roles.py is full CRUD. A
				// deployment that wanted a `security_reviewer` role had to
				// INSERT it into auth_core__role by hand.
				//
				// THE SECOND SEGMENT IS NOT A PROJECT ID HERE. These three take
				// `{scope}/{mode}` — the shape /admin/permissions already uses,
				// where the first segment picks the matrix (administration,
				// public, support) and the second the target mode. That is the
				// pair the admin Roles page's four tabs are keyed on, and the
				// role columns those tabs render come from exactly that pair.
				//
				// chi keeps the two shapes apart: `{mode}` and `{scope}` are
				// separate param nodes, and the static `administration` node
				// the GET above registers carries no POST/PUT/DELETE, so those
				// fall through to `{scope}`.
				// TestAdminRoleWriteRoutesResolve pins that resolution, because
				// it is a property of chi's trie rather than of this file.
				//
				// Gated on the three permissions roles.py declares, resolved in
				// ADMINISTRATION mode like every other admin-panel gate above.
				// They are distinct from `configuration.roles.permissions.*`:
				// moving a checkbox in the matrix and deleting the role that
				// checkbox belongs to are different privileges, and legacy
				// separates them too.
				//
				// migrations/shared/0111 grants them. No migration did before,
				// so all three would have answered 403 to every caller on a
				// clean database.
				r.With(central(admin.RolesCreatePermission)).
					Post("/roles/{scope}/{mode}", adminHandler.AdminRoleCreate)
				r.With(central(admin.RolesEditPermission)).
					Put("/roles/{scope}/{mode}", adminHandler.AdminRoleRename)
				r.With(central(admin.RolesDeletePermission)).
					Delete("/roles/{scope}/{mode}", adminHandler.AdminRoleDelete)

				// App requests / moderation (unit A14). Four routes, of which
				// three did not exist and the fourth answered from a constant:
				// `moderation_status/{mode}/{projectID}/{entityID}` returned
				// `{"status":"approved"}` to every caller for every entity while
				// its POST created nothing, so the catalogue's "Request Access"
				// button wrote to nowhere and the gate it feeds always said yes.
				// See internal/api/v2/moderation/requests.go.
				//
				// Gated on the permissions the legacy handlers declare
				// (legacy/plugins/admin/api/v2/moderation_status*.py). The split
				// between CENTRAL and RESOLVED is the same one the schedules and
				// admin-user writes needed: an operator answering requests that
				// arrive from every tenant is a member of none of those
				// projects, so a project-scoped resolver would refuse every
				// legitimate moderator — while the two project-scoped routes are
				// exactly as project-scoped as they look.
				//
				// `administration` is a STATIC segment on the queue and the
				// decision, so neither binds a `{mode}` param and both handlers
				// state their mode by existing rather than sniffing the URL.
				// `requireModeration` is #209's `central("admin.moderation")` —
				// the same middleware that gated the stub this route replaces.
				r.With(requireModeration).
					Get("/moderation_statuses/console", moderationHandler.AdministrationRequests)
				r.With(apimw.RequireCentralPermissions(
					permissionResolver, platformauth.PermissionModeAdministration,
					adminaccess.AdminModerationEdit,
				)).Put("/moderation_status/console", moderationHandler.AdministrationRequestUpdate)
				r.With(apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					"admin.moderation.view",
				)).Get("/moderation_status/{mode}/{projectID}/{entityID}", moderationHandler.Requests)
				r.With(apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					"admin.moderation.create",
				)).Post("/moderation_status/{mode}/{projectID}/{entityID}", moderationHandler.RequestCreate)
				// Withdraw (#544). The same permission as the POST, on purpose:
				// a person who may file a request may take it back, so no
				// deployment needs a new grant. The handler scopes the delete to
				// the CALLER's own rows in SQL, so an `administration` value on
				// `{mode}` does not let a moderator erase what they answered.
				r.With(apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					"admin.moderation.create",
				)).Delete("/moderation_status/{mode}/{projectID}/{entityID}", moderationHandler.RequestDelete)

				// Self-service "request a project" (#871). No permission
				// wrapper on either route — deliberately: r.Use(apimw.Auth(...))
				// already gates everything under /api/v2 (this whole block is
				// inside that group), and the issue's own gate is "any
				// authenticated user may request", not a granted string. The
				// APPROVAL half stays on the PUT above, which already answers
				// this exact request shape (an `id` and a `status`) — see
				// internal/api/v2/moderation/project_requests.go for the branch
				// that runs the project-creation pipeline instead of a plain
				// status flip when the row names this issue type.
				r.Post("/moderation_status/project_request", moderationHandler.CreateProjectRequest)
				r.Get("/moderation_status/project_requests/mine", moderationHandler.MyProjectRequests)

				// Preserve current-main gateway administration. Server-side
				// permission enforcement is required even when the UI hides
				// these controls.
				//
				// This gate used `apimw.RequirePermissions`, which reads
				// `auth.User.Permissions` instead of asking the resolver.
				// Production never fills that field. The only source that
				// assigned it was the legacy Redis-RPC validator that #383
				// deleted, and production wires
				// `authsvc.NewPrincipalValidator` instead, which leaves the
				// field nil. So the gate refused EVERY caller by construction,
				// the operator included, and no migration could reach it. That
				// is #386.
				//
				// `RequireCentralPermissions` in the `administration` mode is
				// what every neighbour in this block uses, and it is the right
				// shape here: the path carries no `{projectID}`, so the surface
				// is platform-wide rather than project-scoped. The permission
				// string does not change.
				// shared/0082_admin_panel_permissions.sql grants it.
				// The store is built over the shared pool because the config it
				// holds is global and durable (issue #322). It used to be a
				// process-local struct, which made a PUT a per-replica opinion
				// that a restart discarded.
				if cfg.BudgetAlertStore == nil {
					cfg.BudgetAlertStore = gateway.NewBudgetAlertStore(cfg.Pool)
				}
				budgetAlertHandler := gateway.NewBudgetAlertHandler(cfg.BudgetAlertStore)
				// Every change of a guardrail row writes its config.changed
				// event, and a detection-weakening one raises
				// platform.control_disabled from it (issue 2636).
				// A routing rule decides which credentials a model may use:
				// every committed write is announced to the gateway's
				// credential cache (issue #3501).
				governanceHandler := gateway.NewGovernanceHandler(cfg.Pool, gateway.WithGovernanceAudit(mustGovernanceAudit()),
					gateway.WithGovernanceCredentialChanges(cfg.CredentialChanges, apimw.PublicProjectID()))
				// The LLM Proxy surface: the gateway's enforcement status and
				// the model price catalogue, joined to the usage that makes the
				// catalogue actionable. The status, usage and logs are usage
				// reads; the prices are the catalogue (gates below).
				//
				// `cfg.GatewayStatus` may be nil. A deployment with no gateway
				// address is supported, and the handler reports that posture
				// rather than the composition refusing to build — but it is
				// passed as a typed field rather than assigned into the
				// interface here, because boxing a nil *GatewayStatusClient
				// would make the handler's `status == nil` check false and turn
				// "not configured" into a nil-receiver call.
				//
				// The pool is passed only when it is non-nil, for the same
				// reason: `llmProxyQuerier` is an interface, and a nil
				// *pgxpool.Pool boxed into it is NOT nil, so the handler's
				// "no database pool" branches would never run and the first
				// read would panic on a nil receiver instead.
				var llmProxyDB gateway.LLMProxyQuerier
				if cfg.Pool != nil {
					llmProxyDB = cfg.Pool
				}
				llmProxyHandler := gateway.NewLLMProxyHandler(llmProxyDB, cfg.GatewayStatus)
				// One gate per sub-surface (ADR-0059 R0.3). Until R0.3 one
				// group-wide `configuration.governance` gate covered all of
				// /gateway, so a person who should manage models and spend had
				// to be given `admin`. Each gate now accepts the narrow name of
				// ADR-0059 decision 2 OR `configuration.governance`, so a
				// holder of the legacy name sees no change
				// (testdata/admin_gateway_legacy.golden). The sub-routers take
				// the gates as arguments, so a route cannot be mounted
				// without one. Shared 0261 grants the narrow names.
				requireLLMUsageView := central(adminaccess.LLMUsageView)
				requireLLMAlertsManage := central(adminaccess.LLMAlertsManage)
				requireLLMPolicyView := central(adminaccess.LLMPolicyView)
				// The governance writes admit a policy OR a guardrails
				// manager; the handler then decides by the kind of the row, so
				// only the second writes a guardrail (gateway/gates.go).
				requireLLMPolicyOrGuardrailsManage := central(
					adminaccess.LLMPolicyManage, adminaccess.LLMGuardrailsManage,
				)
				// The kind check reads the permissions the Manage gate resolved
				// for this request (administration mode, no project), so it
				// asks the resolver no second time and cannot disagree with
				// the gate about who the caller is.
				holdsCentralAdministrationPermission := func(r *http.Request, names ...string) bool {
					held, ok := apimw.ResolvedProjectPermissions(
						r.Context(), platformauth.PermissionModeAdministration, "",
					)
					return ok && slices.ContainsFunc(names, func(name string) bool {
						return slices.Contains(held, name)
					})
				}
				catalogueGates := v2configs.CatalogueGates{
					View:   central(adminaccess.LLMCatalogueView),
					Manage: central(adminaccess.LLMCatalogueManage),
				}
				r.Route("/gateway", func(r chi.Router) {
					r.Mount("/", budgetAlertHandler.Routes(requireLLMUsageView, requireLLMAlertsManage))
					governanceHandler.Register(r, gateway.GovernanceGates{
						View:   requireLLMPolicyView,
						Manage: requireLLMPolicyOrGuardrailsManage,
						Holds:  holdsCentralAdministrationPermission,
					})
					llmProxyHandler.Register(r, gateway.LLMProxyGates{
						Usage:           requireLLMUsageView,
						CatalogueView:   catalogueGates.View,
						CatalogueManage: catalogueGates.Manage,
					})
					// PLATFORM-WIDE provider credentials — the public
					// project's shared `ai_credentials` rows, which the LLM
					// gateway already resolves for every project (issue
					// #316). See global_providers.go for why this is the
					// same rows and the same handlers rather than a second
					// credential model.
					//
					// The listing takes the catalogue view gate; every other
					// route, `check` and `revalidate` included (they use the
					// stored credential), the manage gate.
					r.Mount("/providers", configurationsHandler.GlobalProviderRoutes(catalogueGates))
					// PLATFORM-WIDE models — the other half. A credential
					// authenticates; a model is what a caller addresses.
					// Both are the public project's shared rows, and the
					// gateway resolves a public model against public
					// credentials ONLY, so the two surfaces are mounted
					// together and global_models.go enforces that pairing.
					r.Mount("/platform_models", configurationsHandler.GlobalModelRoutes(catalogueGates))
					// The PLATFORM DEFAULT model (#6826): which platform
					// model a new project starts with, and what a project
					// with no usable default of its own falls back to.
					// platform_default_model.go has the precedence.
					r.Mount("/default_model", configurationsHandler.PlatformDefaultModelRoutes(catalogueGates))
				})
				// PLATFORM-WIDE web search provider keys (#4199): the public
				// project's shared tavily, firecrawl and brave_search rows,
				// which the freeze already resolves for every project. Same
				// catalogue gates as the LLM providers above; see
				// global_web_providers.go for why this is the same write path.
				r.Mount("/web-providers", configurationsHandler.WebProviderRoutes(catalogueGates))
			})

			// === Configurations ===
			//
			// The per-project CREDENTIAL surface: 22 routes that derive the
			// tenant schema from `{projectID}` and then read, write or delete
			// that project's `configuration` rows. Until #496 the mounted
			// subrouter applied NO gate — see the Routes() header in
			// internal/api/v2/configurations/handler.go for what that let any
			// authenticated caller do to any project, and for the permission
			// each route now takes.
			//
			// `configurationsHandler` is built at the top of this function and
			// mounted twice — see its declaration for why one construction is
			// load-bearing rather than tidy.
			//
			// The gates live inside the package, not on this mount, for the two
			// reasons /secrets gives: the routes need five different strings, and
			// a mount carries one middleware. `coreResolver` is used rather than
			// `permissionResolver` so the route tests can substitute a resolver
			// through cfg.ProjectPermissionResolver, exactly as the sibling
			// groups below do; production leaves that field unset and both names
			// are the same object.
			r.Mount("/configurations", configurationsHandler.Routes())

			// What a credential form offers as "Default app" (ADR-0057
			// decision 5): the Microsoft apps an administrator registered that
			// are active, serve the credential type and serve the project.
			// The permission is the one the form's own create button takes
			// (the connection check shares it); the answer carries no client
			// id, authority or secret, and the registry applies the
			// availability rule again at every sign-in.
			var microsoftOffers v2microsoftapps.Source
			if microsoftResolver != nil {
				microsoftOffers = microsoftResolver
			}
			r.With(projectPermission(v2configs.CurrentConfigurationCreatePermission)).
				Get(v2microsoftapps.Path, v2microsoftapps.New(microsoftOffers).List)

			// The Microsoft sign-in's authenticated half (ADR-0057 decision 6):
			// start builds the Entra authorization URL for a saved credential,
			// redeem hands the access token of a finished sign-in to the person
			// who started it. Both take the credential's update permission in the
			// body's project_id, the permission the stored check takes.
			microsoftLoginGate := apimw.RequireResolvedPermissionsForProject(
				coreResolver, platformauth.PermissionModeDefault,
				v2microsoftlogin.BodyProject, v2configs.CurrentConfigurationUpdatePermission)
			r.With(v2microsoftlogin.DecodeStart, microsoftLoginGate).
				Post(v2microsoftlogin.StartPath, microsoftLogin.Start)
			r.With(v2microsoftlogin.DecodeRedeem, microsoftLoginGate).
				Post(v2microsoftlogin.RedeemPath, microsoftLogin.Redeem)

			// === Secrets ===
			// Mounted under "/secrets" — the legacy PLUGIN name — while the
			// subrouter's own three prefixes are the plugin's RESOURCE
			// MODULES (secrets.py / secret.py / hide.py). The doubled
			// "secrets" in /api/v2/secrets/secrets/default/{projectID} is the
			// real legacy shape, shared by apps/elitea-ui, elitea-sdk,
			// admin_ui and qa/elitea-api-testing. #137 read it as a
			// double-mount bug and moved the routes to the v2 root, which
			// broke every consumer outside apps/elitea-web; #151 restores it.
			// The resolver gates BOTH mode families: the `administration`
			// routes over the GLOBAL vault (unit A14) and the `default`
			// project routes, which until then had no gate at all — any
			// authenticated caller could name any {projectID} and read that
			// project's secret VALUES in plaintext. Both gates live inside
			// the package, because chi carries no per-route gate across this
			// mount.
			r.Mount("/secrets", prebuiltMCPVault.Routes())

			// === Notifications ===
			//
			// Every route here names {projectID} and then reads or writes
			// centry.notifications for that project. They shipped with NO gate
			// of any kind: not a permission, not a membership check.
			//
			// The permissions are transcribed from the legacy notifications
			// plugin, which is the same source the REVIEWED copy of this surface
			// uses — internal/api/v2/notifications/api.go gates the identical
			// paths on the identical four strings. That copy is registered by
			// production_router.go only when cfg.CurrentNotifications is
			// composed, and chi prefers its static path over this group's mount,
			// so it SHADOWS these five registrations wherever it exists. Where it
			// does not exist, this group is what answers, and until now it
			// answered ungated. Two registrations of one surface must not carry
			// two different authorization contracts.
			//
			//   notifications.py GET    → models.notifications.notifications.list
			//   notifications.py PUT    → models.notifications.notification.update
			//   notifications.py DELETE → models.notifications.notification.delete
			//   notification.py  PUT    → models.notifications.notification.update
			//   notification.py  DELETE → models.notifications.notification.delete
			//
			// migrations/shared/0079_notification_permissions.sql grants all
			// four in DEFAULT mode, with the legacy matrix split: the list and
			// the delete go to admin, editor and viewer, and the update goes to
			// admin and editor alone.
			requireNotificationUpdate := projectPermission("models.notifications.notification.update")
			requireNotificationDelete := projectPermission("models.notifications.notification.delete")
			r.Route("/notifications", func(r chi.Router) {
				r.With(projectPermission("models.notifications.notifications.list")).
					Get("/notifications/prompt_lib/{projectID}", coreHandler.Notifications)
				r.With(requireNotificationUpdate).
					Put("/notification/prompt_lib/{projectID}/{notificationID}", coreHandler.UpdateNotification)
				r.With(requireNotificationDelete).
					Delete("/notification/prompt_lib/{projectID}/{notificationID}", coreHandler.UpdateNotification)
				r.With(requireNotificationDelete).
					Delete("/notifications/prompt_lib/{projectID}", coreHandler.UpdateNotification)
				r.With(requireNotificationUpdate).
					Put("/notifications/prompt_lib/{projectID}", coreHandler.UpdateNotification)
			})

			// === elitea_core plugin routes ===
			r.Route("/elitea_core", func(r chi.Router) {
				// projectScoped closes the cross-project hole measured in #302.
				// 116 of this group's registrations named {projectID} in the
				// path and ran on the group's Auth middleware alone. Every
				// handler behind them derives its tenant schema straight from
				// that path parameter — v2apps.Handler.Delete calls
				// tenantSchema(projectID), eliteacore's Unpublish builds
				// fmt.Sprintf("p_%s", projectID) — and none of them reads the
				// caller's membership. Any authenticated principal, including
				// any PAT holder, could therefore read and mutate any project
				// by editing one path segment.
				//
				// MEMBERSHIP was all the first pass enforced, deliberately:
				// the legacy permission NAMES were recoverable
				// (testdata/legacy/legacy-rbac-static-catalog.json) but nothing
				// granted them, and 0063's header states what that costs —
				// "gating a route on a permission nothing grants is
				// 403-for-everyone, which reads as a broken page rather than as
				// a missing grant". #313 closed that: migrations/shared/
				// 0068_elitea_core_route_permissions.sql seeds the default-mode
				// grants, transcribed per role from the exported legacy matrix,
				// so `projectPermission` below can be used at all. The two land
				// together on purpose; either alone is a defect.
				//
				// `projectScoped` therefore survives only where the legacy runtime has NO
				// permission to copy — see each remaining use for which one and
				// why. Everywhere else the named permission REPLACES it, which
				// is strictly stronger: legacyrbac's projectPermissions() joins
				// the central default-mode fallback THROUGH the caller's
				// assigned project roles, so a non-member resolves the empty
				// set and is refused before any permission is compared.
				//
				// One behaviour does narrow. RequireProjectAccess admits a
				// central `super_admin` who holds no role in the named project;
				// the resolver does not, in default mode, and never has — the
				// secrets, budgets, cost, trace, chat-config and index_meta
				// gates already in this file all behave that way. A super_admin
				// who needs a project's data joins the project, as they must
				// today for every one of those.
				//
				// Both are resolved through locals, exactly as artifactResolver
				// is above, and for a reason beyond style:
				// TestNilGatedRouterFieldsAreWiredOrDeclared scans router.go
				// for nil-comparisons against a config field and demands every
				// such field be wired in main.go or allowlisted (note: it
				// scans TEXT, so naming the pattern literally in a comment
				// trips it), because those gates normally decide
				// whether routes get REGISTERED. These do not — the same
				// routes are registered either way, only the authorization
				// decision behind them changes — so writing them as cfg gates
				// would file a false "silently unregistered, answers 404"
				// report against fields production is meant to leave unset.
				projectAccessQuerier := cfg.ProjectAccessQuerier
				projectScoped := apimw.RequireProjectAccess(cfg.Pool)
				if projectAccessQuerier != nil {
					projectScoped = apimw.RequireProjectAccessWith(projectAccessQuerier)
				}

				// `projectPermission` gates one route on the named legacy
				// permission, resolved in DEFAULT mode against the {projectID}
				// path segment. It is declared above the /notifications group,
				// because /notifications and /context_manager need the same
				// helper and are siblings of this group rather than children.
				//
				// Every name passed to it is transcribed from the legacy
				// `check_api` declaration of the matching elitea_core/api/v2/*.py
				// module and verb; router_elitea_core_permission_map_test.go
				// re-derives both directions from
				// testdata/legacy/legacy-rbac-static-catalog.json and from 0068,
				// so a name that the legacy runtime never declared — or one that nothing
				// grants — fails the build instead of shipping as a 403 nobody
				// can clear.

				// Applications
				// The run caps (ADR-0041 decision 3): an agent save refuses
				// an author cap above the agent's tier cap, and a holder of
				// safety.override_cap lets a capped conversation continue.
				// runCaps is built beside coreHandler (the import routes
				// apply the same author-cap check). The editor reads the
				// caps of the agent's tier with the right to read the agent;
				// a nil checker stays out of the interface (no typed nil).
				var tierCaps v2runcaps.TierCapsReader
				if runCaps.checker != nil {
					tierCaps = runCaps.checker
				}
				tierCapsHandler := v2runcaps.NewTierCapsHandler(tierCaps)
				r.With(projectPermission("models.applications.application.details")).
					Get(v2runcaps.TierCapsPath, tierCapsHandler.Read)
				// An agent that has no id yet (getNewAgentRunCaps).
				r.With(projectPermission("models.applications.application.details")).
					Get(v2runcaps.TierCapsNewAgentPath, tierCapsHandler.Read)
				r.With(projectPermission(overrideCapPermission)).
					Post(v2runcaps.ProjectPath, runCaps.override.Grant)
				if cfg.AppsRepo != nil {
					// The save-time thinking rules (ADR-0038) read the
					// model catalogue the chat participants read.
					reasoningModels, _ := dbrepos.NewCurrentModelsRepository(cfg.Pool)
					appHandler := v2apps.NewHandler(cfg.AppsRepo, cfg.Pool).
						WithToolkitSettingsExporter(toolkitHandler).
						WithRunCapsChecker(runCaps.checker).
						WithReasoningModels(chatDefaults{models: reasoningModels}).
						WithAuditRecorder(auditRecorder)
					// A nil gate stays out of the interface: a typed nil would
					// read as a gate.
					if gate := newMemoryAutoGate(cfg.Pool); gate != nil {
						appHandler.WithMemoryAutoGate(gate)
					}
					r.With(projectPermission("models.applications.applications.list")).
						Get("/applications/prompt_lib/{projectID}", appHandler.List)
					r.With(projectPermission("models.applications.applications.create")).
						Post("/applications/prompt_lib/{projectID}", appHandler.Create)
					r.With(projectPermission("models.applications.application.details")).
						Get("/application/prompt_lib/{projectID}/{applicationID}", appHandler.Get)
					r.With(projectPermission("models.applications.application.update")).
						Put("/application/prompt_lib/{projectID}/{applicationID}", appHandler.Update)
					r.With(projectPermission("models.applications.application.delete")).
						Delete("/application/prompt_lib/{projectID}/{applicationID}", appHandler.Delete)
					// The delegation grants of the agent's composition edges (ADR-0044
					// amendment 1): read with the agent, proposed, approved and revoked
					// with the right to edit it. Under the governed profile a grant is
					// approved through its change request instead. Audited as a surface.
					if delegationService != nil {
						grants := v2delegationgrants.NewHandler(delegationService)
						readAgent := projectPermission("models.applications.application.details")
						editAgent := projectPermission("models.applications.application.update")
						r.With(readAgent).Get("/delegation_grants/prompt_lib/{projectID}/{applicationID}", grants.List)
						r.With(editAgent).Post("/delegation_grants/prompt_lib/{projectID}/{applicationID}", grants.Propose)
						r.With(readAgent).Get("/delegation_preview/prompt_lib/{projectID}/{applicationID}", grants.Preview)
						r.With(readAgent).Get("/delegation_grant/prompt_lib/{projectID}/{applicationID}/{grantID}", grants.Get)
						r.With(editAgent).Post("/delegation_grant/prompt_lib/{projectID}/{applicationID}/{grantID}/approve", grants.Approve)
						r.With(editAgent).Delete("/delegation_grant/prompt_lib/{projectID}/{applicationID}/{grantID}", grants.Revoke)
					}
					r.With(projectPermission("models.applications.versions.get")).
						Get("/versions/prompt_lib/{projectID}/{applicationID}", appHandler.ListVersions)
					r.With(projectPermission("models.applications.versions.create")).
						Post("/versions/prompt_lib/{projectID}/{applicationID}", appHandler.CreateVersion)
					r.With(projectPermission("models.applications.version.details")).
						Get("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", appHandler.GetVersion)
					r.With(projectPermission("models.applications.version.update")).
						Put("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", appHandler.UpdateVersion)
					// The Auto-discovery switch of one version (ADR-0080): the
					// only writer of meta.discovery_off, with the permission
					// that edits the version.
					r.With(projectPermission("models.applications.version.update")).
						Put(v2itemdiscovery.VersionPath, itemDiscovery.PutVersion)
					r.With(projectPermission("models.applications.version.delete")).
						Delete("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", appHandler.DeleteVersion)
					// PATCH on this path is a READ, not a partial update (#336).
					// It serves the SDK's `get_app_version_details`, which sends
					// a body-less PATCH and expects the expanded, secret-resolved
					// version details.
					//
					// The legacy runtime declares the READ permission
					// `models.applications.version.details` on its own handler
					// (legacy/plugins/elitea_core/api/v2/version.py:100-106), so
					// this route takes the same permission as the GET above it —
					// NOT `version.update`, which would refuse the viewer that
					// legacy admits.
					r.With(projectPermission("models.applications.version.details")).
						Patch("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", appHandler.GetVersionExpanded)
					// The legacy default_version.py declares only `patch`; the
					// GET beside it has no legacy verb to copy, so it takes the
					// READ permission of the resource it returns — a version —
					// rather than a name invented for it.
					r.With(projectPermission("models.applications.version.details")).
						Get("/default_version/prompt_lib/{projectID}/{applicationID}", appHandler.GetDefaultVersion)
					r.With(projectPermission("models.applications.version.update")).
						Patch("/default_version/prompt_lib/{projectID}/{applicationID}/{versionID}", appHandler.SetDefaultVersion)
				}

				// Agent categories — deliberately NOT project-scoped.
				//
				// This is a global taxonomy, not project data: the handler
				// returns nine hardcoded defaults merged with a globally
				// authored extras row, and reads no project data. So a project
				// gate here protects nothing.
				//
				// It also breaks a cross-project surface. The Agent HUB renders
				// this list beside the PUBLIC published-agent catalogue, which
				// is itself ungated below; gating the categories emptied the
				// hub's rail while the catalogue beside it kept working. Caught
				// by the @visual agents-hub snapshot, whose oracle is a category
				// name — no unit test covers a route that answers correctly for
				// a member and is simply unreachable from a public page.
				r.Get("/agent_categories/prompt_lib/{projectID}", coreHandler.AgentCategories)

				// Skills (UI calls /skill/ and /skills/ paths)
				if cfg.SkillsRepo != nil {
					// An import that replaces a skill needs the update
					// permission as well as the create one the route holds, and
					// the name check reports it as can_replace.
					skillHandler := v2skills.NewHandler(cfg.SkillsRepo, v2skills.WithUpdatePermission(
						apimw.HoldsPermissionIn(coreResolver, platformauth.PermissionModeDefault, "models.applications.skills.update")),
						// The name check names existing skills only to a caller who may list them.
						v2skills.WithListPermission(
							apimw.HoldsPermissionIn(coreResolver, platformauth.PermissionModeDefault, "models.applications.skills.list")))
					requireSkillCreate := projectPermission("models.applications.skills.create")
					requireSkillUpdate := projectPermission("models.applications.skills.update")
					requireSkillExport := projectPermission("models.applications.skills.export")
					requireSkillDelete := projectPermission("models.applications.skills.delete")
					requireSkillDetails := projectPermission("models.applications.skills.details")
					r.With(projectPermission("models.applications.skills.list")).
						Get("/skills/{mode}/{projectID}", skillHandler.List)
					r.With(requireSkillCreate).Post("/skills/{mode}/{projectID}", skillHandler.Create)
					// A project's trust in the text of a skill written in another project
					// (ADR-0051 amendment 1, A1.6): read with the skill, granted and revoked
					// with the right to edit it. Audited as a surface.
					if cfg.SkillTrustRepo != nil {
						skillTrust := v2skilltrust.NewHandler(cfg.SkillTrustRepo)
						r.With(requireSkillDetails).
							Get("/skill_trust/prompt_lib/{projectID}/{skillID}", skillTrust.Get)
						r.With(requireSkillUpdate).
							Post("/skill_trust/prompt_lib/{projectID}/{skillID}", skillTrust.Trust)
						r.With(requireSkillUpdate).
							Delete("/skill_trust/prompt_lib/{projectID}/{skillID}", skillTrust.Revoke)
					}
					r.With(requireSkillDetails).
						Get("/skill/{mode}/{projectID}/{skillID}", skillHandler.Get)
					// The {versionID} segment lets a caller read one NAMED
					// version's content (switch-version, compare) instead of
					// whichever version Get() answers by default (#874). Same
					// handler as the 4-segment form above — Get reads the
					// optional chi param itself, the pattern skill_export
					// already uses below.
					r.With(requireSkillDetails).
						Get("/skill/{mode}/{projectID}/{skillID}/{versionID}", skillHandler.Get)
					// #874: this used to be bound to Create, which ignores the
					// {skillID} path segment entirely and creates an UNRELATED
					// new skill — the frontend's createSkillVersion() call
					// (features/skills/api/skillsApi.ts) has posted here since
					// before this change, so every "New version" click quietly
					// left the target skill's version set unchanged and leaked
					// a stray skill into the project's list instead.
					// CreateVersion reads {skillID} and adds a NAMED version
					// row to the skill the URL names.
					r.With(requireSkillCreate).Post("/skill/{mode}/{projectID}/{skillID}", skillHandler.CreateVersion)
					r.With(requireSkillUpdate).Put("/skill/{mode}/{projectID}/{skillID}", skillHandler.Update)
					r.With(requireSkillUpdate).Patch("/skill/{mode}/{projectID}/{skillID}", skillHandler.Update)
					// #874: edits a NAMED version's instructions/tags (the
					// skill's own name/description still come from the body,
					// same as the 4-segment form — those columns are shared
					// across every version of the skill).
					r.With(requireSkillUpdate).
						Put("/skill/{mode}/{projectID}/{skillID}/{versionID}", skillHandler.Update)
					r.With(requireSkillDelete).Delete("/skill/{mode}/{projectID}/{skillID}", skillHandler.Delete)
					// #874: deletes one NAMED version. Delete reads the
					// optional {versionID} param itself; refuses `base` and
					// the current default version (skills.go's DeleteVersion).
					r.With(requireSkillDelete).
						Delete("/skill/{mode}/{projectID}/{skillID}/{versionID}", skillHandler.Delete)
					// #874: rollback — copies a named version's content back
					// onto `base`, mirroring "restore" as agents' version bar
					// terms the "Set as default" action's confirmation
					// dialog (SetDefaultVersionDialog.tsx), except skills
					// have no distinguished "latest" row to repoint, so the
					// restore itself copies fields rather than moving a
					// pointer.
					r.With(requireSkillUpdate).
						Post("/skill_version_restore/{mode}/{projectID}/{skillID}/{versionID}", skillHandler.RestoreVersion)
					// #874: this used to be bound to the generic Update,
					// which decodes the body as {name, description,
					// instructions, tags} and therefore read no "version_id"
					// key at all — a click on "Set default" sent
					// {"version_id": N}, Update saw no "name" key, and wrote
					// the skill's OWN name to "". SetDefaultVersion reads
					// version_id and writes skills.meta.default_version_id,
					// the same shape applications.meta.default_version_id
					// already uses (repos/applications.go).
					r.With(requireSkillUpdate).
						Patch("/skill_default_version/{mode}/{projectID}/{skillID}", skillHandler.SetDefaultVersion)
					// NOTE(#395): GET
					// /application_skills/{mode}/{projectID}/{appVersionID}
					// stood here, on skillHandler.ListForApplication. It was
					// the PROTOTYPE fallback for the attached-skills read.
					//
					// It is deleted, not moved. The reviewed route,
					// internal/api/v2/applicationskills, is the only handler
					// for this path now; production_router.go registers it at
					// the exact contract path, and the chart and the compose
					// stacks turn it on wherever the install authenticates.
					// Two handlers for one path were never a fallback pair:
					// chi resolved the explicitly registered path first, so
					// this mount only ever answered where the reviewed route
					// was absent, and there it answered a different envelope
					// from a different read.
					//
					// The published contract fixes the mode segment to
					// `prompt_lib` (getListApplicationSkillsUrl in
					// apps/elitea-web/src/shared/api/generated/skills/skills.ts),
					// and projectPermission resolved PermissionModeDefault for
					// every value of {mode}, so the deleted wildcard carried no
					// authorization meaning and no client used another mode.
					r.With(requireSkillCreate).Post("/skill_import/{mode}/{projectID}", skillHandler.Import)
					// Client contract 1.151: the names an import holds, checked
					// before it, under the permission the import needs.
					r.With(requireSkillCreate).Post("/skill_name_check/{mode}/{projectID}", skillHandler.CheckNames)
					r.With(requireSkillExport).Get("/skill_export/{mode}/{projectID}/{skillID}", skillHandler.Export)
					r.With(requireSkillExport).
						Get("/skill_export/{mode}/{projectID}/{skillID}/{versionID}", skillHandler.Export)
					r.With(requireSkillDetails).
						Get("/skill_files/{mode}/{projectID}/{skillID}/{versionID}", skillHandler.ListFiles)
					r.With(requireSkillDetails).
						Get("/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", skillHandler.GetFile)
					r.With(requireSkillUpdate).
						Put("/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", skillHandler.PutFile)
					r.With(requireSkillUpdate).
						Patch("/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", skillHandler.RenameFile)
					r.With(requireSkillUpdate).
						Delete("/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*", skillHandler.DeleteFile)
				}

				// Toolkits
				// toolkitHandler is shared with the fixed internal MCP toolkit
				// category. It was composed once above the route groups so both
				// entry points enforce the same schemas, credentials and
				// guardrails.
				r.Method(http.MethodGet, "/runtime_capabilities", runtimeCapabilitiesRoute(permissionResolver, toolkitHandler.RuntimeCapabilities))
				// /tool(s)/ and /toolkits/ paths route to toolkitHandler (toolkit instances, not skills).
				//
				// NOTE the split, which was wrong until #129: /tools/ is the
				// INSTANCE list (toolkitHandler.List) and /toolkits/ is the
				// TYPE catalogue (toolkitHandler.ListTypeSchemas — a map of
				// toolkit type name to its settings JSON Schema). That is what
				// api/openapi/v2.yaml specifies (listToolkits ->
				// ToolkitTypeSchemas, listToolkitInstances -> the array), what
				// the generated web client requests (apps/elitea-web/src/
				// shared/api/generated/toolkits/toolkits.ts:562 vs :764), and
				// what the legacy runtime served (legacy elitea_core
				// api/v2/toolkits.py -> get_toolkit_schemas, api/v2/tools.py ->
				// the instance list). Both /toolkits/ registrations previously
				// pointed at List, so ListTypeSchemas had no route at all and
				// the MCP create screen could never show a type.
				// Gate behind FEATURE_FLAG_TOOLKIT_PROJECT_ACCESS for gradual
				// rollout: when enabled, each route resolves the permission its
				// legacy module declares; setting the env var to "false"
				// registers the same routes with no gate at all — the legacy
				// vllm/bifrost compatibility path. The flag selects GATED
				// versus UNGATED, never registered versus not.
				//
				// One registration list serves both settings. It used to be
				// written out twice, once per branch, which is how twenty-two
				// routes ended up maintained in two places where only the ON
				// copy is ever read.
				//
				// The permissions replace the membership check this block
				// carried: the legacy tools.py/tool.py split `list`/`create`
				// from `details`/`update`/`patch`/`delete`, and PATCH is a
				// different string from PUT there, which is why `tool.patch`
				// also gates the index-START route and the MCP proxies below.
				toolkitGate := projectPermission
				if os.Getenv("FEATURE_FLAG_TOOLKIT_PROJECT_ACCESS") == "false" {
					toolkitGate = func(string) func(http.Handler) http.Handler {
						return func(next http.Handler) http.Handler { return next }
					}
				}
				requireToolDetails := toolkitGate("models.applications.tool.details")
				requireToolPatch := toolkitGate("models.applications.tool.patch")
				requireToolkitValidate := toolkitGate("models.applications.toolkit_validator.check")
				requireIndexMetaRead := toolkitGate("models.applications.index_meta.details")
				r.With(toolkitGate("models.applications.tools.list")).
					Get("/tools/prompt_lib/{projectID}", toolkitHandler.List)
				r.With(toolkitGate("models.applications.tools.create")).
					Post("/tools/prompt_lib/{projectID}", toolkitHandler.Create)
				r.With(requireToolDetails).
					Get("/tool/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.Get)
				r.With(toolkitGate("models.applications.tool.update")).
					Put("/tool/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.Update)
				// The Auto-discovery switch of one toolkit (ADR-0080).
				r.With(toolkitGate("models.applications.tool.update")).
					Put(v2itemdiscovery.ToolkitPath, itemDiscovery.PutToolkit)
				r.With(requireToolPatch).
					Patch("/tool/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.Update)
				r.With(toolkitGate("models.applications.tool.delete")).
					Delete("/tool/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.Delete)
				r.With(toolkitGate("models.applications.toolkits.details")).
					Get("/toolkits/prompt_lib/{projectID}", toolkitHandler.ListTypeSchemas)
				r.With(toolkitGate("models.applications.tools.list")).
					Get("/toolkit_types/prompt_lib/{projectID}", toolkitHandler.ListTypes)
				r.With(requireToolDetails).
					Get("/toolkit_available_tools/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.AvailableTools)
				r.With(requireToolDetails).
					Post("/toolkit_discover_tools/prompt_lib/{projectID}/{toolkitType}", toolkitHandler.DiscoverTools)
				// toolkit_validator.py declares only `get`; the POST beside it
				// runs the same check over a body and takes the same name.
				r.With(requireToolkitValidate).
					Get("/toolkit_validator/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.ValidateToolkit)
				r.With(requireToolkitValidate).
					Post("/toolkit_validator/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.ValidateToolkit)
				// A fork makes a toolkit in the target project, so it takes the
				// create permission of a toolkit as well (#4975).
				r.With(toolkitGate("models.applications.fork.post"), toolkitGate("models.applications.tools.create")).
					Post("/fork_toolkit/prompt_lib/{projectID}", toolkitHandler.ForkToolkit)
				// The legacy runtime has test_toolkit_tool.py and no test_tool.py; both
				// verbs here run one toolkit tool, so both take the string that
				// module declares.
				//
				// ONE exception on the POST, chosen by the owner (ADR-0027
				// P4): the native Inventory engine's `investigate` calls a
				// source toolkit's READ-ONLY tool here with the callback
				// bearer minted for that invocation. Such a call takes the
				// chat-time `tool.execute` instead of patch — only when the
				// authenticating token's recorded grant (shared/0159) names
				// investigate, this project, this caller and this toolkit,
				// is unexpired, and the tool passes the engine's read-only
				// rule. Every other request takes requireToolPatch unchanged
				// (material.SourceToolGate). The result GET is not opened:
				// the engine waits on the POST and never polls.
				requireTestTool := material.SourceToolGate(
					dbrepos.NewCallbackTokenGrants(cfg.Pool),
					"inventory", "investigate", material.ReadOnlySourceTool,
					requireToolPatch, toolkitGate(desktopopsapi.RemoteToolkitPermission), nil)
				r.With(requireTestTool).
					Post("/test_tool/prompt_lib/{projectID}/{toolID}", toolkitHandler.TestTool)
				r.With(requireToolPatch).
					Get("/test_tool/prompt_lib/{projectID}/{toolID}/{executionID}", toolkitHandler.TestToolResult)
				r.With(requireToolPatch).
					Post("/test_toolkit_tool/prompt_lib/{projectID}", toolkitHandler.TestToolkitTool)
				r.With(toolkitGate("models.applications.export_toolkit.export")).
					Get("/export_toolkit/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.ExportToolkit)
				// NOTE(#394): GET /index_types/prompt_lib/{projectID} stood
				// here, on toolkitHandler.IndexTypes. It was the PROTOTYPE
				// fallback for the index-type catalogue: first a static
				// six-loader list that no data backs, then a 501 refusal.
				//
				// It is deleted. internal/api/v2/indextypes answers this path
				// from the snapshot pinned out of the SDK, production_router.go
				// registers it at the exact contract path, and the chart and
				// the compose stacks turn it on wherever the install
				// authenticates. A second registration of the same path is not
				// a fallback: chi resolved the explicit path first, so this
				// mount only ever answered where the reviewed route was absent.
				r.With(requireIndexMetaRead).
					Get("/index_meta/prompt_lib/{projectID}/{toolkitID}", toolkitHandler.IndexMeta)
				r.With(requireIndexMetaRead).
					Get("/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}", toolkitHandler.IndexMetaGet)
				r.With(toolkitGate("models.applications.index_meta.edit")).
					Patch("/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}", toolkitHandler.IndexMetaUpdate)
				r.With(toolkitGate("models.applications.index_meta.delete")).
					Delete("/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}", toolkitHandler.IndexMetaDelete)
				r.With(toolkitGate("models.applications.task.delete")).
					Delete("/index_cancel/prompt_lib/{projectID}/{toolkitID}/{indexName}/{taskID}", toolkitHandler.IndexCancel)

				// Folders
				if cfg.FoldersRepo != nil {
					// WithPool is what makes the grouped sidebar have any
					// content at all: every conversation the listing
					// groups is read through it, and without it the
					// endpoint answered 200 with empty folders and empty
					// date_groups for a project with nine conversations
					// (#128 defects 1 and 2).
					requireFolderRead := projectPermission("models.chat.folders.get")
					requireFolderUpdate := projectPermission("models.chat.folders.update")
					r.With(requireFolderRead).Get("/folder/prompt_lib/{projectID}", folderHandler.List)
					r.With(projectPermission("models.chat.folders.create")).
						Post("/folder/prompt_lib/{projectID}", folderHandler.Create)
					r.With(requireFolderRead).Get("/folder/prompt_lib/{projectID}/{folderID}", folderHandler.Get)
					r.With(requireFolderUpdate).Put("/folder/prompt_lib/{projectID}/{folderID}", folderHandler.Update)
					r.With(requireFolderUpdate).Patch("/folder/prompt_lib/{projectID}/{folderID}", folderHandler.Update)
					r.With(projectPermission("models.chat.folders.delete")).
						Delete("/folder/prompt_lib/{projectID}/{folderID}", folderHandler.Delete)
				}

				// Project folders of the entity lists (issue 2048). One route set
				// per kind, each gated by the permissions of THAT list: list
				// reads, create makes a folder, update renames, reorders, moves
				// an entity and deletes a folder. No new permission.
				if cfg.EntityFoldersRepo != nil {
					registerEntityFolderRoutes(r, v2entityfolders.NewHandler(cfg.EntityFoldersRepo), projectPermission)
				}

				// Long-term memory (#870) — Settings > Memory's persistent,
				// cross-conversation personal memory CRUD. Read declares
				// `models.chat.conversation.details`, write declares
				// `models.chat.conversation.update` — the same two strings
				// promptcontextreads' current chat-config/project-context
				// reads and the current conversation update route already
				// declare, so this needs no new permission and no migration
				// to seed one (same reasoning as message_feedback's own
				// router comment). Recall — reading these rows INTO a chat
				// turn — is wired separately, straight into
				// agentexecutionapp.CurrentApplicationStartService at
				// composition (internal/runtimecomposition/composition.go),
				// not through this HTTP surface.
				if cfg.MemoriesRepo != nil {
					memoryHandler := v2memories.NewHandler(cfg.MemoriesRepo)
					requireMemoryRead := projectPermission("models.chat.conversation.details")
					requireMemoryWrite := projectPermission("models.chat.conversation.update")
					r.With(requireMemoryRead).Get("/memories/prompt_lib/{projectID}", memoryHandler.List)
					r.With(requireMemoryWrite).Post("/memories/prompt_lib/{projectID}", memoryHandler.Create)
					r.With(requireMemoryWrite).Delete("/memories/prompt_lib/{projectID}", memoryHandler.ClearAll)
					r.With(requireMemoryWrite).Put("/memory/prompt_lib/{projectID}/{memoryID}", memoryHandler.Update)
					r.With(requireMemoryWrite).Delete("/memory/prompt_lib/{projectID}/{memoryID}", memoryHandler.Delete)
				}

				// Tags
				if cfg.TagsRepo != nil {
					tagHandler := v2tags.NewHandler(cfg.TagsRepo)
					r.With(projectPermission("models.promptlib_shared.tags.list")).
						Get("/tags/prompt_lib/{projectID}", tagHandler.List)
					// POST and DELETE stay at the MEMBERSHIP tier, alone in this
					// group. The legacy tags.py defines `get` and nothing else —
					// no legacy deployment has ever served a tag write on this
					// resource, so there is no `check_api` declaration to
					// transcribe. Naming one here would be a guess in one of two
					// directions with no way to tell which: reuse
					// `tags.list` and any viewer can delete a project's tags;
					// invent `models.promptlib_shared.tags.create` and nothing
					// grants it, so the button 403s for everyone. Both are worse
					// than the membership check, which is at least the
					// authorization these routes had a moment ago. #313 records
					// this as a product decision rather than a transcription.
					r.With(projectScoped).Post("/tags/prompt_lib/{projectID}", tagHandler.Create)
					r.With(projectScoped).Delete("/tags/prompt_lib/{projectID}/{tagID}", tagHandler.Delete)
				}

				// Agent Evaluation — the DIMENSION LIBRARY. The datasets, the
				// runs, the suites and Build with AI follow below. An unbuilt
				// evaluation route is absent rather than stubbed, so it answers
				// 404 — a 200 with an empty body is indistinguishable, in a
				// browser, from a feature that works and has no data.
				//
				// WHY THESE FOUR GATES DO NOT USE `projectPermission`.
				//
				// They build the identical middleware — same resolver, same
				// DEFAULT mode — and differ only in that the permission comes
				// from a package constant rather than a string literal.
				// router_elitea_core_permission_map_test.go asserts that every
				// literal handed to `projectPermission` appears in
				// testdata/legacy/legacy-rbac-static-catalog.json, and that
				// assertion is exactly right for a PORTED legacy route: a name
				// the catalogue does not know is a typo, and a typo ships as a
				// permanent 403 nobody can clear. Agent Evaluation is not in
				// the legacy corpus this repository carries — there is no
				// evaluation module in legacy/plugins/elitea_core/api/v2/ — so
				// these four names have no `check_api` to be transcribed from.
				// Routing them through that helper would make a provenance
				// claim that is false; the names come from the product's own UI
				// constants instead (see the package doc in
				// internal/api/v2/evaluation).
				//
				// The check that MATTERS still binds:
				// router_permission_grant_gate_test.go resolves these constants
				// through the AST and fails unless a shared migration grants
				// each of them in `default` mode.
				// shared/0100_evaluation_dimension_permissions.sql is that
				// grant, and it lands with this registration rather than after
				// it — either alone is the #354/#359 defect.
				//
				// ONE gate constructor for every evaluation route, hoisted out
				// of the dimension block that first declared it: slice 2's
				// dataset and run routes are registered behind their own nil
				// checks, and a second copy of this closure would be a second
				// place for the resolver or the mode to drift.
				evaluationGate := func(permission string) func(http.Handler) http.Handler {
					return apimw.RequireResolvedPermissions(
						coreResolver, platformauth.PermissionModeDefault, permission)
				}
				if cfg.EvalDimensionsRepo != nil {
					// A PUT that promotes an agent dimension to the project
					// library is a create as well as an update; the handler
					// asks this check, resolved like the gates above.
					evaluationHandler := v2evaluation.NewHandler(cfg.EvalDimensionsRepo,
						v2evaluation.WithCreatePermissionCheck(apimw.HoldsResolvedPermission(
							coreResolver, platformauth.PermissionModeDefault, v2evaluation.PermissionDimensionCreate)))
					r.With(evaluationGate(v2evaluation.PermissionDimensionRead)).
						Get("/eval_dimensions/prompt_lib/{projectID}", evaluationHandler.List)
					r.With(evaluationGate(v2evaluation.PermissionDimensionCreate)).
						Post("/eval_dimensions/prompt_lib/{projectID}", evaluationHandler.Create)
					r.With(evaluationGate(v2evaluation.PermissionDimensionUpdate)).
						Put("/eval_dimension/prompt_lib/{projectID}/{dimensionID}", evaluationHandler.Update)
					r.With(evaluationGate(v2evaluation.PermissionDimensionDelete)).
						Delete("/eval_dimension/prompt_lib/{projectID}/{dimensionID}", evaluationHandler.Delete)
				}

				// Agent Evaluation SLICE 2 — the dataset, the run and the
				// read-only scorecard: five routes for the dataset, six for its
				// cases, four for the run and one scorecard.
				//
				// STILL NOT REGISTERED, and absent rather than stubbed: the
				// binding family and the platform dimension catalogue. They
				// answer 404, which is what an unbuilt route should answer.
				//
				// The gates use the same package constants and the same
				// `apimw.RequireResolvedPermissions` construction the dimension
				// four use, and NOT router.go's `projectPermission` helper, for
				// the reason recorded above and in
				// migrations/shared/0115_evaluation_dataset_run_permissions.sql:
				// Agent Evaluation is not in the legacy corpus this repository
				// carries, so these names have no `check_api` to be transcribed
				// from and the helper's provenance assertion would be false.
				// router_permission_grant_gate_test.go still binds them to a
				// shared migration, and 0115 is that migration.
				//
				// CANCEL is gated on `run.create` and not on a `run.cancel`
				// string, because the reference's vocabulary has no such
				// string: the right that started a run is the right that stops
				// it. Inventing a name would ship either a widened vocabulary
				// or a permanent 403 (#313).
				if cfg.EvalDatasetsRepo != nil {
					datasetHandler := v2evaluation.NewDatasetHandler(cfg.EvalDatasetsRepo)
					requireDatasetRead := evaluationGate(v2evaluation.PermissionDatasetRead)
					requireDatasetUpdate := evaluationGate(v2evaluation.PermissionDatasetUpdate)

					r.With(requireDatasetRead).
						Get("/eval_datasets/prompt_lib/{projectID}", datasetHandler.List)
					r.With(evaluationGate(v2evaluation.PermissionDatasetCreate)).
						Post("/eval_datasets/prompt_lib/{projectID}", datasetHandler.Create)
					r.With(requireDatasetRead).
						Get("/eval_dataset/prompt_lib/{projectID}/{datasetID}", datasetHandler.Get)
					r.With(requireDatasetUpdate).
						Put("/eval_dataset/prompt_lib/{projectID}/{datasetID}", datasetHandler.Update)
					r.With(evaluationGate(v2evaluation.PermissionDatasetDelete)).
						Delete("/eval_dataset/prompt_lib/{projectID}/{datasetID}", datasetHandler.Delete)

					// A CASE is part of its dataset, so its writes take the
					// dataset UPDATE permission rather than a permission of
					// their own. The reference declares none for cases, and a
					// caller who may not edit a dataset must not be able to
					// change what it asks.
					r.With(requireDatasetUpdate).
						Post("/eval_dataset_cases/prompt_lib/{projectID}/{datasetID}", datasetHandler.AddCase)
					r.With(requireDatasetUpdate).
						Put("/eval_dataset_case/prompt_lib/{projectID}/{datasetID}/{caseID}", datasetHandler.UpdateCase)
					r.With(requireDatasetUpdate).
						Delete("/eval_dataset_case/prompt_lib/{projectID}/{datasetID}/{caseID}", datasetHandler.DeleteCase)
					// Cases from a CSV or JSON file (issue 4138): case writes.
					r.With(requireDatasetUpdate).
						Post("/eval_dataset_import/prompt_lib/{projectID}/{datasetID}", datasetHandler.ImportCases)

					// Cases from chats and runs (issue 4139). They read chat
					// text, so they take the chat permissions of the transcript
					// as well as the dataset update permission. WHICH chats the
					// caller may read is decided per conversation in the
					// repository (chatauthority), on the list and again on the
					// write.
					requireTranscript := projectPermission("models.chat.messages.list")
					r.With(requireDatasetUpdate, projectPermission("models.chat.conversations.list"), requireTranscript).
						Get("/eval_case_sources/prompt_lib/{projectID}/{applicationID}", datasetHandler.ListCaseTurns)
					r.With(requireDatasetUpdate, requireTranscript).
						Post("/eval_dataset_promote/prompt_lib/{projectID}/{datasetID}", datasetHandler.AddCaseFromTurn)
				}

				// The run routes need BOTH repositories: the run one for the
				// rows, and the dimension one to freeze the snapshot a run is
				// scored against. Registering them on the run repository alone
				// would produce a route that starts runs whose snapshot has no
				// dimensions in it, and every case would then score nothing
				// behind a 201.
				if cfg.EvalRunsRepo != nil && cfg.EvalDimensionsRepo != nil {
					runHandler := v2evaluation.NewRunHandler(
						cfg.EvalRunsRepo, cfg.EvalDimensionsRepo, cfg.EvalOrchestrator)
					if cfg.EvalSuitesRepo != nil {
						runHandler.WithSuites(cfg.EvalSuitesRepo)
					}
					// Tool outputs a runtime_plane case kept are returned only
					// to callers who hold runs.evidence.read in the project.
					evidenceRead := v2evaluation.EvidenceReadCheck(apimw.HoldsResolvedPermission(
						coreResolver, platformauth.PermissionModeDefault, v2runevidence.Permission))
					runHandler.WithEvidenceReadCheck(evidenceRead)
					requireRunRead := evaluationGate(v2evaluation.PermissionRunRead)
					requireRunWrite := evaluationGate(v2evaluation.PermissionRunCreate)

					r.With(requireRunRead).
						Get("/eval_runs/prompt_lib/{projectID}", runHandler.List)
					r.With(requireRunWrite).
						Post("/eval_runs/prompt_lib/{projectID}", runHandler.Start)
					r.With(requireRunRead).
						Get("/eval_run/prompt_lib/{projectID}/{runID}", runHandler.Get)
					r.With(requireRunWrite).
						Post("/eval_run_cancel/prompt_lib/{projectID}/{runID}", runHandler.Cancel)
					r.With(requireRunRead).
						Get("/eval_results/prompt_lib/{projectID}/{runID}", runHandler.Results)

					// Human scores (issue 2008).
					if cfg.EvalHumanScoresRepo != nil {
						humanHandler := v2evaluation.NewHumanScoreHandler(cfg.EvalRunsRepo, cfg.EvalHumanScoresRepo).
							WithEvidenceReadCheck(evidenceRead)
						r.With(evaluationGate(v2evaluation.PermissionHumanScoreRead)).
							Get("/eval_human_scores/prompt_lib/{projectID}/{runID}", humanHandler.List)
						r.With(evaluationGate(v2evaluation.PermissionHumanScoreCreate)).
							Post("/eval_human_scores/prompt_lib/{projectID}/{runID}", humanHandler.Create)
					}
				}

				// Suites: run settings and limits (issue 2013, step 1). Read
				// takes run.read and write takes run.create, the rights to
				// see and to start runs.
				if cfg.EvalSuitesRepo != nil {
					suiteHandler := v2evaluation.NewSuiteHandler(cfg.EvalSuitesRepo)
					r.With(evaluationGate(v2evaluation.PermissionRunRead)).
						Get("/eval_suites/prompt_lib/{projectID}", suiteHandler.List)
					r.With(evaluationGate(v2evaluation.PermissionRunCreate)).
						Post("/eval_suites/prompt_lib/{projectID}", suiteHandler.Create)
					r.With(evaluationGate(v2evaluation.PermissionRunCreate)).
						Put("/eval_suite/prompt_lib/{projectID}/{suiteID}", suiteHandler.Update)
					r.With(evaluationGate(v2evaluation.PermissionRunCreate)).
						Delete("/eval_suite/prompt_lib/{projectID}/{suiteID}", suiteHandler.Delete)
				}

				// Enhance with AI: one proposal from a finished run, written
				// nowhere. It spends model tokens (run create) and it quotes
				// the pinned version's instructions, which the run read does
				// not grant (version read). Accepted fixes are saved by the
				// existing routes, so the ADR-0040 change request path is
				// not touched.
				if cfg.EvalRunsRepo != nil {
					enhanceHandler := v2evaluation.NewEnhanceHandler(cfg.EvalRunsRepo, cfg.PredictCompleter)
					r.With(evaluationGate(v2evaluation.PermissionRunCreate),
						projectPermission("models.applications.versions.get")).
						Post("/eval_run_enhance/prompt_lib/{projectID}/{runID}", enhanceHandler.Enhance)

					// Build with AI (issue 4137): dimension drafts from a saved
					// agent version, written nowhere. It takes the permission to
					// save a dimension, as the other drafts take the create
					// permission of what they draft, and the version read,
					// because the drafts restate the instructions.
					r.With(evaluationGate(v2evaluation.PermissionDimensionCreate),
						projectPermission("models.applications.versions.get")).
						Post("/generate_eval_dimensions/prompt_lib/{projectID}", draftHandler.GenerateEvalDimensions)
				}

				// The evaluation release gate (ADR-0040 decision 4). Marking
				// a dataset as a gate suite changes what a release must pass,
				// so the write takes the publish permission as well as the
				// dataset update permission; a write that loosens the gate
				// of an agent whose tier needs approval also takes the
				// governance role (resolved in the handler). The reads take
				// the evaluation reads. A gate is started and overridden by
				// the change request flow, not by a route.
				{
					gates := v2releasegates.NewHandler(cfg.ReleaseGate, v2releasegates.WithGovernance(agentLifecycle,
						apimw.HoldsResolvedPermission(coreResolver, platformauth.PermissionModeDefault, agentlifecycle.GovernancePermission)))
					r.With(evaluationGate(v2evaluation.PermissionDatasetRead)).
						Get(v2releasegates.SuitesPath, gates.ListSuites)
					r.With(evaluationGate(v2evaluation.PermissionDatasetUpdate),
						projectPermission("models.applications.publish.post")).
						Put(v2releasegates.SuitePath, gates.PutSuite)
					r.With(evaluationGate(v2evaluation.PermissionRunRead)).
						Get(v2releasegates.GatesPath, gates.ListGates)
					r.With(evaluationGate(v2evaluation.PermissionRunRead)).
						Get(v2releasegates.GatePath, gates.GetGate)
				}

				// Conversations
				if cfg.ConvsRepo != nil {
					// S20a: chat attachment byte path — WithPool/WithObjectStore/
					// WithAttachmentStore are no-ops (nil) when cfg.Pool/
					// cfg.ObjectStore are unset, so AddAttachments' JSON-metadata
					// branch keeps working exactly as before wherever storage isn't
					// wired (matching newArtifactHandler's own degrade convention).

					requireConversationRead := projectPermission("models.chat.conversation.details")
					requireMessageDelete := projectPermission("models.chat.messages.delete")
					requireEntitySettings := projectPermission("models.chat.entity_settings.update")
					requireConversationEdit := projectPermission("models.chat.conversation.edit")
					r.With(projectPermission("models.chat.conversations.list")).
						Get("/conversations/prompt_lib/{projectID}", convHandler.List)
					r.With(projectPermission("models.chat.conversations.create")).
						Post("/conversations/prompt_lib/{projectID}", convHandler.Create)
					// Chat import (#4834): the file of a chat export becomes a new private
					// chat of the caller, written in one transaction. It creates a
					// conversation, so it needs the create permission and nothing else; the
					// file chooses no author, id or permission (conversations/import.go).
					r.With(projectPermission("models.chat.conversations.create")).
						Post("/conversation_import/prompt_lib/{projectID}", convHandler.Import)
					r.With(requireConversationRead).
						Get("/conversation/prompt_lib/{projectID}/{conversationID}", convHandler.Get)
					r.With(projectPermission("models.chat.conversation.update")).
						Put("/conversation/prompt_lib/{projectID}/{conversationID}", convHandler.Update)
					// A title from the first exchange (the project's default
					// model): a rename, under the rename's permission. It
					// renames only a name the client still states as its own.
					r.With(projectPermission("models.chat.conversation.update")).
						Post("/conversation_name/prompt_lib/{projectID}/{conversationID}", convHandler.GenerateName)
					// Client contract 1.15: `meta.internal_tools` alone, in one
					// statement, under the PUT's permission (internal_tools.go).
					r.With(projectPermission("models.chat.conversation.update")).
						Patch("/conversation_internal_tools/prompt_lib/{projectID}/{conversationID}", convHandler.UpdateInternalTools)
					// Skills pinned to the conversation (ADR-0050 amendment 1): read with
					// the conversation, pinned and unpinned under the conversation's
					// update permission AND the message-write rule (a pin is content the
					// model reads as part of the conversation). Audited as a surface.
					if cfg.ConversationSkillsRepo != nil {
						skillPins := v2conversationskills.NewHandler(cfg.ConversationSkillsRepo,
							func(ctx context.Context, projectID, conversationID string) error {
								return cfg.ConvsRepo.AuthorizeChatResource(ctx, projectID, "conversation", conversationID)
							},
							func(ctx context.Context, projectID, conversationID string) error {
								return cfg.ConvsRepo.AuthorizeChatWrite(ctx, projectID, "conversation", conversationID)
							})
						r.With(requireConversationRead).
							Get("/conversation_skills/prompt_lib/{projectID}/{conversationID}", skillPins.List)
						r.With(projectPermission("models.chat.conversation.update")).
							Post("/conversation_skills/prompt_lib/{projectID}/{conversationID}", skillPins.Pin)
						r.With(projectPermission("models.chat.conversation.update")).
							Delete("/conversation_skill/prompt_lib/{projectID}/{conversationID}/{pinID}", skillPins.Unpin)
						r.With(projectPermission("models.chat.conversation.update")).
							Put(v2conversationskills.SettingsPath, skillPins.UpdateSettings)
					}
					// What the caller allowed in this chat for the tools that the model
					// found itself (ADR-0080). Each person sees and removes their own
					// answers only, so reading the chat is enough for both.
					if cfg.DiscoveryClearancesRepo != nil {
						clearances := v2discoveryclearances.NewHandler(cfg.DiscoveryClearancesRepo,
							func(ctx context.Context, projectID, conversationID string) error {
								return cfg.ConvsRepo.AuthorizeChatResource(ctx, projectID, "conversation", conversationID)
							})
						r.With(requireConversationRead).Get(v2discoveryclearances.ListPath, clearances.List)
						r.With(requireConversationRead).Delete(v2discoveryclearances.DeletePath, clearances.Delete)
					}
					r.With(projectPermission("models.chat.conversations.delete")).
						Delete("/conversation/prompt_lib/{projectID}/{conversationID}", convHandler.Delete)
					// Conversation archive (client contract 1.10), shared by
					// the project as the conversation pin is. An archive
					// changes every member's default list, so it is a write
					// of the conversation: it takes the conversation EDIT
					// permission (shared 0068 grants it to admin and editor,
					// not to viewer), and the repository applies the chat
					// detail rule on top, so the caller must also see the
					// conversation. No permission migration needed.
					r.With(requireConversationEdit).
						Put("/conversation_archive/prompt_lib/{projectID}/{conversationID}", convHandler.Archive)
					r.With(requireConversationEdit).
						Delete("/conversation_archive/prompt_lib/{projectID}/{conversationID}", convHandler.Unarchive)
					// Conversation fork (client contract 1.11). It creates a
					// conversation, so it needs the create permission; it
					// reads the source, so it needs the read permission too.
					// The repository applies the detail rule to the source.
					r.With(projectPermission("models.chat.conversations.create"), requireConversationRead).
						Post("/conversation_fork/prompt_lib/{projectID}/{conversationID}", convHandler.Fork)
					// Conversation read marker (client contract 1.12). The
					// marker is the caller's own state, so reading the
					// conversation is enough: it declares the read
					// permission, and the repository applies the detail
					// rule. No permission migration needed.
					r.With(requireConversationRead).
						Put("/conversation_read/prompt_lib/{projectID}/{conversationID}", convHandler.MarkRead)
					r.With(projectPermission("models.chat.messages.list")).
						Get("/messages/prompt_lib/{projectID}/{conversationID}", convHandler.ListMessages)
					// Conversation export (#851). It reads the TRANSCRIPT, so
					// it declares the transcript's own permission rather than
					// a new name: anybody who may read the messages may keep
					// a copy of them, and nobody else. No migration needed.
					// The zip carries file bytes, which the attachment download
					// gates on the conversation read permission; the zip needs
					// it too (issue 3748), where md and json do not.
					r.With(projectPermission("models.chat.messages.list"), zipExportNeeds(requireConversationRead)).
						Get("/conversation_export/prompt_lib/{projectID}/{conversationID}", convHandler.Export)
					r.With(requireMessageDelete).
						Delete("/messages/prompt_lib/{projectID}/{conversationID}", convHandler.DeleteMessages)
					// message.py declares BOTH verbs on one module, so the
					// per-message read shares this DELETE's URL and its
					// {messageID} param — the legacy `message_group_uid`, a
					// message-GROUP uuid string (message.py:176-183). The read
					// declares `models.chat.messages.details`
					// (message.py:39), which is NOT a new name: it is the
					// string message_trace.py already declares and 0063 already
					// grants, so mounting this needs no migration and 403s
					// nobody who could read the transcript.
					//
					// GetMessage was implemented and routed by nothing until
					// now (#126's dead-wiring class). Its repository read is
					// the only caller of ConversationsRepo.GetMessageByUUID,
					// whose unconditional LEFT JOIN on chat_messages_canvas is
					// what the fresh-install tenant migration made safe.
					r.With(projectPermission("models.chat.messages.details")).
						Get("/message/prompt_lib/{projectID}/{messageID}", convHandler.GetMessage)
					r.With(requireMessageDelete).
						Delete("/message/prompt_lib/{projectID}/{messageID}", convHandler.DeleteMessage)
					// Message feedback — like/dislike + optional comment (#880).
					// All three verbs declare `models.chat.messages.details`, the
					// SAME string GetMessage above declares: reading or casting a
					// vote on a message's feedback is not a wider claim than
					// reading the message itself, so this needs no new permission
					// and no migration to seed one (see tenant/0135's own header).
					r.With(projectPermission("models.chat.messages.details")).
						Get("/message_feedback/prompt_lib/{projectID}/{messageID}", convHandler.GetMessageFeedback)
					r.With(projectPermission("models.chat.messages.details")).
						Post("/message_feedback/prompt_lib/{projectID}/{messageID}", convHandler.SetMessageFeedback)
					r.With(projectPermission("models.chat.messages.details")).
						Delete("/message_feedback/prompt_lib/{projectID}/{messageID}", convHandler.DeleteMessageFeedback)
					r.With(projectPermission("models.chat.participants.create")).
						Post("/participants/prompt_lib/{projectID}/{conversationID}", convHandler.AddParticipant)
					r.With(projectPermission("models.chat.participant.delete")).
						Delete("/participant/prompt_lib/{projectID}/{conversationID}/{participantID}", convHandler.RemoveParticipant)
					// Client contract 1.1: who may be added. It answers project
					// members, so it declares the permission that governs the ADD
					// it feeds (no new permission, so no RBAC seed migration).
					r.With(projectPermission("models.chat.participants.create")).
						Get("/participant_candidates/prompt_lib/{projectID}/{conversationID}", convHandler.ListParticipantCandidates)
					r.With(requireEntitySettings).
						Put("/entity_settings/prompt_lib/{projectID}/{conversationID}/{participantID}", convHandler.UpdateEntitySettings)
					r.With(requireEntitySettings).
						Patch("/entity_settings/prompt_lib/{projectID}/{conversationID}", convHandler.BatchUpdateEntitySettings)
					// select_conversation.py declares the conversation READ for
					// both its verbs — selecting one is a per-user marker, not
					// an edit of the conversation.
					r.With(requireConversationRead).
						Post("/select_conversation/prompt_lib/{projectID}/{conversationID}", convHandler.SelectConversation)
					r.With(requireConversationRead).
						Delete("/select_conversation/prompt_lib/{projectID}", convHandler.DeselectConversation)
					// No regenerate here. This group used to mount a stub
					// convHandler.Regenerate (200 {"ok":true}, nothing run) on
					// the reviewed agent-execution regeneration's method and
					// path; the reviewed route is the only regenerate
					// (TestRegenerateHasOneHandlerTheReviewedOne).
					r.With(projectPermission("models.chat.canvas.create")).
						Post("/canvases/prompt_lib/{projectID}", convHandler.CreateCanvas)
					r.With(projectPermission("models.chat.canvas.details")).
						Get("/canvas/prompt_lib/{projectID}/{canvasID}", convHandler.GetCanvas)
					r.With(projectPermission("models.chat.canvas.update")).
						Put("/canvas/prompt_lib/{projectID}/{canvasID}", convHandler.UpdateCanvas)
					// Canvas editor presence (#622). A heartbeat, published onto
					// events.ProjectChannel({projectID}) — the SSE room primitive
					// mounted further down this same group — instead of the
					// socket.io server #615 decided not to rebuild.
					//
					// It takes `projectPermission`, the SAME composition root as
					// the three canvas routes above it, and the same permission
					// string as the canvas READ: announcing presence on a canvas
					// is not a wider claim than reading it, and reusing the
					// string is what keeps this route out of a new migration.
					//
					// WithBackend is called UNCONDITIONALLY on purpose. It is a
					// no-op on the zero Backend, and the route serves either way
					// on the package's in-process store, so this is not a
					// registration gate — see the option's own note.
					r.With(projectPermission(v2canvaspresence.Permission)).
						Post("/canvas/prompt_lib/{projectID}/{canvasID}/presence",
							v2canvaspresence.NewHandler(
								cfg.ConvsRepo,
								v2canvaspresence.WithBackend(cfg.CanvasPresence),
							).Heartbeat)
					// attachment_storage has no legacy module; it writes the
					// conversation's own storage setting, so it takes
					// context_strategy.py's string — the other per-conversation
					// setting write — rather than a name invented for it.
					r.With(requireConversationEdit).
						Put("/attachment_storage/prompt_lib/{projectID}/{conversationID}", convHandler.UpdateAttachmentStorage)
					r.With(projectPermission("models.chat.attachments.create")).
						Post("/attachments/prompt_lib/{projectID}/{conversationID}", convHandler.AddAttachments)
					r.With(projectPermission("models.chat.attachments.delete")).
						Delete("/attachments/prompt_lib/{projectID}/{conversationID}", convHandler.DeleteAttachments)
					// Client contract 1.14: ONE stored file, addressed like the
					// download below, under the conversation-wide delete's
					// permission (attachment_delete.go).
					r.With(projectPermission("models.chat.attachments.delete")).
						Delete("/attachments/prompt_lib/{projectID}/{conversationID}/{name}", convHandler.DeleteAttachment)
					// Client contract 1.1: one attachment's bytes, scoped by the
					// conversation (attachment_download.go). It takes the
					// conversation READ, like getConversation — reading a file
					// that was sent in a conversation is not a wider claim than
					// reading the conversation — and NOT the artifacts bucket
					// permission, which would reach every conversation's files.
					r.With(requireConversationRead).
						Get("/attachments/prompt_lib/{projectID}/{conversationID}/{name}", convHandler.DownloadAttachment)
					r.With(requireConversationRead).
						Head("/attachments/prompt_lib/{projectID}/{conversationID}/{name}", convHandler.DownloadAttachment)
					r.With(requireConversationRead).
						Get("/context_analytics/prompt_lib/{projectID}/{conversationID}", convHandler.GetContextStatus)
					// The strategy READ is new here (legacy exposed only the
					// write). It takes the conversation-details permission,
					// like every other read of this conversation's own
					// settings, and it sits on the same path as the write so
					// the pair reads as one resource.
					r.With(requireConversationRead).
						Get("/context_strategy/prompt_lib/{projectID}/{conversationID}", convHandler.GetContextStrategy)
					r.With(requireConversationEdit).
						Put("/context_strategy/prompt_lib/{projectID}/{conversationID}", convHandler.UpdateContextStrategy)

					// Saved teams (ADR-0050 decision 8, #1620; shared 0233).
					// A team adds no capability: saving one from a
					// conversation also takes the conversation read (and the
					// handler applies its detail rule), and starting one also
					// takes the conversation create, whose participant path
					// checks the caller may use every agent.
					teams := v2agentteams.NewHandler(dbrepos.NewAgentTeams(cfg.Pool),
						newTeamConversations(cfg.ConvsRepo, convHandler))
					readTeams := projectPermission(agentteamsdomain.ListPermission)
					r.With(readTeams).Get(v2agentteams.TeamsPath, teams.List)
					r.With(projectPermission(agentteamsdomain.CreatePermission)).Post(v2agentteams.TeamsPath, teams.Create)
					r.With(readTeams).Get(v2agentteams.TeamPath, teams.Get)
					r.With(projectPermission(agentteamsdomain.UpdatePermission)).Put(v2agentteams.TeamPath, teams.Update)
					r.With(projectPermission(agentteamsdomain.DeletePermission)).Delete(v2agentteams.TeamPath, teams.Delete)
					r.With(projectPermission(agentteamsdomain.CreatePermission), requireConversationRead).
						Post(v2agentteams.FromConversationPath, teams.CreateFromConversation)
					r.With(readTeams, projectPermission("models.chat.conversations.create")).
						Post(v2agentteams.StartPath, teams.Start)

					// "What the agent saw" (ADR-0050 decision 9, #1669;
					// tenant/0167): the view one answer was given. The
					// message read's permission, and the handler applies the
					// conversation's rule to the message before it reads.
					contextViews := v2contextviews.NewHandler(dbrepos.NewContextViews(cfg.Pool), cfg.ConvsRepo)
					r.With(projectPermission(v2contextviews.Permission)).
						Get(v2contextviews.Path, contextViews.Get)
				}

				// Share a conversation by link — the OWNER-FACING half. The
				// anonymous half (shared_chat_view / shared_chat_view_unlock)
				// is registered far above this group, outside every auth
				// middleware; see mountSharedChatAnonymousRoutes.
				//
				// PERMISSIONS. Listing links takes the conversation READ
				// permission: a link is metadata about a conversation the
				// caller can already read. Creating and revoking take the
				// conversation UPDATE permission, not the read one —
				// publishing a transcript to anyone holding a URL, and taking
				// that publication away, are changes to who can see the
				// conversation, and the weakest role that may merely read it
				// must not be the role that may expose it.
				//
				// They sit inside this group, so `projectScoped` has already
				// bound {projectID} to the caller's membership before the
				// permission is resolved.
				if cfg.SharedChatStore != nil {
					sharedChatHandler := sharedchat.NewHandler(
						cfg.SharedChatStore, cfg.SharedChatTranscript, []byte(cfg.SessionSecret)).
						WithPreviousSecrets(cfg.SessionSecretPrevious...).
						WithLifetimeSource(func(ctx context.Context) platformconfig.ShareLinkLifetime {
							// A read that fails answers the 30-day default,
							// never the longer ceiling.
							lifetime, err := platformconfig.LoadShareLinkMaxLifetime(ctx, cfg.Pool)
							if err != nil {
								slog.WarnContext(ctx, "share links: the longest lifetime could not be read; using the 30-day default", "err", err)
							}
							return lifetime
						})
					r.With(projectPermission("models.chat.conversation.details")).
						Get("/shared_chat_links/prompt_lib/{projectID}/{conversationID}", sharedChatHandler.List)
					r.With(projectPermission("models.chat.conversation.update")).
						Post("/shared_chat_links/prompt_lib/{projectID}/{conversationID}", sharedChatHandler.Create)
					r.With(projectPermission("models.chat.conversation.update")).
						Delete("/shared_chat_link/prompt_lib/{projectID}/{conversationID}/{linkID}", sharedChatHandler.Revoke)
				}

				// NOTE(#126): the Predict/LLM, Chat and Pipeline-trigger route
				// groups stood here, each behind a nil gate on RouterConfig's
				// Predictor, ChatService or PipelineRunner field. Nothing ever
				// assigned those fields, so the groups were never registered
				// and the paths 404'd in every deployment:
				//   POST   /chat/prompt_lib/{projectID}/{conversationID}/messages
				//   GET|POST|PUT /pipeline_trigger/prompt_lib/{projectID}/pipeline/{versionID}/trigger
				// See the IndexerDeps note at the top of this file for why the
				// transport behind them was retired rather than repaired, and
				// #192/#193/#93 for the capability records.
				//
				// FOUR paths have left that list and are NOT in it any more. A
				// comment that keeps claiming a route is absent after it has
				// landed is the "disclosed gap goes stale" failure this
				// repository has produced repeatedly, so each line was removed
				// rather than annotated:
				//   POST   /predict_llm/prompt_lib/{projectID} — registered
				//          immediately below (#194).
				//   GET    /chat_config/prompt_lib/{projectID} — served by
				//          internal/api/v2/promptcontextreads, mounted in
				//          production_router.go (#194).
				//   DELETE /task/prompt_lib/{projectID}/{responseMessageID} —
				//          served by internal/api/v2/agentexecution, mounted in
				//          production_router.go under the runtime plane.
				//   GET|DELETE /application_task/prompt_lib/{projectID}/
				//          {responseMessageID} — served by the same package and
				//          mounted the same way (#254 P2).

				// Predict LLM — one stateless turn, no agent, no tools, no
				// version id (#194). Registered UNCONDITIONALLY, unlike the
				// group it replaces: the handler carries its own optional
				// dependency and answers 503 naming LLM_GATEWAY_URL when no LLM
				// plane is composed, so an unconfigured deployment is
				// distinguishable from a missing route. Gating the registration
				// on the dependency instead is exactly what produced #126.
				//
				// The permission is the legacy runtime's own
				// (elitea_core/api/v2/predict_llm.py check_api), and its
				// default-mode split reaches VIEWER — see
				// migrations/shared/0105_predict_llm_permission.sql, which is
				// what grants it.
				r.With(projectPermission("models.applications.predict.post")).
					Post("/predict_llm/prompt_lib/{projectID}", v2predict.NewHandler(cfg.PredictCompleter).PredictLLM)

				// Batch version replacement
				if cfg.AppsRepo != nil {
					appHandler := v2apps.NewHandler(cfg.AppsRepo, cfg.Pool).
						WithToolkitSettingsExporter(toolkitHandler)
					// Neither this route nor the one below it has a legacy
					// module: both are Go-side additions that WRITE an
					// application version — one swaps a version reference across
					// a project's agents, the other rewrites a version's
					// attachment-storage setting — so both take version.py's
					// update string rather than a name invented for them.
					r.With(projectPermission("models.applications.version.update")).
						Post("/batch_replace_version/prompt_lib/{projectID}/{oldVersionID}/{newVersionID}", appHandler.BatchReplaceVersion)
				}

				// Application attachment storage
				r.With(projectPermission("models.applications.version.update")).
					Put("/application_attachment_storage/prompt_lib/{projectID}/{applicationID}/{versionID}", coreHandler.UpdateAttachmentStorage)

				// The three AI-draft routes (#254 P1). They stood in the
				// NOTE(#126) tombstone here with webchat, behind the same nil
				// gate on RouterConfig.Predictor, and answered 404 in every
				// deployment. They are pure LLM plays — one blocking turn each,
				// no runtime, no task — so they take the same PredictCompleter
				// predict_llm above takes, and are registered UNCONDITIONALLY
				// for the same reason it is: the handler answers 503 naming
				// LLM_GATEWAY_URL when no LLM plane is composed, so an
				// unconfigured deployment stays distinguishable from a missing
				// route. Gating the registration on the dependency is exactly
				// what produced #126.
				//
				// The permissions are the legacy runtime's own check_api declarations, with
				// ONE deliberate substitution. generate_project_context_draft
				// declares `models.project_context.generate`, a string this
				// repository's migration history does not grant and the legacy runtime's
				// own catalogue reaches only through that one module; gating on
				// it would ship a permanent 403 nobody can clear (#313).
				// `models.project_context.edit` is granted by 0068 to exactly
				// the roles the legacy runtime's recommended_roles gives .generate — admin
				// and editor, never viewer — and it is the permission the
				// caller needs anyway, since the only thing to do with a
				// generated Project Background is save it.
				//
				// NOT restored, here or anywhere: webchat. It is not a chat
				// surface. legacy/plugins/elitea_core/api/v2/webchat.py is an
				// unauthenticated Microsoft Bot Framework webhook stub that
				// echoes the caller's own text back through a connector URL
				// taken from the request body, with the literal placeholder
				// strings 'MICROSOFT-APP-ID' and 'MICROSOFT-APP-PASSWORD' as
				// its credentials and a `# FIXME: auth` where the permission
				// gate belongs. It never predicts, never reads its own
				// {version_id}, and creates no conversation. #254 carries the
				// full finding and a bounded design for a real public chat
				// surface, which is a NEW feature and not a restoration.
				// AppsRepo/SkillsRepo/the toolkit-instance reader back
				// GenerateApplicationDraft's five suggested_* lists (#881).
				// All three options are nil-safe (v2drafts.Handler degrades
				// a missing one to an empty suggestion list, never a broken
				// response), so this composes whichever of cfg.AppsRepo/
				// cfg.SkillsRepo happen to be set in THIS deployment exactly
				// as every other optional RouterConfig dependency does.

				r.With(projectPermission("models.applications.applications.create")).
					Post("/generate_application_draft/prompt_lib/{projectID}", draftHandler.GenerateApplicationDraft)
				// ADR-0037: the conversational builder's streamed draft and the
				// published agent schemas both drafts are validated against.
				// Same permission as the one-shot draft: both serve the people
				// who may create an agent. The stream is text/event-stream,
				// which the compressor below leaves alone.
				r.With(projectPermission("models.applications.applications.create")).
					Post("/generate_application_draft_stream/prompt_lib/{projectID}", draftHandler.GenerateApplicationDraftStream)
				r.With(projectPermission("models.applications.applications.create")).
					Get("/agent_schema/prompt_lib/{projectID}", draftHandler.GetAgentSchema)
				// ADR-0037 amendment 1: pipeline drafts beside the agent drafts. Build
				// takes the permission of the create route, Edit that of the version
				// update route; neither saves anything.
				r.With(projectPermission("models.applications.applications.create")).
					Post("/generate_pipeline_draft/prompt_lib/{projectID}", draftHandler.GeneratePipelineDraft)
				r.With(projectPermission("models.applications.applications.create")).
					Post("/generate_pipeline_draft_stream/prompt_lib/{projectID}", draftHandler.GeneratePipelineDraftStream)
				r.With(projectPermission("models.applications.version.update")).
					Post("/edit_pipeline_draft/prompt_lib/{projectID}", draftHandler.EditPipelineDraft)
				r.With(projectPermission("models.applications.version.update")).
					Post("/edit_pipeline_draft_stream/prompt_lib/{projectID}", draftHandler.EditPipelineDraftStream)
				r.With(projectPermission("models.applications.applications.create")).
					Get("/pipeline_schema/prompt_lib/{projectID}", draftHandler.GetPipelineSchema)
				r.With(projectPermission("models.applications.skills.create")).
					Post("/generate_skill_draft/prompt_lib/{projectID}", draftHandler.GenerateSkillDraft)
				r.With(projectPermission("models.project_context.edit")).
					Post("/generate_project_context_draft/prompt_lib/{projectID}", draftHandler.GenerateProjectContextDraft)

				// Fork, and the application publish plane. These are the
				// routes #302 names explicitly: publish writes a catalogue row
				// for {projectID}, unpublish reverts that project's version to
				// draft with a bare `UPDATE p_<projectID>.application_versions`,
				// and fork imports an entity INTO the named project. The only
				// caller-related read any of them performed was
				// publishGuardrail, which is a deployment-wide kill switch plus
				// a project whitelist — not a membership check.
				//
				// #302 asks explicitly for publish and unpublish to be gated on
				// the publish permission rather than on membership; these are
				// the strings publish.py, unpublish.py, publish_validate.py and
				// fork.py declare. publish and unpublish are DIFFERENT names in
				// the legacy runtime, and its matrix withholds both from a
				// viewer — which is the whole point of the tier, since a viewer
				// that could publish would push a project's agent into the
				// public catalogue.
				requirePublish := projectPermission("models.applications.publish.post")
				requireVersionValidate := projectPermission("models.applications.version_validator.check")
				// The fork route runs the FORK handler (#505). It was registered
				// on ExportImportPost, so `Handler.Fork` had no caller and a fork
				// ran the import. The import does not read the keys `?fork=true`
				// adds to the export the wizard sends it: it leaves
				// llm_settings.model_project_id pointing at the SOURCE project,
				// writes no meta.parent_entity_id, and drops every version variable
				// and tag. api/openapi/v2.yaml already describes this path as the
				// Fork handler.
				//
				// A fork writes into the target project, so it also takes the
				// create permission of each thing it writes (#4975):
				// applications.create at the gate, and skills.create and
				// tools.create in the handler, which reads the body and so
				// knows whether it carries skills or toolkits. fork.post alone
				// is held by the Viewer role.
				r.With(
					projectPermission("models.applications.fork.post"),
					projectPermission("models.applications.applications.create"),
				).Post("/fork/prompt_lib/{projectID}", coreHandler.Fork)
				r.With(requirePublish).Post("/publish/prompt_lib/{projectID}/{versionID}", coreHandler.Publish)
				r.With(projectPermission("models.applications.unpublish.post")).
					Post("/unpublish/prompt_lib/{projectID}/{versionID}", coreHandler.Unpublish)
				// Agent releases and draft revisions (ADR-0040 decision 2).
				// A rollback changes what the agent runs, so it takes the
				// publish permission, and for an agent whose tier needs
				// approval the governance role too (resolved in the
				// handler); the reads take the version reads'.
				{
					releases := v2agentreleases.NewHandler(agentReleases, v2agentreleases.WithGovernance(agentLifecycle,
						apimw.HoldsResolvedPermission(coreResolver, platformauth.PermissionModeDefault, agentlifecycle.GovernancePermission)))
					r.With(projectPermission("models.applications.versions.get")).
						Get(v2agentreleases.ReleasesPath, releases.List)
					r.With(projectPermission("models.applications.version.details")).
						Get(v2agentreleases.ReleasePath, releases.Get)
					r.With(requirePublish).Post(v2agentreleases.RollbackPath, releases.Rollback)
					r.With(projectPermission("models.applications.versions.get")).
						Get(v2agentreleases.RevisionsPath, releases.Revisions)
				}
				// The connector approval queue, project side (ADR-0044
				// decision 1, #1501). Reads take the toolkit list
				// permission; a request, its submit and its withdrawal take
				// the permission that adds a toolkit
				// (models.applications.tools.create).
				{
					inProject := apimw.HoldsPermissionIn(coreResolver, platformauth.PermissionModeDefault, connectorapproval.RequestPermission)
					approver := apimw.HoldsPermissionIn(permissionResolver, platformauth.PermissionModeAdministration, connectorapproval.ApprovePermission)
					connectors := v2connectorrequests.NewHandler(connectorRequests, connectorGate).WithRequestScope(v2connectorrequests.RequestScope{
						InProject: func(r *http.Request, projectID objectids.ProjectID) (bool, error) {
							return inProject(r, projectID.String())
						},
						// Central modes ignore the project id.
						PlatformWide: func(r *http.Request) (bool, error) { return approver(r, "") },
					})
					readToolkits := projectPermission("models.applications.tools.list")
					requestConnector := projectPermission(connectorapproval.RequestPermission)
					r.With(readToolkits).Get(v2connectorrequests.CataloguePath, connectors.Catalogue)
					r.With(readToolkits).Get(v2connectorrequests.RequestsPath, connectors.ListProject)
					r.With(requestConnector).Post(v2connectorrequests.RequestsPath, connectors.Create)
					r.With(readToolkits).Get(v2connectorrequests.RequestPath, connectors.GetProject)
					r.With(requestConnector).Post(v2connectorrequests.SubmitPath, connectors.Submit)
					r.With(requestConnector).Post(v2connectorrequests.WithdrawPath, connectors.Withdraw)
				}
				// Agent lifecycle governance (ADR-0040 decisions 1, 3, 5 and
				// 6). The reads take the version reads' permission; a change
				// request and a registry edit take the publish permission.
				// The governance role (models.applications.governance) is
				// resolved in the handler where a decision depends on it,
				// and gates the gate override route. Attestations and
				// mark-due take their own permissions, for a GRC or
				// monitoring tool's API token.
				{
					lifecycle := v2agentlifecycle.NewHandler(agentLifecycle, apimw.HoldsResolvedPermission(
						coreResolver, platformauth.PermissionModeDefault, agentlifecycle.GovernancePermission))
					readVersions := projectPermission("models.applications.versions.get")
					// The project's permission trimming report and its
					// one-click removals (ADR-0044 decision 5): the project
					// admin's agents.trimming.manage. A project egress
					// entry also needs the configuration route's
					// models.project_settings.edit (resolved in the handler).
					trimming := v2credentialreview.NewHandler(cfg.CredentialReview, cfg.PermissionTrimming,
						apimw.HoldsResolvedPermission(coreResolver, platformauth.PermissionModeDefault,
							v2credentialreview.ProjectEgressPermision))
					r.With(projectPermission(v2credentialreview.TrimmingPermission)).
						Get(v2credentialreview.ProjectTrimmingPath, trimming.ProjectTrimming)
					r.With(projectPermission(v2credentialreview.TrimmingPermission)).
						Post(v2credentialreview.ProjectTrimmingRemove, trimming.ProjectRemove)

					r.With(readVersions).Get(v2agentlifecycle.RegistryPath, lifecycle.GetRegistry)
					r.With(requirePublish).Put(v2agentlifecycle.RegistryPath, lifecycle.UpdateRegistry)
					r.With(projectPermission(agentlifecycle.MarkDuePermission)).
						Post(v2agentlifecycle.MarkDuePath, lifecycle.MarkDue)
					r.With(readVersions).Get(v2agentlifecycle.ChangeRequestsPath, lifecycle.ListChangeRequests)
					r.With(requirePublish).Post(v2agentlifecycle.ChangeRequestsPath, lifecycle.CreateChangeRequest)
					r.With(readVersions).Get(v2agentlifecycle.ChangeRequestPath, lifecycle.GetChangeRequest)
					r.With(requirePublish).Post(v2agentlifecycle.SubmitPath, lifecycle.SubmitChangeRequest)
					r.With(requirePublish).Post(v2agentlifecycle.ApprovePath, lifecycle.ApproveChangeRequest)
					r.With(requirePublish).Post(v2agentlifecycle.RejectPath, lifecycle.RejectChangeRequest)
					r.With(requirePublish).Post(v2agentlifecycle.WithdrawPath, lifecycle.WithdrawChangeRequest)
					r.With(projectPermission(agentlifecycle.GovernancePermission)).
						Post(v2agentlifecycle.GateOverridePath, lifecycle.OverrideGate)
					r.With(readVersions).Get(v2agentlifecycle.AttestationsPath, lifecycle.ListAttestations)
					r.With(projectPermission(agentlifecycle.AttestationsWritePermission)).
						Post(v2agentlifecycle.AttestationsPath, lifecycle.RecordAttestation)
					r.With(projectPermission(agentlifecycle.AttestationsWritePermission)).
						Post(v2agentlifecycle.RevokeAttestPath, lifecycle.RevokeAttestation)
				}
				// An agent's own memory (ADR-0050 decision 1b, #1607). Every
				// route takes models.applications.memory.list; the handler
				// decides edit, delete and approve from ownership and the
				// update, delete and approve permissions, and keeps an entry
				// about a person to that person and the agent's managers. The
				// agent proposals block below reuses the same store as its
				// owner check.
				var memoryStore *dbrepos.AgentMemory
				if cfg.Pool != nil {
					store, err := dbrepos.ComposeAgentMemory(cfg.Pool)
					memoryStore = composedStore(slog.Default(), "agent memory", store, err)
				}
				{
					memory := v2agentmemory.NewHandler(memoryStore, func(r *http.Request, permission string) (bool, error) {
						return apimw.HoldsResolvedPermission(coreResolver, platformauth.PermissionModeDefault, permission)(r)
					})
					readMemory := projectPermission(v2agentmemory.ListPermission)
					r.With(readMemory).Get(v2agentmemory.EntriesPath, memory.List)
					r.With(readMemory).Delete(v2agentmemory.EntriesPath, memory.Clear)
					r.With(readMemory).Get(v2agentmemory.EntryPath, memory.Get)
					r.With(readMemory).Patch(v2agentmemory.EntryPath, memory.Update)
					r.With(readMemory).Delete(v2agentmemory.EntryPath, memory.Delete)
					r.With(readMemory).Put(v2agentmemory.OptOutPath, memory.SetOptOut)
					r.With(readMemory).Post(v2agentmemory.ApprovePath, memory.ApproveAll)
				}
				// The heartbeat of a proactive agent (ADR-0050 decision 2,
				// #1618): reads take models.applications.versions.get, saves
				// take models.applications.publish.post; the handler applies
				// the tier rule and checks the mandate.
				{
					var heartbeatStore *dbrepos.AgentHeartbeats
					if cfg.Pool != nil {
						heartbeatStore = dbrepos.NewAgentHeartbeats(cfg.Pool)
					}
					beats := v2agentheartbeat.NewHandler(heartbeatStore, cfg.AgentHeartbeatMandates)
					readBeats := projectPermission(v2agentheartbeat.ReadPermission)
					writeBeats := projectPermission(v2agentheartbeat.WritePermission)
					r.With(readBeats).Get(v2agentheartbeat.SettingsPath, beats.Get)
					r.With(writeBeats).Put(v2agentheartbeat.SettingsPath, beats.Put)
					r.With(readBeats).Get(v2agentheartbeat.HistoryPath, beats.History)
					r.With(readBeats).Get(v2agentheartbeat.ProjectPath, beats.GetProject)
					r.With(writeBeats).Put(v2agentheartbeat.ProjectPath, beats.PutProject)
				}
				// Agent proposals and Copy to project (ADR-0050 decisions 5a
				// and 1, #1615). Reading takes applications.list; Create
				// records and memory copies take applications.create in the
				// path's project; Dismiss takes create or ownership of the
				// proposing agent (decided in the handler).
				{
					// The resolver's ensurer is the outer `personalProjects`
					// (*personalproject.Ensurer); the handler's value is named
					// proposalPersonal so it cannot shadow it (#1862).
					var proposalStore *dbrepos.AgentProposals
					var owners v2agentproposals.Owners
					var proposalPersonal v2agentproposals.PersonalProjects
					if cfg.Pool != nil {
						store, err := dbrepos.ComposeAgentProposals(cfg.Pool)
						proposalStore = composedStore(slog.Default(), "agent proposals", store, err)
						if memoryStore != nil {
							owners = memoryStore
						}
						resolver := apimw.NewDBPersonalProjectResolver(cfg.Pool)
						if personalProjects != nil {
							resolver = resolver.WithPersonalProjectEnsurer(personalProjects)
						}
						proposalPersonal = resolver
					}
					proposals := v2agentproposals.NewHandler(proposalStore, owners,
						func(r *http.Request, projectID, permission string) (bool, error) {
							return apimw.HoldsPermissionIn(coreResolver, platformauth.PermissionModeDefault, permission)(r, projectID)
						}, proposalPersonal)
					readProposals := projectPermission(v2agentproposals.ListPermission)
					createAgents := projectPermission(v2agentproposals.CreatePermission)
					r.With(readProposals).Get(v2agentproposals.ProposalsPath, proposals.List)
					r.With(readProposals).Get(v2agentproposals.ProposalPath, proposals.Get)
					r.With(readProposals).Post(v2agentproposals.DismissPath, proposals.Dismiss)
					r.With(createAgents).Post(v2agentproposals.CreatedPath, proposals.MarkCreated)
					r.With(createAgents).Post(v2agentproposals.CopyMemoryPath, proposals.CopyMemory)
				}
				// The agent workforce (ADR-0050 decisions 5b, 5g-5j, #1616).
				// Every route takes applications.list; who may read the
				// scorecards, the impact and the proposals, and who may
				// propose, decide, reinstate, comment or appeal, is decided
				// in the handler and the store (agents.workforce.manage, or
				// the agent's owner). Anyone else reads the ladder state only.
				{
					var workforceStore *dbrepos.AgentWorkforce
					if cfg.Pool != nil {
						workforceStore, _ = dbrepos.ComposeAgentWorkforce(cfg.Pool, cfg.SuspensionChanged)
					}
					workforce := v2agentworkforce.NewHandler(workforceStore,
						func(r *http.Request, projectID, permission string) (bool, error) {
							return apimw.HoldsPermissionIn(coreResolver, platformauth.PermissionModeDefault, permission)(r, projectID)
						})
					readWorkforce := projectPermission(v2agentworkforce.ListPermission)
					r.With(readWorkforce).Get(v2agentworkforce.AgentPath, workforce.GetAgent)
					r.With(readWorkforce).Get(v2agentworkforce.ScorecardsPath, workforce.ListScorecards)
					r.With(readWorkforce).Get(v2agentworkforce.ImpactPath, workforce.GetImpact)
					r.With(readWorkforce).Post(v2agentworkforce.ReinstatePath, workforce.Reinstate)
					r.With(readWorkforce).Get(v2agentworkforce.ProposalsPath, workforce.List)
					r.With(readWorkforce).Post(v2agentworkforce.ProposalsPath, workforce.Propose)
					r.With(readWorkforce).Get(v2agentworkforce.ProposalPath, workforce.Get)
					r.With(readWorkforce).Post(v2agentworkforce.ApprovePath, workforce.Approve)
					r.With(readWorkforce).Post(v2agentworkforce.RejectPath, workforce.Reject)
					r.With(readWorkforce).Post(v2agentworkforce.AskOwnerPath, workforce.AskOwner)
					r.With(readWorkforce).Post(v2agentworkforce.CommentPath, workforce.Comment)
					r.With(readWorkforce).Post(v2agentworkforce.AppealPath, workforce.Appeal)
					r.With(readWorkforce).Post(v2agentworkforce.AppealDecidePath, workforce.DecideAppeal)
					// The workforce policy (ADR-0050 decisions 5c and 5k,
					// #1617): reading it and its automatic actions, setting
					// it, undoing or keeping a hire take
					// agents.workforce.manage (decided in the handler and
					// the store); objecting takes it or the agent's
					// ownership.
					r.With(readWorkforce).Get(v2agentworkforce.PolicyPath, workforce.GetPolicy)
					r.With(readWorkforce).Put(v2agentworkforce.PolicyPath, workforce.SetPolicy)
					r.With(readWorkforce).Get(v2agentworkforce.ActionsPath, workforce.ListActions)
					r.With(readWorkforce).Post(v2agentworkforce.ActionUndoPath, workforce.UndoAction)
					r.With(readWorkforce).Post(v2agentworkforce.ActionKeepPath, workforce.KeepAction)
					r.With(readWorkforce).Post(v2agentworkforce.ActionObjectPath, workforce.ObjectAction)
				}
				// Run step records (ADR-0042 decisions 1 and 2): every read,
				// the content's included, takes runs.evidence.read; a content
				// read is recorded in audit_events before it is answered.
				{
					readEvidence := projectPermission(v2runevidence.Permission)
					r.With(readEvidence).Get(v2runevidence.StepsPath, runEvidence.ListSteps)
					r.With(readEvidence).Get(v2runevidence.VerifyPath, runEvidence.Verify)
					r.With(readEvidence).Get(v2runevidence.ContentPath, runEvidence.GetContent)
					r.With(readEvidence).Get(v2runevidence.ConversationRunsPath, runEvidence.ListConversationRuns)
					// An evidence reference of a signal of this project
					// (ADR-0058 E7.1b): the same permission, the signal
					// checked to be of the path project, the read audited.
					r.With(readEvidence).Post(v2runevidence.ProjectReferencePath, evidenceReferences.ResolveProject)
					// The chat's guardrail notices (issue 2012) take the
					// permission that sends a chat message: a person who
					// chats must learn why a message was refused, and the
					// notice carries no step content.
					r.With(projectPermission(v2runevidence.NoticesPermission)).Get(v2runevidence.NoticesPath, runEvidence.GuardrailNotices)
				}
				r.With(requirePublish).
					Get("/publish_validate/prompt_lib/{projectID}/{versionID}", coreHandler.PublishValidate)
				r.With(requirePublish).
					Post("/publish_validate/prompt_lib/{projectID}/{versionID}", coreHandler.PublishValidate)
				r.With(requireVersionValidate).
					Post("/version_validator/prompt_lib/{projectID}/{applicationID}/{versionID}", coreHandler.VersionValidator)
				r.With(requireVersionValidate).
					Get("/version_validator/prompt_lib/{projectID}/{applicationID}/{versionID}", coreHandler.VersionValidator)

				// Public applications
				r.Get("/public_applications/prompt_lib", coreHandler.PublicApplications)
				r.Get("/public_applications/prompt_lib/", coreHandler.PublicApplications)
				r.Get("/public_application/prompt_lib/{applicationID}", coreHandler.PublicApplications)
				r.Get("/public_application/prompt_lib/{applicationID}/{versionName}", coreHandler.PublicApplications)

				// The Marketplace (ADR-0051, issue 1629): facet search over the
				// listings, the listing page, the publisher and administrator
				// actions, the hire and the origin of a hired agent. They take
				// the caller's project, so the project gate runs before any
				// read: the hired-here facet is that project's. Reads take the
				// agent list permission. A hire takes the permission that
				// creates an agent. A version state change is the publisher's
				// or an administrator's, and the handler decides which.
				requireMarketplaceRead := projectPermission("models.applications.applications.list")
				r.With(requireMarketplaceRead).
					Get("/marketplace_listings/prompt_lib/{projectID}", coreHandler.MarketplaceSearch)
				r.With(requireMarketplaceRead).
					Get("/marketplace_listing/prompt_lib/{projectID}/{listingID}", coreHandler.MarketplaceListing)
				// Featuring and delisting are a platform administrator's alone:
				// the handler refuses anyone without the moderation
				// permission, so the route keeps its moderators during a
				// maintenance window (ADR-0059 R0.4b).
				r.With(requireMarketplaceRead, apimw.MarkAdministrationRoute).
					Patch("/marketplace_listing/prompt_lib/{projectID}/{listingID}", coreHandler.MarketplaceListingUpdate)
				r.With(requireMarketplaceRead).
					Post("/marketplace_listing_version/prompt_lib/{projectID}/{listingID}/{versionID}", coreHandler.MarketplaceVersionState)
				r.With(projectPermission("models.applications.applications.create")).
					Post("/marketplace_hire/prompt_lib/{projectID}", coreHandler.MarketplaceHire)
				// Saved teams in the Marketplace (ADR-0051 amendment, issue
				// 3137; shared 0286). Publishing a team takes the agent publish
				// permission and the team read; hiring one creates agents AND a
				// team, so it takes both create permissions.
				r.With(projectPermission("models.applications.publish.post"), projectPermission(agentteamsdomain.ListPermission)).
					Post("/marketplace_team_publish/prompt_lib/{projectID}/{teamID}", coreHandler.MarketplaceTeamPublish)
				r.With(projectPermission("models.applications.applications.create"), projectPermission(agentteamsdomain.CreatePermission)).
					Post("/marketplace_team_hire/prompt_lib/{projectID}", coreHandler.MarketplaceTeamHire)
				r.With(requireMarketplaceRead).
					Get("/marketplace_origin/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceOrigin)
				// Feedback per listing version (ADR-0051 decision 5, issue
				// 1631). A review needs a hire by the caller's project, which
				// the store checks; a report is a person approving a workforce
				// manager's account of a hired agent, from the proposal that
				// agent drafted with suggest_feedback (#1632). The route takes
				// the update permission; the handler also needs the agent
				// manager's (agents.workforce.manage), as the workforce routes
				// do. Reply, flag and hide are the publisher's or an
				// administrator's, and the handler decides.
				r.With(requireMarketplaceRead).
					Get("/marketplace_feedback/prompt_lib/{projectID}/{listingID}", coreHandler.MarketplaceFeedback)
				r.With(requireMarketplaceRead).
					Post("/marketplace_feedback/prompt_lib/{projectID}/{listingID}", coreHandler.MarketplaceFeedbackReview)
				r.With(projectPermission("models.applications.application.update")).
					Post("/marketplace_feedback_report/prompt_lib/{projectID}/{listingID}", coreHandler.MarketplaceFeedbackReport)
				r.With(requireMarketplaceRead).
					Post("/marketplace_feedback_action/prompt_lib/{projectID}/{listingID}/{feedbackID}", coreHandler.MarketplaceFeedbackAction)
				// The bindings of a hired agent stay editable while its
				// definition is read-only (ADR-0051 decision 3).
				r.With(requireMarketplaceRead).
					Get("/marketplace_bindings/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceBindings)
				r.With(projectPermission("models.applications.application.update")).
					Put("/marketplace_bindings/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceBindings)
				// Upgrades of an installed agent and the upstream update of a
				// fork (ADR-0051 decision 4, issue 1630). The plan and the
				// review are reads; the upgrade, the policy and the merge
				// change the agent, so they take its update permission.
				r.With(requireMarketplaceRead).
					Get("/marketplace_upgrade/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceUpgradePlan)
				r.With(projectPermission("models.applications.application.update")).
					Post("/marketplace_upgrade/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceUpgrade)
				r.With(projectPermission("models.applications.application.update")).
					Put("/marketplace_upgrade_policy/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceUpgradePolicy)
				r.With(requireMarketplaceRead).
					Get("/marketplace_upstream/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceUpstream)
				r.With(projectPermission("models.applications.application.update")).
					Post("/marketplace_upstream/prompt_lib/{projectID}/{applicationID}", coreHandler.MarketplaceUpstream)

				// Skill publishing (#249) — the skill-level counterpart of the
				// application publish block above, plus the skills-parity
				// extras that live in the same domain. Registered here rather
				// than in the skills block because none of it goes through
				// SkillsRepo: publishing is cross-schema SQL, the way
				// application publishing is.
				skillPublishHandler := v2skillpublish.NewHandlerWithKeys(cfg.Pool, cfg.PublishValidationKeys).WithObjectStore(cfg.ObjectStore)

				// The catalog reads are project-independent: they serve the
				// public project's schema and take no {projectID}, so there is
				// no membership to check.
				r.Get("/public_skills/prompt_lib", skillPublishHandler.PublicSkills)
				r.Get("/public_skills/prompt_lib/", skillPublishHandler.PublicSkills)
				r.Get("/public_skill/prompt_lib/{skillID}", skillPublishHandler.PublicSkill)
				r.Get("/public_skill/prompt_lib/{skillID}/{versionName}", skillPublishHandler.PublicSkill)

				// Everything project-scoped carries the permission its legacy
				// module declares.
				//
				// These routes take {projectID} from the path and then read and
				// write THAT project's schema — unpublish deletes a catalog row
				// and reverts a source version, attach creates a skill and maps
				// it onto that project's agents. They shipped behind the
				// membership check because nothing granted a permission then;
				// #313's seeding migration is what lets them carry one now.
				// The legacy publish_skill.py, unpublish_skill.py and
				// publish_skill_validate.py all declare ONE string —
				// `skills.publish` — unlike the application plane above, where
				// publish and unpublish are separate names.
				requireSkillPublish := projectPermission("models.applications.skills.publish")
				requireSkillFork := projectPermission("models.applications.fork.post")
				r.With(requireSkillPublish).
					Post("/publish_skill/prompt_lib/{projectID}/{skillID}/{versionID}", skillPublishHandler.Publish)
				r.With(requireSkillPublish).
					Post("/unpublish_skill/prompt_lib/{projectID}/{skillID}/{versionID}", skillPublishHandler.Unpublish)
				r.With(requireSkillPublish).
					Post("/publish_skill_validate/prompt_lib/{projectID}/{skillID}/{versionID}", skillPublishHandler.PublishValidate)
				// Attaching a public skill makes a skill in the project, so it
				// takes the create permission of a skill as well (#4975).
				r.With(requireSkillFork, projectPermission("models.applications.skills.create")).
					Post("/attach_public_skill/prompt_lib/{projectID}", skillPublishHandler.AttachPublicSkill)
				r.With(projectPermission("models.promptlib_shared.tags.list")).
					Get("/skill_categories/prompt_lib/{projectID}", skillPublishHandler.SkillCategories)
				r.With(requireSkillFork).
					Get("/skill_export_fork/prompt_lib/{projectID}/{skillID}", skillPublishHandler.ExportFork)
				r.With(requireSkillFork).
					Get("/skill_export_fork/prompt_lib/{projectID}/{skillID}/{versionID}", skillPublishHandler.ExportFork)
				r.With(projectPermission("models.applications.applications.details")).
					Get("/agents_with_skill/prompt_lib/{projectID}/{skillID}", skillPublishHandler.AgentsWithSkill)

				// Check version in use
				r.With(projectPermission("models.applications.version.details")).
					Get("/check_version_in_use/prompt_lib/{projectID}/{appID}/{versionID}", coreHandler.ApplicationRelation)

				// Authors / trending. /author names no project in its path —
				// its id is the AUTHOR's — so there is no project for a route
				// gate to resolve against. The decision is the handler's: it
				// reads the caller and the author's shared projects and returns
				// the e-mail and the counts only for the caller themself or a
				// caller who shares a project with the author.
				r.Get("/author/prompt_lib/{authorID}", coreHandler.Author)
				r.With(projectPermission("models.applications.trending_authors.list")).
					Get("/trending_authors/prompt_lib/{projectID}", coreHandler.TrendingAuthors)

				// Moderation used to be registered here as well, on
				// `/elitea_core/moderation_status/…`. The legacy runtime serves that
				// resource under `admin` only and no client has ever called this
				// copy; it is removed with the stub it pointed at rather than
				// re-pointed at the real handler, which would publish a second
				// URL for the same rows. See
				// internal/api/v2/moderation/requests.go.

				// Application relations. application_relation.py declares only
				// `patch`; the GET beside it is the same handler answering the
				// same rows as check_version_in_use above, so it takes that
				// module's read string.
				r.With(projectPermission("models.applications.version.details")).
					Get("/application_relation/prompt_lib/{projectID}/{appID}/{versionID}", coreHandler.ApplicationRelation)
				// PATCH used to be bound to ApplicationRelation — the READ
				// handler — so UpdateApplicationRelation was unreachable and
				// every agent-as-tool attach answered 200 while writing
				// nothing. Found in a live browser: the + Agent picker's PATCH
				// returned the relation LIST and no row appeared anywhere.
				r.With(projectPermission("models.applications.application_relation.patch")).
					Patch("/application_relation/prompt_lib/{projectID}/{appID}/{versionID}", coreHandler.UpdateApplicationRelation)

				// Recommendations — recommendations.py declares the agent LIST
				// permission, since that is what it returns a slice of.
				r.With(projectPermission("models.applications.applications.list")).
					Get("/recommendations/prompt_lib/{projectID}", coreHandler.Recommendations)

				// Feedbacks — the same listing as the social twin
				// (/social/feedbacks/default/{projectID}), from the shared
				// centry.social_feedbacks table, behind the same project gate
				// and the same permission.
				r.With(projectScoped, projectPermission(v2social.CurrentFeedbackListPermission)).
					Method(http.MethodGet, "/feedbacks/default/{projectID}", v2social.NewFeedbackListHandler(cfg.Pool))

				// Analytics (flat paths matching UI expectations). All seven
				// legacy analytics_*.py modules declare the SAME string as
				// analytics_costs.py below — `models.monitoring.tracing.view` —
				// so the eighth endpoint is no longer the only gated one. The
				// grant that makes it resolvable on a Go-bootstrapped database
				// is 0063's, already in the history.
				if cfg.AnalyticsRepo != nil {
					analyticsHandler := v2analytics.NewHandler(cfg.AnalyticsRepo)
					requireAnalyticsView := projectPermission(v2analytics.ViewPermission)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics/prompt_lib/{projectID}", analyticsHandler.Usage)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_agents/prompt_lib/{projectID}", analyticsHandler.Agents)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_agent_detail/prompt_lib/{projectID}", analyticsHandler.Agents)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_tools/prompt_lib/{projectID}", analyticsHandler.Tools)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_tool_detail/prompt_lib/{projectID}", analyticsHandler.Tools)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_users/prompt_lib/{projectID}", analyticsHandler.Users)
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_user_detail/prompt_lib/{projectID}", analyticsHandler.Users)
					// One run's analytics, read by id rather than by window
					// (legacy issues 6667, 6816 and 6817). The execution read
					// is a project analytics read and takes the same gate.
					r.With(requireAnalyticsView, requireAnalyticsEnabled).Get("/analytics_execution/prompt_lib/{projectID}/{executionID}", analyticsHandler.Execution)
					// The evaluation run read is spend, so it takes the
					// analytics gate, AND it names one run, so it also takes
					// the run READ permission the run's own routes take.
					r.With(evaluationGate(v2evaluation.PermissionRunRead), requireAnalyticsView, requireAnalyticsEnabled).
						Get("/eval_run_analytics/prompt_lib/{projectID}/{runID}", analyticsHandler.EvaluationRun)
				}

				// The eighth analytics endpoint (issue 253), and the only one
				// of the eight that reads a real table: the LLM cost
				// breakdown, straight from gateway.llm_budget_accumulators —
				// the rows elitea-scheduler's budgetwriteback consumer folds
				// the gateway's GATEWAY_BUDGET_DELTAS into. Same source as
				// /usage and /project_budget (#246), so the three cannot
				// report different money.
				//
				// Registered OUTSIDE the cfg.AnalyticsRepo block above, and
				// behind no nil gate of its own: it does not use that
				// repository, and hanging a route off a dependency it does not
				// need is how six paths ended up registered in no deployment at
				// all (#126). It takes cfg.Pool the way the budgets routes do.
				//
				// Gated, unlike its seven neighbours, on the permission
				// analytics_costs.py itself declares. The neighbours answer
				// with counts and zero-filled stubs; this one answers with
				// spend. The default-mode grant that makes the gate resolvable
				// on a Go-bootstrapped database is seeded by
				// migrations/shared/0063_trace_and_cost_read_permissions.sql.
				costsHandler := v2analytics.NewCostsHandler(cfg.Pool)
				r.With(projectPermission(v2analytics.ViewPermission), requireAnalyticsEnabled).
					Get("/analytics_costs/prompt_lib/{projectID}", costsHandler.Costs)

				// Chat execution-step traces (issue 253) — the pin strip under
				// an agent's answer, and the step behind one pin.
				//
				// The producer is this service's own agent-execution trace
				// projection (internal/infra/db/repos/agent_trace.go writes
				// <tenant>.chat_message_trace_step on every frame), so these
				// are reads over a live table rather than an API waiting for a
				// schema. The old web app already called
				// `message_traces/prompt_lib/{projectId}/{conversationId}` —
				// see apps/elitea-web/src/processes/chat/model/
				// useLoadMoreMessages.ts, which records the fetch as a
				// not-yet-ported feature — so the paths and parameters are the
				// ones a client already speaks.
				//
				// Gated on the two permissions the legacy handlers declare,
				// resolved against the project in DEFAULT mode.
				traceHandler := v2messagetraces.NewHandler(cfg.Pool)
				r.With(projectPermission(v2messagetraces.ListPermission)).
					Get("/message_traces/prompt_lib/{projectID}/{conversationID}", traceHandler.List)
				r.With(projectPermission(v2messagetraces.DetailPermission)).
					Get("/message_trace/prompt_lib/{projectID}/{stepID}", traceHandler.Get)

				// Icons. default_icons returns the deployment's built-in icon
				// set, the same list for every project, so there is no project
				// data for a gate to protect (it is on the route-walk
				// allowlist with that reason). upload_icon.py
				// declares all four verbs, and the legacy matrix withholds every
				// one of them from a viewer INCLUDING the GET, which is why the
				// listing is gated on `.get` rather than treated as a free read.
				r.Get("/default_icons/prompt_lib/{projectID}", coreHandler.DefaultIcons)
				requireIconUpload := projectPermission("models.applications.upload_icon.post")
				r.With(projectPermission("models.applications.upload_icon.get")).
					Get("/upload_icon/prompt_lib/{projectID}", coreHandler.ListUploadedIcons)
				r.With(requireIconUpload).Post("/upload_icon/prompt_lib/{projectID}", coreHandler.UploadIcon)
				r.With(requireIconUpload).Post("/upload_icon/prompt_lib/{projectID}/{entityID}", coreHandler.UploadIcon)
				r.With(projectPermission("models.applications.upload_icon.update")).
					Put("/upload_icon/prompt_lib/{projectID}/{versionId}", coreHandler.UpdateIcon)
				r.With(projectPermission("models.applications.upload_icon.delete")).
					Delete("/upload_icon/prompt_lib/{projectID}/{name}", coreHandler.DeleteIcon)

				// Avatar pack media (ADR-0050 decision 6, issue 1619): upload and
				// generation take the icon upload permission, because a pack's
				// still is the agent's icon.
				{
					media := v2agentmedia.NewHandler(cfg.ObjectStore, cfg.ImageGateway)
					requireMedia := projectPermission(v2agentmedia.Permission)
					r.With(requireMedia).Post(v2agentmedia.UploadPath, media.Upload)
					r.With(requireMedia).Post(v2agentmedia.GeneratePath, media.Generate)
				}

				// Skill icons. upload_skill_icon.py declares the same four verbs
				// as upload_icon.py under its own permission family
				// (`models.applications.skills.upload_icon.*`), and the legacy
				// matrix withholds all four from a viewer — the GET included,
				// exactly as it does for the agent listing. 0100 grants them.
				//
				// The POST is registered twice for the same reason the agent one
				// is: the legacy url_params carry an OPTIONAL trailing version
				// id, and with it the upload binds the icon to that skill
				// version in one call.
				requireSkillIconUpload := projectPermission("models.applications.skills.upload_icon.post")
				r.With(projectPermission("models.applications.skills.upload_icon.get")).
					Get("/upload_skill_icon/prompt_lib/{projectID}", coreHandler.ListSkillIcons)
				r.With(requireSkillIconUpload).
					Post("/upload_skill_icon/prompt_lib/{projectID}", coreHandler.UploadSkillIcon)
				r.With(requireSkillIconUpload).
					Post("/upload_skill_icon/prompt_lib/{projectID}/{versionId}", coreHandler.UploadSkillIcon)
				r.With(projectPermission("models.applications.skills.upload_icon.update")).
					Put("/upload_skill_icon/prompt_lib/{projectID}/{versionId}", coreHandler.UpdateSkillIcon)
				r.With(projectPermission("models.applications.skills.upload_icon.delete")).
					Delete("/upload_skill_icon/prompt_lib/{projectID}/{name}", coreHandler.DeleteSkillIcon)

				// Export/Import. export_import.py declares `get` — the EXPORT —
				// and nothing else; the POST beside it is an import, and
				// import_wizard.py declares exactly that string for exactly that
				// operation, so the two share it rather than the POST inheriting
				// the export's read tier. export_converter.py carries no guard in
				// the legacy runtime and names no project in its path, so it
				// stays open.
				r.With(projectPermission("models.applications.export_import.import")).
					Post("/export_import/prompt_lib/{projectID}/{entityID}", coreHandler.ExportImportPost)
				r.With(projectPermission("models.applications.export_import.export")).
					Get("/export_import/prompt_lib/{projectID}/{entityID}", coreHandler.ExportImportGet)
				r.Post("/export_converter/prompt_lib", coreHandler.ExportConverter)

				// Pin. Both verbs share one project/entity row. The route takes
				// the project-membership gate (as the social twin does), and
				// the repository repeats the membership decision inside the
				// write itself, so a membership revoked between the two is
				// still refused. Handlers enforce chat visibility.
				r.With(projectScoped).Post("/pin/prompt_lib/{projectID}/{entityType}/{entityID}", coreHandler.Pin)
				r.With(projectScoped).Delete("/pin/prompt_lib/{projectID}/{entityType}/{entityID}", coreHandler.Unpin)

				// Project info/context. project_info.py, project_icon.py and
				// project_context.py all declare the same pair —
				// `models.project_context.view` for the reads and `.edit` for the
				// writes. `.view` is 0062's grant, already in the history; `.edit`
				// arrives with 0068.
				//
				// The project SETTINGS writes — the name, the description and
				// the icon — take `models.project_settings.edit` instead (#6789).
				// Under `.edit` an editor could rename a team project and change
				// its icon; the settings are the project admin's. Shared
				// migration 0136 grants the string to `admin` only. The project
				// CONTEXT writes below keep `models.project_context.edit`: the
				// context is content an editor maintains.
				//
				// In the caller's OWN personal project the settings writes accept
				// `models.project_context.edit` too. A personal project has one
				// member, and the legacy runtime made that member an `editor`.
				requireProjectContextView := projectPermission("models.project_context.view")
				requireProjectContextEdit := projectPermission("models.project_context.edit")
				requireProjectSettingsEdit := apimw.RequireResolvedPermissionOrPersonalProject(
					coreResolver, platformauth.PermissionModeDefault,
					personalproject.NewOwnershipCheck(cfg.Pool).IsOwnPersonalProject,
					"models.project_context.edit",
					"models.project_settings.edit")
				// The project's own Send to cloud switch (ADR-0034 decision
				// 11). Any member reads it; only the project admin writes it,
				// the same rule the `cloud_executor` configuration rows follow
				// (internal/api/v2/configurations/project_settings_access.go),
				// so there is no personal-project exception here.
				projectCloudExecutor := newProjectCloudExecutorHandler(cfg.Pool)
				// The project's own Auto-discovery switch (ADR-0080): read by
				// any member, written by the project admin.
				projectChatDiscovery := newProjectChatDiscoveryHandler(chatDiscoveryGate)
				// The project admin's kill switch (ADR-0041 decision 1):
				// one agent of the project, or the whole project. Resolved
				// in the project, so the project admin's safety.suspend
				// grant (shared 0194) reaches it. Unconditional, like the
				// admin routes: a nil handler answers 503.
				{
					suspensions := cfg.ExecutionSuspensions
					suspend := projectPermission(safetyPermission)
					r.With(suspend).Get(v2safety.ProjectPath, suspensions.ProjectList)
					r.With(suspend).Post(v2safety.ProjectPath, suspensions.ProjectCreate)
					r.With(suspend).Post(v2safety.ProjectResumePath, suspensions.ProjectResume)
				}
				// The security signal read API, project surface (ADR-0058
				// E5.2a, issue 2404): the path project's partition only,
				// behind security.signals.project.view resolved in the
				// project. The handler filters by the path project in SQL.
				{
					signals := securitySignalHandler(cfg, centralEvidenceRead, projectEvidenceRead)
					view := projectPermission(v2security.PermissionProjectView)
					r.With(view).Get(v2security.ProjectListPath, signals.ProjectList)
					r.With(view).Get(v2security.ProjectDetailPath, signals.ProjectDetail)
					r.With(view).Get(v2security.ProjectAggregatePath, signals.ProjectAggregate)
					r.With(view).Get(v2security.ProjectReferencePath, signals.ProjectReference)
				}
				// The project's excerpt switch of the security signal export
				// (ADR-0058 E7.2a, issue 2430): read and written by the project
				// admin only (models.project_settings.edit, no personal-project
				// exception). The write audits and raises platform.sink_changed
				// when it turns the switch on.
				{
					content := newSecurityContentHandler(cfg.Pool)
					edit := projectPermission(v2configs.ProjectSettingsEditPermission)
					r.With(edit).Get(v2securitycontent.ProjectPath, content.Get)
					r.With(edit).Put(v2securitycontent.ProjectPath, content.Put)
				}
				r.With(requireProjectContextView).Get(v2projectcloudexecutor.ProjectPath, projectCloudExecutor.Get)
				r.With(projectPermission(v2configs.ProjectSettingsEditPermission)).
					Put(v2projectcloudexecutor.ProjectPath, projectCloudExecutor.Put)
				r.With(requireProjectContextView).Get(v2projectchatdiscovery.ProjectPath, projectChatDiscovery.Get)
				r.With(projectPermission(v2configs.ProjectSettingsEditPermission)).
					Put(v2projectchatdiscovery.ProjectPath, projectChatDiscovery.Put)
				r.With(requireProjectContextView).
					Get("/project_info/prompt_lib/{projectID}/project-info", coreHandler.ProjectInfo)
				r.With(requireProjectSettingsEdit).
					Put("/project_info/prompt_lib/{projectID}/project-info", coreHandler.UpdateProjectInfo)
				r.With(requireProjectContextView).
					Get("/project_icon/prompt_lib/{projectID}", coreHandler.ListProjectIcons)
				r.With(requireProjectSettingsEdit).
					Post("/project_icon/prompt_lib/{projectID}", coreHandler.CreateProjectIcon)
				r.With(requireProjectSettingsEdit).
					Delete("/project_icon/prompt_lib/{projectID}/{name}", coreHandler.DeleteProjectIcon)
				// Chat templates (issue 4237; shared 0417): any member who holds the
				// project-context view permission reads them (a new chat of any member may use the
				// default), and the writes take the project settings
				// permission, in a personal project too, like the project's
				// name and icon above.
				{
					templates := v2chattemplates.NewHandler(dbrepos.NewChatTemplates(cfg.Pool), apimw.PublicProjectID())
					r.With(requireProjectContextView).Get(v2chattemplates.TemplatesPath, templates.List)
					r.With(requireProjectSettingsEdit).Post(v2chattemplates.TemplatesPath, templates.Create)
					r.With(requireProjectSettingsEdit).Put(v2chattemplates.TemplatePath, templates.Update)
					r.With(requireProjectSettingsEdit).Delete(v2chattemplates.TemplatePath, templates.Delete)
				}
				// Registered unconditionally: this is the ONLY registration
				// source for project-context GET/PUT/DELETE in the router every real
				// deployment reaches (CURRENT_PARITY_EVIDENCE.md,
				// internal/api/v2/promptcontextreads — "the compatibility
				// router mounts the chat-config path only... the production
				// router mounts both", and #243 made this the only router
				// left). CurrentPromptContextReads' own project-context
				// handler is a real, RBAC-scoped, parity-verified
				// implementation, but wiring it here too would double-register
				// the same method+path (chi panics on that) — see
				// mountReviewedProductionRoutes (production_router.go), which
				// deliberately does not mount it for the same reason.
				//
				// The relative suffix is derived from
				// v2promptcontextreads.CurrentProjectContextPath (the "/api/v2/elitea_core"
				// prefix comes from this route's enclosing r.Route groups)
				// rather than a second hardcoded literal, purely so the two
				// files can't drift on what path they're both talking about.
				r.With(requireProjectContextView).
					Get(strings.TrimPrefix(v2promptcontextreads.CurrentProjectContextPath, "/api/v2/elitea_core"), coreHandler.ProjectContext)
				r.With(requireProjectContextEdit).
					Put(strings.TrimPrefix(v2promptcontextreads.CurrentProjectContextPath, "/api/v2/elitea_core"), coreHandler.UpdateProjectContext)
				r.With(requireProjectContextEdit).
					Delete(strings.TrimPrefix(v2promptcontextreads.CurrentProjectContextPath, "/api/v2/elitea_core"), coreHandler.DeleteProjectContext)

				// Platform settings. The project-less form is the platform's
				// own switches and is what the web app reads before and after
				// sign-in, so it stays open to any authenticated caller. The
				// {projectID} form overlays the project's own
				// `environment_settings` configuration row, so it is a project
				// read and takes the membership gate.
				r.With(projectScoped).Get("/platform_settings/prompt_lib/{projectID}", coreHandler.PlatformSettings)
				r.Get("/platform_settings/prompt_lib", coreHandler.PlatformSettings)

				// Search
				r.With(projectPermission("models.promptlib_shared.search")).
					Get("/search_options/prompt_lib/{projectID}", coreHandler.SearchOptions)

				// MCP OAuth & sync. All three legacy modules declare
				// `models.applications.tool.patch`. Only the sync writes a
				// project's toolkit rows, so only the sync keeps that string.
				//
				// The two proxies (#6885) are a CONNECTION action, not a
				// configuration edit. eliteacore/mcp_oauth_proxy.go and
				// mcp_dcr_clients.go/mcp_delegated_tokens.go relay one
				// token or registration exchange and store the result bound to
				// (project, CALLER, toolkit). They never write a toolkit row and
				// never read or replace another member's token or client. A
				// viewer who may run an agent must be able to authorize the MCP
				// server that agent calls, so the proxies take the agent RUN
				// permission, `models.applications.predict.post`. Under
				// `tool.patch` the chat "Authorize" button failed for every
				// viewer with "Dynamic client registration failed: access_denied".
				//
				// The two proxies are mode-less ProjectAPI paths in the legacy
				// runtime, which is why they carry no `prompt_lib` segment here
				// either.
				requireMCPConnect := projectPermission("models.applications.predict.post")
				requireMCPToolWrite := projectPermission("models.applications.tool.patch")
				r.With(requireMCPConnect).Post("/mcp_oauth_proxy/{projectID}", coreHandler.MCPOAuthProxy)
				r.With(requireMCPConnect).Post("/mcp_dcr_proxy/{projectID}", coreHandler.MCPDCRProxy)
				r.With(requireMCPToolWrite).Post("/mcp_sync_tools/prompt_lib/{projectID}", coreHandler.MCPSyncTools)
				// FU-250: a fan-out sign-in card's consent metadata, read from
				// the stored toolkit the actor can see; it reads no request
				// URL. It takes the run permission, as the two proxies the
				// same dialog calls next do: the run's own user may be a
				// viewer, who does not hold `tool.patch` (#6885).
				r.With(requireMCPConnect).Post("/mcp_authorization_challenge/prompt_lib/{projectID}/{toolkitID}", coreHandler.MCPAuthorizationChallenge)

				// The MCP REST surface (issue 252 P1). All three stay at the
				// MEMBERSHIP tier, and unlike the tag writes above that is not a
				// gap waiting on a decision: the legacy tools_list.py and
				// tools_call.py are two of the thirty-seven handlers the legacy
				// catalogue lists as UNGUARDED, and internal_mcp_pat_status has
				// no legacy module at all. There is no permission to
				// transcribe, and #302's acceptance notes forbid tightening
				// what the legacy runtime leaves open — but each still names a project in
				// its path and then reads that project's toolkit rows or the
				// caller's own tokens, so the membership check they shipped
				// with stays.
				//
				// The modes are the legacy runtime's, not a guess:
				// tools_list/tools_call register `c.DEFAULT_MODE` only,
				// internal_mcp_pat_status registers `prompt_lib` only. A mode
				// the legacy runtime does not serve on a path 404s here rather than being
				// answered with something plausible.
				//
				// tools_list is registered in BOTH mode shapes. The legacy
				// `api_tools.with_modes` registers a route with and without the
				// mode segment, so `/tools_list/1` and `/tools_list/default/1`
				// are one endpoint there. The Python execution worker builds
				// the mode-less form (`elitea_sdk/runtime/clients/client.py`),
				// so registering only `/default/` would leave the caller that
				// actually exists unserved.
				//
				// tools_call still answers 501 with a stated reason — see
				// internal/api/v2/mcp/registry.go. It is registered rather than
				// left off so the refusal is explicit and pinned by a test: a
				// 404 leaves the next person free to wire a stub up.
				// The resolver asks for the personal project it could not
				// find, exactly as the MCP server route above does.
				mcpResolver := apimw.NewDBPersonalProjectResolver(cfg.Pool)
				if personalProjects != nil {
					mcpResolver = mcpResolver.WithPersonalProjectEnsurer(personalProjects)
				}
				mcpHandler := v2mcp.NewHandlerWithToolkitRuns(cfg.Pool, mcpResolver, cfg.MCPAgentStart, cfg.MCPToolkitRun, permissionResolver)
				r.Group(func(r chi.Router) {
					r.Use(projectScoped)
					r.Get("/tools_list/{projectID}", mcpHandler.ToolsList)
					r.Get("/tools_list/default/{projectID}", mcpHandler.ToolsList)
					r.Post("/tools_call/default/{projectID}", mcpHandler.ToolsCall)
					r.Get("/internal_mcp_pat_status/prompt_lib/{projectID}/{toolkitType}", mcpHandler.InternalMCPPATStatus)
					r.Post("/builder/changesets/{projectID}/{changesetID}/confirm", mcpHandler.ConfirmChangeset)
				})

				// Import wizard
				r.With(projectPermission("models.applications.export_import.import")).
					Post("/import_wizard/prompt_lib/{projectID}", coreHandler.ExportImportPost)
				// The read behind the import preview (client contract 1.151):
				// which existing toolkits a file's toolkits could reuse.
				r.With(projectPermission("models.applications.export_import.import")).
					Post("/toolkit_import_check/prompt_lib/{projectID}", coreHandler.CheckToolkitImport)
				// Agent files (ADR-0070): the plan reads a file and writes
				// nothing; the apply writes it as a draft and needs the right
				// to change a version as well as the right to import.
				r.With(projectPermission("models.applications.export_import.import")).
					Post("/agent_file_plan/prompt_lib/{projectID}", coreHandler.PlanAgentFile)
				r.With(projectPermission("models.applications.export_import.import"), projectPermission("models.applications.version.update")).
					Post("/agent_file_apply/prompt_lib/{projectID}", coreHandler.ApplyAgentFile)
				// A set of agents imported as one saved team, in one transaction
				// (issue 3010): it creates agents AND a team, so it takes both
				// rights.
				r.With(projectPermission("models.applications.export_import.import"), projectPermission(agentteamsdomain.CreatePermission)).
					Post("/team_import/prompt_lib/{projectID}", coreHandler.TeamImportPost)
				// What the team import's setup step shows: the delegations, the
				// credential fields, the models and the tiers. A read.
				r.With(projectPermission("models.applications.export_import.import"), projectPermission(agentteamsdomain.CreatePermission)).
					Post("/team_import_setup/prompt_lib/{projectID}", coreHandler.TeamImportSetupPlan)

				// Users / Roles (served under /admin/ for UI compat, registered
				// here as fallback). elitea_core has no users.py or roles.py;
				// the legacy runtime serves both from the ADMIN plugin, whose ProjectAPI
				// variants declare `configuration.users.users.view` and
				// `configuration.roles.roles.view`. Both handlers here read the
				// named project's membership — Users returns every member's
				// email — so the project-scoped tier is the right one.
				r.With(projectPermission("configuration.users.users.view")).
					Get("/users/{mode}/{projectID}", coreHandler.Users)
				r.With(projectPermission("configuration.roles.roles.view")).
					Get("/roles/{mode}/{projectID}", coreHandler.Roles)
				// /permissions stays ungated, and gating it would be the
				// agent_categories mistake in a second shape. It is the caller's
				// own permission SELF-READ: the handler resolves the requester's
				// permissions for the project and hands them back, so a
				// non-member already gets an empty list and there is nothing to
				// leak. The legacy counterpart is auth/api/v2/permissions.py,
				// which the legacy catalogue lists among the UNGUARDED handlers.
				// The admin plugin's permissions.py IS guarded, on
				// `configuration.roles.permissions.view`, but that is the
				// role→permission MATRIX editor and a different resource; the
				// legacy matrix grants that string to the default-mode ADMIN
				// alone, so borrowing it here would 403 every editor and viewer
				// on the request the web app uses to decide what to render.
				r.Get("/permissions/prompt_lib/{projectID}", coreHandler.Permissions)

				// The admin SERVICE DESCRIPTORS page (unit A14) — the legacy
				// provider hub. All three routes answer 501 with one reason;
				// see internal/api/v2/eliteacore/service_descriptors.go for
				// why, and for what each of them used to do.
				//
				// The listing was `r.Get("/admin/{mode}", …)` answering 200
				// with three hardcoded rows naming `elitea_core`, `auth` and
				// `indexer` — legacy plugin names, not providers — in a shape
				// the client does not read, from a handler taking
				// `_ *http.Request` and therefore ungated. `administration` is
				// now a STATIC segment because that is the only mode legacy
				// registers on this path (`mode_handlers = {'administration':
				// AdminAPI}`); another mode 404s rather than being answered
				// with something plausible, and the handler states its mode
				// rather than reading a `{mode}` param a static segment does
				// not bind.
				//
				// The two register_descriptor verbs had NO route at all —
				// `coreHandler.RegisterDescriptor` was dead code answering
				// `{"ok": true}` to a discarded body. They are registered now
				// so the refusal is explicit and pinned by a test: a 404 leaves
				// the next person free to wire the stub back up.
				//
				// Gated on the permissions the legacy originals declare,
				// resolved in administration mode — `runtime.airun
				// .serviceproviders` for the listing (elitea_core/api/v2/
				// admin.py) and `provider_hub.descriptor.register` for the
				// writes (elitea_core/api/v2/register_descriptor.py). The gate
				// runs before the refusal: which subsystems a deployment runs
				// is itself information about it.
				r.With(central(v2core.ServiceDescriptorListPermission)).
					Get("/console/console", coreHandler.ServiceDescriptors)
				// The admin dashboard's published-agents adoption listing
				// (#255), registered next to the other `/…/administration`
				// admin routes. `administration` is the only mode the legacy
				// admin_published_agents.py registers, so it is a STATIC
				// segment here too. Gated on the permission that file declares,
				// resolved in administration mode: the listing names every
				// agent this deployment has published and who published it.
				//
				// A handler by this name already existed in the eliteacore
				// package and was mounted on NO route — see the note where it
				// used to be, in handler.go.
				r.With(central(v2core.PublishedAgentsListPermission)).
					Get("/published_agents/console", coreHandler.AdminPublishedAgents)
				requireDescriptorRegister := central(v2core.ServiceDescriptorRegisterPermission)
				r.With(requireDescriptorRegister).
					Post("/register_descriptor/{projectID}", coreHandler.RegisterDescriptor)
				r.With(requireDescriptorRegister).
					Delete("/register_descriptor/{projectID}", coreHandler.RegisterDescriptor)

				// ACTIVATION (ADR-0012 phase P3, migration 0109). Migration
				// 0107 could record an admission and physically could not put
				// one in force: its CHECK requires an overlay revision and
				// nothing could issue one. 0109 adds the overlay table, and the
				// FOREIGN KEY it puts on `overlay_revision` is what makes the
				// constraint mean what it reads as — before it, any string
				// satisfied the CHECK.
				//
				// A DIFFERENT PERMISSION FROM THE TWO ABOVE, and that split is
				// the point of registering them separately here rather than
				// reusing `requireDescriptorRegister`. Every facade registrar
				// files a registration at boot, so `.register` is handed out
				// freely; `.activate` is the switch that lets agents call the
				// provider. A holder of `.register` alone gets 403 on these two
				// routes, which the acceptance suite asserts.
				//
				// Both are POST — deactivate is not a DELETE, because DELETE on
				// this surface already means REVOKE, which is terminal and
				// records revoked_at/by. Deactivating returns a revision to the
				// state registration left it in, and spelling two different
				// lifecycle transitions with one verb is how an operator
				// reaches for the recoverable one and gets the terminal one.
				//
				// Audited: `/api/v2/elitea_core/register_descriptor/` is
				// already an audited prefix, and these paths sit under it.
				requireDescriptorActivate := central(v2core.ServiceDescriptorActivatePermission)
				r.With(requireDescriptorActivate).
					Post("/register_descriptor/{projectID}/activate", coreHandler.ActivateDescriptor)
				r.With(requireDescriptorActivate).
					Post("/register_descriptor/{projectID}/deactivate", coreHandler.DeactivateDescriptor)

				// === Budgets and usage (issue #246) ===
				//
				// The port of legacy/plugins/elitea_core/api/v2/
				// {project_budget,project_budgets,user_budget,user_budgets,
				// usage}.py. The project-budget WRITE lands on
				// gateway.project_budget, which the LLM gateway's failmode
				// store reads on every call, so this is an enforcement path and
				// not a second write-only config table (#218).
				//
				// `prompt_lib` and `administration` are STATIC segments, as
				// they are throughout this file: the mode is not a value the
				// caller chooses, it selects which handler and which gate
				// runs. That matters more here than elsewhere — the
				// project-scoped member read carries an ownership check the
				// administration one deliberately does not, and a shared
				// `{mode}` route would let any member skip it by asking for
				// `administration`.
				//
				// Gates, transcribed from the legacy `check_api` declarations:
				// the project-scoped reads resolve `models.project_context.view`
				// against the project in DEFAULT mode; the administration reads
				// and writes resolve `models.admin.project_budgets.view` /
				// `.edit` centrally. The default-mode grant that makes the
				// former resolvable at all is seeded by
				// migrations/shared/0062_budgets_quota_statistics.sql — without
				// it, a project-scoped gate is 403-for-everyone on a
				// Go-bootstrapped database.
				budgetsHandler := v2budgets.NewHandler(cfg.Pool)
				requireBudgetsView := central(v2budgets.AdminViewPermission)
				requireBudgetsEdit := central(v2budgets.AdminEditPermission)
				requireProjectBudgetRead := apimw.RequireResolvedPermissions(
					permissionResolver, platformauth.PermissionModeDefault,
					v2budgets.ProjectViewPermission,
				)
				r.With(requireProjectBudgetRead).
					Get("/project_budget/prompt_lib/{projectID}/budget", budgetsHandler.GetProjectBudget)
				r.With(requireBudgetsView).
					Get("/project_budget/console/{projectID}/budget", budgetsHandler.GetProjectBudgetAdmin)
				r.With(requireBudgetsEdit).
					Put("/project_budget/console/{projectID}/budget", budgetsHandler.PutProjectBudget)
				// Clearing a budget is the same authority as setting one, so it
				// takes the SAME permission rather than a new string. A separate
				// `…delete` permission would need its own grant migration to
				// reach anybody and would be 403-for-everyone until it did
				// (#386), while the operator who may set a ceiling to any value
				// can already remove it in every way that matters.
				r.With(requireBudgetsEdit).
					Delete("/project_budget/console/{projectID}/budget", budgetsHandler.DeleteProjectBudget)
				r.With(requireBudgetsView).
					Get("/project_budgets/console", budgetsHandler.ListProjectBudgets)
				r.With(requireProjectBudgetRead).
					Get("/user_budget/prompt_lib/{projectID}/user_budget/{userID}", budgetsHandler.GetUserBudget)
				r.With(requireBudgetsView).
					Get("/user_budget/console/{projectID}/user_budget/{userID}", budgetsHandler.GetUserBudgetAdmin)
				r.With(requireBudgetsEdit).
					Put("/user_budget/console/{projectID}/user_budget/{userID}", budgetsHandler.PutUserBudget)
				r.With(requireBudgetsEdit).
					Delete("/user_budget/console/{projectID}/user_budget/{userID}", budgetsHandler.DeleteUserBudget)
				r.With(requireProjectBudgetRead).
					Get("/user_budgets/prompt_lib/{projectID}", budgetsHandler.ListUserBudgets)
				r.With(requireBudgetsView).
					Get("/user_budgets/console/{projectID}", budgetsHandler.ListUserBudgetsAdmin)
				r.With(requireProjectBudgetRead).
					Get("/usage/prompt_lib/{projectID}/usage", budgetsHandler.GetUsage)

				// The admin audit trail (unit A14). All four are READS; the
				// surface has no writes. Two of them (`audit`, `audit_heatmap`)
				// had no route at all before this unit, and the other two were
				// stubs returning empty arrays.
				//
				// Gated on the permission the legacy originals declare
				// (`models.admin.audit_trail.view`,
				// legacy/plugins/elitea_core/api/v2/audit*.py), resolved from
				// auth_core__user_role per request. Unlike the admin USER
				// listing, these reads are gated rather than open: an audit row
				// names the user, the project and the action taken, so the
				// listing itself is the sensitive part.
				requireAuditTrail := apimw.RequireCentralPermissions(
					permissionResolver, platformauth.PermissionModeAdministration,
					adminaccess.ModelsAdminAuditTrailView,
				)
				r.With(requireAuditTrail).Get("/audit/{mode}", coreHandler.AuditTrail)
				r.With(requireAuditTrail).Get("/audit_heatmap/{mode}", coreHandler.AuditHeatmap)
				r.With(requireAuditTrail).Get("/audit_traces/{mode}", coreHandler.AuditTraces)
				r.With(requireAuditTrail).Get("/audit_trace_heatmap/{mode}", coreHandler.AuditTraceHeatmap)
				// The audit_events hash chain's verification (ADR-0042, issue
				// 1499; shared 0206). A read of the same table, so the same
				// gate; no new permission, no grant migration.
				r.With(requireAuditTrail).Get("/audit_chain_verify/console", coreHandler.AuditChainVerify)
				// The export of the filtered rows (ADR-0058 E5.17, issue 2419):
				// the same table and filters, so the same gate. It writes its own
				// audit row before the body and answers 503 when it cannot.
				r.With(requireAuditTrail).Get("/audit_export/console", coreHandler.AuditExport)

				// Per-user event counts for ONE project — the admin Projects
				// page's activity drawer (unit A14). Same table and therefore
				// the same gate as the four reads above; the legacy
				// project_user_activity.py declares that same permission. It had
				// no route and no handler at all before this unit.
				r.With(requireAuditTrail).
					Get("/project_user_activity/{mode}", coreHandler.ProjectUserActivity)
				// One person's model calls per day across projects, the
				// User activity drawer's summary strip (ADR-0058 E10.4b).
				// Counts only, behind the drawer's own gate.
				r.With(requireAuditTrail).
					Get("/user_activity_summary/console", coreHandler.UserActivitySummary)
			})

			// === Social plugin ===
			//
			// The personal-project ensurer is wired here and nowhere else.
			// `GET /social/author` is the endpoint that answers
			// `personal_project_id`, and until this option existed it answered
			// "" for every account a fresh deployment ever created: nothing in
			// this service provisioned the `project_user_<uid>` project the
			// resolver looks for. The SPA reads "" as "no personal project yet"
			// and parks the browser on `/onboarding`, which is where every new
			// user was stuck.
			//
			// The SAME pipeline the project-create route and the support
			// assistant use, for the reason stated at that call site: a project
			// assembled by a second, simpler path is a half-provisioned project.
			socialOptions := []v2social.Option{}
			if personalProjects != nil {
				socialOptions = append(socialOptions,
					v2social.WithPersonalProjectEnsurer(personalProjects))
			}
			// Through a local, for the reason given at projectAccessQuerier
			// above: this decides which gate answers, not whether the routes
			// are registered.
			socialProjectAccess := cfg.ProjectAccessQuerier
			if socialProjectAccess != nil {
				socialOptions = append(socialOptions,
					v2social.WithProjectAccessQuerier(socialProjectAccess))
			}
			// The feedback routes carry an RBAC gate of their own; the resolver is
			// the one projectPermission uses. Without it they answer 503.
			socialOptions = append(socialOptions, v2social.WithPermissionResolver(coreResolver))
			r.Mount("/social", v2social.NewHandler(cfg.Pool, socialOptions...).Routes())

			// === Tracing plugin (issue #250) ===
			//
			// Port of legacy/plugins/tracing/api/v2/{collect,otlp,status}.py —
			// see internal/api/v2/tracing's package doc for the option-(a)
			// architecture decision. The admin-status gate accepts
			// "platform.operations.view" (ADR-0059 R0.4a), rather than seeding the legacy
			// runtime's unseeded "models.admin.tracing.view" fresh.
			requireTracingAdminStatus := apimw.RequireCentralPermissions(
				permissionResolver, platformauth.PermissionModeAdministration,
				adminaccess.PlatformOperationsView,
			)
			tracingHandler := v2tracing.NewHandler(
				cfg.Pool,
				v2tracing.ConfigFromEnv("elitea-main"),
				func() trace.Tracer { return otel.Tracer("elitea-main/tracing") },
			)
			r.Mount("/tracing", tracingHandler.Routes(requireTracingAdminStatus))

			// Artifacts are mounted by mountArtifactRoutes below, outside
			// this /api/v2 group — see S11: this group's JSON compression
			// would buffer and encode a downloaded object rather than
			// streaming it (S12).

			// === Context Manager ===
			//
			// Six routes that shipped with NO gate of any kind. Each one names
			// {projectID} and then builds that project's schema from the segment
			// — internal/api/v2/contextmgr/handler.go:121 does
			// `fmt.Sprintf("p_%s", projectID)` and reads chat_message_group from
			// it — so any authenticated caller could read and write any
			// project's conversation summaries by editing one path segment. That
			// is the #302 hole in a group #302 did not reach.
			//
			// THE LEGACY MATRIX HAS NO ENTRY FOR THIS SURFACE, and this file
			// says so rather than implying a transcription. There is no
			// context_manager module in the legacy runtime at all:
			// testdata/legacy/legacy-rbac-static-catalog.json lists none, guarded
			// or unguarded. So there is no `check_api` declaration to copy and no
			// legacy role split to read.
			//
			// THE SPLIT THIS FILE PROPOSES, and why. Every route acts on ONE
			// conversation, named by {conversationID}, and the data is derived
			// from that conversation's own messages. So each route takes the
			// permission the conversation itself takes:
			//
			//   the two reads  → models.chat.conversation.details
			//   the four writes → models.chat.conversation.edit
			//
			// This is the rule this router already applies to the other Go-only
			// routes that act on a conversation and have no legacy module:
			// `attachment_storage` and `context_strategy` both take
			// `models.chat.conversation.edit` for the same reason, and their note
			// states it. Reusing the conversation strings also keeps the surface
			// GRANTABLE: 0068 seeds both in DEFAULT mode with the legacy matrix
			// split — `details` to admin, editor and viewer, `edit` to admin and
			// editor. A name invented for this surface would be granted by
			// nothing and would answer 403 to every caller (#354, #359).
			//
			// A VIEWER KEEPS THE READS AND LOSES THE WRITES. That is the same
			// line the chat screen already draws: a viewer may open a
			// conversation and may not edit it. `optimize_context` is a write by
			// that rule even though its handler is a stub today, because the
			// name states what the route is for and a gate must match the route,
			// not the current body.
			requireConversationContextRead := projectPermission("models.chat.conversation.details")
			requireConversationContextWrite := projectPermission("models.chat.conversation.edit")
			// === Inbound webhooks (ADR-0069) ===
			//
			// The settings routes of the webhook as a resource are
			// session-authenticated and project-gated; only the sender's own
			// call, mounted above the Auth group, is not. The gates are the
			// pipeline VERSION's own read and update permissions, so a person
			// who may edit a pipeline may configure how it starts. No new
			// permission is introduced.
			if cfg.PipelineTriggers != nil {
				pipelineTriggers := cfg.PipelineTriggers
				requirePipelineRead := projectPermission(v2pipelinetriggers.ReadPermission)
				requirePipelineWrite := projectPermission(v2pipelinetriggers.WritePermission)
				// === Inbound webhooks (ADR-0069, issues 4552 and 4556) ===
				//
				// The routes of the webhook as a resource: create, list, read,
				// change, pause, resume, revoke, move to a version, rotate and
				// regenerate. Session-authenticated and project-gated, with the
				// same two permissions as every route here (the read of
				// the pipeline version for a read, its update for a write); a
				// write also needs the right to run the agent, and the owner is
				// the one who writes (the handler checks both). The sender's own
				// route, POST /hooks/{webhookID}, is mounted above the Auth group.
				//
				// The connection check of a create and a move is the version
				// validator's, composed here (webhook_connections.go).
				pipelineTriggers.UseConnectionChecker(webhookConnections{core: coreHandler})
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/inbound_webhooks", pipelineTriggers.ListProjectWebhooks)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/application_versions/{versionID}/inbound_webhooks", pipelineTriggers.ListVersionWebhooks)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/application_versions/{versionID}/inbound_webhooks", pipelineTriggers.CreateWebhook)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/inbound_webhooks/{webhookID}", pipelineTriggers.GetWebhook)
				r.With(requirePipelineWrite).
					Patch("/projects/{projectID}/inbound_webhooks/{webhookID}", pipelineTriggers.PatchWebhook)
				r.With(requirePipelineWrite).
					Delete("/projects/{projectID}/inbound_webhooks/{webhookID}", pipelineTriggers.RevokeWebhook)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{id}:pause", pipelineTriggers.PauseWebhook)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{id}:resume", pipelineTriggers.ResumeWebhook)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{id}:move_to_version", pipelineTriggers.MoveWebhookToVersion)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{id}:rotate", pipelineTriggers.RotateWebhook)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{id}:regenerate", pipelineTriggers.RegenerateWebhook)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/inbound_webhooks/{webhookID}/deliveries", pipelineTriggers.ListWebhookDeliveries)
				// A person tries a webhook with a typed body, as themselves. The
				// handler checks the right to run the agent.
				r.With(requirePipelineRead).
					Post("/projects/{projectID}/inbound_webhooks/{id}:run_with_sample", pipelineTriggers.RunWebhookWithSample)
				// The change of owner (webhook_owner.go): a holder of the manage
				// permission asks or cancels, the member who was asked answers.
				// Each handler checks who the caller is.
				r.With(requirePipelineRead).
					Post("/projects/{projectID}/inbound_webhooks/{id}:change_owner", pipelineTriggers.ChangeWebhookOwner)
				r.With(requirePipelineRead).
					Post("/projects/{projectID}/inbound_webhooks/{id}:accept_owner", pipelineTriggers.AcceptWebhookOwner)
				r.With(requirePipelineRead).
					Post("/projects/{projectID}/inbound_webhooks/{id}:decline_owner", pipelineTriggers.DeclineWebhookOwner)
				r.With(requirePipelineRead).
					Post("/projects/{projectID}/inbound_webhooks/{id}:cancel_owner_change", pipelineTriggers.CancelWebhookOwnerChange)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/inbound_webhooks/{webhookID}/owner_change", pipelineTriggers.GetWebhookOwnerChange)
				// The grant of "run without asking" (webhook_grant_routes.go). The
				// handlers check who the caller is: the owner makes and renews,
				// the owner or a holder of the manage permission withdraws, and
				// only a holder of the manage permission reads or saves the
				// switches and withdraws every grant of the project.
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{webhookID}/grant", pipelineTriggers.CreateWebhookGrant)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/inbound_webhooks/{webhookID}/grant", pipelineTriggers.GetWebhookGrant)
				r.With(requirePipelineWrite).
					Post("/projects/{projectID}/inbound_webhooks/{webhookID}/grant:renew", pipelineTriggers.RenewWebhookGrant)
				r.With(requirePipelineRead).
					Delete("/projects/{projectID}/inbound_webhooks/{webhookID}/grant", pipelineTriggers.WithdrawWebhookGrant)
				// What a screen offers for a grant, and the project page's list
				// of waiting runs (webhook_grant_candidates.go, webhook_project_views.go).
				// Each handler shows a member their own and a holder of the
				// manage permission every one.
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/inbound_webhooks/{webhookID}/grant_candidates", pipelineTriggers.GetWebhookGrantCandidates)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/webhook_waiting_runs", pipelineTriggers.ListWebhookWaitingRuns)
				r.With(requirePipelineRead).
					Post("/projects/{projectID}/webhook_grants:withdraw_all", pipelineTriggers.WithdrawAllWebhookGrants)
				r.With(requirePipelineRead).
					Get("/projects/{projectID}/webhook_grant_settings", pipelineTriggers.GetWebhookGrantSettings)
				r.With(requirePipelineRead).
					Put("/projects/{projectID}/webhook_grant_settings", pipelineTriggers.PutWebhookGrantSettings)
				r.Route("/pipeline_schedules", func(r chi.Router) {
					r.With(requirePipelineRead).
						Get("/prompt_lib/{projectID}/{versionID}", pipelineTriggers.GetSchedule)
					r.With(requirePipelineWrite).
						Put("/prompt_lib/{projectID}/{versionID}", pipelineTriggers.SaveSchedule)
					r.With(requirePipelineWrite).
						Delete("/prompt_lib/{projectID}/{versionID}", pipelineTriggers.DeleteSchedule)
				})
			}

			ctxMgrHandler := v2contextmgr.NewHandler(cfg.Pool)
			r.Route("/context_manager", func(r chi.Router) {
				r.With(requireConversationContextWrite).
					Post("/optimize_context/{projectID}/{conversationID}", ctxMgrHandler.OptimizeContext)
				r.With(requireConversationContextRead).
					Get("/analytics/{projectID}/{conversationID}", ctxMgrHandler.GetAnalytics)
				r.With(requireConversationContextRead).
					Get("/summaries/{projectID}/{conversationID}", ctxMgrHandler.ListSummaries)
				r.With(requireConversationContextWrite).
					Post("/summaries/{projectID}/{conversationID}", ctxMgrHandler.CreateSummary)
				r.With(requireConversationContextWrite).
					Put("/summary/{projectID}/{conversationID}/{summaryID}", ctxMgrHandler.UpdateSummary)
				r.With(requireConversationContextWrite).
					Delete("/summary/{projectID}/{conversationID}/{summaryID}", ctxMgrHandler.DeleteSummary)
			})

			// === Support Assistant ===
			//
			// The in-app support widget: config, the caller's own support
			// conversations, and one turn against the operator-chosen agent.
			// See internal/api/v2/supportassistant for why no route here takes a
			// {projectID} — the hidden support project is resolved from
			// centry.platform_config and never from the request — and why the
			// gates name `models.chat.*` rather than the reference's
			// `models.support_assistant.*` strings, which this catalogue has
			// never seeded.
			//
			// The subrouter carries its OWN gates (Handler.Routes), because the
			// project they resolve against is one the router does not know: it
			// comes out of the section this handler reads.
			{
				// Mounted UNCONDITIONALLY, including without a pool.
				//
				// The widget asks `GET /support_assistant/config` on every page
				// load and treats a non-answer as a failure, so the route has to
				// exist on every deployment. With no pool the handler reads no
				// configuration, resolves the assistant as disabled, and answers
				// that question truthfully — the same degrade the branch that
				// used to sit here achieved with a hardcoded stub, minus the
				// second implementation of one boolean.
				supportOptions := []v2support.Option{
					v2support.WithPermissionResolver(coreResolver),
				}
				if cfg.ConvsRepo != nil {
					supportOptions = append(supportOptions, v2support.WithChatStore(cfg.ConvsRepo))
				}
				if cfg.SupportAssistantStart != nil {
					supportOptions = append(supportOptions, v2support.WithStartUseCase(cfg.SupportAssistantStart))
				}
				// The SAME provisioner the project-create route uses. The
				// hidden support project is provisioned by the pipeline every
				// other project goes through — tenant schema, RBAC roles,
				// secrets vault, buckets — because a project assembled by a
				// second, simpler path is exactly the half-provisioned project
				// the support routes would then 500 against.
				if projectProvisionerOK {
					supportOptions = append(supportOptions,
						v2support.WithProvisioner(supportProjectProvisioner{projectProvisioner}))
				}
				// Attachments (issue #625 item 2): the SAME artifact path chat
				// itself uses, not a second store — `convHandler` (this
				// function's one instance, S20a-wired above) writes the bytes
				// exactly as `POST .../attachments/prompt_lib/{p}/{c}` does, and
				// `artifactHandler` (also this function's one instance) serves
				// them back exactly as the generic `GET .../artifacts/objects/
				// {p}/{bucket}/*` route does. Both are nil-guarded the same way
				// every other optional dependency here is: absent storage means
				// the support routes answer 503, not a panic.
				if convHandler != nil {
					supportOptions = append(supportOptions, v2support.WithAttachmentUploader(convHandler))
				}
				if artifactHandler != nil {
					supportOptions = append(supportOptions, v2support.WithAttachmentDownloader(artifactHandler))
				}
				r.Mount("/support_assistant", v2support.NewHandler(cfg.Pool, supportOptions...).Routes())
			}

			// === Webhooks ===
			//
			// The routes over `webhooks WHERE project_id = $1`. The signing
			// secret is write-only (issue 2963): it lives in the project vault
			// and only Create and rotate_secret return it, once. Until #496
			// the subrouter carried no gate, so any authenticated caller could
			// name any project id. The gates are inside the package — see that
			// Routes() header for the permission each route takes and why the
			// `configurations` strings are the proposal for a surface the legacy
			// matrix has no entry for.
			//
			// NOTE FOR A READER MEASURING THE IMPACT: no migration in this
			// repository creates a `webhooks` table, and nothing dispatches from
			// it. On a database built from this corpus the routes answer the
			// repository's error rather than another project's rows. The gate is
			// still the fix: the disclosure is one CREATE TABLE away, and the
			// route must not be the thing that decides.
			if cfg.WebhookRepo != nil {
				webhookOptions := []webhook.Option{webhook.WithPermissionResolver(coreResolver)}
				// SSRF hardening: without this, Create and Update fail closed
				// with 400 on every request — see the field's own doc comment.
				if cfg.WebhookDestinationGuard != nil {
					webhookOptions = append(webhookOptions, webhook.WithDestinationGuard(cfg.WebhookDestinationGuard))
				}
				// The delivery log routes (#876's second half). Both
				// WebhookDispatcher and WebhookDeliveries are set together by
				// main.go's composition (one Dispatcher, one repository) —
				// nil-checking the pair here rather than trusting
				// WithDispatcher's own internal nil-safety keeps the SAME
				// "gate what you mount" discipline this file applies to every
				// other optional route group.
				if cfg.WebhookDispatcher != nil && cfg.WebhookDeliveries != nil {
					webhookOptions = append(webhookOptions, webhook.WithDispatcher(cfg.WebhookDispatcher, cfg.WebhookDeliveries))
				}
				r.Mount("/webhooks/prompt_lib/{projectID}", webhook.NewHandler(
					cfg.WebhookRepo,
					webhookOptions...,
				).Routes())
			}

			// === HTTP action rules ===
			//
			// Project rules the `type: http` pipeline node names. Mounted
			// unconditionally so the audited surface always matches a route;
			// the gates (manage for the rules, list for the names) are inside
			// the package, and the project comes only from this mount pattern.
			r.Mount("/httpactions/prompt_lib/{projectID}", v2httpactions.NewHandler(
				cfg.HTTPActionRules, cfg.HTTPActionGuard, coreResolver,
			).Routes())

			// === DB action rules ===
			//
			// Project rules the `type: db` pipeline node names. Mounted
			// unconditionally so the audited surface always matches a route;
			// the gates (manage for rules, list for redacted names) are inside
			// the package, and the project comes only from this mount pattern.
			r.Mount("/dbactions/prompt_lib/{projectID}", v2dbactions.NewHandler(
				cfg.DBActionRules, cfg.DBActionGuard, coreResolver,
			).Routes())

			// === Events (SSE) ===
			//
			// The project event stream. Until #496 it carried no gate, so any
			// authenticated caller could subscribe to
			// events.ProjectChannel({projectID}) for any tenant. It had a second,
			// Redis transport arm until that bus was retired; #152 records what
			// happened when both arms of that fallback were left unwired.
			if cfg.EventSource != nil {
				r.Mount("/events/prompt_lib/{projectID}", v2events.NewHandlerFromSource(
					cfg.EventSource,
					v2events.WithPermissionResolver(coreResolver),
				).Routes())
			}
		})
	})

	// /llm has one composed backend: GatewayProxy, the gRPC client of
	// elitea-llm-gateway (LLM_GATEWAY_URL). The gateway is the only LLM
	// data plane — it pulls per-project credentials and model definitions from
	// p_{projectID}.configuration itself, so there is no second proxy for Main
	// to compose and no LiteLLM facade to fall back to (that facade, its
	// administration client and its ELITEA_LITELLM_* env surface were deleted;
	// nothing may reintroduce a fallback here).
	//
	// LLMProxy survives as a deliberately unwired seam: it is a plain
	// http.Handler with no composition site in cmd/elitea-main, declared
	// optional-by-design in router_nil_gate_test.go, and exists so an
	// alternative LLM backend can be mounted with the same Auth+Project
	// middleware without reopening this routing decision. It is NOT the old
	// facade. Gateway wins when both are set: it is the migration target, and
	// preferring anything else over it would be a silent downgrade.
	//
	// The gateway arm is mounted HERE, not in production_router.go's
	// mountReviewedProductionRoutes: NewRouter always builds this router
	// (#243 deleted the only other build path, which was unreachable in
	// every real deployment), so mounting it in exactly one place is what
	// matters now — mountReviewedProductionRoutes explicitly defers to this
	// registration rather than mounting /llm itself.
	//
	// Each backend keeps its own literal per-field nil gate rather than being
	// collapsed into one nil-check over a local. TestNilGatedRouterFieldsAreWiredOrDeclared
	// reads this file as SOURCE to prove no route group is gated behind a field
	// the composition root never assigns, so a gate hidden behind a local
	// variable is invisible to it — which is the precise failure mode it exists
	// to catch.
	mountLLM := func(proxy http.Handler, resolver apimw.PersonalProjectResolver) {
		r.Group(func(r chi.Router) {
			// The sign-in challenge of a 401, once the endpoint is open to it.
			r.Use(codingDiscovery.Challenge(nativeauth.ResourceModel))
			// A governed run's run token reaches the model gateway here.
			r.Use(apimw.Auth(withModelTokens(withRunTokens(runTokenScope(cfg.RunTokens, runtoken.AudienceModelGateway, nil)))))
			// The session cookie authenticates /llm, and the browser voice
			// client POSTs audio here with it. A cookie-authenticated write
			// must prove it came from this origin (CSRF from a same-site
			// sibling). Bearer, API-key and forwarded-token callers pass.
			r.Use(apimw.BrowserWriteOrigin)
			// Membership admits the caller-supplied project selector header
			// (issue #318). Without it the edge admits no selector that names
			// another project, so /llm keeps billing the caller's own project
			// and never bills a project on an unchecked header.
			r.Use(apimw.Project(apimw.ProjectConfig{
				Resolver:   resolver,
				Membership: apimw.NewProjectMembership(cfg.Pool),
			}))
			r.Mount("/llm", proxy)
		})
	}
	// The /llm resolver ASKS for the personal project it could not find.
	//
	// `/social/author` is the SPA's reader of that value; this is the other
	// one, and it is the reader a PAT-only caller reaches — the SDK, a
	// scheduled job, a scripted client. Hooking only the SPA's endpoint left
	// those callers with no personal project and `project_not_resolved` on
	// every /llm request, permanently. The concrete type is asserted rather
	// than the interface widened: only the database-backed resolver can be
	// given an ensurer, and a composition that supplied any other one keeps
	// exactly the resolver it supplied.
	withPersonalProjects := func(resolver apimw.PersonalProjectResolver) apimw.PersonalProjectResolver {
		if personalProjects == nil {
			return resolver
		}
		if database, ok := resolver.(*apimw.DBPersonalProjectResolver); ok {
			return database.WithPersonalProjectEnsurer(personalProjects)
		}
		return resolver
	}
	if cfg.GatewayProxy != nil {
		mountLLM(cfg.GatewayProxy, withPersonalProjects(cfg.GatewayProjectResolver))
	} else if cfg.LLMProxy != nil {
		mountLLM(cfg.LLMProxy, withPersonalProjects(cfg.LLMProjectResolver))
	} else {
		// Issue #463: NO backend is composed, because LLM_GATEWAY_URL is empty.
		//
		// This arm used to be absent. The path then stayed unregistered and
		// answered 404, and the comment in production_router.go called that
		// "visible". It is not visible. A 404 on /llm/v1/models is the same
		// answer the caller gets for a misspelt path, so an operator who
		// forgot the variable and a user who typed the URL wrongly read one
		// response and cannot tell the two apart. The chart's own default for
		// LLM_GATEWAY_URL is the empty value, so this was the DEFAULT state of
		// a Kubernetes install: the gateway pods ran and nothing routed to
		// them, silently.
		//
		// 503 with a named code is the same refusal, said out loud. It names
		// the variable that turns the path on, so the answer itself is the
		// remedy. It does NOT route anywhere: there is still exactly one
		// composed backend for /llm, and nothing here reintroduces a fallback
		// to a superseded data plane.
		// Mount, not Handle, and on the same "/llm" pattern the composed arm
		// uses. The route-surface snapshot in production_router_test.go and the
		// spec-conformance suite both classify a /llm MOUNT as router plumbing
		// and exclude it; two r.Handle registrations would instead appear as
		// nine new API routes each and change a surface that has not changed.
		r.Mount("/llm", llmNotConfiguredHandler())
	}

	// Register reviewed current-compatible routes last. Some broad prototype
	// repositories own the same path with a partial or older method set (for
	// example conversations owns GET/DELETE messages and a legacy regenerate
	// POST). The reviewed handlers must remain authoritative whenever those
	// repositories are also composed; otherwise merely adding an unrelated
	// compatibility repository can silently remove agent execution or SSE.
	// The broad prototype compatibility handler above already owns the current
	// project-context GET/PUT/DELETE. Keep that single live registration while adding the
	// reviewed routes it does not provide, including chat config and agent SSE.
	//
	// They get the group's whole post-authentication chain, in the group's
	// order: apiGates, then Audit last. The reviewed set includes the
	// configuration writes (POST/PUT/DELETE /api/v2/configurations/...),
	// where a project's ai_credentials are created, overwritten and deleted;
	// without Audit here they left no centry.audit_events row. A fresh slice,
	// so the append can never write into apiGates' backing array.
	reviewedGates := make([]func(http.Handler) http.Handler, 0, len(apiGates)+5)
	reviewedGates = append(reviewedGates, apiGates...)
	reviewedGates = append(reviewedGates, apimw.Audit(auditRecorder), tokenRule.middleware, elevationRule.middleware,
		reauthRule.middleware, reasonRule.Middleware)
	mountReviewedProductionRoutes(r, cfg, reviewedGates)

	telemetryRoutes.Bind(r)
	administrationRoutes.mark(r)
	tokenRule.mark(r)
	elevationRule.mark(r)
	reauthRule.mark(r)
	reasonRule.Mark(r)
	return r
}

// LLMNotConfiguredCode is the machine-readable code the /llm path answers with
// when no gateway backend is composed (issue #463). It is a DISTINCT code from
// the proxy's own upstream_unavailable: that one means "the gateway is
// configured and did not answer", this one means "no gateway is configured at
// all". An operator who cannot tell those apart cannot tell a broken deployment
// from an unconfigured one.
const LLMNotConfiguredCode = "llm_gateway_not_configured"

// llmNotConfiguredHandler answers every /llm request while LLM_GATEWAY_URL is
// empty.
//
// The body mirrors the shape internal/llmproxy already writes on an upstream
// error, so a client parses one envelope for both. 503 rather than 404: the
// path exists and the capability is off, which is a server state, and a client
// may retry after the operator sets the variable.
//
// The message names the environment variable on purpose. This response is read
// by the person who has to fix it far more often than by an end user, and the
// alternative is a log line in a pod they have not thought to look at.
func llmNotConfiguredHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"the LLM gateway is not configured: LLM_GATEWAY_URL is empty, so no /llm backend is composed","type":"service_unavailable","code":"` + LLMNotConfiguredCode + `"}}`))
	})
}

func mountRuntimeRoutes(router chi.Router, routes RuntimeRoutes) {
	// A partial composition is not exposed. Both public runtime paths share the
	// same authenticated-principal provenance and strict PostgreSQL membership
	// authorizer, so mounting only one is a startup wiring error and fails closed.
	if routes.Validation == nil || routes.ExecutionEvents == nil {
		return
	}
	router.Method(http.MethodPost, runtimeValidationPath, routes.Validation)
	router.Method(http.MethodGet, runtimeEventsPath, routes.ExecutionEvents)
}

// configurationSecretSealer builds the project-vault writer the compatibility
// configurations router seals provider credentials into.
//
// A nil result REFUSES every write that carries a schema-declared password
// field. That is the required behaviour. The alternative is the defect this
// function exists to close: the handler used to store the submitted `api_key`
// verbatim in p_{project}.configuration, and migrations/shared/0072 grants the
// read of that column to the project VIEWER role.
//
// cmd/elitea-main validates SECRETS_MASTER_KEY at start-up and stops on a
// malformed value, so the error branch here is the programmatic caller's case,
// not an operator's. An ABSENT variable is a supported state: the project key
// is then stored unwrapped, and every path here reads it that way.
//
// The sealer also carries the vault creator, because a project can hold rows
// and no vault. migrations/001_initial.sql inserts centry.project id 1 and
// creates p_1 without calling the provisioner, so the default project of a
// fresh install has no vault rows at all. Without the creator the first
// credential save into that project answers 503, and the deployment can store
// no provider credential.
//
// v2secrets.NewHandler is the creator because it is the ONE minter of a vault
// key (#399). It reads the same vault key ring this function reads, so the
// creator and this writer share one key source.
func configurationSecretSealer(pool *pgxpool.Pool) v2configs.SecretSealer {
	if pool == nil {
		return nil
	}
	// The process's vault key ring, the one the secrets handler wraps every
	// project key with. An encoding mismatch between two key sources once
	// made NewCurrentSecretVaultRepository reject the key and refuse EVERY
	// credential save with 503; one ring for every reader and writer is the
	// repair (#399, issue 2956).
	ring, err := v2secrets.RingFromEnv(os.LookupEnv)
	if err != nil {
		return nil
	}
	sealer, err := dbrepos.NewCurrentSecretVaultRepository(pool, ring,
		dbrepos.WithProjectVaultCreator(v2secrets.NewHandler(pool)))
	if err != nil || sealer == nil {
		return nil
	}
	return sealer
}

// conversationNamer adapts the shared predict completer to the
// conversations package's NameCompleter (POST /conversation_name). A nil
// completer answers nil: the route then answers 503.
func conversationNamer(completer v2predict.Completer) v2convs.NameCompleter {
	if completer == nil {
		return nil
	}
	return conversationNameCompleter{completer: completer}
}

// conversationNameCompleter names a conversation through the shared predict
// completer: the project's default model, the caller's identity and budget.
type conversationNameCompleter struct {
	completer v2predict.Completer
}

func (c conversationNameCompleter) Complete(ctx context.Context, request v2convs.NameRequest) (string, error) {
	// A title is a few words: a low temperature keeps it plain, and the
	// output cap bounds what one naming call can cost.
	temperature := 0.2
	maxTokens := 40
	return c.completer.Complete(ctx, v2predict.CompletionRequest{
		ProjectID: request.ProjectID,
		UserID:    request.UserID,
		Messages: []v2predict.Message{
			{Role: "system", Content: request.System},
			{Role: "user", Content: request.User},
		},
		Temperature: &temperature,
		MaxTokens:   &maxTokens,
	})
}

// publishAIValidator adapts the predict gateway hop onto the four fields the
// publish validation's AI step needs (internal/api/v2/eliteacore/
// publish_ai_validation.go).
//
// It exists so eliteacore depends on its own small interface rather than on
// v2predict's request struct — and so the step's tests take a four-line fake
// instead of a gateway. A nil completer answers nil, which leaves the option
// unapplied rather than installing a client that panics on first use.
func publishAIValidator(completer v2predict.Completer) v2core.PublishModelClient {
	if completer == nil {
		return nil
	}
	return publishAICompleter{completer: completer}
}

type publishAICompleter struct {
	completer v2predict.Completer
}

func (p publishAICompleter) Complete(
	ctx context.Context, request v2core.PublishModelRequest,
) (string, error) {
	// Temperature 0: this is a review, and a review that answers differently
	// on two identical versions is not one. MaxTokens bounds what one advisory
	// pass can cost — the answer is a short JSON object by construction.
	temperature := 0.0
	maxTokens := 800
	return p.completer.Complete(ctx, v2predict.CompletionRequest{
		ProjectID: request.ProjectID,
		UserID:    request.UserID,
		Model:     request.Model,
		Messages: []v2predict.Message{
			{Role: "system", Content: request.System},
			{Role: "user", Content: request.User},
		},
		Temperature: &temperature,
		MaxTokens:   &maxTokens,
	})
}

// discoveryAttachmentPolicy carries the conversations package's attachment
// limits into the discovery document's shape. The two packages do not import
// each other; this composition root imports both.
func discoveryAttachmentPolicy(limits v2convs.AttachmentLimits) v2discovery.AttachmentPolicy {
	return v2discovery.AttachmentPolicy{
		MaxFiles:             limits.MaxFiles,
		MaxTotalBytes:        limits.MaxTotalBytes,
		MaxFileBytes:         limits.MaxFileBytes,
		MaxImageBytes:        limits.MaxImageBytes,
		ChunkBytes:           limits.ChunkBytes,
		AcceptedExtensions:   limits.AcceptedExtensions,
		MaxExtractBytes:      limits.MaxExtractBytes,
		InlineImageMaxBytes:  limits.InlineImageMaxBytes,
		InlineImageFormats:   limits.InlineImageFormats,
		InlineImageDownscale: limits.InlineImageDownscale,
	}
}

// newProjectCloudExecutorHandler serves a project's Send to cloud switch over
// the cloud executor settings repository. Without a database every call
// answers 503.
func newProjectCloudExecutorHandler(pool *pgxpool.Pool) *v2projectcloudexecutor.Handler {
	if pool == nil {
		return v2projectcloudexecutor.NewHandler(nil)
	}
	repo, err := dbrepos.NewCloudExecutorSettingsRepository(pool)
	if err != nil {
		return v2projectcloudexecutor.NewHandler(nil)
	}
	service, err := handoffapp.NewProjectSwitchService(repo, repo)
	if err != nil {
		return v2projectcloudexecutor.NewHandler(nil)
	}
	return v2projectcloudexecutor.NewHandler(service)
}

// newChatDiscoveryGate is the router's Auto-discovery gate over the pool: the
// installation setting, the project's switch and the "anything to find" probe.
// Nil when the pool or the repository is missing.
func newChatDiscoveryGate(pool *pgxpool.Pool, suspensions dbrepos.SuspensionChecker, toolkits *chatdiscoveryapp.ToolkitRules) *chatdiscoveryapp.Gate {
	if pool == nil {
		return nil
	}
	repo, err := dbrepos.NewChatDiscoverySwitchRepository(pool)
	if err != nil {
		return nil
	}
	repo.WithSuspensionGate(suspensions).WithToolkitRules(toolkits)
	return chatdiscoveryapp.NewGate(platformconfig.NewCachedSection(
		func(ctx context.Context) (platformconfig.ChatDiscoverySettings, error) {
			return platformconfig.LoadChatDiscoverySettings(ctx, pool)
		}, platformconfig.ChatDiscoverySettingsTTL)).WithProjects(repo).WithFindable(repo)
}

// newProjectChatDiscoveryHandler serves a project's Auto-discovery switch.
// Without a database every call answers 503.
func newProjectChatDiscoveryHandler(gate *chatdiscoveryapp.Gate) *v2projectchatdiscovery.Handler {
	if gate == nil {
		return v2projectchatdiscovery.NewHandler(nil)
	}
	return v2projectchatdiscovery.NewHandler(gate)
}

// newSecurityContentHandler serves a project's excerpt switch over the
// shared database; without one every call answers 503.
func newSecurityContentHandler(pool *pgxpool.Pool) *v2securitycontent.Handler {
	if pool == nil {
		return v2securitycontent.NewHandler(nil)
	}
	return v2securitycontent.NewHandler(v2securitycontent.PostgresStore{Pool: pool})
}

// securitySignalHandler is the security signal read API over the configured
// store, or over the ledger in cfg.Pool.
//
// A detail carries an evidence reference for a caller who holds
// runs.evidence.read on its surface (ADR-0058 E5.4b): centralRead and
// projectRead answer that, in the administration mode and in the path
// project. The signal key set that verifies the references also signs
// them (keys.Set), so the signer is EvidenceReferenceKeys; without one, or
// without the ledger's database, no detail carries a reference.
func securitySignalHandler(cfg RouterConfig, centralRead v2security.HoldsCentral, projectRead v2security.HoldsInProject) *v2security.Handler {
	var handler *v2security.Handler
	if cfg.SecuritySignalStore != nil {
		handler = v2security.NewHandler(cfg.SecuritySignalStore)
	} else {
		handler = v2security.NewHandler(v2security.NewPostgresStore(cfg.Pool))
	}
	refs := v2security.EvidenceReferences{CentralRead: centralRead, ProjectRead: projectRead}
	refs.Signer = evidenceReferenceSigner(cfg.EvidenceReferenceKeys)
	if cfg.Pool != nil {
		refs.Steps = securitysignal.PostgresStepStatus{DB: cfg.Pool}
	}
	return handler.WithEvidenceReferences(refs)
}

// evidenceReferenceSigner is the signer of the signal detail's evidence
// reference: the key source itself when it signs. A source that verifies
// but cannot sign leaves every detail without a reference, so it is logged
// once here, at composition, instead of each drawer silently lacking its
// link.
func evidenceReferenceSigner(keys securitysignal.ReferenceKeySource) securitysignal.ReferenceSigner {
	if keys == nil {
		return nil
	}
	signer, ok := keys.(securitysignal.ReferenceSigner)
	if !ok {
		slog.Warn("security signal detail: the evidence reference key source cannot sign; no detail carries an evidence reference",
			"key_source", reflect.TypeOf(keys).String())
		return nil
	}
	return signer
}

// securitySignalReidentify is the re-identification route's handler over
// cfg.Pool; without a pool it answers 503.
func securitySignalReidentify(cfg RouterConfig) *v2security.ReidentifyHandler {
	store, err := v2security.NewReidentifyPostgresStore(cfg.Pool, nil)
	if err != nil {
		slog.Error("security signal re-identification: no audit appender; the route answers 503", "err", err)
	}
	return v2security.NewReidentifyHandler(store)
}

// securitySignalStream composes the security signal live feed route
// (ADR-0058 E5.12): central viewers by security.signals.view in the
// administration mode, project-only viewers by
// security.signals.project.view, held in some project to open the stream
// and in a frame's project to receive it.
func securitySignalStream(cfg RouterConfig, central RouterPermissionResolver, project platformauth.PermissionResolver) *v2security.Stream {
	return v2security.NewStream(v2security.StreamConfig{
		Source: cfg.SecuritySignalFeed,
		Health: cfg.SecuritySignalFeedHealth,
		Central: func(r *http.Request) (bool, error) {
			return apimw.HoldsCentralPermission(r.Context(), central, v2security.PermissionView)
		},
		Member: apimw.HoldsMembershipPermission(central, platformauth.PermissionModeDefault, v2security.PermissionProjectView),
		InProject: v2security.HoldsInProject(apimw.HoldsPermissionIn(project,
			platformauth.PermissionModeDefault, v2security.PermissionProjectView)),
	})
}

// securitySignalReviewStore is the triage store: the configured signal
// store when it is one, else the ledger in cfg.Pool.
func securitySignalReviewStore(cfg RouterConfig) v2security.ReviewStore {
	if store, ok := cfg.SecuritySignalStore.(v2security.ReviewStore); ok && store != nil {
		return store
	}
	return v2security.NewPostgresStore(cfg.Pool)
}

// securitySignalRoutes is the notification routes' service, or nil (503)
// without a pool.
func securitySignalRoutes(cfg RouterConfig) v2security.RouteService {
	if cfg.Pool == nil {
		return nil
	}
	return notify.NewRouteManager(cfg.Pool)
}

// securitySignalResponses is the responses' store, or nil (503) without an
// engine or a pool.
func securitySignalResponses(cfg RouterConfig) v2security.ResponseStore {
	if cfg.SecuritySignalResponses == nil || cfg.Pool == nil {
		return nil
	}
	return &v2security.ResponseService{Pool: cfg.Pool, Engine: cfg.SecuritySignalResponses}
}

// safetyPermission is the kill switch's grant (shared 0194).
const safetyPermission = safetyapp.Permission

// newWorkerEgressHostsHandler reads the stored egress summaries; no pool
// answers 503 rather than mounting a typed-nil store.
func newWorkerEgressHostsHandler(pool *pgxpool.Pool) *v2workeregress.Handler {
	if pool == nil {
		return v2workeregress.NewHandler(nil)
	}
	return v2workeregress.NewHandler(dbrepos.NewEgressRunSummaries(pool))
}

// composedStore returns a store a Compose* constructor built, logging the
// compose error instead of discarding it (#1862). A store that fails to build
// (its audit appender, say) leaves its routes answering 503, and the log line
// says why. A failed compose returns the zero value, so the handler's
// nil-store guard applies.
func composedStore[T any](logger *slog.Logger, what string, store T, err error) T {
	if err != nil {
		logger.Error("compose store; its routes answer 503", "store", what, "err", err)
		var zero T
		return zero
	}
	return store
}

// RouterPermissionResolver is what the router's one shared resolver answers:
// a permission set in one project or mode, and the union over the caller's
// memberships. legacyrbac.PostgresResolver is the production implementation.
type RouterPermissionResolver interface {
	platformauth.PermissionResolver
	platformauth.MembershipPermissionResolver
}

// newEvidenceReferenceHandler composes the evidence reference resolve
// routes (ADR-0058 E7.1b). The central route's signal view is
// security.signals.view in the administration mode, or, for a signal of a
// project, security.signals.project.view in that project.
func newEvidenceReferenceHandler(cfg RouterConfig, steps *dbrepos.RunSteps, content runevidence.ContentStore,
	central, project platformauth.PermissionResolver,
) *v2runevidence.ReferenceHandler {
	var store v2runevidence.ReferenceStore
	if steps != nil && cfg.Pool != nil {
		store = v2runevidence.ReferenceStores{Steps: steps, Ledger: cfg.Pool}
	}
	return v2runevidence.NewReferenceHandler(v2runevidence.ReferenceConfig{
		Store: store, Content: content, Keys: cfg.EvidenceReferenceKeys, View: v2runevidence.SignalView(central, project), Signals: cfg.EvidenceReadSignals,
	})
}

// zipExportNeeds applies extra to an export request for `format=zip` only.
// The zip streams the conversation's files, so it needs what the attachment
// download needs on top of the message read the transcript formats need.
func zipExportNeeds(extra func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		gated := extra(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "zip") {
				gated.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// reasonCallerCheck answers whether the caller may hold the permission of any
// entry a marked request may be, so the reason check (middleware/reason.go)
// leaves a caller who may not do the action at all to the route gates, which
// refuse it with 403 rather than ask it for a reason. When the resolution
// cannot be read it answers true, and the reason is asked for. It is its own
// function so the router function does not resolve the administration mode.
func reasonCallerCheck(resolver RouterPermissionResolver) func(*http.Request, []adminaccess.Action) bool {
	return func(r *http.Request, entries []adminaccess.Action) bool {
		principal, ok := platformauth.UserFromContext(r.Context())
		if !ok || resolver == nil {
			return true
		}
		resolution, err := resolver.ResolvePermissions(r.Context(), principal, platformauth.PermissionModeAdministration, "")
		if err != nil {
			return true
		}
		return adminaccess.HoldsEntryPermission(resolution.Permissions, entries)
	}
}

// candidatePublisher hands a published candidate to the handler that owns the
// tenant schema. The lifecycle store names the project by its number.
type candidatePublisher struct{ *v2core.Handler }

func (c candidatePublisher) AnnouncePublished(ctx context.Context, projectID objectids.ProjectID, published agentlifecycle.PublishedCandidate) {
	c.Handler.AnnouncePublished(ctx, projectID, published)
}
