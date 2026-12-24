#!/usr/bin/env node
// No new numeric ids of projects, chats, agents, agent versions, toolkits,
// skills, skill versions and agent teams (issue #4462). These objects move to
// GUIDs (epic #4459); a number added now is one more place to convert.
//
// It reports a pull request that adds:
//
//   column  an integer `*_id` / `*_ids` column in a migration that is not in
//           services/elitea-main/migrations/id_columns.json;
//   go, rust, ts, proto, openapi
//           an integer-typed id of one of these objects;
//   tsparse in the TypeScript clients and libs/ts: Number(), parseInt() or parseFloat() on such an id,
//           arithmetic on it (`+ 1`, `++`) or an order check against a number (`> 0`). A GUID is text:
//           it becomes NaN, and `> 0` is false for it. Read an id with parseObjectId or idOrNone from
//           libs/ts/client-core/src/ids and compare two ids with sameId;
//   schema  a tenant schema name (`p_<id>`) built or parsed outside
//           libs/go/tenantschema.
//
// `column`, `schema`, `go`, `rust`, `ts` and `tsparse` fail the pull request. The
// other kinds only warn until the typed ids are on main: see BLOCKING.
//
// The objects of epic #4672 (users, tokens, messages, runs, releases, ...: NEW_OBJECT) are
// known by name too, and a use of one of their names only warns, in every kind but `column`
// (a column is checked against the list by the same rule as before). The story of each kind
// moves its words from NEW_OBJECT to OBJECT when its typed id is on main.
//
// CLOSED lists the Go packages whose ids are typed (libs/go/objectids). The
// baseline of a closed package is empty: any integer id in it fails, whether the
// pull request touched that line or not, so the package cannot be reopened by
// accident. A package joins the list in the pull request that finishes it.
//
// THE BASELINE IS THE BASE COMMIT. The check counts the uses in the files that
// the pull request changes, at the base and at the head, and adds them up per
// kind and area (services/elitea-main, libs/go, apps/elitea-web, ...). It reports
// a sum that grows. No file with counts exists, so nothing goes stale, nothing
// conflicts when two pull requests remove uses, and a moved line, a renamed
// file or a split file changes no sum. After a merge the new, lower number is
// the baseline.
//
// Only what the pull request adds is reported. A use that is already on the
// base branch never fails another pull request.
//
// MIGRATIONS test (services/elitea-main/migrations, TestIDColumnList...) reads
// a freshly migrated database and holds the list complete, also for a column
// that dynamic SQL adds and this script cannot see.
//
// Not covered: test code and generated code, Swift, Kotlin and plain
// JavaScript, an id in an untyped variable, a column whose name does not end
// in `_id` or `_ids`, and an integer schema behind an OpenAPI `$ref`.
//
//   node scripts/ci/check-numeric-ids.mjs                   HEAD against its first parent
//   node scripts/ci/check-numeric-ids.mjs --base <commit>   HEAD against the merge base
//   node scripts/ci/check-numeric-ids.mjs --report [path]   the uses at HEAD,
//                                                           per kind and area
//   node scripts/ci/check-numeric-ids.mjs --list [path]     the same, one line per use

import { execFileSync } from 'node:child_process';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const LIST_PATH = 'services/elitea-main/migrations/id_columns.json';
const MIGRATIONS = 'services/elitea-main/migrations/';
const FIRST_MIGRATION = 'services/elitea-main/internal/infra/db/migrations/';
const OPENAPI = 'services/elitea-main/api/openapi/v2.yaml';
// guidswitch is the command that renames the schemas, so it reads both forms of the name.
const SCHEMA_HOMES = [
  'libs/go/tenantschema/',
  'services/elitea-main/internal/infra/db/tenantschema/',
  'services/elitea-main/internal/guidswitch/',
  // The command of the upgrade reads the schemas of the database it converts, which still has the old names.
  'services/elitea-main/cmd/elitea-migrate/',
];
const DOCS = 'docs/contributing/ci.md, "Numeric ids only shrink"';

// Which kinds fail a pull request; the others print a warning and exit 0. The
// story that brings the typed ids of a kind to main sets its line to true.
export const BLOCKING = {
  column: true,
  schema: true,
  go: true, // #4464, #4465, #4466: the closed packages are typed, and the others only shrink
  rust: true, // #4468
  ts: true, // #4469: the web, mobile, Pi, CLI and libs/ts hold no numeric id type
  tsparse: true, // #4469
  proto: false, // #4467
  openapi: false, // #4464
};

// The TypeScript clients and the shared libraries that the `tsparse` kind reads. The desktop host has
// no TypeScript client of its own (the web app is its UI) and its Rust ids belong to #4468.
export const TS_CLIENTS = ['apps/elitea-web/', 'apps/elitea-mobile/', 'apps/elitea-cli/', 'extensions/pi-elitea/', 'libs/ts/'];

// The Go packages whose ids are all typed (issues #4464, #4465, #4466, #4467).
// One directory per entry, without its subdirectories. The pull request that
// converts a package adds it here; nothing leaves the list except by deleting or
// renaming the package. Every Go package of the repository is either here or
// holds plain ids that the base-commit rule only lets shrink (BLOCKING.go). What
// is not here: nothing. No package under services/elitea-main (the cmd and
// internal directories) holds a plain id outside EXCEPTIONS. Some fields hold the id of an object by
// the kind beside it (a version of an agent, a pipeline or a skill; an audit row;
// the caller of a delegation edge): they are in EXCEPTIONS with their reason. The
// configuration family (configurations, indexregistry, indexing) and the
// packages that implement or call its ports (infra/db/repos, infra/storage,
// api/v2/deepwiki, api/adminsurface) are closed: the id of a configuration is
// not one of the objects that move to GUIDs (ADR-0068, "Configurations and
// credentials stay"), so it stays an int32, and its name is not an object name
// of this check.
export const CLOSED = [
  'services/elitea-main/internal/application/agentexecution',
  'services/elitea-main/internal/application/toolkitcalltool',
  'services/elitea-main/internal/domain/delegationgrant',
  'services/elitea-main/internal/domain/executionchildscope',
  'services/elitea-main/internal/marketplace',
  'services/elitea-main/internal/providerhost/chathistory',
  'services/elitea-main/internal/providerhost/material',
  'services/elitea-main/internal/runtimecomposition',
  'services/elitea-main/internal/auditexport',
  'services/elitea-main/internal/audit',
  'services/elitea-main/internal/adminaccess',
  'services/elitea-main/internal/mcpoauth',
  'services/elitea-main/cmd/elitea-migrate',
  'services/elitea-main/internal/application/configurations',
  'services/elitea-main/internal/application/indexregistry',
  'services/elitea-main/internal/application/indexing',
  'services/elitea-main/internal/infra/db/repos',
  'services/elitea-main/internal/infra/storage',
  'services/elitea-main/internal/api/v2/deepwiki',
  'services/elitea-main/internal/api/adminsurface',
  'services/elitea-main/internal/transport/credentialgrpc',
  'services/elitea-main/internal/transport/internaltoolgrpc',
  'services/elitea-main/internal/api/v2/mcp',
  'services/elitea-main/internal/api/v2/configurations',
  'services/elitea-main/internal/api/v2/conversations',
  'services/elitea-main/internal/transport/artifactgrpc',
  'services/elitea-main/internal/api/v2/artifacts',
  'services/elitea-main/internal/api/v2/credentialgovernance',
  'services/elitea-main/internal/api/v2/credentialprobe',
  'services/elitea-main/internal/api/v2/entitlements',
  'services/elitea-main/internal/api/v2/indexing',
  'services/elitea-main/internal/api/v2/mandateattachments',
  'services/elitea-main/internal/api/v2/messagetraces',
  'services/elitea-main/internal/api/v2/microsoftlogin',
  'services/elitea-main/internal/api/v2/notifications',
  'services/elitea-main/internal/api/v2/pipelinetriggers',
  'services/elitea-main/internal/api/v2/predict',
  'services/elitea-main/internal/api/v2/projectcloudexecutor',
  'services/elitea-main/internal/api/v2/runcaps',
  'services/elitea-main/internal/api/v2/safety',
  'services/elitea-main/internal/api/v2/toolkitrun',
  'services/elitea-main/internal/api/v2/workeregress',
  'services/elitea-main/internal/api/adminui',
  'services/elitea-main/internal/api/browserauth',
  'services/elitea-main/internal/api/clientcontract',
  'services/elitea-main/internal/api/codingconsent',
  'services/elitea-main/internal/api/gateway',
  'services/elitea-main/internal/api/health',
  'services/elitea-main/internal/api/httpcache',
  'services/elitea-main/internal/api/localprobe',
  'services/elitea-main/internal/api/middleware',
  'services/elitea-main/internal/api/nativeauth',
  'services/elitea-main/internal/api/oapiserver',
  'services/elitea-main/internal/api/scim',
  'services/elitea-main/internal/api/v2/admin',
  'services/elitea-main/internal/api/v2/adminaccess',
  'services/elitea-main/internal/api/v2/adminmcp',
  'services/elitea-main/internal/api/v2/adminplans',
  'services/elitea-main/internal/api/v2/agentexecution',
  'services/elitea-main/internal/api/v2/agentheartbeat',
  'services/elitea-main/internal/api/v2/agentidentity',
  'services/elitea-main/internal/api/v2/agentlifecycle',
  'services/elitea-main/internal/api/v2/agentmediaapi',
  'services/elitea-main/internal/api/v2/agentmemory',
  'services/elitea-main/internal/api/v2/agentmonitoring',
  'services/elitea-main/internal/api/v2/agentproposals',
  'services/elitea-main/internal/api/v2/agentreleases',
  'services/elitea-main/internal/api/v2/agentteams',
  'services/elitea-main/internal/api/v2/agentworkforce',
  'services/elitea-main/internal/api/v2/analytics',
  'services/elitea-main/internal/api/v2/applications',
  'services/elitea-main/internal/api/v2/applicationskills',
  'services/elitea-main/internal/api/v2/auditchain',
  'services/elitea-main/internal/api/v2/auth',
  'services/elitea-main/internal/api/v2/branding',
  'services/elitea-main/internal/api/v2/browsersessions',
  'services/elitea-main/internal/api/v2/budgets',
  'services/elitea-main/internal/api/v2/canvaspresence',
  'services/elitea-main/internal/api/v2/codingmeta',
  'services/elitea-main/internal/api/v2/connectorrequests',
  'services/elitea-main/internal/api/v2/contextmgr',
  'services/elitea-main/internal/api/v2/contextviews',
  'services/elitea-main/internal/api/v2/conversationskills',
  'services/elitea-main/internal/api/v2/credentialconsent',
  'services/elitea-main/internal/api/v2/credentialgrants',
  'services/elitea-main/internal/api/v2/credentialreferences',
  'services/elitea-main/internal/api/v2/credentialreview',
  'services/elitea-main/internal/api/v2/dbactions',
  'services/elitea-main/internal/api/v2/delegationgrants',
  'services/elitea-main/internal/api/v2/desktopops',
  'services/elitea-main/internal/api/v2/desktopwire',
  'services/elitea-main/internal/api/v2/discovery',
  'services/elitea-main/internal/api/v2/drafts',
  'services/elitea-main/internal/api/v2/eliteacore',
  'services/elitea-main/internal/api/v2/entityfolders',
  'services/elitea-main/internal/api/v2/evaluation',
  'services/elitea-main/internal/api/v2/evaluation/runtimeplane',
  'services/elitea-main/internal/api/v2/events',
  'services/elitea-main/internal/api/v2/executions',
  'services/elitea-main/internal/api/v2/folders',
  'services/elitea-main/internal/api/v2/httpactions',
  'services/elitea-main/internal/api/v2/indextypes',
  'services/elitea-main/internal/api/v2/inventory',
  'services/elitea-main/internal/api/v2/localturns',
  'services/elitea-main/internal/api/v2/mcpwire',
  'services/elitea-main/internal/api/v2/memories',
  'services/elitea-main/internal/api/v2/microsoftoauthapps',
  'services/elitea-main/internal/api/v2/moderation',
  'services/elitea-main/internal/api/v2/openapidocs',
  'services/elitea-main/internal/api/v2/projectauditexport',
  'services/elitea-main/internal/api/v2/projectinfo',
  'services/elitea-main/internal/api/v2/projects',
  'services/elitea-main/internal/api/v2/promptcontextreads',
  'services/elitea-main/internal/api/v2/releasegates',
  'services/elitea-main/internal/api/v2/retention',
  'services/elitea-main/internal/api/v2/runevidence',
  'services/elitea-main/internal/api/v2/secrets',
  'services/elitea-main/internal/api/v2/security',
  'services/elitea-main/internal/api/v2/securitycontent',
  'services/elitea-main/internal/api/v2/sharedchat',
  'services/elitea-main/internal/api/v2/skillpublish',
  'services/elitea-main/internal/api/v2/skills',
  'services/elitea-main/internal/api/v2/skilltrust',
  'services/elitea-main/internal/api/v2/social',
  'services/elitea-main/internal/api/v2/supportassistant',
  'services/elitea-main/internal/api/v2/tags',
  'services/elitea-main/internal/api/v2/telemetry',
  'services/elitea-main/internal/api/v2/toolkits',
  'services/elitea-main/internal/api/v2/toolkittypes',
  'services/elitea-main/internal/api/v2/tracing',
  'services/elitea-main/internal/api/v2/unattendedwire',
  'services/elitea-main/internal/api/v2/workspacehandoff',
  'services/elitea-main/internal/api/webedge',
  'services/elitea-main/internal/api/webhook',
  'services/elitea-main/internal/transport/commandbus',
  'services/elitea-main/internal/transport/grpcauth',
  'services/elitea-main/internal/transport/modelgrpc',
  'services/elitea-main/internal/transport/platformcall',
  'services/elitea-main/internal/transport/runtimegrpc',
  'services/elitea-main/internal/transport/runtimegrpc/control',
  'services/elitea-main/internal/transport/runtimegrpc/egressaudit',
  'services/elitea-main/internal/transport/runtimegrpc/nodeevent',
  'services/elitea-main/internal/transport/runtimegrpc/output',
  'services/elitea-main/internal/transport/runtimegrpc/securitysignal',
  'services/elitea-main/internal/transport/runtimegrpc/workspace',
  'services/elitea-main/internal/transport/workloadauth',
  'services/elitea-main/cmd/elitea-main',
  'services/elitea-main/cmd/handoff-live-cloudturn',
  'services/elitea-main/internal/accesssignal',
  'services/elitea-main/internal/agenticadmin/plans',
  'services/elitea-main/internal/agenticadmin/steprunner',
  'services/elitea-main/internal/agentidentity',
  'services/elitea-main/internal/agentidentity/eliteanative',
  'services/elitea-main/internal/agentidentity/reconcile',
  'services/elitea-main/internal/agentmonitoring',
  'services/elitea-main/internal/api',
  'services/elitea-main/internal/application/agentmemoryvector',
  'services/elitea-main/internal/application/artifactbootstrap',
  'services/elitea-main/internal/application/breaker',
  'services/elitea-main/internal/application/browserruntime',
  'services/elitea-main/internal/application/cleanupjournal',
  'services/elitea-main/internal/application/codeplatform',
  'services/elitea-main/internal/application/conditionwait',
  'services/elitea-main/internal/application/connectorapproval',
  'services/elitea-main/internal/application/conversationactivity',
  'services/elitea-main/internal/application/conversationretention',
  'services/elitea-main/internal/application/dbaction',
  'services/elitea-main/internal/application/delegationdrift',
  'services/elitea-main/internal/application/delegationedge',
  'services/elitea-main/internal/application/delegationgrants',
  'services/elitea-main/internal/application/delegationnotice',
  'services/elitea-main/internal/application/egressaudit',
  'services/elitea-main/internal/application/egresstoken',
  'services/elitea-main/internal/application/handoffcontinue',
  'services/elitea-main/internal/application/heartbeat',
  'services/elitea-main/internal/application/httpaction',
  'services/elitea-main/internal/application/identity',
  'services/elitea-main/internal/application/indexmeta',
  'services/elitea-main/internal/application/indexschedule',
  'services/elitea-main/internal/application/inventoryrefresh',
  'services/elitea-main/internal/application/localturn',
  'services/elitea-main/internal/application/mailer',
  'services/elitea-main/internal/application/noderecovery',
  'services/elitea-main/internal/application/notifications',
  'services/elitea-main/internal/application/personalproject',
  'services/elitea-main/internal/application/pipelineruns',
  'services/elitea-main/internal/application/projectprovisioning',
  'services/elitea-main/internal/application/runbrief',
  'services/elitea-main/internal/application/runevidence',
  'services/elitea-main/internal/application/runfinished',
  'services/elitea-main/internal/application/runmandate',
  'services/elitea-main/internal/application/runmandate/runmandatetest',
  'services/elitea-main/internal/application/safety',
  'services/elitea-main/internal/application/social',
  'services/elitea-main/internal/application/toolkitcatalogue',
  'services/elitea-main/internal/application/toolkitcleanup',
  'services/elitea-main/internal/application/toolkitdiscovery',
  'services/elitea-main/internal/application/toolkitexecution',
  'services/elitea-main/internal/application/unattended',
  'services/elitea-main/internal/application/unattendedchain',
  'services/elitea-main/internal/application/webpush',
  'services/elitea-main/internal/application/workerapprovalpolicy',
  'services/elitea-main/internal/application/workercontentcontrols',
  'services/elitea-main/internal/application/workerdelegation',
  'services/elitea-main/internal/application/workeregress',
  'services/elitea-main/internal/application/workerruncaps',
  'services/elitea-main/internal/application/workspacechanges',
  'services/elitea-main/internal/application/workspaceexecutor',
  'services/elitea-main/internal/application/workspacehandoff',
  'services/elitea-main/internal/application/workspaceruntime',
  'services/elitea-main/internal/application/workspacestore',
  'services/elitea-main/internal/auth',
  'services/elitea-main/internal/auth/runtoken',
  'services/elitea-main/internal/authcomposition',
  'services/elitea-main/internal/authzcompose',
  'services/elitea-main/internal/credentialadapters',
  'services/elitea-main/internal/credentialbroker',
  'services/elitea-main/internal/credentialbroker/cache',
  'services/elitea-main/internal/credentialchange',
  'services/elitea-main/internal/credentialgovernance/scale',
  'services/elitea-main/internal/credentialuse',
  'services/elitea-main/internal/domain/agentidentity',
  'services/elitea-main/internal/domain/agentlifecycle',
  'services/elitea-main/internal/domain/agentmemory',
  'services/elitea-main/internal/domain/agentrelease',
  'services/elitea-main/internal/domain/agentteams',
  'services/elitea-main/internal/domain/agentworkforce',
  'services/elitea-main/internal/domain/analytics',
  'services/elitea-main/internal/domain/applicationcomposition',
  'services/elitea-main/internal/domain/applications',
  'services/elitea-main/internal/domain/browsersession',
  'services/elitea-main/internal/domain/codeplatform',
  'services/elitea-main/internal/domain/codesandbox',
  'services/elitea-main/internal/domain/contextsettings',
  'services/elitea-main/internal/domain/credentialgrant',
  'services/elitea-main/internal/domain/entitlements',
  'services/elitea-main/internal/domain/execution',
  'services/elitea-main/internal/domain/executioninterrupt',
  'services/elitea-main/internal/domain/mandate',
  'services/elitea-main/internal/domain/providerchat',
  'services/elitea-main/internal/domain/retention',
  'services/elitea-main/internal/domain/runtime',
  'services/elitea-main/internal/domain/runtime/securitycontext',
  'services/elitea-main/internal/domain/skilltrust',
  'services/elitea-main/internal/egresssignal',
  'services/elitea-main/internal/gatewaygrant',
  'services/elitea-main/internal/governedmcp',
  'services/elitea-main/internal/guids',
  'services/elitea-main/internal/infra/agentmemoryembed',
  'services/elitea-main/internal/infra/authsvc',
  'services/elitea-main/internal/infra/centrysecrets',
  'services/elitea-main/internal/infra/db',
  'services/elitea-main/internal/infra/db/migrate',
  'services/elitea-main/internal/infra/egress',
  'services/elitea-main/internal/infra/githubci',
  'services/elitea-main/internal/infra/identity/entra/agentid',
  'services/elitea-main/internal/infra/identity/entra/delegationstore',
  'services/elitea-main/internal/infra/identityrepo',
  'services/elitea-main/internal/infra/legacypgvector',
  'services/elitea-main/internal/infra/legacyrbac',
  'services/elitea-main/internal/infra/storage/guidnames',
  'services/elitea-main/internal/infra/vectorguids',
  'services/elitea-main/internal/infra/vectorclient',
  'services/elitea-main/internal/llmproxy',
  'services/elitea-main/internal/mcpregistry',
  'services/elitea-main/internal/microsoftapps',
  'services/elitea-main/internal/microsoftlogin',
  'services/elitea-main/internal/nativeauth',
  'services/elitea-main/internal/platformconfig',
  'services/elitea-main/internal/providerhost/admission',
  'services/elitea-main/internal/providerhost/platformops',
  'services/elitea-main/internal/providerhost/registrar',
  'services/elitea-main/internal/providerhub',
  'services/elitea-main/internal/provideroauth',
  'services/elitea-main/internal/releasegate',
  'services/elitea-main/internal/remoteagent',
  'services/elitea-main/internal/scheduledeval',
  'services/elitea-main/internal/scimdirectory',
  'services/elitea-main/internal/secretstore',
  'services/elitea-main/internal/secretstore/pgvault',
  'services/elitea-main/internal/securityaudit',
  'services/elitea-main/internal/securityaudit/accessevent',
  'services/elitea-main/internal/securitysignal',
  'services/elitea-main/internal/securitysignal/notify',
  'services/elitea-main/internal/securitysignal/reportsink',
  'services/elitea-main/internal/securitysignal/response',
  'services/elitea-main/internal/securitysignal/rules',
  'services/elitea-main/internal/securitysignal/signalconfig',
  'services/elitea-main/internal/securitysignal/signaltest',
  'services/elitea-main/internal/transport/runtimegrpc/vectorintrospection',
  'conformance/nativeclient/client',
  'libs/go/egresslib/runtoken',
  'libs/go/natsconn',
  'libs/go/securitysignalclient',
  'services/elitea-egress-proxy/internal/proxy',
  'services/elitea-scheduler/internal/budgetwriteback',
  'services/elitea-subapp-host/internal/spi',
  'services/elitea-subapp-host/internal/apps/deepwiki/run',
  'services/elitea-subapp-host/internal/apps/inventory/run',
  'services/elitea-llm-gateway/cmd/elitea-llm-gateway',
  'services/elitea-llm-gateway/internal/account',
  'services/elitea-llm-gateway/internal/config',
  'services/elitea-llm-gateway/internal/failmode',
  'services/elitea-llm-gateway/internal/governance',
  'services/elitea-llm-gateway/internal/llmproxy',
  'services/elitea-llm-gateway/internal/policy',
  'services/elitea-llm-gateway/internal/preflight',
  'services/elitea-llm-gateway/internal/signalpub',
  'libs/go/authlib',
  'libs/go/egresslib',
  'libs/go/egresslib/addrcheck',
  'libs/go/egresslib/cmd/egress-test-token',
  'libs/go/egresslib/refusalsignal',
  'libs/go/eventslib',
  'libs/go/faults',
  'libs/go/faults/cmd/faultsgen',
  'libs/go/faults/grpcrecover',
  'libs/go/faults/httperr',
  'libs/go/faults/logx',
  'libs/go/guardrailoutcome',
  'libs/go/observability',
  'libs/go/observability/grpctrace',
  'libs/go/observability/pgxstats',
  'libs/go/observability/servermetrics',
  'libs/go/routines',
  'libs/go/rpclib',
  'libs/go/secretstrength',
  'libs/go/tenantschema',
  'libs/go/vaultkey',
  'services/elitea-egress-proxy/cmd/elitea-egress-proxy',
  'services/elitea-egress-proxy/internal/audit',
  'services/elitea-egress-proxy/internal/config',
  'services/elitea-llm-gateway/internal/api',
  'services/elitea-llm-gateway/internal/bifrostlog',
  'services/elitea-llm-gateway/internal/cost',
  'services/elitea-llm-gateway/internal/credentialgrant',
  'services/elitea-llm-gateway/internal/gatewaycodes',
  'services/elitea-llm-gateway/internal/grpcapi',
  'services/elitea-llm-gateway/internal/guardrail',
  'services/elitea-llm-gateway/internal/hopmarker',
  'services/elitea-llm-gateway/internal/infra/nats',
  'services/elitea-llm-gateway/internal/metrics',
  'services/elitea-llm-gateway/internal/overhead',
  'services/elitea-llm-gateway/internal/pgtest',
  'services/elitea-llm-gateway/internal/requestlog',
  'services/elitea-llm-gateway/internal/server',
  'services/elitea-llm-gateway/internal/signalkeys',
  'services/elitea-llm-gateway/internal/workloadidentity',
  'services/elitea-llm-gateway/pkg/ssewriter',
  'services/elitea-main/cmd/cutover-ctl',
  'services/elitea-main/cmd/elitea-admission-ctl',
  'services/elitea-main/cmd/elitea-auth-material',
  'services/elitea-main/cmd/elitea-auth-validate',
  'services/elitea-main/cmd/elitea-grpc-health',
  'services/elitea-main/cmd/elitea-keda-cleanup',
  'services/elitea-main/cmd/elitea-key-bootstrap',
  'services/elitea-main/cmd/elitea-runtime-material',
  'services/elitea-main/cmd/index-v2-preflight',
  'services/elitea-main/internal/accesssignal/accesssignaltest',
  'services/elitea-main/internal/adminaccess/formsignin',
  'services/elitea-main/internal/adminaccess/rolegrants',
  'services/elitea-main/internal/agenticadmin',
  'services/elitea-main/internal/agenticadmin/elicitation',
  'services/elitea-main/internal/agenticadmin/reads',
  'services/elitea-main/internal/agenticadmin/slots',
  'services/elitea-main/internal/agentidentity/fakeprovider',
  'services/elitea-main/internal/api/middleware/authtest',
  'services/elitea-main/internal/application/brandpackage',
  'services/elitea-main/internal/application/browserauth',
  'services/elitea-main/internal/application/changesync',
  'services/elitea-main/internal/application/clienttelemetry',
  'services/elitea-main/internal/application/edgeauth',
  'services/elitea-main/internal/application/egressaudit/storetest',
  'services/elitea-main/internal/application/entitydiscovery',
  'services/elitea-main/internal/application/execution',
  'services/elitea-main/internal/application/foldervisibility',
  'services/elitea-main/internal/application/nativepolicy',
  'services/elitea-main/internal/application/output',
  'services/elitea-main/internal/application/patexpiry',
  'services/elitea-main/internal/application/scheduling',
  'services/elitea-main/internal/application/workercodepackages',
  'services/elitea-main/internal/application/workeroutputcontract',
  'services/elitea-main/internal/application/workspacestore/workspacestoretest',
  'services/elitea-main/internal/auditexport/exporttest',
  'services/elitea-main/internal/auditexport/sinkmarker',
  'services/elitea-main/internal/auth/browserflow',
  'services/elitea-main/internal/auth/browsersession',
  'services/elitea-main/internal/auth/session',
  'services/elitea-main/internal/auth/workloadidentity',
  'services/elitea-main/internal/buildinfo',
  'services/elitea-main/internal/chainlink',
  'services/elitea-main/internal/chainlink/chainlinktest',
  'services/elitea-main/internal/clientversion',
  'services/elitea-main/internal/codingclients',
  'services/elitea-main/internal/credentialadapters/mcp',
  'services/elitea-main/internal/credentialadapters/synthetic',
  'services/elitea-main/internal/credentialbroker/epoch',
  'services/elitea-main/internal/credentialbroker/refresh',
  'services/elitea-main/internal/credentialgovernance/modechange',
  'services/elitea-main/internal/credentialgovernance/profile',
  'services/elitea-main/internal/credentialshape',
  'services/elitea-main/internal/cutover',
  'services/elitea-main/internal/db/schema',
  'services/elitea-main/internal/domain/admin',
  'services/elitea-main/internal/domain/agentidentity/governance',
  'services/elitea-main/internal/domain/agentmedia',
  'services/elitea-main/internal/domain/agentproposal',
  'services/elitea-main/internal/domain/agentsoul',
  'services/elitea-main/internal/domain/agenttype',
  'services/elitea-main/internal/domain/approvalpolicy',
  'services/elitea-main/internal/domain/citations',
  'services/elitea-main/internal/domain/configurations',
  'services/elitea-main/internal/domain/contextview',
  'services/elitea-main/internal/domain/conversations',
  'services/elitea-main/internal/domain/externalwait',
  'services/elitea-main/internal/domain/guardrails',
  'services/elitea-main/internal/domain/idlecompaction',
  'services/elitea-main/internal/domain/indexcatalog',
  'services/elitea-main/internal/domain/indexer',
  'services/elitea-main/internal/domain/internaltools',
  'services/elitea-main/internal/domain/noderecovery',
  'services/elitea-main/internal/domain/outputcontract',
  'services/elitea-main/internal/domain/ownership',
  'services/elitea-main/internal/domain/pipelinelimits',
  'services/elitea-main/internal/domain/predict',
  'services/elitea-main/internal/domain/proactivity',
  'services/elitea-main/internal/domain/projectskills',
  'services/elitea-main/internal/domain/publishcontent',
  'services/elitea-main/internal/domain/publishing',
  'services/elitea-main/internal/domain/responsepause',
  'services/elitea-main/internal/domain/runcaps',
  'services/elitea-main/internal/domain/skilllimit',
  'services/elitea-main/internal/domain/svgcheck',
  'services/elitea-main/internal/domain/toolcategory',
  'services/elitea-main/internal/domain/toolenvelope',
  'services/elitea-main/internal/domain/toolkits',
  'services/elitea-main/internal/domain/toolkittargets',
  'services/elitea-main/internal/domain/turntaking',
  'services/elitea-main/internal/emailsettings',
  'services/elitea-main/internal/events',
  'services/elitea-main/internal/identityproviders',
  'services/elitea-main/internal/infra/authattempt',
  'services/elitea-main/internal/infra/authflow',
  'services/elitea-main/internal/infra/authsession',
  'services/elitea-main/internal/infra/authstatetest',
  'services/elitea-main/internal/infra/db/chatactivity',
  'services/elitea-main/internal/infra/db/chatactivity/chatactivitytest',
  'services/elitea-main/internal/infra/db/chatauthority',
  'services/elitea-main/internal/infra/db/projectaccess',
  'services/elitea-main/internal/infra/db/provisionalgrants',
  'services/elitea-main/internal/infra/db/tenant',
  'services/elitea-main/internal/infra/db/tenantschema',
  'services/elitea-main/internal/infra/db/toolrelation',
  'services/elitea-main/internal/infra/depfailure',
  'services/elitea-main/internal/infra/extract',
  'services/elitea-main/internal/infra/failurelimit',
  'services/elitea-main/internal/infra/githubapp',
  'services/elitea-main/internal/infra/identity/entra/entraoauth',
  'services/elitea-main/internal/infra/identity/entra/entratest',
  'services/elitea-main/internal/infra/identity/entra/obo',
  'services/elitea-main/internal/infra/identity/oidc',
  'services/elitea-main/internal/infra/mailer',
  'services/elitea-main/internal/infra/mtlsclient',
  'services/elitea-main/internal/infra/natsbus',
  'services/elitea-main/internal/infra/scheduler',
  'services/elitea-main/internal/infra/storage/azure',
  'services/elitea-main/internal/infra/storage/gcs',
  'services/elitea-main/internal/infra/storage/s3',
  'services/elitea-main/internal/keys',
  'services/elitea-main/internal/llmproxy/gatewaytest',
  'services/elitea-main/internal/llmproxy/llmproxytest',
  'services/elitea-main/internal/microsoftauth',
  'services/elitea-main/internal/microsoftauth/scopes',
  'services/elitea-main/internal/providerhost/facade',
  'services/elitea-main/internal/providerhost/hop',
  'services/elitea-main/internal/providerhost/proxy',
  'services/elitea-main/internal/providerhost/proxy/providertest',
  'services/elitea-main/internal/providerhost/routes',
  'services/elitea-main/internal/providerhost/run',
  'services/elitea-main/internal/providerhost/spi',
  'services/elitea-main/internal/providerhost/tokenstream',
  'services/elitea-main/internal/publicorigin',
  'services/elitea-main/internal/publicproject',
  'services/elitea-main/internal/runtimecontracts',
  'services/elitea-main/internal/runtimesignal',
  'services/elitea-main/internal/rustonly',
  'services/elitea-main/internal/savedvalue',
  'services/elitea-main/internal/scimclient',
  'services/elitea-main/internal/sdkfixture',
  'services/elitea-main/internal/secretstore/backends',
  'services/elitea-main/internal/secretstore/vault',
  'services/elitea-main/internal/security/materialinstall',
  'services/elitea-main/internal/security/securefile',
  'services/elitea-main/internal/securitysignal/cspreport',
  'services/elitea-main/internal/securitysignal/egresssink',
  'services/elitea-main/internal/securitysignal/excerpt',
  'services/elitea-main/internal/securitysignal/excerpt/mask',
  'services/elitea-main/internal/securitysignal/keys',
  'services/elitea-main/internal/securitysignal/ocsf',
  'services/elitea-main/internal/securitysignal/ocsf/ocsftest',
  'services/elitea-main/internal/securitysignal/posture',
  'services/elitea-main/internal/testpg',
  'services/elitea-main/internal/toolkitexport',
  'services/elitea-main/internal/toolkitnaming',
  'services/elitea-main/internal/transport/grpcauth/grpcauthtest',
  'services/elitea-main/internal/vaultring',
  'services/elitea-main/internal/vaultrotation',
  'services/elitea-main/internal/vaultseal',
  'services/elitea-main/internal/vaultseal/vaultsealtest',
  'services/elitea-main/pkg/apierr',
  'services/elitea-main/pkg/arbiter',
  'services/elitea-main/pkg/entitylimits',
  'services/elitea-main/pkg/pagination',
  'services/elitea-main/pkg/ssewriter',
  'services/elitea-scheduler/cmd/elitea-scheduler',
  'services/elitea-scheduler/internal/auditretention',
  'services/elitea-scheduler/internal/authstateretention',
  'services/elitea-scheduler/internal/config',
  'services/elitea-scheduler/internal/deadletterretention',
  'services/elitea-scheduler/internal/health',
  'services/elitea-scheduler/internal/maintenance',
  'services/elitea-scheduler/internal/nativeauthretention',
  'services/elitea-scheduler/internal/pricesync',
  'services/elitea-scheduler/internal/retentionpolicy',
  'services/elitea-scheduler/internal/securityauditretention',
  'services/elitea-scheduler/internal/securitysignalretention',
  'services/elitea-scheduler/internal/syncretention',
  'services/elitea-scheduler/internal/testpg',
  'services/elitea-subapp-host/cmd/elitea-subapp-host',
  'services/elitea-subapp-host/internal/apps',
  'services/elitea-subapp-host/internal/apps/deepwiki',
  'services/elitea-subapp-host/internal/apps/echo',
  'services/elitea-subapp-host/internal/apps/inventory',
  'services/elitea-subapp-host/internal/artifacts',
  'services/elitea-subapp-host/internal/cancelbus',
  'services/elitea-subapp-host/internal/engine',
  'services/elitea-subapp-host/internal/engine/enginetest',
  'services/elitea-subapp-host/internal/spi/spitest',
  'services/elitea-subapp-host/internal/testpg',
];

// The Rust crates whose ids are typed (libs/rust/object-ids, #4468). A crate is a
// whole tree: its directory and everything below it, test modules and files named
// *_tests.rs excepted, as for Go. Same rule as CLOSED: any plain integer id in one
// of its files fails, whether the pull request touched the line or not. The crates
// that still hold plain ids (agent-runtime, worker, vector, inventory, code
// runner, deepwiki, ...) are not listed: their ids are on the wire or in the
// database and shrink by the base-commit rule. A crate joins in the pull request
// that finishes it.
export const CLOSED_RUST = [
  'libs/rust/adk-gateway',
  'libs/rust/browser-session',
  'libs/rust/browser-tools',
  'libs/rust/code-parsers',
  'libs/rust/content-source',
  'libs/rust/conversation',
  'libs/rust/desktop-control',
  'libs/rust/doc-chunk',
  'libs/rust/doc-extract',
  'libs/rust/egress-guard',
  'libs/rust/engine-core',
  'libs/rust/engine-sidecar',
  'libs/rust/faults',
  'libs/rust/graph-algos',
  'libs/rust/llm-wire',
  'libs/rust/local-embed',
  'libs/rust/local-index',
  'libs/rust/local-tools',
  'libs/rust/metrics',
  'libs/rust/model-client',
  'libs/rust/model-rpc',
  'libs/rust/object-ids',
  'libs/rust/office-core',
  'libs/rust/pg-migrate',
  'libs/rust/repo-ingest',
  'libs/rust/trace-grpc',
  'libs/rust/untrusted-envelope',
  'libs/rust/workspace-runner',
  'services/elitea-doc-extractor',
  'apps/elitea-desktop/src-tauri',
  'apps/elitea-desktop/doc-extract-sidecar',
];

// A plain id inside a closed package that is allowed on purpose. An entry names
// the file and the name of the variable, parameter or field, so another plain id
// in the same file still fails, and it carries the reason. Only an id that names
// an object by the type or kind next to it belongs here: no single id type fits
// it, and a typed id would be the wrong one for most of its values. An id that
// has a type is typed, not listed.
const BY_KIND = 'the id names an agent, a pipeline, a toolkit or a skill by the kind beside it, and no one id type fits';
const MCP = 'services/elitea-main/internal/api/v2/mcp';
const API = 'services/elitea-main/internal/api/v2';
const UPGRADE = 'the upgrade to GUIDs works on the old numbers of a database that is not converted yet';
const AUDIT_V1 = 'a chain of the audit log that was written under a number (schema v1) is verified with that number; the chains of GUIDs use ProjectGUID';
const AUDIT_ROW_NUMBER = 'a row of the audit log that was written under a project number (before shared 0432) is read with that number: ProjectGUID is the project of a row after the switch, and the sources that still hold numbers move with #4475';
const CANVAS_VERSION = 'the id of a row of chat_canvas_versions, an object that keeps its number (id_columns.json: stays)';
const REPOS = 'services/elitea-main/internal/infra/db/repos';
const LISTING_VERSION = 'the id is the one of a Marketplace listing version, and listings do not move to GUIDs (ADR-0068)';
const CATALOGUE = 'the id names the public catalogue agent or skill, or its catalogue version, by the listing or install kind beside it, and no one id type fits';
const WIRE = 'the id is carried as a uint64 by the scope library wire messages (SourceReference, SourceWire), and their canonical bytes pin it';
const AUDIT_ROW = 'the id is the one of an audit row, which names its object by the EntityType beside it';
const MARKET = 'services/elitea-main/internal/marketplace';
const LEDGER_OLD_FORM = 'a row of the signal ledger that was chained before the switch is verified with the number it was hashed with; new rows use the GUID fields';
const SIGNALS = 'services/elitea-main/internal/securitysignal';
export const EXCEPTIONS = [
  { file: `${SIGNALS}/epoch_link.go`, name: 'ProjectID', reason: LEDGER_OLD_FORM },
  { file: `${SIGNALS}/ledger.go`, name: 'ProjectID', reason: LEDGER_OLD_FORM },
  { file: `${SIGNALS}/hold.go`, name: 'LegacyAgentID', reason: LEDGER_OLD_FORM },
  { file: `${SIGNALS}/hold.go`, name: 'LegacyActorAgentID', reason: LEDGER_OLD_FORM },
  { file: `${API}/conversations/changes.go`, name: 'entityID', reason: 'the id of a tombstone row names a message or a conversation by its kind, and its consumer is changesync.Tombstone.ID' },
  { file: `${MCP}/builder_apply_link.go`, name: 'entityID', reason: BY_KIND },
  { file: `${MCP}/builder_changesets.go`, name: 'EntityID', reason: BY_KIND },
  { file: `${MCP}/builder_changesets.go`, name: 'entityID', reason: BY_KIND },
  { file: `${MCP}/builder_execute.go`, name: 'EntityID', reason: BY_KIND },
  { file: `${MCP}/builder_execute.go`, name: 'entityID', reason: BY_KIND },
  { file: `${MCP}/builder_execute.go`, name: 'targetEntityID', reason: BY_KIND },
  { file: `${MCP}/pipeline_draft_execute.go`, name: 'snapEntityID', reason: BY_KIND },
  { file: `${API}/admin/identity_trust.go`, name: 'entityID', reason: 'the id is the one of the audit row, which names an identity provider or a SCIM client by its EntityType' },
  { file: `${API}/adminaccess/reviews.go`, name: 'EntityID', reason: 'the id is the one of an audit row, which names its object by the EntityType beside it' },
  { file: `${API}/entityfolders/handler.go`, name: 'entityID', reason: 'the id names an agent, a pipeline, a skill, a toolkit or an MCP server by the folder Kind beside it' },
  { file: `${REPOS}/entity_folders.go`, name: 'entityID', reason: 'the id names an agent, a pipeline, a skill, a toolkit or an MCP server by the folder Kind beside it' },
  { file: `${REPOS}/agent_workforce.go`, name: 'ListingVersionID', reason: 'the id is the one of a Marketplace listing version, and listings do not move to GUIDs (ADR-0068)' },
  { file: `${REPOS}/code_source_saved_child.go`, name: 'ApplicationID', reason: 'the selector is read from JSON and compared with the uint64 ids of the scope library wire messages (SourceReference, SourceWire)' },
  { file: `${REPOS}/code_source_saved_child.go`, name: 'VersionID', reason: 'the selector is read from JSON and compared with the uint64 ids of the scope library wire messages (SourceReference, SourceWire)' },
  { file: `${REPOS}/execution_source_definitions.go`, name: 'VersionID', reason: 'the id is read from the application JSON and compared with the uint64 id of the scope library wire message (SourceReference)' },
  { file: `${API}/supportassistant/predict.go`, name: 'CurrentEntityID', reason: 'the page context names its object by the CurrentEntityType beside it' },
  // Numbers on purpose (ADR-0068, decision 1 of the server guide): the code of the upgrade works on the OLD numbers
  // of a database that is not converted yet, and a chain of the audit log that was written under numbers is verified
  // with the numbers it was written under.
  ...['ProjectID', 'projectID'].flatMap((name) => [
    { file: 'services/elitea-main/internal/guids/guids.go', name, reason: UPGRADE },
    { file: 'services/elitea-main/internal/infra/legacypgvector/legacypgvector.go', name, reason: UPGRADE },
    { file: 'services/elitea-main/internal/infra/storage/guidnames/guidnames.go', name, reason: UPGRADE },
    { file: 'services/elitea-main/internal/infra/storage/guidnames/status.go', name, reason: UPGRADE },
    { file: 'services/elitea-main/internal/transport/runtimegrpc/vectorintrospection/server.go', name, reason: UPGRADE },
  ]),
  { file: 'services/elitea-main/internal/transport/runtimegrpc/vectorintrospection/server.go', name: 'toolkitID', reason: UPGRADE },
  { file: 'services/elitea-main/internal/application/runevidence/record.go', name: 'ProjectID', reason: 'LegacyIDs are the two numbers that a step hashed before ids became GUIDs: the hash of an old row is checked with them' },
  { file: 'services/elitea-main/internal/application/runevidence/record.go', name: 'ApplicationID', reason: 'LegacyIDs are the two numbers that a step hashed before ids became GUIDs: the hash of an old row is checked with them' },
  { file: 'services/elitea-main/internal/infra/vectorguids/pass.go', name: 'projectID', reason: UPGRADE },
  { file: 'services/elitea-main/internal/infra/vectorguids/status.go', name: 'ProjectID', reason: UPGRADE },
  { file: 'services/elitea-main/internal/auditexport/event.go', name: 'ProjectID', reason: AUDIT_ROW_NUMBER },
  { file: 'services/elitea-main/internal/auditexport/event.go', name: 'TenantProjectID', reason: AUDIT_ROW_NUMBER },
  { file: 'services/elitea-main/internal/auditexport/relay.go', name: 'projectID', reason: AUDIT_ROW_NUMBER },
  ...['versionID', 'canvasVersionID'].map((name) => ({ file: `${REPOS}/conversations.go`, name, reason: CANVAS_VERSION })),
  ...['TenantProjectID', 'tenantProjectID'].flatMap((name) => [
    { file: 'services/elitea-main/internal/securityaudit/event.go', name, reason: AUDIT_V1 },
    { file: 'services/elitea-main/internal/securityaudit/verify.go', name, reason: AUDIT_V1 },
  ]),
  { file: `${MARKET}/attach.go`, name: 'ToolkitID', reason: 'a binding names a project toolkit for a toolkit or MCP requirement and a project skill for a skill requirement, by the requirement kind' },
  { file: `${MARKET}/attach.go`, name: 'listingVersionID', reason: LISTING_VERSION },
  { file: `${MARKET}/feedback.go`, name: 'VersionID', reason: LISTING_VERSION },
  { file: `${MARKET}/feedback.go`, name: 'entityID', reason: 'the id names a hired agent, skill or team by the entityKind beside it' },
  { file: `${MARKET}/origin.go`, name: 'EntityID', reason: 'the id names a hired agent, skill or team by the entity kind beside it, or the catalogue entity of a listing by its kind' },
  { file: `${MARKET}/origin.go`, name: 'VersionID', reason: LISTING_VERSION },
  { file: `${MARKET}/origin.go`, name: 'versionID', reason: LISTING_VERSION },
  { file: `${MARKET}/origin.go`, name: 'catalogueVersionID', reason: CATALOGUE },
  { file: `${MARKET}/search.go`, name: 'EntityID', reason: CATALOGUE },
  { file: `${MARKET}/signals.go`, name: 'VersionID', reason: LISTING_VERSION },
  { file: `${MARKET}/store.go`, name: 'SourceEntityID', reason: 'the id names the agent, skill or team in the source project by the listing kind beside it' },
  { file: `${MARKET}/store.go`, name: 'EntityID', reason: CATALOGUE },
  { file: `${MARKET}/store.go`, name: 'VersionID', reason: CATALOGUE },
  { file: `${MARKET}/store.go`, name: 'catalogueVersionIDs', reason: CATALOGUE },
  { file: `${MARKET}/store.go`, name: 'versionID', reason: LISTING_VERSION },
  { file: `${MARKET}/teams.go`, name: 'VersionID', reason: LISTING_VERSION },
  { file: `${MARKET}/teams.go`, name: 'versionID', reason: LISTING_VERSION },
  { file: `${MARKET}/upgrade.go`, name: 'VersionID', reason: LISTING_VERSION },
  { file: `${MARKET}/upgrade.go`, name: 'versionID', reason: LISTING_VERSION },
  { file: `${MARKET}/upgrade_store.go`, name: 'versionID', reason: LISTING_VERSION },
  { file: `${MARKET}/workforce.go`, name: 'versionID', reason: LISTING_VERSION },
  { file: 'services/elitea-main/internal/application/agentexecution/orchestrator.go', name: 'VersionID', reason: 'the id is an agent version for an agent or a pipeline and a skill version for a skill, by the Kind beside it' },
  { file: 'services/elitea-main/internal/domain/delegationgrant/grant.go', name: 'CallerEntityID', reason: 'an edge joins two entities by the Kind of the edge, and the columns of delegation_grants are named by entity' },
  { file: 'services/elitea-main/internal/domain/delegationgrant/grant.go', name: 'CalleeEntityID', reason: 'an edge joins two entities by the Kind of the edge, and the columns of delegation_grants are named by entity' },
  { file: 'services/elitea-main/internal/domain/executionchildscope/contract.go', name: 'ApplicationID', reason: WIRE },
  { file: 'services/elitea-main/internal/domain/executionchildscope/contract.go', name: 'VersionID', reason: WIRE },
  { file: 'services/elitea-main/internal/domain/executionchildscope/source.go', name: 'ApplicationID', reason: WIRE },
  { file: 'services/elitea-main/internal/domain/executionchildscope/source.go', name: 'VersionID', reason: WIRE },
  { file: 'services/elitea-main/internal/audit/event.go', name: 'EntityID', reason: AUDIT_ROW },
  { file: 'services/elitea-main/internal/adminaccess/elevation_review.go', name: 'EntityID', reason: AUDIT_ROW },
  { file: 'services/elitea-main/internal/adminaccess/elevation_review.go', name: 'entityID', reason: AUDIT_ROW },
  { file: 'services/elitea-main/internal/auditexport/event.go', name: 'EntityID', reason: AUDIT_ROW },
  { file: 'services/elitea-main/internal/auditexport/relay.go', name: 'entityID', reason: AUDIT_ROW },
];

// `ancestor` is the chain of agents that launched a delegated run (active_ancestor_ids): a list of agent ids.
// `owner`, `parent`, `source`, `target` stay out: they name users, rows and counts as often as objects.
const OBJECT = '(?:project|conversation|chat|application|agent|version|toolkit|skill|tool|entity|team|ancestor)';
// A number that belongs to another product is not one of our ids. Its name must
// say so, which is also the way out for a contributor who needs one.
const OTHER_PRODUCT =
  /(?:ado|azure|bitbucket|carrier|confluence|devops|external|figma|github|gitlab|jira|mcp_?client|pull_?request|qtest|rally|salesforce|sentry|service_?now|sharepoint|slack|sonar|telegram|testio|testrail|xray|zephyr)/i;
const ID_NAME = new RegExp(`(?:^|_|[a-z0-9])${OBJECT}_?ids?$`, 'i');
// The objects of epic #4672 (ADR-0068: every object has a GUID): the identity objects and the
// objects of chat, evaluation, configurations, releases, storage and signals. A name of them
// only warns for now; the story of each kind turns it into a failure when its typed id is on
// main. Words that are too general (object, case, entry, change) are not in it.
const NEW_OBJECT = '(?:user|actor|author|approver|reviewer|requester|recipient|person|attester|token|role|group|scope|message|participant|folder|canvas|frame|dataset|dimension|run|release|gate|listing|bucket|tag|template|webhook|trigger|schedule|rule|suspension|signal|route|notification|configuration|revision|proposal|server)';
const NEW_ID_NAME = new RegExp(`(?:^|_|[a-z0-9])${NEW_OBJECT}_?ids?$`, 'i');
// A marketplace listing and its versions stay as they are (ADR-0068, decision 1):
// `listing_version_id` ends in `version_id` and is not the version of an agent.
// Only that name: a `listing_agent_id` is still the id of an agent.
const LISTING = /listing_?version_?ids?$/i;

/** isObjectID: the name is an id of an object that moves to a GUID. */
export function isObjectID(name) {
  return ID_NAME.test(name) && !OTHER_PRODUCT.test(name) && !LISTING.test(name);
}

/** isProvisionalObjectID: the name is an id of an object of epic #4672; it warns and does not fail. */
export function isProvisionalObjectID(name) {
  return !isObjectID(name) && NEW_ID_NAME.test(name) && !OTHER_PRODUCT.test(name) && !LISTING.test(name);
}

// What the scanners look for: both sets of names.
const isTrackedID = (name) => isObjectID(name) || isProvisionalObjectID(name);

// ---------------------------------------------------------------------------
// Which files are read
// ---------------------------------------------------------------------------

const TEST_OR_GENERATED = [
  /_test\.go$/, /\.gen\.(?:go|ts)$/, /\.pb\.go$/, /\/sqlcgen\//, /\/generated\//, /^gen\//, /\/testdata\//,
  /\/testutil\//, /\/dbtest\//, /\/tests?\//, /\/__tests__\//, /\/__mocks__\//, /\/mocks?\//, /\/fixtures?\//,
  /\/e2e\//, /_tests?\.rs$/, /\/tests?\.rs$/, /\.(?:test|spec|stories)\.tsx?$/, /\/vendor\//, /\/node_modules\//,
];

/** languageOf returns the scanner of a repository path, or null. */
export function languageOf(file) {
  if (TEST_OR_GENERATED.some((pattern) => pattern.test(file))) return null;
  if (file === OPENAPI) return 'openapi';
  if (file.endsWith('.go')) return 'go';
  if (file.endsWith('.rs')) return 'rust';
  if (/\.tsx?$/.test(file)) return 'ts';
  if (file.endsWith('.proto')) return 'proto';
  if (file.endsWith('.sql') && (file.startsWith(MIGRATIONS) || file.startsWith(FIRST_MIGRATION))) return 'sql';
  return null;
}

/** areaOf names the part of the repository whose uses are added up. */
export function areaOf(file) {
  const parts = file.split('/');
  return parts.length > 2 ? parts.slice(0, 2).join('/') : parts[0];
}

// ---------------------------------------------------------------------------
// Scanners. Each returns [{ kind, name, line, text }].
// ---------------------------------------------------------------------------

/** blankComments replaces comments with spaces; lines keep their numbers. */
export function blankComments(text, language) {
  const line = language === 'sql' ? '--' : '//';
  const quotes = { go: '"`\'', rust: '"', ts: '"\'`', proto: '"\'', sql: "'" }[language] ?? '"';
  let out = '';
  let i = 0;
  while (i < text.length) {
    if (text.startsWith(line, i)) {
      const end = text.indexOf('\n', i);
      const stop = end < 0 ? text.length : end;
      out += ' '.repeat(stop - i);
      i = stop;
    } else if (text.startsWith('/*', i)) {
      const end = text.indexOf('*/', i + 2);
      const stop = end < 0 ? text.length : end + 2;
      out += text.slice(i, stop).replace(/[^\n]/g, ' ');
      i = stop;
    } else if (quotes.includes(text[i])) {
      const quote = text[i];
      const raw = quote === '`' || language === 'rust' || language === 'sql';
      let j = i + 1;
      while (j < text.length && text[j] !== quote) {
        if (text[j] === '\n' && !raw) break;
        if (text[j] === '\\' && !(language === 'go' && quote === '`') && language !== 'sql') j += 1;
        j += 1;
      }
      out += text.slice(i, j + 1);
      i = j + 1;
    } else {
      out += text[i];
      i += 1;
    }
  }
  return out;
}

function* lines(text) {
  let number = 0;
  for (const line of text.split('\n')) yield [(number += 1), line];
}

const GO_INTEGER = String.raw`(?:\[\]|\*|\.\.\.)*(?:u?int(?:8|16|32|64)?|(?:sql\.Null|pgtype\.)Int(?:2|4|8|16|32|64))\b`;
const GO_TYPED = new RegExp(String.raw`(\btype\s+)?(?<![\w.])([A-Za-z_]\w*(?:\s*,\s*[A-Za-z_]\w*)*)\s+${GO_INTEGER}`, 'g');
const RUST_TYPED = /\b([a-z_]\w*)\s*:\s*(?:&(?:'\w+\s+)?(?:mut\s+)?|(?:Option|Vec|Box|Arc|HashSet|BTreeSet)<|\[)*[iu](?:8|16|32|64|128|size)\b/g;
const TS_TYPED =
  /\b([A-Za-z_]\w*)['"]?\??\s*:\s*(?:(?:readonly\s+)?\(?(?:(?:string|null|undefined)\s*\|\s*)*(?:(?:Readonly)?Array<\s*|ReadonlySet<\s*|Set<\s*)?\(?(?:(?:string|null|undefined)\s*\|\s*)*number\b|z\.(?:coerce\.)?(?:number|int)\()/g;
const PROTO_TYPED =
  /^\s*(?:(?:repeated|optional)\s+)?(?:u?int(?:32|64)|s?(?:int|fixed)(?:32|64)|google\.protobuf\.U?Int(?:32|64)Value)\s+(\w+)\s*=/;

const ID_WORD = new RegExp(`(?:^|_|[a-z0-9])${OBJECT}_?ids?$`, 'i');
const CONVERSION = /(?<![\w.$])(?:Number\.(?:parseInt|parseFloat|isInteger|isSafeInteger|isFinite|isNaN)|Number|parseInt|parseFloat|isNaN|isFinite)\s*\(/g;
const MAP_CONVERSION = /\b([A-Za-z_]\w*)\s*\.\s*(?:map|flatMap)\(\s*(?:Number|parseInt|parseFloat)\s*\)/g;
// typeof id === 'number' keeps only the old form of an id; a GUID fails it.
const TYPEOF_NUMBER = /\btypeof\s+([\w.?$\[\]'"]+)\s*[!=]==?\s*['"]number['"]/g;
// A local helper that asks "is this a positive number" of an id: asPositiveNumber(x.application_id), readNumber(r['project_id']).
const GUARD_CALL = /(?<![\w.$])(\w*(?:positive|integer|readnumber|asnumber|tonumber)\w*)\s*\(/gi;
const ID = String.raw`\b([A-Za-z_]\w*)`;
const ARITHMETIC = [
  new RegExp(`${ID}\\s*(?:\\+\\+|--)`, 'g'),
  new RegExp(`(?:\\+\\+|--)\\s*${ID}`, 'g'),
  new RegExp(`${ID}\\s*(?:[-+*/%]|<=|>=|<|>)=?\\s*-?\\d`, 'g'),
  new RegExp(`\\b\\d+\\s*(?:[-+*/%]|<=|>=|<|>)\\s*${ID}\\b(?!\\s*[:(])`, 'g'),
];

/** The text inside the parentheses that open at `open`, or the rest of the text when they never close. */
function argumentOf(text, open) {
  let depth = 0;
  for (let i = open; i < text.length; i += 1) {
    if (text[i] === '(') depth += 1;
    else if (text[i] === ')' && (depth -= 1) === 0) return text.slice(open + 1, i);
  }
  return text.slice(open + 1);
}

const lineAt = (text, index) => text.slice(0, index).split('\n').length;

/** scanTsParse finds Number(), parseInt() and arithmetic on an id of one of the objects. */
export function scanTsParse(text) {
  const found = [];
  const add = (index, name) => {
    const line = lineAt(text, index);
    found.push({ kind: 'tsparse', name, line, text: text.split('\n')[line - 1].trim(), ...(isProvisionalObjectID(name) ? { provisional: true } : {}) });
  };
  for (const match of text.matchAll(CONVERSION)) {
    const argument = argumentOf(text, match.index + match[0].length - 1);
    // Number(a === b) and Number(set.has(id)) turn a yes or no into 1 or 0: no id is parsed.
    if (/===|!==|==|!=|&&|\|\||\.(?:has|includes|some|every)\(/.test(argument)) continue;
    const name = (argument.match(/[A-Za-z_]\w*/g) ?? []).find((word) => isTrackedID(word));
    if (name) add(match.index, name);
  }
  for (const match of text.matchAll(TYPEOF_NUMBER)) {
    // typeof x === 'string' || typeof x === 'number' takes both forms of an id: that is the goal.
    const around = text.slice(Math.max(0, match.index - 160), match.index + match[0].length + 160);
    if (new RegExp(`typeof\\s+${match[1].replace(/[.?$\[\]]/g, '\\$&')}\\s*[!=]==?\\s*['"]string['"]`).test(around)) continue;
    const name = (match[1].match(/[A-Za-z_]\w*/g) ?? []).find((word) => isTrackedID(word));
    if (name) add(match.index, name);
  }
  for (const match of text.matchAll(GUARD_CALL)) {
    const argument = argumentOf(text, match.index + match[0].length - 1);
    const name = (argument.match(/[A-Za-z_]\w*/g) ?? []).find((word) => isTrackedID(word));
    if (name) add(match.index, name);
  }
  for (const match of text.matchAll(MAP_CONVERSION)) if (isTrackedID(match[1])) add(match.index, match[1]);
  for (const pattern of ARITHMETIC) {
    for (const match of text.matchAll(pattern)) if (isTrackedID(match[1])) add(match.index, match[1]);
  }
  return found;
}

const SCHEMA_GO = [
  /["`]p_["`]/, /["`]p_%[dsvq]/, /'p_'/, /\^p_/, /["`]p_\d+["`]/, /\\?"p_%[dsv]\\?"/, /\bp_%[ds]\b/,
];
const SCHEMA_RUST = /"\\?"?p_\{(?:\w+)?\}/;
const SCHEMA_TS = /(?:^|[^\w])p_\$\{/;

function scanTyped(text, kind, pattern, namesOf) {
  const found = [];
  for (const [number, line] of lines(text)) {
    for (const match of line.matchAll(pattern)) {
      for (const name of namesOf(match)) {
        if (isTrackedID(name)) found.push({ kind, name, line: number, text: line.trim() });
      }
    }
  }
  return found;
}

function scanSchema(text, patterns) {
  const found = [];
  for (const [number, line] of lines(text)) {
    if (patterns.some((pattern) => pattern.test(line))) {
      found.push({ kind: 'schema', name: 'p_', line: number, text: line.trim() });
    }
  }
  return found;
}

const indentOf = (line) => line.length - line.trimStart().length;
const INTEGER_TYPE = /\btype:\s*\[?\s*['"]?integer\b/;

/** scanOpenAPI finds properties and parameters with an integer type. */
function scanOpenAPI(text) {
  const all = text.split('\n');
  const found = [];
  for (let i = 0; i < all.length; i += 1) {
    const property = all[i].match(/^\s*(?:- )?['"]?(\w+)['"]?:\s*(\{.*\})?\s*$/);
    const parameter = all[i].match(/^\s*(?:- )?name:\s*['"]?(\w+)['"]?\s*$/);
    const name = parameter?.[1] ?? property?.[1];
    if (!name || !isTrackedID(name)) continue;
    let integer = Boolean(property?.[2] && INTEGER_TYPE.test(property[2]));
    const indent = all[i].search(/[\w'"]/);
    for (let j = i + 1; !integer && j < all.length; j += 1) {
      if (all[j].trim() === '' || all[j].trimStart().startsWith('#')) continue;
      const deeper = parameter ? indentOf(all[j]) >= indent : indentOf(all[j]) > indent;
      if (!deeper) break;
      integer = INTEGER_TYPE.test(all[j]) && !/^\s*-/.test(all[j]);
    }
    if (integer) found.push({ kind: 'openapi', name, line: i + 1, text: all[i].trim() });
  }
  return found;
}

const SQL_INTEGER = /^(?:bigint|integer|int|int2|int4|int8|smallint|bigserial|serial)\b/i;
const SQL_NAME = String.raw`(?:"[^"]+"|[\w%\[\]$]+)`;
const SQL_TABLE = new RegExp(
  String.raw`\b(CREATE\s+(?:UNLOGGED\s+)?TABLE|ALTER\s+TABLE)\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(?:ONLY\s+)?(${SQL_NAME}(?:\.${SQL_NAME})?)`, 'gi');

const unquote = (name) => name.replaceAll('"', '');

/** scanColumns finds the integer `*_id` columns that a migration adds. */
export function scanColumns(text, file) {
  const scopeOfFile = file.startsWith(`${MIGRATIONS}tenant/`) ? 'project'
    : file.startsWith(`${MIGRATIONS}agentstate/`) ? 'agentstate' : 'shared';
  const sql = blankComments(text, 'sql');
  const found = [];
  const starts = [...sql.matchAll(SQL_TABLE)];
  for (const [index, match] of starts.entries()) {
    const from = match.index + match[0].length;
    const limit = starts[index + 1]?.index ?? sql.length;
    const semicolon = sql.indexOf(';', from);
    const body = sql.slice(from, semicolon >= 0 && semicolon < limit ? semicolon : limit);
    const create = /^CREATE/i.test(match[1]);
    const pattern = create
      ? /(^\s*\(|[(,\n])\s*("?[a-z]\w*_ids?"?)\s+([a-z]\w*(?:\s*\[\])?)/gi
      : /(\bADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?)("?[a-z]\w*_ids?"?)\s+([a-z]\w*(?:\s*\[\])?)/gi;
    for (const column of body.matchAll(pattern)) {
      if (!SQL_INTEGER.test(column[3])) continue;
      const at = from + column.index + column[0].indexOf(column[2]);
      const table = unquote(match[2]);
      // `%I.name` in format() is a table of a project schema.
      const scope = table.startsWith('%') ? 'project' : scopeOfFile;
      found.push({
        kind: 'column',
        name: unquote(column[2]),
        scope,
        // A project table has no fixed schema: compare its bare name.
        table: scope === 'project' ? table.split('.').pop() : table,
        type: column[3].toLowerCase(),
        line: sql.slice(0, at).split('\n').length,
        text: `${table}.${unquote(column[2])} ${column[3]}`,
      });
    }
  }
  return found;
}

/** listedColumns indexes the checked-in list. */
export function listedColumns(json) {
  const listed = new Set();
  for (const entry of JSON.parse(json)) {
    if (entry.path) continue;
    listed.add(`${entry.scope}|${entry.table}|${entry.column}`);
    // Migration 001 writes tables without a schema name: accept the bare name.
    listed.add(`bare|${entry.table.split('.').pop()}|${entry.column}`);
  }
  return listed;
}

export function isListed(listed, use) {
  if (listed.has(`${use.scope}|${use.table}|${use.name}`)) return true;
  return use.scope !== 'project' && !use.table.includes('.') && listed.has(`bare|${use.table}|${use.name}`);
}

/** scan returns every use in one file. A use of a name of epic #4672 is marked provisional. */
export function scan(file, text, listed = new Set()) {
  return scanAll(file, text, listed).map((use) => (use.kind !== 'column' && isProvisionalObjectID(use.name) ? { ...use, provisional: true } : use));
}

function scanAll(file, text, listed) {
  const language = languageOf(file);
  if (!language || text === null) return [];
  if (language === 'openapi') return scanOpenAPI(text);
  if (language === 'sql') return scanColumns(text, file).filter((use) => !isListed(listed, use));
  let code = blankComments(text, language);
  if (language === 'rust') {
    const tests = code.search(/#\[cfg\(test\)\]\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+\w+\s*\{/);
    if (tests >= 0) code = code.slice(0, tests);
    return [
      ...scanTyped(code, 'rust', RUST_TYPED, (match) => [match[1]]),
      ...scanSchema(code, [SCHEMA_RUST]),
    ];
  }
  if (language === 'ts') {
    // `const { conversation_id: number } = x` names a variable, not a type.
    code = code.replace(/\b(?:const|let|var)\s*\{[^{}]*\}\s*=/g, (match) => match.replace(/[^\n]/g, ' '));
    return [
      ...scanTyped(code, 'ts', TS_TYPED, (match) => [match[1]]),
      ...scanSchema(code, [SCHEMA_TS]),
      ...(TS_CLIENTS.some((area) => file.startsWith(area)) ? scanTsParse(code) : []),
    ];
  }
  if (language === 'proto') {
    const found = [];
    for (const [number, line] of lines(code)) {
      const name = line.match(PROTO_TYPED)?.[1];
      if (name && isTrackedID(name)) found.push({ kind: 'proto', name, line: number, text: line.trim() });
    }
    return found;
  }
  // The two tenantschema packages turn a project id into a name: a number goes
  // in there by design, until the switch changes the package.
  if (SCHEMA_HOMES.some((home) => file.startsWith(home))) return [];
  return [
    // `type ProjectID int64` declares an id type, which is what we want.
    ...scanTyped(code, 'go', GO_TYPED, (match) => (match[1] ? [] : match[2].split(/\s*,\s*/))),
    ...scanSchema(code, SCHEMA_GO),
  ];
}

// ---------------------------------------------------------------------------
// Comparison
// ---------------------------------------------------------------------------

/**
 * compare returns the groups that grew. `files` holds
 * { file, base, head }: the text at the base and at the head, or null.
 * Both sides are read with the list of the head, so an entry added by the pull
 * request counts for its new column.
 */
export function compare(files, listed = new Set()) {
  const groups = new Map();
  for (const { file, base, head } of files) {
    for (const [side, text] of [['base', base], ['head', head]]) {
      for (const use of scan(file, text, listed)) {
        const key = `${use.kind}|${areaOf(file)}|${use.provisional ? 'provisional' : ''}`;
        if (!groups.has(key)) groups.set(key, { kind: use.kind, area: areaOf(file), provisional: Boolean(use.provisional), base: [], head: [] });
        groups.get(key)[side].push({ ...use, file });
      }
    }
  }
  const grown = [];
  for (const group of groups.values()) {
    if (group.head.length <= group.base.length) continue;
    // Name the uses the base does not hold in the same words.
    const known = new Map();
    for (const use of group.base) known.set(`${use.name}|${use.text}`, (known.get(`${use.name}|${use.text}`) ?? 0) + 1);
    const added = group.head.filter((use) => {
      const key = `${use.name}|${use.text}`;
      const left = known.get(key) ?? 0;
      if (left > 0) known.set(key, left - 1);
      return left === 0;
    });
    grown.push({ kind: group.kind, area: group.area, provisional: group.provisional, base: group.base.length, head: group.head.length, added });
  }
  return grown.sort((a, b) => `${a.kind}|${a.area}|${a.provisional}`.localeCompare(`${b.kind}|${b.area}|${b.provisional}`));
}

const CLOSED_ADVICE = [
  `The ids of this package are typed, and the check does not accept a number for one, wherever the line is.`,
  `Use the type of the object from libs/go/objectids (ProjectID, ...) or libs/rust/object-ids (ProjectId, ...), parse it`,
  `once at the edge with its Parse function, and hand it on as that type. Where the code you call still takes a`,
  `number, convert at the call with Int64() (Go). Rust has no number form: hand on the typed id. Do not turn the id into text to pass this check. The method of an`,
  `interface (a port to application or repository code) is not read: it changes with its implementation.`,
];

const TYPED_ADVICE = (example) => [
  `This is a number for an object that moves to a GUID.`,
  `  - Use the id type of the object if the code has one (${example}).`,
  `  - Do not turn the id into text only to pass this check: that makes the conversion harder.`,
  `  - If the number belongs to another product, say so in the name (jiraProjectID).`,
  `A change that removes as many uses in the same area as it adds passes.`,
];

export function advice(kind, added) {
  switch (kind) {
    case 'column':
      return [
        `An integer id column must be in ${LIST_PATH}.`,
        `If the column points to a project, chat, agent, agent version, toolkit, skill, skill version or`,
        `agent team, a uuid column with the GUID is better. Otherwise add a line for it:`,
        ...added.map((use) => `  ${suggestedEntry(use)},`),
        `Set "decision" to "moves" for one of these objects and to "stays" for every other object.`,
        `Set "on_deleted" to what happens to a reference whose object is gone: "set-empty", "remove-row",`,
        `"remove-element" (arrays), "keep-number" (evidence), or "none" for a column that stays.`,
      ];
    case 'schema':
      return [
        `The name of a project schema is built and parsed in one package only. Use`,
        `services/elitea-main/internal/infra/db/tenantschema in elitea-main (Quote, QuoteInt, NameInt, ProjectID)`,
        `and libs/go/tenantschema in the other Go services. Put the result of Quote into SQL with %s, not with %q.`,
      ];
    case 'go':
      return TYPED_ADVICE('type ProjectID int64');
    case 'rust':
      return TYPED_ADVICE('struct ProjectId(i64)');
    case 'ts':
      return TYPED_ADVICE("ProjectId from @elitea/client-core/ids");
    case 'tsparse':
      return [
        `An id of a project, chat, agent, version, toolkit, skill or team is text after the switch (ADR-0068).`,
        `Number(), parseInt() and arithmetic turn a GUID into NaN, and "> 0" is false for it.`,
        `  - Read an id from a link, a route, a saved file or a payload with parseObjectId (a GUID or nothing:`,
        `    digit text is dropped) or idOrNone.`,
        `  - Test that an id is set with hasId and compare two ids with sameId.`,
        `  - Pass an id to a generated API function as it is. All of them are in libs/ts/client-core/src/ids.`,
        `  - If the number belongs to another product, say so in the name (jiraProjectId).`,
      ];
    default:
      return [
        `This is a number for an object that moves to a GUID. If the object has a GUID, add the GUID as`,
        `a string field. Do not send the number as text only to pass this check. An existing field`,
        `keeps its type.`,
      ];
  }
}

/** suggestedEntry is the list line for a new column, to complete by hand. */
export function suggestedEntry(use) {
  return JSON.stringify({
    scope: use.scope, table: use.table, column: use.name, type: use.type,
    object: 'the table or object it points to', decision: 'moves or stays', on_deleted: 'see below',
  });
}

/** render returns the text for the log of the step. */
export function render(grown) {
  const out = [];
  for (const group of grown) {
    if (group.closed) {
      out.push(`FAILS, ${group.kind}: ${group.area} is a closed package or crate and holds ${group.head} integer id(s).`);
      for (const use of group.added) out.push(`  ${use.file}:${use.line}  ${use.text.slice(0, 160)}`);
      out.push(...CLOSED_ADVICE.map((line) => `    ${line}`), '');
      continue;
    }
    const blocking = BLOCKING[group.kind] && !group.provisional;
    out.push(`${blocking ? 'FAILS' : 'warning'}, ${group.kind}${group.provisional ? ' (an object of epic #4672, warning only for now)' : ''}: ${group.area} goes from ${group.base} to ${group.head} use(s) in the changed files.`);
    for (const use of group.added) out.push(`  ${use.file}:${use.line}  ${use.text.slice(0, 160)}`);
    out.push(...advice(group.kind, group.added).map((line) => `    ${line}`), '');
  }
  out.push(`More: ${DOCS}.`);
  return out.join('\n');
}

// ---------------------------------------------------------------------------
// Git
// ---------------------------------------------------------------------------

function git(root, args, input) {
  return execFileSync('git', args, { cwd: root, input, maxBuffer: 1 << 30, stdio: ['pipe', 'pipe', 'pipe'] });
}

function commitOf(root, revision) {
  try {
    return git(root, ['rev-parse', '--verify', '-q', `${revision}^{commit}`]).toString().trim();
  } catch {
    return null;
  }
}

/** readBlobs reads many `<commit>:<path>` in one git process; a missing one is null. */
function readBlobs(root, names) {
  const texts = new Map();
  if (names.length === 0) return texts;
  const out = git(root, ['cat-file', '--batch'], `${names.join('\n')}\n`);
  let at = 0;
  for (const name of names) {
    const end = out.indexOf(10, at);
    const header = out.subarray(at, end).toString();
    at = end + 1;
    const size = header.match(/ blob (\d+)$/)?.[1];
    if (size === undefined) {
      texts.set(name, null);
      continue;
    }
    texts.set(name, out.subarray(at, at + Number(size)).toString('utf8'));
    at += Number(size) + 1;
  }
  return texts;
}

/** changedFiles reads both sides of every scanned file that differs. */
export function changedFiles(root, base, head) {
  const names = git(root, ['diff', '--name-only', '--no-renames', '-z', base, head])
    .toString().split('\0').filter((file) => file && languageOf(file) !== null);
  const blobs = readBlobs(root, names.flatMap((file) => [`${base}:${file}`, `${head}:${file}`]));
  return names.map((file) => ({ file, base: blobs.get(`${base}:${file}`), head: blobs.get(`${head}:${file}`) }));
}

function excepted(file, use, exceptions) {
  return exceptions.some((entry) => entry.file === file && entry.name === use.name);
}

/**
 * closedUses reads the files of each closed package or crate at head and returns
 * what they hold, as one group per directory, and the directories that no longer
 * exist. A Go package is one directory; a Rust crate is the tree below it.
 */
export function closedUses(root, head, closed = CLOSED, exceptions = EXCEPTIONS, closedRust = CLOSED_RUST) {
  const groups = [];
  const missing = [];
  const read = (dir, language, recursive) => {
    const args = recursive ? ['ls-tree', '-r', '--name-only', '-z', head, `${dir}/`] : ['ls-tree', '--name-only', '-z', head, `${dir}/`];
    const names = git(root, args).toString().split('\0')
      .filter((file) => file && languageOf(file) === language);
    if (names.length === 0) {
      missing.push(dir);
      return;
    }
    const blobs = readBlobs(root, names.map((file) => `${head}:${file}`));
    const added = names.flatMap((file) => {
      const text = blobs.get(`${head}:${file}`);
      return scan(file, text).filter((use) => use.kind === language && !use.provisional && !excepted(file, use, exceptions)).map((use) => ({ ...use, file }));
    });
    if (added.length > 0) groups.push({ kind: language, area: dir, base: 0, head: added.length, added, closed: true });
  };
  for (const dir of closed) read(dir, 'go', false);
  for (const dir of closedRust) read(dir, 'rust', true);
  return { groups, missing };
}

/** check compares two commits of a repository. */
export function check(root, base, head) {
  const list = readBlobs(root, [`${head}:${LIST_PATH}`]).get(`${head}:${LIST_PATH}`);
  if (list === null) throw new Error(`${LIST_PATH} is not in ${head}`);
  const files = changedFiles(root, base, head);
  const { groups, missing } = closedUses(root, head);
  return { files: files.length, grown: [...compare(files, listedColumns(list)), ...groups], missing };
}

function treeUses(root, prefix) {
  const names = git(root, ['ls-files', '-z', '--', prefix ?? '.']).toString().split('\0')
    .filter((file) => file && languageOf(file) !== null);
  const blobs = readBlobs(root, [`HEAD:${LIST_PATH}`, ...names.map((file) => `HEAD:${file}`)]);
  const listed = listedColumns(blobs.get(`HEAD:${LIST_PATH}`) ?? '[]');
  return names.flatMap((file) => scan(file, blobs.get(`HEAD:${file}`), listed).map((use) => ({ ...use, file })));
}

function main() {
  const args = process.argv.slice(2);
  const root = git(process.cwd(), ['rev-parse', '--show-toplevel']).toString().trim();
  const value = (flag) => {
    const at = args.indexOf(flag);
    return at < 0 ? undefined : args[at + 1];
  };
  if (args.includes('--report') || args.includes('--list')) {
    const mode = args.includes('--list') ? '--list' : '--report';
    const uses = treeUses(root, value(mode));
    if (mode === '--list') {
      for (const use of uses) console.log(`${use.kind}  ${use.file}:${use.line}  ${use.text}`);
    } else {
      const sums = new Map();
      for (const use of uses) {
        const key = `${use.kind.padEnd(8)} ${areaOf(use.file)}`;
        sums.set(key, (sums.get(key) ?? 0) + 1);
      }
      for (const [key, count] of [...sums].sort()) console.log(`${String(count).padStart(6)}  ${key}`);
    }
    console.log(`numeric ids: ${uses.length} use(s) at HEAD`);
    return 0;
  }

  const head = commitOf(root, value('--head') ?? 'HEAD');
  const named = value('--base');
  // On a pull request the checkout is the merge commit: its first parent is the
  // base branch, so the difference is exactly what the pull request changes.
  let base = commitOf(root, named ?? 'HEAD^1');
  if (base && named) base = git(root, ['merge-base', base, head]).toString().trim();
  if (!base) {
    console.error(`::error::numeric ids: the base commit ${named ?? 'HEAD^1'} is not in this clone, so nothing was checked. The checkout needs fetch-depth: 0.`);
    return 1;
  }
  const { files, grown, missing } = check(root, base, head);
  for (const dir of missing) {
    console.error(`::error::numeric ids: the closed package ${dir} has no Go or Rust files at HEAD. If it was renamed or removed, change CLOSED or CLOSED_RUST in scripts/ci/check-numeric-ids.mjs.`);
  }
  if (missing.length > 0) return 1;
  if (grown.length === 0) {
    console.log(`numeric ids: ${files} changed file(s) read against ${base.slice(0, 10)}; no kind grew`);
    return 0;
  }
  console.error(render(grown));
  for (const group of grown) {
    const level = group.closed || (BLOCKING[group.kind] && !group.provisional) ? 'error' : 'warning';
    for (const use of group.added) {
      console.error(`::${level} file=${use.file},line=${use.line}::numeric ids (${group.kind}): ${use.name} — see the log of this step for what to do`);
    }
  }
  return grown.some((group) => group.closed || (BLOCKING[group.kind] && !group.provisional)) ? 1 : 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  process.exit(main());
}
