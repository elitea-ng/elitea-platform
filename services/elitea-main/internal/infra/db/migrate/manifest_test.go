package migrate

import (
	"crypto/sha256"
	"testing"
	"testing/fstest"

	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
	"github.com/stretchr/testify/require"
)

func TestLoadManifestOrdersAndHashesMigrations(t *testing.T) {
	t.Parallel()

	files := fstest.MapFS{
		"shared/0030_second.sql": {Data: []byte("SELECT 2")},
		"shared/0001_first.sql":  {Data: []byte("SELECT 1")},
	}
	manifest, err := LoadManifest(files, ScopeShared)
	require.NoError(t, err)
	require.Equal(t, []int64{1, 30}, []int64{manifest[0].Version, manifest[1].Version})
	require.Equal(t, sha256.Sum256([]byte("SELECT 1")), manifest[0].Checksum)
}

func TestLoadManifestRejectsInvalidAndDuplicateFiles(t *testing.T) {
	t.Parallel()

	tests := map[string]fstest.MapFS{
		"invalid name": {
			"shared/latest.sql": {Data: []byte("SELECT 1")},
		},
		"duplicate version": {
			"shared/0001_first.sql":  {Data: []byte("SELECT 1")},
			"shared/0001_second.sql": {Data: []byte("SELECT 2")},
		},
		"empty migration": {
			"shared/0001_first.sql": {Data: nil},
		},
	}

	for name, files := range tests {
		files := files
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadManifest(files, ScopeShared)
			require.Error(t, err)
		})
	}
}

func TestVerifyChecksumRejectsEditedAppliedMigration(t *testing.T) {
	t.Parallel()

	migration := Migration{Path: "shared/0001_first.sql", Checksum: sha256.Sum256([]byte("new"))}
	recorded := sha256.Sum256([]byte("old"))
	require.Error(t, verifyChecksum(migration, recorded[:]))
}

func TestValidateRecordedLedgerRejectsDatabaseAheadAndMetadataDrift(t *testing.T) {
	t.Parallel()
	first := Migration{Scope: ScopeShared, Version: 1, Name: "first", Path: "shared/0001_first.sql", Checksum: sha256.Sum256([]byte("one"))}
	second := Migration{Scope: ScopeShared, Version: 2, Name: "second", Path: "shared/0002_second.sql", Checksum: sha256.Sum256([]byte("two"))}
	futureChecksum := sha256.Sum256([]byte("future"))
	manifest := []Migration{first, second}

	for name, recorded := range map[string][]recordedMigration{
		"database ahead":  {{version: 3, name: "future", checksum: futureChecksum[:]}},
		"renamed history": {{version: 1, name: "other", checksum: first.Checksum[:]}},
		"edited history":  {{version: 1, name: first.Name, checksum: second.Checksum[:]}},
	} {
		recorded := recorded
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := validateRecordedLedger(manifest, recorded, false); err == nil {
				t.Fatal("ledger drift was accepted")
			}
		})
	}
	if _, err := validateRecordedLedger(manifest, []recordedMigration{{version: 1, name: first.Name, checksum: first.Checksum[:]}}, true); err == nil {
		t.Fatal("incomplete head was accepted")
	}
}

func TestAdvisoryLockKeyIsScopedAndStable(t *testing.T) {
	t.Parallel()

	require.Equal(t, advisoryLockKey(ScopeShared, "platform"), advisoryLockKey(ScopeShared, "platform"))
	require.NotEqual(t, advisoryLockKey(ScopeShared, "platform"), advisoryLockKey(ScopeTenant, "platform"))
	require.NotEqual(t, advisoryLockKey(ScopeTenant, "1"), advisoryLockKey(ScopeTenant, "2"))
	require.NotEqual(t, advisoryLockKey(ScopeShared, "platform"), advisoryLockKey(ScopeAgentState, "agentstate"))
}

func TestEmbeddedHistoriesHaveExpectedHeads(t *testing.T) {
	t.Parallel()

	shared, err := LoadManifest(platformmigrations.Files, ScopeShared)
	require.NoError(t, err)
	// 84: shared/0084_budget_usage_dimensions.sql, the per-request usage ledger
	// and the nullable soft-alert thresholds that issues #320, #321 and #322
	// need. It follows shared/0083_viewer_secret_list_and_own_avatar.sql, the
	// two role splits #402 corrects, which itself follows the nine per-surface
	// permission grants #386 adds in 0074 to 0082.
	// 85: shared/0085_project_member_and_role_listings_administration.sql, the
	// two administration-mode listing grants #313 needs. It follows
	// shared/0084_budget_usage_dimensions.sql above.
	// 86: shared/0086_gateway_audio_prices.sql, the four per-1,000,000-unit
	// audio price columns the /llm/v1/audio/* routes need. It arrived on main
	// while the five below were in review, so they moved up one number each.
	// 87: shared/0087_artifact_object_expiry_from_object_age.sql, the backfill
	// that re-derives every artifact object's expires_at from its own
	// created_at. Rows written before the fix carry the bucket's frozen
	// deadline, and the ones already past it are swept within 15 minutes.
	// 88: shared/0088_administration_secret_permissions.sql, the four
	// administration-mode grants the global secret vault needs. Without them
	// every global-vault route answered 403, a super_admin included.
	// 89: shared/0089_central_system_role.sql, the central default-mode
	// `system` role the per-project machine identity resolves through. With no
	// such role the scheduled-execution PAT resolved the empty set and every
	// worker callback answered 403.
	// 90: shared/0090_project_override_reconciliation.sql, the one-time
	// delivery of the corpus's default-mode grants to the projects whose own
	// permission rows suppress the central fallback.
	// 91: shared/0091_viewer_secret_list_parity.sql, which withdraws
	// 0083's `configuration.secrets.secret.list` grant from the default-mode
	// `viewer` on a legacy-managed auth_core. 0083 states that no existing
	// deployment gains anything; a legacy-backed database carries no
	// per-project permission row, so the central fallback is live there and
	// every project viewer did gain the secret listing.
	// 93: shared/0093_governance_config_type_check.sql, which constrains
	// gateway.governance_config.type to the value set every reader switches on,
	// and carries the correction 0067's checksum-immutable header could not: the
	// gateway now DOES read this table (#218). The constraint is NOT VALID so an
	// existing row with an unknown type does not fail the release.
	// 94: shared/0094_mcp_prebuilt_catalogue.sql, the platform-wide catalogue of
	// pre-built MCP servers. It replaces the indexer_worker plugin descriptor
	// block that the legacy runtime distributes over the Arbiter event bus, which
	// this service has no way to read.
	//
	// It was written as 0092 and renumbered here. 0093's header records that it
	// left 0092 free for this file, and 92 IS still free — but a free number is
	// not the rule. scripts/database/check-migration-version.sh requires an added
	// migration to be ABOVE the base head, gap or no gap, so that two deployments
	// applying the corpus at different times apply it in the same order. The
	// ledger would have tolerated the back-fill; the policy does not, and the
	// policy is the stricter of the two on purpose.
	//
	// 92 stays empty. Nothing needs to fill it: LoadManifest sorts by version and
	// Head() reads the last entry, so a gap costs nothing.
	// 95: shared/0095_identity_providers.sql, the typed identity provider
	// revision. It replaces the four environment variables that were this
	// service's only federation configuration, and gives the admin
	// Configuration page's Authentication section a store and a reader.
	// 96: shared/0096_scim_provisioning.sql, the side table SCIM 2.0 user
	// provisioning needs. It holds the identity provider's externalId and the
	// resource timestamps, keyed by user id — the account row itself is
	// legacy-owned and is read and updated, never reshaped.
	// 97: shared/0097_gateway_model_price_override.sql, which lets an operator
	// author a model price that the scheduler's price-sync UPSERT will not
	// overwrite. The column is the handshake between two writers of the same
	// row: without it the syncer's ON CONFLICT DO UPDATE reassigns every price
	// column from EXCLUDED, so an authored price is correct until the next tick
	// and then silently reverts.
	//
	// It was written as 0095 and renumbered on merge: 0095 and 0096 landed on
	// main while this was in review. Both authors were right when they wrote the
	// number and only one could stay — the same collision 0094's header records,
	// and the reason check-migration-version.sh reads the base branch at check
	// time rather than the pull request's own history.
	// 98: shared/0098_scim_group_bindings.sql, the authored binding of one SCIM
	// group to one project role, and the ledger of what a push granted. It
	// reverses 0096's refusal of /Groups: the project and the role are authored
	// by an administrator before any push, so the identity provider supplies the
	// membership and never invents the half a SCIM group cannot carry.
	//
	// It was written as 0097 and renumbered on merge, for the reason the entry
	// above records: 0097 landed on main while this was in review, and a number
	// is claimed at merge rather than at authoring.
	// 99: shared/0099_gateway_request_logs.sql, the gateway's per-request log.
	// It is a THIRD per-request table beside the money accumulator and the
	// billing ledger, and the reason is that a billing delta rides only a
	// BILLED request — so a call refused by a budget, rejected by a policy,
	// addressed to an unresolvable model or failed upstream produces no ledger
	// row at all. A log built over the ledger would list successes and no
	// failures, which is the opposite of what a log is for.
	//
	// It stores NO request or response content, including no upstream error
	// text: the failure column is a classification the gateway assigns, so
	// there is no column a prompt fragment can reach.
	// 100: shared/0100_gateway_request_log_execution_id.sql, which gives the
	// request log an AGENT dimension: the runtime execution id the request was
	// made from, signed into the identity tuple at the edge under signature
	// version v2 so it cannot be attached by a caller.
	//
	// It is an EXECUTION id and not an agent id on purpose. Resolving it to an
	// agent happens at READ time, because elitea_runtime.execution_jobs carries
	// resource_project_id AND projection_project_id and they can differ —
	// writing an agent id onto the log would have had to pick one of those two
	// project meanings and bake it in, importing the exact ambiguity 0099 was
	// built to keep out.
	//
	// THERE IS NO BACKFILL AND THERE CANNOT BE ONE: nothing on a row written
	// before this file identifies an agent. The read side reports availability
	// and omits the breakdown rather than answering "0 agent runs" for a window
	// it cannot speak for.
	// 101: shared/0101_gateway_usage_event_execution_id.sql, the same column on
	// the billing ledger, so per-agent SPEND is answerable and not only
	// per-agent volume — the log has no cost column, deliberately, so that
	// there is one money path and not two.
	//
	// A separate file from 0100 because the two tables have separate WRITERS
	// (the gateway in process; the scheduler's write-back consumer) and
	// therefore separate deployment risk — and because a migration's checksum
	// is immutable once applied, so a combined file could never be split later.
	//
	// 102: shared/0102_skill_icon_permissions.sql, the four default-mode grants
	// the skill icon route family is gated on. A separate file rather than four
	// more rows in 0068 because a migration is checksum-immutable once it has
	// run, and it is not optional: 0063's header records that gating a route on
	// a permission nothing grants is 403-for-everyone, which reads as a broken
	// page rather than as a missing grant. It grants centrally AND delivers the
	// same four strings to the projects that carry their own permission rows,
	// because the central set is discarded wholesale for those callers — see
	// shared/0090's header and migrations/project_override_reconciliation_test.go.
	//
	// RENUMBERED from 0100 at merge. It and the two gateway files above were
	// authored in parallel and each correctly claimed the next free number at
	// the time; only the merge can see the collision. The number belongs to
	// whichever lands first.
	//
	// 103: shared/0103_shared_chat_links.sql, the store behind "share a
	// conversation by link". It is SHARED rather than tenant even though every
	// other chat object is tenant-scoped, because the anonymous view is handed
	// a token and nothing else: resolving it against per-project schemas would
	// mean either scanning every `p_%` schema on each anonymous request, or
	// encoding the project into the token so a caller could steer which schema
	// is queried. One central table keyed on the token settles both, and the
	// project id is a column the reader takes from the resolved row.
	//
	// It stores SHA-256 of the token, never the token, so a database dump is
	// not a set of live links; and expires_at is NOT NULL, so a link with no
	// end of life is unrepresentable rather than merely un-offered.
	//
	// RENUMBERED from 0100 at merge, for the same reason 0102 was: three
	// streams authored a 0100 in parallel and each was correct at the time.
	//
	// 104: shared/0104_evaluation_dimension_permissions.sql, the four
	// default-mode grants the evaluation dimension library needs. It is the
	// RBAC half of the first Agent Evaluation slice; the table itself is
	// tenant/0130, because a dimension is one project's authored content and
	// these four strings are central role grants.
	//
	// It is the first file in this corpus to seed a permission the legacy
	// catalogue does not declare, and it says why in its own header: Agent
	// Evaluation is not in the plugin corpus this repository carries, so the
	// names come from the product's own UI constants rather than from a
	// `check_api` transcription, and the routes therefore gate through
	// exported constants instead of router.go's `projectPermission` helper.
	// The grant gate (router_permission_grant_gate_test.go) still binds; only
	// the legacy-provenance assertion, which would be false, does not.
	//
	// RENUMBERED from 0100 at merge — the FOURTH stream to claim that
	// number, each correct when it was written. Only the merge sees it.
	//
	// 105: shared/0105_predict_llm_permission.sql, the single default-mode
	// grant behind POST /elitea_core/predict_llm/prompt_lib/{projectID} (#194).
	// Nothing in this corpus granted `models.applications.predict.post` before
	// it, so the route it gates would have shipped registered and
	// 403-for-everyone.
	//
	// It is the first grant file here whose default-mode split reaches VIEWER,
	// and that is not a widening invented for the port: the legacy runtime's own
	// predict_llm.py declares recommended_roles viewer=True in DEFAULT_MODE and
	// viewer=False in ADMINISTRATION_MODE, and testdata/postgres/legacy-rbac-matrix.json
	// carries the same asymmetry. Only the default mode is delivered, because
	// only the default-mode route exists.
	//
	// Like 0102 and 0104 it grants centrally AND delivers the same string to
	// the projects that carry their own permission rows, because the central
	// set is discarded wholesale for those callers — see shared/0090's header
	// and migrations/project_override_reconciliation_test.go.
	//
	// 106: shared/0106_deepwiki_permissions.sql, the two default-mode grants
	// behind the DeepWiki facade (ADR-0022 phase P2). It is the SECOND file
	// here — after 0104 — whose strings are chosen rather than recovered, and
	// for a sharper reason than 0104's: the legacy `deepwiki_plugin` declares
	// no permissions at all. It has no `api/` package and no `check_api` call;
	// its five routes were reached by the legacy provider hub over mTLS and
	// authorised by the HOP. There is nothing in the legacy catalogue to
	// transcribe, so the legacy-provenance assertion would be false here for
	// the same reason it is false for 0104. The grant gate still binds.
	//
	// The split is read/generate, not read/write: a viewer may see capacity and
	// follow a running generation, and may not start one or cancel someone
	// else's. Like 0102, 0104 and 0105 it grants centrally AND delivers to the
	// projects carrying their own permission rows.
	//
	// 107: shared/0107_provider_admitted_revisions.sql, the provider ADMISSION
	// plane (ADR-0012 phase P3). It is the storage the three service-descriptor
	// routes had been refusing for want of, and it is the first file here that
	// creates a whole schema rather than granting into an existing one.
	//
	// Two of its constraints are the architecture rather than hygiene:
	// UNIQUE (project_id, provider_id) WHERE status = 'active' makes "which
	// manifest is this deployment running" answerable, and
	// CHECK (status <> 'active' OR overlay_revision IS NOT NULL) is ADR-0012's
	// "a missing overlay policy fails admission" written where Go cannot
	// bypass it — this deployment can record and show a provider and
	// physically cannot activate one.
	//
	// It claims no legacy-owned table. Every name is new, in a new schema, so
	// it cannot collide with a seeded fixture at 42P07 the way three earlier
	// migrations did.
	//
	// 108: shared/0108_inventory_permissions.sql, the two default-mode grants
	// behind the Inventory facade — the SECOND provider, and ADR-0012's
	// falsification test for the runner generalisation. It is the third file
	// here whose strings are chosen rather than recovered, for 0106's reason:
	// the legacy inventory_plugin has no api/ package and no check_api call,
	// so the legacy catalogue has nothing to transcribe.
	//
	// Its grant blocks are 0106's with two strings substituted, copied rather
	// than factored out: each migration names the permissions it grants
	// inline, and a shared procedure would put them somewhere a reader of that
	// migration cannot see.
	// 109: shared/0109_provider_policy_overlay.sql, which lifts the refusal 0107
	// wrote into the schema. 0107's CHECK — `status <> 'active' OR
	// overlay_revision IS NOT NULL` — made activation impossible because nothing
	// could issue an overlay, and `overlay_revision` was a free TEXT column with
	// nothing behind it: any string satisfied the CHECK, so a constraint reading
	// as "activation requires a reviewed policy" really said "requires a
	// non-empty string". This file adds provider_policy_overlay (insert-only,
	// keyed on 'lpo_' || left(sha256(canonical body), 32), bound to the
	// published manifest it was reviewed against) and the FOREIGN KEY that makes
	// the reference true.
	//
	// It records `created_by` and `approved_by` and deliberately does NOT
	// enforce that they differ. The specification's creator-≠-approver rule is
	// right for a reviewed deployment and would make activation impossible on
	// every single-operator one — the standalone stack, an evaluation install, a
	// laptop — turning "cannot activate, no overlay issuer" into "cannot
	// activate, no second operator". The columns are recorded so that
	// enforcement is later a policy decision rather than a migration over live
	// rows. The file's header carries the full argument.
	//
	// It also grants `provider_hub.descriptor.activate` to the
	// administration-mode super_admin and admin — a NEW string, not a reuse of
	// `.register`, because every facade registrar files a registration at boot
	// while activation is the switch that lets agents call the provider.
	//
	// 110: shared/0110_branding_permission.sql, the one administration-mode
	// grant behind the admin Branding surface (ADR-0024 decision 5):
	// `configuration.branding` to super_admin and admin, the holder set of
	// every other central configuration grant. Chosen rather than recovered:
	// white-labeling is net-new, so the legacy catalogue has no string for
	// it. A new file for 0082's reason — 0060 returns early on any configured
	// deployment, and migrations are checksum-immutable.
	// 111: shared/0111_default_project_roles_and_bootstrap_account.sql, two
	// repairs to rows the BOOTSTRAP schema hand-writes and nothing else does.
	// "Default Project" (id 1) got none of the four project roles every
	// provisioned project gets, so nobody could be made a member of the
	// shared/AI project and it appeared in no switcher. And the pre-seeded
	// `dev@elitea.ai` account held `administration|admin` while holding no
	// identity-provider link: it cannot sign in, but the OIDC path adopts an
	// existing account BY E-MAIL, so anyone who obtained that address became a
	// global administrator on first login. The revoke is fenced on the account
	// still being the untouched seed, so an adopted one keeps its roles. It
	// grants no permission string, so no grant ledger moves.
	//
	//
	// 112: shared/0112_governance_config_egress_allowlist.sql, which widens
	// 0093's `governance_config_type_known` CHECK with `egress_allowlist` — the
	// LLM gateway's egress policy, which until now had one authoring surface:
	// the GATEWAY_EGRESS_ALLOWLIST environment variable in the chart. An
	// on-premise model endpoint therefore needed a chart edit and a pod restart.
	// A new file for 0093's reason: migrations are checksum-immutable, so the
	// value set is widened by REPLACING the constraint rather than by editing
	// the file that added it.
	//
	// It was written as 0111 and renumbered when 0111 was taken by the
	// default-project repair above; both authors were correct against a main
	// whose head was 0110. LoadManifest sorts by version and Head() reads the
	// last entry.
	//
	// 113: shared/0113_role_definition_permissions.sql, the three
	// administration-mode grants behind role create, rename and delete (gap
	// G9): `configuration.roles.roles.create`, `.edit` and `.delete` to
	// super_admin, admin and system.
	//
	// Recovered rather than chosen, unlike 106, 108 and 110: all three strings
	// are the `permissions` lists of legacy/plugins/admin/api/v2/roles.py, and
	// all three are already in testdata/postgres/legacy-rbac-matrix.json's
	// catalogue. 0068 and 0085 granted the fourth string of that group,
	// `.view`, and left the three writes to no migration at all — which is the
	// exact shape router_permission_grant_gate_test.go was written for. The
	// routes that need them ship in the same change, so the gate never sees a
	// window in which they are ungranted.
	//
	// A new file for 0110's reason: 0060 returns early on any configured
	// deployment, and migrations are checksum-immutable.
	//
	// Written as 0111 and renumbered at merge: 0111 and 0112 were taken above.
	//
	// 114: shared/0114_toolkit_type_policy.sql, the store behind the new
	// `Admin › Toolkits` page: centry.toolkit_type_policy (one deployment-wide
	// decision per toolkit type — enabled, disabled, or restricted to granted
	// projects — with a required reason and a recorded decider) and
	// centry.toolkit_type_project_grant (the per-project exception, in either
	// direction, cascading off the policy row).
	//
	// BOTH TABLES RECORD DEVIATIONS ONLY. There is no bootstrap INSERT, and an
	// empty pair of tables serves the FULL default catalogue. An allow-list
	// seeded at install would make a fresh deployment offer no toolkit at all,
	// and the failure would read as a broken catalogue rather than a missing
	// seed.
	//
	// It also grants `toolkit_catalogue.type.manage` to the administration-mode
	// super_admin, admin and system. A NEW string, CHOSEN rather than recovered
	// — the legacy platform has no add-or-remove-a-type surface, so there is no
	// legacy declaration to transcribe — and deliberately not a reuse of
	// `runtime.plugins`: that grant already reaches the guardrails deny-list
	// editor, which stops a type WORKING, while this decides what the product
	// OFFERS and to which projects.
	//
	// A new file for 0110's reason: 0060 returns early on any configured
	// deployment, and migrations are checksum-immutable.
	//
	// 0115 (WP16, issues #340/#616) admits the worker's fourth capability,
	// `toolkit.call_tool.v1`, into the kernel's capability allowlists so a
	// single toolkit tool can run on the existing runtime plane. The producer
	// in elitea-main is a follow-up; the acceptance lands first so the
	// worker's manifest and the kernel agree on the capability name.
	//
	// 116: shared/0116_evaluation_dataset_run_permissions.sql, the six
	// default-mode grants Agent Evaluation slice 2 needs — the dataset CRUD
	// four plus `run.read` and `run.create`. It is the RBAC half of the slice;
	// the tables are tenant/0132.
	//
	// It is the SECOND file here, after 0104, to seed permissions the legacy
	// catalogue does not declare, and for the same verified reason: Agent
	// Evaluation is not in the plugin corpus this repository carries. The
	// search was repeated for this slice rather than inherited — `eval_dataset`,
	// `eval_run`, `eval_result`, `eval_suite` and `eval_dimension` across
	// legacy/plugins/* and legacy/centry/*/plugins/* return only three vestiges
	// of a feature that was planned and never built. So the names come from the
	// product's own UI constants and the routes gate through exported
	// constants rather than router.go's `projectPermission` helper. The grant
	// gate still binds; only the legacy-provenance assertion, which would be
	// false, does not.
	//
	// `run.delete`, `suite.*` and `human_score.*` are declared by the reference
	// and NOT granted here, because this slice serves no route for them: a
	// grant nothing gates is a string nothing would notice was misspelled.
	//
	// A new file for 0110's reason: 0060 returns early on any configured
	// deployment, and migrations are checksum-immutable.
	//
	// RENUMBERED from 0115 at merge — 0115 was free when it was written and the
	// toolkit call-tool capability above claimed it first. 0102, 0103 and 0104
	// carry the same note for the same reason: two streams each correctly claim
	// the next free number, and only the merge can see the collision.
	// 117: shared/0117_browser_sessions.sql, the server-side browser session
	// table. The `elitea_session` cookie used to be a self-contained signed
	// token, so nothing on the server knew a session existed: logout only
	// deleted the browser's copy, there was no idle deadline, and SAML single
	// logout had no session index to name. The row is now the session and the
	// cookie carries only its opaque id.
	//
	// It lives in `elitea_auth`, beside 0095's identity providers and 0096's
	// SCIM tables, and it takes NO foreign key to `auth_core__user`: that table
	// belongs to the legacy runtime, and a shared migration that claims it
	// breaks the repository seeds.
	//
	// 118: shared/0118_artifact_bucket_permissions.sql, the per-bucket access
	// list the artifacts plugin calls `bucket_permissions`, plus the two
	// default-mode grants its routes gate on
	// (`configuration.artifacts.s3_credentials.view` and `.edit`).
	//
	// TWO CONCERNS IN ONE FILE, like 0072. The table and the grants are one
	// feature: the routes that read and write the table are gated on strings no
	// file in this corpus grants, so shipping the table without the grants
	// leaves every ACL route answering 403 on a clean database — the class
	// internal/api/router_permission_grant_gate_test.go names. Splitting them
	// would take two numbers for one indivisible change.
	//
	// A new file for 0110's reason: 0060 returns early on any configured
	// deployment, and migrations are checksum-immutable.
	//
	// 119: shared/0119_tool_call_records.sql, the durable per-tool-call record
	// the Analytics Tools tab is built on. Two producers write it — the
	// explicit tool run (toolkit.call_tool.v1, whose execution_jobs row carries
	// a project but neither toolkit id nor tool name) and the agent turn's
	// tool-call trace step (which carries a tool name but no toolkit id, and
	// covers chat turns only). Either one alone under-reports by an unknown
	// factor, which is why issue 618 stayed refused until a table existed.
	//
	// It is SHARED rather than tenant for the three reasons the analytics
	// header gives: one project column, one clock, one statement. Nothing is
	// backfilled — a window ending before this migration was applied is
	// reported unavailable, and the read finds that moment in
	// elitea_runtime.schema_migrations.
	//
	// It took 119 rather than 118 because the artifact-ACL package above ran
	// concurrently off the same base and 0118 was reserved for it at dispatch,
	// so the two streams could not both claim the next free number and discover
	// it only at merge — the collision 0102, 0103, 0104 and 0115 each carry a
	// note about. Both numbers are used, and the reservation worked.
	//
	// 120: shared/0120_application_task_status_permission.sql, the one
	// default-mode grant the restored `application_task` GET needs
	// (`models.applications.task.get`, issue 254 P2). 0068 transcribed the
	// legacy default-mode matrix for the routes that EXISTED then;
	// application_task had been deleted by #126, so its read string had no gate
	// to reach and was left out while its sibling
	// `models.applications.task.delete` went in. A new file for 0116's reason:
	// 0068 is checksum-immutable and 0060 returns early on any configured
	// deployment.
	//
	// 121: shared/0121_bulk_invite_permissions.sql, the two administration-mode
	// grants the cross-project bulk membership invite needs
	// (`invites.bulkusers`, `invites.bulkprojects`, issue 247). The legacy runtime declares
	// both on the two console pages that route replaces, so the strings are
	// parity rather than a new policy, and the route would answer 403 on a
	// clean database without them. A new file for 0120's reason: 0082 is
	// checksum-immutable and 0060 returns early on any configured deployment.
	//
	// 122: shared/0122_webhooks_and_deliveries.sql, the `webhooks` table
	// #876's first half shipped a repository and five routes against but no
	// migration ever created (router.go said so explicitly), plus
	// `webhook_deliveries`, the delivery log #876's second half adds when it
	// wires the Dispatcher to real producers. No new permission grant: every
	// route reuses the `configurations.configuration*` strings 0072 already
	// grants, so this file has no shared-permission sibling of its own kind
	// — it IS the shared file, for a table rather than a grant.
	//
	// 123: shared/0123_webhook_delivery_blocked_status.sql, the SSRF-hardening
	// follow-up's third delivery outcome — a destination the new
	// DestinationGuard refuses to dial (loopback, private, link-local or
	// metadata) is logged 'blocked', distinct from 'failed' because it is
	// never retried. DROP + ADD CONSTRAINT on 0122's CHECK, since 0122 is
	// checksum-immutable.
	//
	// 124: shared/0124_pipeline_runs.sql, the tracking table that lets
	// execution.SettlementService's new AfterSettle hook report
	// pipeline.run.succeeded/failed once a pipeline run's claim-fence
	// settlement commits — the two catalogue events #876 declared but left
	// unwired because the settlement engine itself carries no notion of
	// "this execution is a pipeline run". See the file's own header for why
	// this lives outside elitea_runtime's claim-fence tables entirely.
	//
	// 125: shared/0125_token_lifecycle.sql, the per-token side row the
	// personal-access-token expiry notice needs: `issued_at` (so a key whose
	// WHOLE lifetime is under a day is not warned about the moment it is
	// minted) and `notified_for_expires` (the dedupe mark, in a place the
	// notification's own recipient cannot delete). The legacy runtime owns
	// auth_core__token, so this is a side table, the same shape and for the
	// same reason as 0071.
	//
	// 126: shared/0126_agent_admission_reservations.sql, the durable slot
	// marker for two-phase agent admission (#965). A start reserves its slot in
	// a short synchronous-commit-off transaction, then materializes the
	// execution rows in a second one. This table holds the reservation; a
	// BEFORE INSERT guard trigger recomputes the live cap and raises typed
	// codes E9650, E9651 and E9652. A background reaper reclaims a slot a
	// start leaks between the two commits.
	//
	// Feature migrations 127 through 133 retain their SQL bytes.
	// Reconcile existing rehearsal ledgers before deployment.
	//
	// 134: shared/0134_scim_user_name_parts.sql, the SCIM name.givenName,
	// name.familyName and name.formatted, stored on the SCIM side table so a
	// GET answers with what the identity provider sent and Entra ID converges
	// instead of re-PATCHing the name (and overwriting the display name) on
	// every provisioning cycle.
	//
	// 135: shared/0135_scim_clients.sql, the dedicated SCIM client
	// credentials. SCIM stops accepting personal access tokens; it accepts a
	// bearer secret or an OAuth2 client-credentials access token from these
	// two tables. Only SHA-256 hashes of the secrets are stored.
	//
	// 136: shared/0136_project_settings_permission_and_dead_permissions.sql,
	// `models.project_settings.edit` for the default-mode admin (the project
	// name/description/icon writes, #6789) with its per-project override
	// delivery, and the removal of permission strings no code checks (#6874).
	//
	// 137: shared/0137_attachment_extractions.sql, the sidecar for extracted
	// chat attachment text: one row per stored object with the text, the
	// page/section/sheet map and the extractor version, deleted with its
	// object. No new permission: only the claim-authorized runtime content
	// route reads or writes it.
	//
	// 138: shared/0138_attachment_extraction_source_digest.sql, the SHA-256
	// of the bytes an extraction was made from, so a byte-identical
	// re-upload (the chat client uploads the file again with every message)
	// finds the filed extraction. No new permission.
	//
	// 139: shared/0139_gateway_request_log_credential_owner_and_cache_tokens.sql,
	// three columns on gateway.llm_request_logs: who owns the credential that
	// served a request (project or platform, legacy issue 6709) and the
	// provider's cache-read and cache-write token counts. No new permission.
	//
	// 140: shared/0140_execution_trigger_origin.sql, how a runtime execution
	// started (manual, api, schedule, webhook, index), so the analytics
	// active-user reads stop counting a person for an unattended run (legacy
	// issues 6802 and 6881). No request-log index: the runner applies every
	// pending file in one transaction, and a build there would hold the
	// execution_jobs lock. No new permission.
	//
	// 141: shared/0141_native_auth.sql, native authorization for registered
	// public clients (ADR-0025 WP2): the native_clients DB layer, the
	// authorization requests, the device registry (one row per refresh-token
	// family, anchored on an auth_core__token row with uuid NULL), hashed
	// refresh and access tokens with the sealed re-delivery successor, and the
	// `configuration.native_clients` administration grant. 139 and 140 are
	// main's (landed while this branch was open).
	//
	// 143: shared/0143_native_client_min_version.sql, a registered native
	// client's own minimum version (ADR-0025 WP4), which can only raise the
	// `native_client_policy` section's deployment-wide minimum. No new
	// permission: `configuration.native_clients` (0141) guards both. 142 is
	// unused (reserved for a device-registry file WP3 folded into 0141).
	//
	// 144: shared/0144_notification_sync.sql, incremental sync for
	// notifications (ADR-0025 WP6): a trigger-maintained `sync_at` stamp on
	// centry.notifications (backfilled from updated_at/created_at, never on
	// the wire) with a (user_id, sync_at, id) index, and
	// centry.notification_tombstones filled by an AFTER DELETE trigger. No
	// permission. Guarded on centry.notifications for bare databases.
	// Code authority, workspace, broker, debug, and saved source require 0145 through 0152.
	// Their SQL bytes remain unchanged after incoming history claims the former slots.
	// HTTP schema remains inactive until its runtime gate is enabled.
	//
	// 153: shared/0153_form_auth_state.sql, the Form graph's sign-in state off
	// Redis: elitea_auth.form_sessions, form_login_transactions and
	// browser_attempt_windows (bytea records, expiry read on every access,
	// swept by elitea-scheduler's authstateretention). No permission.
	//
	// 154: shared/0154_agent_stop_question_author.sql, the question author a
	// chat stop removed, so a repeated stop by that author still replays
	// (client contract 1.3). Nullable, no backfill, no permission.
	//
	// 155: shared/0155_local_turn_executions.sql, the execution of a desktop
	// local turn (ADR-0029 decision 5c, client contract 1.5): the id the /llm
	// edge keeps, its project/actor/conversation binding, its 24 h deadline
	// and its one commit. No permission (`models.chat.messages.create`).
	//
	// 156: shared/0156_remote_toolkit_execute_permission.sql, the default-mode
	// grant of `models.applications.tool.execute` to admin, editor and viewer
	// (ADR-0029 decision 5b, the desktop's remote toolkit call), with its
	// per-project override block.
	//
	// 157: shared/0157_execution_interrupts.sql, the per-interrupt HITL
	// decision ledger (execution_interrupts, its per-response revision row
	// and audit; fanout-interrupt-decisions-v1 §5). New tables only, no
	// backfill, no permission; unwired until Wave 2.
	//
	// 158: shared/0158_social_feedbacks_project.sql, the legacy shared
	// centry.social_feedbacks table (created if absent) with a nullable
	// project_id and two indexes. No tenant table, no permission.
	//
	// 159: shared/0159_callback_token_grants.sql, what a provider callback
	// token was minted for (elitea_identity.callback_token_grant: provider,
	// tool, project, invoking toolkit, source toolkits), read by the
	// Inventory investigate source-tool gate on test_tool. No permission.
	//
	// 160: shared/0160_vector_claim_tokens.sql, the per-claim worker token
	// for elitea-vector (ADR-0031 decision 1): the SHA-256 of the bearer, its
	// claim, execution, resource project, actor, sources and expiry. Liveness
	// is read from the claim and the execution, never written. No permission.
	//
	// 161: shared/0161_project_deletions_journal.sql, the cleanup journal
	// (centry.project_deletions) a project delete writes in the transaction
	// that removes the project row, and that a reconciler drains (#1211). No
	// tenant table, no permission.
	//
	// 162: shared/0162_index_registry.sql, the index registry of the Rust
	// indexing runtime (ADR-0031 V1, ADR-0030 decision 2):
	// elitea_runtime.index_registry (state, history, counts, skips, embedding
	// stamp, run fence, tombstone) and index_registry_documents (one
	// document_key/version per indexed document). New tables only, nothing
	// migrated from index_meta, no permission.
	//
	// 163: shared/0163_toolkit_deletions_journal.sql, the cleanup journal
	// (centry.toolkit_deletions) a toolkit delete writes in the transaction
	// that removes the toolkit row when its type belongs to an application
	// engine that keeps data per toolkit (Inventory's graph), and that a
	// reconciler drains over the engine's platform gRPC service (#1244). No
	// tenant table, no permission, no data migrated.
	//
	// 164: shared/0164_index_registry_totals.sql, the index's totals on the
	// registry row (index_registry.total_documents, total_chunks; ADR-0030
	// I1). The worker's result frame is bounded, so index_registry_documents
	// is a bounded subset and cannot be summed for the list; the worker
	// reports the whole index's totals and Main stores them. Two columns with
	// DEFAULT 0, nothing migrated, no permission.
	//
	// 165: shared/0165_mcp_prebuilt_token_url.sql, the operator-pinned OAuth
	// token endpoint of a pre-built MCP catalogue entry (one text column,
	// DEFAULT ''), the only endpoint a catalogue entry's client secret may be
	// released to when the entry's URL is a template. No permission, no data.
	//
	// 166: shared/0166_vector_claim_tokens_memory_source.sql, the check on
	// elitea_runtime.vector_claim_tokens.allowed_sources admits the `memory`
	// source; execution_jobs and vector_claim_tokens get memory_toolkit_ids,
	// and elitea_runtime.memory_conversation_taints is created (worker unit
	// M9). No data, no permission.
	//
	// 167: shared/0167_workspace_handoffs.sql, the ownership row of a desktop
	// to cloud handoff (elitea_runtime.workspace_handoffs, ADR-0034 decision
	// 7). No foreign key, no permission, no data.
	//
	// 168: shared/0168_workspace_store.sql, the workspace store's refs and
	// segment log (elitea_runtime.workspace_refs, workspace_segments) and the
	// `workspace` bucket type (ADR-0034 decisions 2 and 3). No foreign key, no
	// permission, no data.
	//
	// 169: shared/0169_egress_run_summaries.sql, elitea_runtime.egress_run_summaries,
	// the egress proxy's per-turn audit summaries (one row per execution and
	// proxy replica), shared by every Main replica so a turn yields one audit
	// event and a Main restart loses nothing (ADR-0034 decision 9). A new
	// table, no data, no permission.
	//
	// 170: shared/0170_execution_admission_cap_4096.sql, the durable admission
	// hard ceiling rises from 1024 to 4096 per capability (#966): the CHECKs on
	// execution_admission_policies.max_outstanding and
	// agent_admission_reservations.configured_max. No data, no permission.
	//
	// 171: shared/0171_provider_origin_grpcs.sql, the CHECK on
	// provider_hub.provider_origin_registration.origin admits grpcs://host:port,
	// the gRPC listener the facades' registrar now records (#1359). No data,
	// no permission.
	//
	// 172: shared/0172_retire_legacy_admin_section_permissions.sql, the removal
	// of `configuration.roles` and `projects.projects`, two legacy admin
	// section names no code checks (the same rule as 0136). No new permission.
	//
	// 173: shared/0173_platform_routines.sql, elitea_runtime.platform_routines,
	// the registry of the Go platform's recurring routines that the admin
	// Schedules tab edits (#1369). A new table, no data, no permission.
	//
	// 174: shared/0174_gateway_metered_operations.sql, gateway.metered_operation_prices
	// (seeded) and the operation, units and unit columns on llm_usage_events
	// and llm_request_logs, plus cost_usd on the request log (#1238). No
	// permission.
	//
	// 175: shared/0175_platform_routine_leases.sql, the lease_token,
	// lease_holder and lease_expires_at columns on
	// elitea_runtime.platform_routines: a routine pass holds a fenced lease on
	// its row for as long as it runs (#1414). No data, no permission.
	//
	// 176: shared/0176_workspace_handoff_rest_pending.sql, the rest_pending
	// column on elitea_runtime.workspace_handoffs: a release that left cloud
	// turns not taken lets the owner's desktop take the rest back within the
	// return grace (#1187). No data, no permission.
	//
	// 177: shared/0177_workspace_turn_changes.sql, the workspace_turn_changes
	// and workspace_change_diffs tables in elitea_runtime: the files each
	// cloud turn changed, which the worker records after it publishes, for
	// the web Files changed view (#1187). No data, no permission.
	//
	// 178: shared/0178_execution_steering_messages.sql, the
	// elitea_runtime.execution_steering_messages queue: user messages sent
	// while a cloud turn runs, injected by the worker at its next safe point.
	// No data, no permission.
	//
	// 179: shared/0179_workspace_handoff_forge_credential.sql, the
	// forge_credential column on elitea_runtime.workspace_handoffs: the
	// GitHub or GitLab configuration reference (never a secret) a cloud turn
	// pushes and opens pull (merge) requests through (ADR-0034 decision 10,
	// amended). No data, no permission.
	//
	// 180: shared/0180_credential_governance_profile.sql, the immutable
	// elitea_identity.credential_policy_revisions and the per-execution
	// elitea_runtime.execution_admission_profiles pin (ADR-0039, #1111).
	// Both empty while the governance flag is off. No data, no permission.
	//
	// 181: shared/0181_agent_identity_mandates.sql, the
	// elitea_identity.agent_identity_bindings, delegations (metadata only)
	// and mandates, with the approver != proposer CHECKs and a unique index on
	// non-revoked bindings per (tenant project, version, digest) (#1112).
	// Grants the four models.agent_identity.* permissions to
	// administration-mode super_admin and admin.
	//
	// 182: shared/0182_secret_write_ledger.sql, the governed SecretStore
	// staged-write ledger (elitea_identity.secret_write_ledger): a crashed
	// backend write is swept and its version retired (#1113). No data, no
	// permission.
	//
	// 183: shared/0183_security_audit_outbox.sql, the durable security audit
	// outbox (#1114): per-partition hash-chain heads, the transactional
	// outbox and the append-only elitea_identity.security_audit_events. No
	// data, no permission.
	//
	// 184: shared/0184_credential_grants.sql, the credential grant model
	// (#1116): elitea_identity.target_bindings, credential_references,
	// agent_toolkit_bindings and credential_use_grants, with the approver !=
	// proposer CHECK and a unique index on non-revoked grants per (agent
	// binding, toolkit, credential reference, target). No data; the five
	// models.credentials.governed.* permissions are granted to no role.
	//
	// 185: shared/0185_entra_delegation_custody.sql, the encrypted assertion
	// columns on elitea_identity.delegations, elitea_identity.signin_assertions
	// and elitea_identity.credential_authorization_requirements (#1117). No
	// data, no permission.
	//
	// 186: shared/0186_external_agent_identities.sql, the
	// elitea_identity.external_agent_identities and agent_sessions tables,
	// the bindings' foreign key to their external identity, and the
	// models.agent_identity.external.manage grant to administration-mode
	// super_admin and admin (#1151).
	//
	// 187: shared/0187_execution_security_contexts.sql, the immutable
	// ExecutionSecurityContextV1 bytes and digest of each governed execution
	// (#1115), written in its admission transaction and served to the
	// governed worker under its claim. No data, no permission.
	//
	// 188: shared/0188_credential_redemptions.sql, the credential broker's
	// elitea_runtime.bound_tool_invocations, credential_redemptions and
	// execution_agent_sessions (#1118): immutable rows, written only by a
	// governed process. The material is never stored. No data, no
	// permission.
	//
	// 190: shared/0190_provider_oauth_grants.sql, provider delegated OAuth
	// custody (elitea_identity.provider_oauth_grants), the consent states and
	// elitea_runtime.credential_refresh_leases (#1121). Written only by a
	// governed process. No token in plaintext. No data, no permission.
	//
	// 191: shared/0191_agent_identity_reconcile.sql, the reconcile loop's
	// elitea_identity.agent_identity_provider_health (pass lease and outage
	// state per provider) and external_identity_drift_findings (#1154). No
	// data, no permission.
	//
	// 193: shared/0193_credential_reference_lifecycle.sql, the stager,
	// activator and migration source of credential references (#1124).
	// Nullable columns only; 0192 is claimed by another branch. No data, no
	// permission.
	//
	// 194: shared/0194_execution_suspensions.sql, the kill switch
	// (elitea_runtime.execution_suspensions, agent_execution_jobs
	// .application_id) and the safety.suspend grant to platform and project
	// admins (ADR-0041 decision 1, #1493). No data.
	//
	// 195: shared/0195_retention_policy.sql, retention policy per data class,
	// legal holds and the conversation attachment cleanup journal (ADR-0042
	// decision 4, #1495). Seeds the platform defaults (today's behaviour) and
	// grants retention.manage and legal_hold.manage to super_admin and admin.
	//
	// 196: shared/0196_audit_export.sql, the SIEM audit export's id cursor
	// (elitea_runtime.audit_export_cursors) and dead-letter list
	// (audit_export_dead_letters), one position per (stream, sink), and
	// centry.audit_events.export_txid so the relay reads in commit order
	// (#1494). No data, no permission.
	//
	// 197: shared/0197_command_outbox_refusal.sql, the refusal a command Main
	// can never prepare settles its run with (command_outbox.refusal_code and
	// refusal_message, CHECK added NOT VALID): a worker egress allowlist that
	// cannot be assembled (ADR-0044 decision 2, #1490). The row's deadline is
	// moved to now, so the existing deadline retirement settles it; no
	// retirement or terminal error code is added. No data, no permission.
	//
	// 198: shared/0198_agent_releases.sql, immutable digest-addressed agent
	// releases with toolkit pins (elitea_lifecycle.application_releases, an
	// UPDATE trigger keeps them immutable), the published-release pointer
	// (application_release_heads) and draft revisions (version_revisions)
	// (ADR-0040 decision 2, #1492). It depends on no other schema. No data,
	// no permission.
	//
	// 199: shared/0199_agent_execution_release.sql,
	// agent_execution_jobs.release_id, the release a run executed (ADR-0040
	// decision 2, #1492). No data, no permission.
	//
	// 200: shared/0200_browser_session_lifecycle.sql, the session records of
	// ADR-0042 decision 5 (#1496): browser_sessions.ref (a non-secret session
	// reference), ended_at and end_reason, and the audit relay's marks.
	// Existing rows are marked audited; no permission.
	//
	// 201: shared/0201_execution_run_safety.sql, what admission records for
	// the runtime safety controls (#1496, #1498): execution_jobs.toolkit_types
	// (a toolkit_type suspension cancels in-flight runs), browser_session_ref,
	// run_started_at (the whole-run wall cap) and cancel_reason (cap_reached).
	// Nullable columns only. No data, no permission.
	//
	// 202: shared/0202_execution_interrupt_wakes.sql, park and wake for the
	// per-interrupt decision ledger (fanout-interrupt-decisions v1.1 §8): the
	// park columns on execution_interrupt_responses and
	// elitea_runtime.execution_interrupt_wakes with the partial unique index
	// "one active continuation per response", and the open-card index a new
	// turn supersedes through. No data, no permission.
	//
	// 203: shared/0203_release_gates.sql, the evaluation release gate of
	// ADR-0040 decision 4 (#1497): elitea_lifecycle.release_gate_suites
	// (gate suite config, one regression suite per agent),
	// release_gates (an UPDATE trigger writes the outcome and the override
	// once) and release_gate_runs. No data, no permission.
	//
	// 204: shared/0204_agent_lifecycle_governance.sql, the agent registry,
	// change requests with maker-checker approvals (a CHECK refuses an
	// approver who is the proposer), attestations and the backfill marker
	// (ADR-0040 decisions 1, 3, 5 and 6, #1497). Backfills a registry row per
	// application (medium; low in a personal project) and a legacy_unreviewed
	// change request per published version. Grants
	// models.applications.governance to super_admin, admin and the project
	// admin, and lifecycle.attestations.write and lifecycle.registry.mark_due
	// to the project admin.
	//
	// 205: shared/0205_run_steps.sql, the step records of a run (ADR-0042
	// decisions 1 and 2, #1499): elitea_runtime.run_step_heads (the per-run
	// chain head and its anchor) and run_steps (append-only by trigger,
	// hash-chained per run, content by digest and object key, export_txid
	// for the audit export). Seeds the step_content and step_record platform
	// retention rows (keep forever) and grants runs.evidence.read to
	// super_admin, admin and the project admin.
	//
	// 206: shared/0206_audit_events_chain.sql, centry.audit_events chained
	// from now on (ADR-0042 decision 3, #1499): the side table
	// elitea_runtime.audit_events_chain (one link per row; no column or index
	// on the audit table, so no full scan under lock),
	// elitea_runtime.audit_events_chain_heads (head lock and retention prune
	// anchor), the canonical-form function, the AFTER INSERT chain trigger
	// and an append-only UPDATE guard on chained rows. No data apart from the
	// head row, no permission.
	//
	// 207: shared/0207_connector_approval.sql, default-deny catalogue mode
	// and connector approval (ADR-0044 decision 1, #1501):
	// centry.connector_requests (four eyes by CHECK), the
	// CONNECTOR_NOT_APPROVED outbox refusal code, the `connector`
	// attestation subject, and connector.approve for super_admin and admin.
	//
	// 208: shared/0208_credential_inventory.sql, the evidence for credential
	// and access review (ADR-0044 decision 5, #1501):
	// elitea_identity.credential_last_use (hourly-coalesced last use per
	// credential), elitea_identity.credential_review_state (first seen,
	// flagged, notified, revoked) and
	// elitea_lifecycle.permission_trimming_candidates (what the weekly
	// routine notified). Grants credentials.inventory.read and
	// credentials.inventory.manage to super_admin and admin, and
	// agents.trimming.manage to the project admin.
	//
	// 209: shared/0209_entitlement_export.sql, the entitlement export
	// permission (ADR-0044 decision 5, #1501): grants entitlements.export to
	// super_admin and admin in the administration mode. No table.
	//
	// 210: shared/0210_remote_agent_assertions.sql, one-time use of inbound
	// delegation assertions (ADR-0044 decision 4, #1501):
	// elitea_identity.remote_agent_assertion_replays (issuer, jti, expiry).
	// No data, no permission.
	//
	// 211: shared/0211_approval_ledger.sql, the approval decision ledger and
	// unattended runs (ADR-0041 decision 5, #1491):
	// elitea_runtime.approval_ledger (one append-only row per pause, decision,
	// timeout and close, mirrored to the security audit outbox),
	// unattended_run_policies, unattended_approval_settings and
	// unattended_approval_actions, two new execution_jobs cancel reasons, and
	// the platform-decider flags of a 0157 card and its audit row
	// (execution_interrupts.decided_by_system,
	// execution_interrupt_audit.system_actor). No data, no permission.
	//
	// 212: shared/0212_run_caps.sql, per-run caps and the cap override
	// (ADR-0041 decision 3, #1498): execution_jobs.run_caps (the run's
	// effective caps) and cancel_cap (max_wall_seconds or max_spend), and
	// elitea_runtime.run_cap_overrides (one grant per stopped response,
	// consumed by the conversation's next run, lapsed_at for one that
	// expired unused), and the spend routine's index
	// idx_llm_request_logs_execution_time. Grants safety.override_cap to
	// super_admin and admin in the administration mode and to the project
	// admin.
	//
	// 213: shared/0213_agent_circuit_breaker.sql, the agent circuit breaker
	// (ADR-0041 decision 2, #1498): elitea_runtime.agent_breaker_runs (the
	// breaker's window of ended agent runs), the partial index
	// execution_jobs_agent_settled, execution_suspensions.detail and the
	// two-person resume approval columns, and
	// agent_registry.circuit_breaker (the per-agent override). No data, no
	// permission.
	//
	// 214: shared/0214_guardrail_pipeline.sql, the gateway guardrail pipeline
	// (ADR-0043 decision 1, #1500): `guardrail` joins the type check of
	// gateway.governance_config, and gateway.guardrail_verdicts holds one
	// verdict per detector per request (no content). No data, no permission.
	//
	// 216: shared/0216_platform_preamble_revisions.sql, the platform
	// preamble's revision history (ADR-0043 decision 3, #1500):
	// elitea_runtime.platform_preamble_revisions (one append-only row per
	// save that changes the text, with its sha256, author and the mirrored
	// security audit event). No data, no permission.
	//
	// 217: shared/0217_guardrail_cloud_detector_types.sql, room for the
	// cloud classifier detector types (ADR-0043 decision 1, #1500):
	// gateway.guardrail_verdicts.detector_type becomes VARCHAR(32), so
	// azure_content_safety and bedrock_guardrails are recorded whole. No
	// data, no permission.
	//
	// 218: shared/0218_agent_continuation_paused_writer.sql, the paused
	// writer a continuation re-enters (FU-269): nullable
	// paused_execution_id and paused_generation on
	// elitea_runtime.agent_execution_jobs, written once by the admitting
	// transaction and served on the claim receipt. No data, no permission.
	//
	// 219: shared/0219_provider_oauth_grant_api_base.sql, the Atlassian 3LO
	// API base of a provider grant (ADR-0039, #1464): nullable
	// provider_oauth_grants.api_base_url, resolved once at consent. No data,
	// no permission.
	//
	// 220: shared/0220_credential_reference_rotation.sql, a pending secret
	// rotation on a credential reference (ADR-0039, #1505): nullable
	// rotation_locator, rotation_generation, rotation_staged_by and
	// rotation_staged_at, all set or all NULL; and the secret write ledger
	// state 'retired' for a version the reference no longer uses. No data,
	// no permission.
	//
	// 221: shared/0221_unattended_run_chains.sql, unattended grants and run
	// chains (ADR-0045 decisions 1, 2 and 4, #1435, #1436):
	// elitea_runtime.run_chains (one row per chain: root, owner, grant,
	// count, spend, limits, deadline and end state),
	// elitea_runtime.run_chain_links (one row per link) and the nullable
	// approval_ledger.grant_id. No data, no permission.
	//
	// 222: shared/0222_run_brief_goal_check.sql, the run brief and the goal
	// check (ADR-0045 decision 11, #1564): run_chains.brief, brief_state,
	// brief_sha256 and goal_check_failures, run_chain_links.done_check, and
	// the link kind goal_not_met. No data, no permission.
	//
	// 223: shared/0223_web_push.sql, web push (ADR-0045 decision 6, #1437):
	// centry.push_subscriptions, the outbox elitea_runtime.web_push_queue
	// (an AFTER INSERT trigger on centry.notifications writes it, so nothing
	// old is sent) and elitea_runtime.web_push_deliveries. No permission.
	//
	// 224: shared/0224_handoff_take_back_when_done.sql, send a running task
	// to the cloud (ADR-0045 decision 8, #1439):
	// workspace_handoffs.take_back_when_done and the link kind handoff. No
	// data, no permission.
	//
	// 225: shared/0225_model_reasoning_control.sql, the reasoning control
	// (ADR-0038 decisions 3 and 5, #1452): the family defaults
	// elitea_runtime.model_reasoning_defaults with their seeds, and
	// gateway.llm_request_logs.reasoning_tokens. No permission.
	//
	// 226: shared/0226_browser_engine_seconds.sql, the cloud browser's engine
	// seconds (ADR-0049 decision 8, #1596): the metered unit `second` and the
	// `browser/engine_seconds` price row at 0. No permission.
	//
	// 227: shared/0227_agent_execution_participant.sql, the participant a
	// chat run speaks as and its answer's addressees on agent_execution_jobs
	// (ADR-0050 decision 7b and 7e, #1605). No data, no permission.
	//
	// 228: shared/0228_browser_sessions.sql, the cloud browser session table
	// (ADR-0049 decision 6, #1597): elitea_runtime.browser_sessions, written
	// by ReportBrowserSession and read by the view relay on any replica. No
	// data, no permission.
	//
	// 229: shared/0229_agent_memory_permissions.sql, the agent memory
	// permissions models.applications.memory.{list,update,delete,approve}
	// (ADR-0050 decision 1b, issue 1607): list to the default-mode admin,
	// editor and viewer, the other three to the default-mode admin, and the
	// same on saved project matrices. No table.
	//
	// 230: shared/0230_agent_idle_compactions.sql, the idle compaction
	// checks per (conversation, agent) (ADR-0050 decision 9b2, issue 1610):
	// one active QUEUED or ADMITTED row per agent, the idle run's measurement
	// for each agent's meter. No backfill, no permission.
	//
	// 231: shared/0231_agent_floor_turns.sql, the turn-taking engine
	// (ADR-0050 decisions 7c and 7d, issue 1611): agent_floor_exchanges and
	// agent_floor_turns, the chain link kind agent_turn and the three loop
	// guard end limits. No backfill, no permission.
	//
	// 232: shared/0232_ephemeral_agents.sql, one row per sub-agent a run
	// started with spawn_agent (ADR-0050 decisions 4 and 9d, issue 1614):
	// elitea_runtime.ephemeral_agents, written by ReportEphemeralAgents. No
	// data, no permission.
	//
	// 233: shared/0233_agent_teams.sql, saved teams (ADR-0050 decision 8,
	// issue 1620): elitea_chat.agent_teams and agent_team_members, and the
	// permissions models.teams.{list,create,update,delete}: list to the
	// default-mode admin, editor and viewer, the other three to admin and
	// editor, and the same on saved project matrices.
	//
	// 234: shared/0234_agent_proposals.sql, an agent's proposals to promote
	// a temporary sub-agent to a saved agent (ADR-0050 decision 5a, issue
	// 1615): elitea_lifecycle.agent_proposals, written by the propose_agent
	// tool, decided in the registry inbox. No data, no permission.
	//
	// 235: shared/0235_agent_heartbeats.sql, one row per heartbeat wake of a
	// proactive agent (ADR-0050 decision 2, issue 1618):
	// elitea_runtime.agent_heartbeats, the daily envelope's ledger. No data,
	// no permission.
	//
	// 236: shared/0236_agent_workforce.sql, the agent workforce (ADR-0050
	// decisions 5b, 5g-5j and 5l, issue 1616): the registry's under_review
	// and lifecycle_state (active, retired, deleted) with the retire
	// snapshot, elitea_lifecycle.agent_scorecards and
	// agent_workforce_proposals, suspension source dismissal, and the
	// agents.workforce.manage grant to the project admin.
	//
	// 237: shared/0237_agent_workforce_policies.sql, the automatic hiring and
	// dismissal policies (ADR-0050 decisions 5c and 5k, issue 1617):
	// elitea_lifecycle.agent_workforce_policies (off by default) and
	// agent_automatic_actions, the registry's probation and orphan columns,
	// and source policy on agent_workforce_proposals (watch, suspend or
	// retire only). No data, no permission.
	//
	// 238: shared/0238_local_turn_floor.sql, several agents in a desktop
	// thread (ADR-0050 decision 7f, issue 1806): local_turn_executions
	// floor_question_id, floor_position, floor_targets and executor. No
	// backfill, no permission.
	//
	// 239: shared/0239_ephemeral_agent_depth.sql, a sub-agent's depth and
	// parent sub-agent in elitea_runtime.ephemeral_agents (ADR-0050
	// decision 4, issue 1872). No backfill, no permission.
	//
	// 240: shared/0240_idle_compaction_run_marker.sql, execution_jobs
	// idle_compaction, an idle compaction run's own marker for the
	// analytics (ADR-0050 decision 9b2, issue 1921). Backfilled from
	// agent_idle_compactions; no permission.
	//
	// 241: shared/0241_agent_teams_keyset_index.sql, the (project_id,
	// lower(name), id) index behind the Teams list's keyset paging (issue
	// 1955). No data, no permission.
	//
	// 242: shared/0242_token_name_limit.sql, a personal access token's name
	// truncated to the 128-character limit (issue 1968). No permission.
	//
	// 243: shared/0243_gateway_image_pricing.sql, the per-image price catalog
	// gateway.gateway_model_image_prices and the kind, image_count, image_size,
	// image_quality and pricing_source columns of gateway.llm_request_logs
	// (issue 1969). No backfill, no permission.
	//
	// 245: shared/0245_evaluation_human_score_permissions.sql, the
	// evaluation.human_score.read and .create grants (issue 2008).
	//
	// 247: shared/0247_guardrail_warn_action.sql, the `warn` action and the
	// `warned` outcome in the CHECK constraints of
	// gateway.guardrail_verdicts (issue 2012). No data, no permission.
	//
	// 248: shared/0248_agent_memory_vector_journal.sql, the journal of an
	// agent's memory vectors (centry.agent_memory_vector_journal, issue 1657),
	// and the one-time enqueue of the entries the tenants already hold. No
	// permission.
	//
	// 249: shared/0249_agent_workforce_manager_source.sql, the proposal source
	// hr_agent renamed workforce_manager (rows and the two CHECK constraints
	// of 0237). No permission.
	//
	// 250: shared/0250_marketplace_listings.sql, the Marketplace's listings,
	// listing versions and hires (elitea_marketplace, ADR-0051, issue 1629), and
	// the hire, upgrade and upstream_merge kinds of change requests. No
	// backfill in SQL (the service builds the listings on first read), no
	// permission.
	//
	// 251: shared/0251_marketplace_upgrades.sql, the upgrade policy of an
	// install and the payload of a Marketplace change request (ADR-0051
	// decision 4, issue 1630). No backfill, no permission.
	//
	// 252: shared/0252_marketplace_feedback.sql, the feedback per listing version,
	// its moderation audit trail, the daily listing signals and the dismissal
	// column of installs (ADR-0051 M5, issue 1631). No permission.
	//
	// 253: shared/0253_marketplace_workforce.sql, the hire_listing and
	// feedback_report kinds of workforce proposals (a workforce manager's
	// Marketplace tools), the auto_feedback switch and the auto_hire numbers of
	// a listing on the workforce policy (ADR-0051 M6, issue 1632). No
	// permission: deciding them is agents.workforce.manage, granted by 0236.
	//
	// 254: shared/0254_delegation_change_requests.sql, the change request kind
	// `delegation` (the governed approval of a delegation grant, ADR-0044
	// amendment 1, delegation epic 2156 story S2b) with its grant column, and
	// the one-open-request index that leaves it out. No permission: approving
	// is the lifecycle's existing change request approval.
	//
	// 255: shared/0255_microsoft_oauth_apps.sql, the Microsoft Default app
	// registry (elitea_identity.microsoft_oauth_apps and its project set, the
	// client secret sealed and write-only) and the administration-mode grant
	// `configuration.microsoft_apps` to super_admin and admin (ADR-0057
	// decisions 4, 5 and 11, epic 2254 story S1b).
	//
	// 256: shared/0256_drop_index_task_restamp_columns.sql, which drops the
	// ten index_meta_task_restamp columns of index_ingest_jobs that 0049 added
	// (no writer or reader since #1378; issue 1382). No permission.
	//
	// 257: shared/0257_microsoft_login.sql, the server side of a Microsoft
	// sign-in: elitea_identity.microsoft_login_states (a started sign-in, the
	// sealed PKCE verifier, single use) and microsoft_login_handoffs (the
	// finished sign-in, parked for the starter to redeem, 60 seconds) (ADR-0057
	// decision 6, epic 2254 story S1c). No permission.
	//
	// 258: shared/0258_identity_provider_bindings.sql, which binds every
	// federated link to the provider and issuer that asserted it
	// (elitea_auth.identity_bindings) and backfills the existing links to the
	// enabled provider of their protocol (issue 2558). No permission.
	//
	// 259: shared/0259_index_meta_terminal_quarantine.sql, which lets a
	// terminal index-metadata effect that keeps failing validation rest as
	// QUARANTINED (with its error code) instead of staying PENDING and
	// stalling the terminal reconciler. No permission.
	//
	// 260: shared/0260_admin_role_grants.sql, the append-only history of
	// central role assignments (elitea_auth.admin_role_grants) and the
	// auth_core__project_user_role (user_id) index (issue 2499, ADR-0059
	// R0.10a). No permission.
	//
	// 261: shared/0261_narrow_admin_permissions.sql, the 25 narrow
	// administration permissions of ADR-0059 decision 2, granted to
	// super_admin and admin (identity.sso.trust.manage to super_admin alone;
	// issue 2491, ADR-0059 R0.2). Deletes nothing.
	//
	// 262: shared/0262_browser_session_authenticated_at.sql, when the person
	// behind a browser session last authenticated
	// (browser_sessions.authenticated_at; issue 2577, ADR-0059 R1.10a). No
	// permission.
	//
	// 263: shared/0263_builtin_admin_roles.sql, the built-in administration
	// roles llm_manager, project_administrator, emergency_access and
	// security_auditor with their grants, and elitea_auth.admin_role_seeds,
	// the record of which roles are built-in (issue 2496, ADR-0059 R0.7).
	// Deletes nothing.
	//
	// 264: shared/0264_recent_authentication_saml_and_form.sql,
	// browser_sessions.authentication_proven and form_sessions.authenticated_at
	// (issue 2594, ADR-0059 R1.10b). No permission.
	//
	// 265: shared/0265_token_admin_access.sql, auth_core__token.admin_access
	// and admin_scopes, with the `inherit` backfill for personal access tokens
	// of administration-role holders (issue 2505, ADR-0059 R1.1). No
	// permission.
	//
	// 266: shared/0266_form_session_ref.sql, elitea_auth.form_sessions.ref
	// from the browser_sessions.ref sequence, so a Form session reaches the
	// resolver with a reference (issue 2506, ADR-0059 R1.2a). No permission.
	//
	// 267: shared/0267_webhook_secret_reference.sql, webhooks.secret_ref, the
	// vault reference that replaces the plaintext signing secret (issue
	// 2963). No permission.
	//
	// 268: shared/0268_admin_audit_role_use.sql, the nullable role-use
	// columns of centry.audit_events (acting_roles, elevation_id,
	// credential_kind, central_override, reason_code, reason,
	// reason_missing), outside the chain hash (issue 2508, ADR-0059 R1.4a).
	// No permission.
	//
	// 269: shared/0269_admin_elevations.sql, the elevation ledger of
	// break-glass access (elitea_auth.admin_elevations), append-only except
	// its end and review columns (issue 2515, ADR-0059 R2.1a). No permission.
	//
	// 270: shared/0270_http_action_rules_and_effects_v3.sql, the project HTTP
	// action rules and their write audit (elitea_runtime.http_action_rules,
	// http_action_rule_audit), the revision-2 identity of
	// elitea_runtime.execution_http_effects (rule, attempt, dispatch
	// deadline), and the grants models.http_action_rules.manage (admin) and
	// models.http_action_rules.list (admin, editor, viewer), including the
	// per-project override rows. No foreign key to centry.project.
	//
	// 271: shared/0271_sealed_credentials.sql, the sealed break-glass
	// credentials (elitea_auth.sealed_credentials): selector and Argon2id
	// digest of the verifier only, never deleted (issue 2520, ADR-0059
	// R2.6a). No permission.
	//
	// 272: shared/0272_sealed_browser_sessions.sql, the provider CHECK of
	// elitea_auth.browser_sessions widened by `sealed`, the session kind of a
	// sealed break-glass sign-in (issue 2521, ADR-0059 R2.7a). No permission.
	//
	// 273: shared/0273_admin_console_areas_default.sql, the switch
	// admin_console.admin_console_areas written off in centry.platform_config
	// on a database that already holds an administration role assignment, so
	// an upgrade keeps the two-group navigation for one release (issue 2532,
	// ADR-0059 R3.2). No permission.
	//
	// 274: shared/0274_entitlement_export_manage.sql, the grant
	// entitlements.export.manage (super_admin, admin): the write permission of
	// the entitlement_export Configuration section (issue 3026). No table.
	//
	// 275: shared/0275_admin_audit_elevation_flag.sql, the nullable
	// elevation_flagged column of centry.audit_events, the review mark of an
	// action the action table flags under an elevation, outside the chain
	// hash (issue 2522, ADR-0059 R2.8a). No permission.
	//
	// 276: shared/0276_audit_events_chain_form_v2.sql, the versioned canonical
	// form of the centry.audit_events chain: the cut-over table
	// elitea_runtime.audit_events_chain_forms, form v2 hashing the role-use
	// columns and the elevation mark, the dispatcher by chain position and
	// the append-only guard by the row's own form (issue 2576, ADR-0059
	// R1.4b). No permission.
	//
	// 277: shared/0277_admin_access_notices.sql, the outbox of the
	// break-glass access notices and of the inherit token notice
	// (elitea_auth.admin_access_notices): one row per recipient and channel,
	// written with the event, sent_at NULL while pending (issue 2519,
	// ADR-0059 R2.5a). No permission.
	//
	// 278: shared/0278_token_lifecycle_inherit_notice.sql, the nullable
	// inherit_notice_delivered_at of elitea_identity.token_lifecycle: when
	// the notice to the owner of an inherit token was delivered, which its
	// end date counts from (issue 2619, ADR-0059 R3.15b). No permission.
	//
	// 279: shared/0279_agent_governance_permissions.sql, the grants
	// agents.governance.view and agents.governance.manage (super_admin, admin):
	// the agent governance pair of ADR-0059 decision 2 (issue 2552, R0.15). No
	// table.
	//
	// 280: shared/0280_admin_elevation_requests.sql, the duration and the
	// denial reason code of an elevation request, the pending and requester
	// indexes, and 0269's trigger function with the reason code in its
	// decision group (issue 2596, ADR-0059 R2.2b). No permission.
	//
	// 281: shared/0281_admin_access_notice_webhook.sql, the `webhook` channel
	// of the access notice outbox: a row with no recipient person, for the
	// five events the webhook reports (issue 2598, ADR-0059 R2.5b). No
	// permission.
	//
	// 282: shared/0282_local_floor_hands.sql, the hand-offs a local turn's
	// hand_floor call queues (elitea_runtime.local_floor_hands) and the guard
	// that stopped a routed message (local_turn_executions.floor_stopped)
	// (issue 3063, ADR-0061 decision 3c). No permission.
	//
	// 283: shared/0283_admin_elevation_items.sql, the items of an elevation's
	// review (elitea_auth.admin_elevation_items): the reviewers recorded at
	// the end, the attestation, the revert list and the notes; append-only
	// but for marking a revert entry handled (issue 2523, ADR-0059 R2.9a). No
	// permission.
	//
	// 284: shared/0284_admin_provisional_grants.sql, the roles and project
	// memberships an elevated person gave to someone else
	// (elitea_auth.admin_provisional_grants): in effect while the elevation
	// is active, standing only when its review confirms them; append-only but
	// for the confirmation (issues 2526 and 2606, ADR-0059 R2.12a/b). No
	// permission.
	//
	// 285: shared/0285_admin_elevation_notes.sql, the operator notes and the
	// acknowledgement of an elevation nobody independent could review
	// (admin_elevation_items.note_source and .acknowledgement, one
	// acknowledgement per elevation) (issue 2604, ADR-0059 R2.9c). No
	// permission.
	//
	// 286: shared/0286_marketplace_teams.sql, saved teams in the Marketplace:
	// listings.kind and installs.entity_kind accept `team` (issue 3137,
	// ADR-0051 amendment). No permission.
	//
	// 287: shared/0287_node_recovery_per_thread_visit.sql, replaces
	// node_recovery_one_pending_visit (execution_id, generation) with
	// (execution_id, generation, graph_thread) and adds
	// node_recovery_latest_visit_by_thread so operator recovery pending visits
	// isolate per fan-out child thread (FU-071, 5b-5). No permission.
	//
	// 288: shared/0288_db_action_rules.sql, the project DB action rules and
	// their write audit (elitea_runtime.db_action_rules,
	// db_action_rule_audit), plus the grants models.db_action_rules.manage
	// (admin) and models.db_action_rules.list (admin, editor, viewer),
	// including the per-project override rows. No foreign key to
	// centry.project.
	//
	// 289: shared/0289_admin_elevation_unreviewed_item.sql, the item kind
	// `unreviewed` of elitea_auth.admin_elevation_items that dates the move to
	// unreviewed_no_reviewer, one per elevation, backfilled at the migration
	// for elevations already in that state (issue 2607, ADR-0059 R2.14b). No
	// permission.
	//
	// 291: shared/0291_scim_administration_role_bindings.sql, a SCIM group
	// binding can name an administration role: scim_group_bindings.mode
	// (project or administration), project_id nullable, and a CHECK that keeps
	// the two shapes apart (issue 2550, ADR-0059 R4.4a). No permission.
	//
	// 292: shared/0292_admin_access_history_indexes.sql, the indexes of the
	// access history: the central override rows of centry.audit_events
	// (partial, skipped without the table), admin_role_grants and
	// admin_elevations newest first (issue 2621, ADR-0059 R3.17). No
	// permission. 290 stays a gap: an added migration must sit above the
	// base head (scripts/database/check-migration-version.sh).
	//
	// 293: shared/0293_admin_console_areas_removed.sql, deletes the row
	// admin_console.admin_console_areas that 0273 wrote, now that the console's
	// six areas are its only navigation (issue 2623, ADR-0059 R4.9). Data
	// only. No permission.
	//
	// 294: shared/0294_security_signal_ledger.sql, the security signal
	// ledger: elitea_runtime.security_signals with its own hash chain per
	// (partition, epoch), the head table security_signal_heads, the
	// append-only and delete-guard triggers, and the delete seam
	// security_signal_row_deletable (issue 2326, ADR-0058 E0.2). No
	// permission.
	//
	// 295: shared/0295_security_signal_subjects.sql, the user to random
	// surrogate mapping of the signal ledger,
	// elitea_runtime.security_signal_subjects, with its erasure_pending
	// marker and a trigger that keeps the mapping immutable (issue 2327,
	// ADR-0058 E0.3). No permission.
	//
	// 296: shared/0296_security_signal_coalescing.sql, the coalescing
	// windows elitea_runtime.security_signal_windows (one row per window key
	// and aligned window start: count, first and last seen, the folded
	// lists of at most 20 ids) and the notice reference index
	// security_signal_references (two ids and a time) (issue 2329, ADR-0058
	// E0.5a). No permission.
	//
	// 297: shared/0297_account_email_lookup_index.sql, an expression index on
	// lower(auth_core__user.email) for the case-insensitive account lookup of
	// security signal ingest, created only where the bootstrap table exists
	// (issue 2628, ADR-0058 E0.4b). No permission.
	//
	// 298: shared/0298_security_signal_rule_counters.sql, the rule counters
	// elitea_runtime.security_signal_counters (one row per rule, group digest
	// and distinct member) and the rule fires security_signal_rule_fires (one
	// derived signal per rule, group and aligned window, at most 20
	// contributing event ids) (issue 2355, ADR-0058 E1.14a). No permission.
	//
	// 299: shared/0299_execution_root_budgets.sql, creates
	// elitea_runtime.execution_root_budgets to hold monotonic per-root token,
	// cost, child-spawn, depth, and hard-deadline bounds.
	//
	// 300: shared/0300_retention_class_security_signal.sql, the retention
	// class security_signal: the data_class CHECK of retention_policy dropped
	// and added again with eight classes, and its platform row seeded (min 30
	// days, keep forever, no override) (issue 2331, ADR-0058 E0.7a1). No
	// permission.
	//
	// 301: shared/0301_audit_events_trace_identity.sql, a BEFORE INSERT
	// trigger on centry.audit_events that fills trace_id and span_id of a row
	// inserted with none, so every writer's row is a trace on the Audit
	// Trail (issue 2473, ADR-0058 E10.1). No data, no permission.
	//
	// 302: shared/0302_security_signal_event_ids.sql, the nullable uuid
	// event_id on gateway.guardrail_verdicts and gateway.llm_request_logs and
	// request_event_id on the verdicts, catalogue changes only: no index, no
	// default, no CHECK (issue 2342, ADR-0058 E1.1). No permission.
	//
	// 303: shared/0303_security_signal_project_settings.sql, the project
	// severity override store elitea_runtime.security_signal_project_settings
	// (one row per project, signal type and row key; a project can only
	// raise) (issue 2337, ADR-0058 E0.10a). No permission.
	//
	// 304: shared/0304_security_signal_epoch_retention.sql,
	// security_signal_row_deletable admits a row of a closed epoch whose
	// newest row is older than the security_signal maximum, and the untouched
	// seeded platform row moves to 400 days (issue 2631, ADR-0058 E0.7a2). No
	// table, no permission.
	//
	// 305: shared/0305_audit_export_sink_records.sql, export sinks as
	// records: elitea_runtime.audit_export_sinks (seeded from the existing
	// cursor rows and, disabled, from dead-letter names without one), the
	// one-row install fact audit_export_install with the function
	// elitea_runtime.is_fresh_install(), and audit_export_cursors re-keyed
	// by (stream, sink_id, partition_key) with every position carried over
	// (issue 2482, ADR-0058 E11.2a). No permission.
	//
	// 306: shared/0306_security_signal_link_cutover.sql, the frozen table
	// elitea_runtime.security_signal_link_cutover: per partition, the first
	// epoch that must start with a signed epoch link (issue 2332, ADR-0058
	// E0.7b). No permission.
	//
	// 307: shared/0307_gateway_signal_publish_failures.sql, the table
	// gateway.security_signal_publish_failures where each gateway replica
	// writes its cumulative count of security signals never published, by
	// type, and elitea-main its last observation for platform.signal_dropped
	// (issue 2651, ADR-0058 E1.10c). Primary key only, no index elsewhere, no
	// permission.
	//
	// 308: shared/0308_security_signal_legal_hold.sql, the legal hold keys of
	// the security signal ledger (five nullable columns repeating the chained
	// form's person surrogates and agent ids, backfilled, with a partial index
	// each, covered by the append-only trigger), the pin test
	// elitea_runtime.security_signal_epoch_pinned and the delete function
	// that refuses a pinned epoch (issue 2333, ADR-0058 E0.7c). No table, no
	// permission.
	//
	// 309: shared/0309_security_signal_project_deletion.sql, the test
	// elitea_runtime.security_signal_project_deleted (a centry.project_deletions
	// row and no centry.project row), the delete function that admits every
	// unpinned row of a deleted project's partition, the head delete function
	// that admits that partition's head once no row is left, and an index on
	// security_signal_counters (project_id) (issue 2562, ADR-0058 E0.16a). No
	// table, no permission.
	//
	// 310: shared/0310_audit_export_dead_letter_retention.sql, the table
	// elitea_runtime.audit_export_dead_letter_classes (stream -> retention
	// class, three seeded rows) and two columns on the export dead letters,
	// stream (NOT NULL, back-filled) and project_id, with indexes on
	// (project_id, dead_lettered_at) and (stream, dead_lettered_at) and an
	// insert trigger that fills them
	// for an older replica (issue 2483, ADR-0058 E11.3). No permission.
	//
	// 311: shared/0311_security_signal_address_sweep.sql, the partial index
	// security_signals_address_pending (recorded_at, including partition and
	// epoch) over the ledger rows whose clear client key is not yet a /24 or
	// a /48, which elitea-main's address sweeper reads (issue 2432, ADR-0058
	// E7.4). No table, no column, no trigger, no permission.
	//
	// 312: shared/0312_signal_export_and_expiry_losses.sql, the dead-letter
	// class row of the security_signal relay stream (issue 2335, ADR-0058
	// E0.8a) and the table elitea_runtime.audit_export_expiry_losses: one
	// row per sink and retention delete that outran it, with a partial index
	// on the rows not yet signalled (issue 2396, ADR-0058 E4.9). No
	// permission.
	//
	// 313: shared/0313_audit_export_sink_signal_switch.sql, the nullable
	// column elitea_runtime.audit_export_sinks.signals_enabled, the
	// per-sink security signal switch (issue 2633, ADR-0058 E0.8b). No
	// table, no index, no permission.
	//
	// 314: shared/0314_browser_session_identity_provider.sql, the nullable
	// column elitea_auth.browser_sessions.idp_id (a provider key, checked to
	// the key form), which the session lifecycle relay names on its audit
	// rows as idp=<id> (issue 2475, ADR-0058 E10.3). No table, no
	// permission.
	//
	// 315: shared/0315_approval_ledger_retention_and_erasure.sql, the third
	// actor_kind 'erased' (actor and grant CHECKs re-created), the
	// replaced append-only trigger now BEFORE UPDATE OR DELETE that admits
	// only a named run's delete, an unheld delete of a named project's rows
	// and the erasure of a named person's actor_user_id (transaction-local
	// settings), the hold test elitea_runtime.approval_ledger_held, the
	// deleted-project test elitea_runtime.approval_ledger_project_deleted
	// and a partial index on actor_user_id (issue 2484, ADR-0058 E11.4). No
	// table, no permission.
	//
	// 316: shared/0316_notifications_platform_scope.sql, centry.notifications
	// project_id nullable (a platform notification) and created_at /
	// updated_at as timestamptz read as UTC (issue 2485, ADR-0058 E11.5a).
	// No table, no index, no permission.
	//
	// 318: shared/0318_guardrail_baseline_row.sql, the three baseline
	// guardrail rows of gateway.governance_config (secrets on input and
	// output, the heuristic injection detector in the prompt_injection slot,
	// all flag), inserted only on a fresh install with no guardrail row
	// (issue 2353, ADR-0058 E1.12). No table, no column, no permission.
	//
	// 320: shared/0320_audit_export_chain_state.sql, the nullable columns
	// last_chain_sequence and last_chain_hash on
	// elitea_runtime.audit_export_cursors (written with the position, where
	// one position covers one chain) and the table
	// elitea_runtime.audit_export_chain_state: one row per chain break or
	// unverifiable position per stream and chain partition, whose first
	// insert raises platform.chain_broken (issue 2395, ADR-0058 E4.8a). No
	// permission.
	//
	// 323: shared/0323_security_signal_trace_id.sql, the nullable column
	// elitea_runtime.security_signals.trace_id (a W3C trace id, checked to
	// its form, no default, not backfilled): a queryable copy of
	// correlation.trace_id outside the chained form, which the append-only
	// trigger of 0294 does not cover (issue 2696, ADR-0058 E8.24). No table,
	// no index, no trigger, no permission (0317, 0319, 0321 and 0322 are
	// taken by open pull requests).
	//
	// 325: shared/0325_notification_retention_and_erasure.sql, the hold tests
	// centry.notification_held and centry.notification_user_held and two
	// partial indexes on centry.notifications (seen rows by age, rows whose
	// meta names a sender) for the age retention and the account delete
	// (issue 2712, ADR-0058 E11.5b). 0324 belongs to other open work. No
	// table, no permission.
	//
	// 327: shared/0327_security_signal_permissions.sql, the six security
	// signal permissions: five to the administration super_admin and admin,
	// security.signals.project.view to the default-mode admin and to the
	// admin role of every project with saved overrides, and the Security
	// auditor's three (security.signals.view, .project.view,
	// runs.evidence.read) under the three seed cases of 0263; creates
	// elitea_auth.admin_role_seeds with 0263's definition if absent.
	// security.signals.reidentify is granted to no role (issue 2403, ADR-0058
	// E5.1). No other table (0326 belongs to other open work).
	//
	// 328: shared/0328_audit_export_sink_identity_mode.sql, the columns
	// elitea_runtime.audit_export_sinks.identity_mode (identified or
	// pseudonymous, default identified) and pseudonym_key_id (nullable, a
	// key id) with their CHECKs (issue 2336, ADR-0058 E0.9a). No table, no
	// index, no permission.
	//
	// 333: shared/0333_native_device_assembler_keys.sql, the table
	// elitea_auth.native_device_assembler_keys: one Ed25519 public key per
	// desktop device session (session_id primary key, ON DELETE CASCADE to
	// native_sessions; public_key 32 bytes; key_id 16 hex characters;
	// registered_at) (issue 2556, ADR-0058 E9.10a). No index beyond the
	// primary key, no permission (0329 to 0332 belong to other open work).
	//
	// 336: shared/0336_audit_events_chain_form_v3.sql, chain form v3 of
	// centry.audit_events (no user_email, no unwritten column, actor_label
	// hashed) recorded after the head and every earlier cut-over, the new
	// column centry.audit_events.actor_label, id, entity_id and the id
	// sequence widened to bigint (a table rewrite), and a refresh of the
	// cached plans of the routines that read the table (issue 2709, ADR-0058
	// E11.1b). 0334 and 0335 belong to other open work. No permission.
	//
	// 337: shared/0337_audit_export_checkpoints.sql, the table
	// elitea_runtime.audit_export_checkpoints: what each sink's last signed
	// chain checkpoint of a partition vouched for (issue 2663, ADR-0058
	// E4.8b). No index beyond its key, no permission.
	//
	// 338: shared/0338_security_signal_notification_routes.sql, the tables
	// elitea_runtime.security_signal_notification_routes,
	// security_signal_notification_deliveries (primary key route, signal,
	// recipient, channel: the idempotency key of a delivery) and
	// security_signal_notification_counters (per route, recipient, hour and
	// class), and the one default route (high and critical of medium
	// confidence or above, floor-type and derived signals, to the holders of
	// security.signals.view, bell and email, cap 20) seeded once (issue 2408,
	// ADR-0058 E5.6a). No permission.
	//
	// 339: shared/0339_security_contact_mail_outbox.sql, the table
	// elitea_runtime.security_contact_mail_outbox: one row per new ledger
	// row of a floor type while the security contact is set, leased by the
	// contact mail dispatcher and deleted once its mail was sent or its
	// attempts ran out (issue 2641, ADR-0058 E0.15b). Ids and enumerations
	// only. No permission.
	//
	// 340: shared/0340_form_session_lifecycle.sql, the columns user_id,
	// created_at, ended_at, end_reason, start_audited_at and end_audited_at
	// of elitea_auth.form_sessions with their NOT VALID CHECKs, the backfill
	// that gives each live signed-in row its person and marks its start
	// audited, and the partial index form_sessions_audit_owed: the session
	// lifecycle relay's Form arm (issue 3290, ADR-0058 E10.3b). No table, no
	// permission.
	//
	// 345: shared/0345_audit_events_erasure_and_indexes.sql, the recorded
	// chain exception for a deleted person's email: the tables
	// elitea_runtime.audit_events_chain_erasures (one row per chained audit
	// row whose hashed user_email or entity_name was erased, with the residual
	// hash of the row after it, ON DELETE CASCADE with its link) and
	// audit_events_erasure_pending (people deleted under an active user legal
	// hold), the append-only trigger that admits that erasure under
	// elitea.audit_erasure, and the functions centry.audit_events_erase_person,
	// audit_events_erase_people, audit_events_finish_erasure and
	// audit_events_erase_orphans, the catch-up (issue 2710, ADR-0058 E11.1c); and the indexes ix_audit_events_project_ts and
	// ix_audit_events_user_ts in place of ix_audit_events_project_id,
	// ix_audit_events_user_id and ix_audit_events_model_name (issue 2486,
	// ADR-0058 E11.6a). 0341 to 0344 belong to other open work. No
	// permission.
	//
	// 347: shared/0347_client_telemetry_recent.sql, the table
	// elitea_runtime.client_telemetry_recent: the bounded recent window of
	// scrubbed client error reports (at most 5 000 rows and 7 days, trimmed
	// on insert by repos.ClientTelemetryRecent), with an index on user_id
	// for the account delete's erasure and one on (received_at, id) for the
	// trim (issue 2698, ADR-0058 E9.1c). 0346 belongs to other open work.
	// No permission.
	//
	// 348: shared/0348_security_signal_rules.sql, the table
	// elitea_runtime.security_signal_rules: one row per tuned correlation
	// rule (enabled, threshold, window, minimum confidence, params, the
	// reserved responses, the notification route, the author); a rule with
	// no row runs with its code defaults and a reset deletes the row (issue
	// 2415, ADR-0058 E5.13a). 0346 belongs to other open work. No
	// permission.
	//
	// 351: shared/0351_markdown_images_default.sql, the two rows of the
	// markdown_images section of centry.platform_config (mode allowlist,
	// hosts empty) on a fresh install only (elitea_runtime.is_fresh_install()
	// and no row of the section); an upgrade gets nothing (issue 2658,
	// ADR-0058 E3.13). 0346, 0349 and 0350 belong to other open work. No
	// table, no permission.
	//
	// 352: shared/0352_audit_chain_links.sql, the table
	// elitea_runtime.audit_chain_links (one signed re-anchor per export chain
	// break, the acknowledger a subject surrogate), the acknowledgement
	// columns of audit_export_chain_state and the last_link_id of
	// audit_export_cursors (issue 2571, ADR-0058 E4.15a). No permission.
	//
	// 353: shared/0353_security_signal_notification_cursor.sql, the table
	// elitea_runtime.security_signal_notification_cursor (one row, the
	// high-water mark of the notification dispatcher, seeded at migration
	// time) and the BRIN index security_signals_recorded_brin on
	// recorded_at that the dispatcher's poll reads (not a btree, which
	// would take the address sweep's plan from its partial index), skipped
	// on a corpus without the ledger (issue 2671, ADR-0058 E5.6b). No
	// permission.
	//
	// 354: shared/0354_model_reasoning_defaults_gpt6.sql, seeds
	// elitea_runtime.model_reasoning_defaults for gpt-6-chat (fixed_off),
	// gpt-6 (effort), and dotted-prefix gpt-5.1+ aliases (effort).
	//
	// 355 to 357 are unclaimed.
	//
	// 358: shared/0358_security_signal_email_deliveries.sql, the e-mail
	// channel's states (pending, sending, failed), attempts, next attempt,
	// lease, suppression reason and payload on
	// security_signal_notification_deliveries, and the partial index of the
	// due e-mails (issue 2672, ADR-0058 E5.6c). No permission.
	//
	// 359 and 360 are unclaimed.
	//
	// 361: shared/0361_security_signal_reviews.sql, the table
	// elitea_runtime.security_signal_reviews (the triage history of a
	// signal: state, reason code, a bounded note, the action taken and the
	// reviewer as a user id cleared to a subject surrogate on erasure;
	// issue 2407, ADR-0058 E5.5a). No permission: security.signals.review is
	// shared 0327's.
	//
	// 362: unclaimed (it was this column's number before 0363 and 0364
	// landed).
	//
	// 363: shared/0363_security_signal_settings_author_erasure.sql, the
	// author column updated_by of elitea_runtime.security_signal_project_settings
	// may be NULL: the account delete clears a deleted person as the author
	// of a project override and of the platform security_signals section
	// (issue 3346, ADR-0058 decision 7). No table, no permission.
	//
	// 364: shared/0364_security_chain_verifications.sql, the table
	// elitea_runtime.security_chain_verifications (the last full check of
	// each chain partition by the scheduled chain verifier, so a missed
	// slice hour is made up; issue 2386, ADR-0058 E3.12). No permission.
	//
	// 365: shared/0365_gateway_request_log_trace_id.sql, the nullable text
	// column trace_id of gateway.llm_request_logs with no default, no index
	// and no CHECK: the request's trace id (issue 2448, ADR-0058 E8.12). No
	// table, no permission.
	//
	// 366: shared/0366_access_history_access_review_index.sql, the partial
	// index audit_events_access_review_recent of centry.audit_events on
	// (timestamp DESC, id DESC) WHERE entity_type = 'access_review': the
	// access review exports in the Access history (issue 3188, ADR-0059
	// R4.3). No table, no permission.
	//
	// 367: shared/0367_vault_key_id.sql, the nullable text column key_id of
	// centry.secrets_key with no default, no index and no CHECK: the vault
	// master key id that wrapped the row, NULL meaning legacy (issue 2956).
	// Guarded on the table. No permission.
	//
	// 368: shared/0368_browser_session_id_hash.sql, the bytea column id_hash
	// of elitea_auth.browser_sessions (SHA-256 of the cookie identifier,
	// backfilled, NOT NULL, unique), a random surrogate in id, and the
	// trigger that hashes an id a previous-release replica writes (issue
	// 2962). No table, no permission.
	//
	// 369: shared/0369_pat_secret_hash.sql, the nullable bytea column
	// secret_hash of public.auth_core__token (SHA-256 of a v2 personal
	// access token's secret; issue 2960). Guarded by to_regclass. No table,
	// no permission.
	//
	// 371: shared/0371_audit_export_sink_registry.sql, the definition
	// columns of elitea_runtime.audit_export_sinks (target, format, framing,
	// max_batch_bytes, auth_mode, options, version) with a shape CHECK in
	// place of 0305's closed type list, the trigger that bumps version on
	// every change of the definition, and the one-row table
	// elitea_runtime.audit_export_operator_boot (issue 2388, ADR-0058
	// E4.1a). No permission.
	//
	// 372: shared/0372_security_signal_daily_digest.sql, the smallint column
	// digest_hour_utc (0 to 23, default 8) of
	// security_signal_notification_routes, the partial index of the due
	// email_digest deliveries, and the table
	// elitea_runtime.security_signal_notification_digests (one daily digest
	// per route, recipient and hour: counts only, the e-mail states of 0358,
	// with a created_at index for its 30-day retention), and the
	// suppression reasons route_changed and not_recipient of the deliveries
	// (issue 2409, ADR-0058 E5.7). Skipped without 0338's tables. No
	// permission.
	//
	// 373: shared/0373_web_push_security_signal.sql, the web push outbox
	// trigger of 0223 recreated with security_signal beside run_finished and
	// agent_approval_required (issue 2410, ADR-0058 E5.8). Guarded on
	// centry.notifications and the outbox function. No table, no permission.
	//
	// 374: shared/0374_database_app_role.sql, the function
	// elitea_runtime.grant_app_role (DML grants for the database app role on
	// every object the migrating owner role owns, and default privileges for
	// what it creates later, tenant schemas included), called when the
	// elitea.app_role setting is present (issue 2965, epic 2949). No table, no
	// permission, no tenant sibling: the default privileges reach every tenant
	// schema the owner creates.
	//
	// 375: shared/0375_pat_purpose.sql, the nullable text column purpose of
	// public.auth_core__token (run, project_system or callback, with a CHECK
	// that a purpose row is a v2 row with an expiry, and a partial index on
	// expires for the scheduler's sweep), and the nullable text column
	// credential_format of centry.audit_events, outside the chain forms
	// (issue 2961). Guarded per table. No table, no permission.
	//
	// 377: shared/0377_database_gateway_role.sql, the functions
	// elitea_runtime.grant_gateway_role (the LLM gateway's narrow role: the
	// tables its queries name, never centry.secrets_*), grant_gateway_tenant
	// (one tenant schema's configuration table) and gateway_role (the
	// recorded role), called by elitea-migrate and tenant provisioning
	// (issue 2966). No table, no permission, no tenant sibling.
	//
	// 378: shared/0378_audit_export_sink_filters.sql, the per-sink filter
	// (filter_sources, min_severity, filter_categories, filter_projects,
	// filter_types) and content_level columns of
	// elitea_runtime.audit_export_sinks, the records already there kept at
	// what they received (issue 2660, ADR-0058 E4.1b). Guarded on the table.
	// No table, no permission.
	//
	// 379: shared/0379_security_signal_responses.sql, the responses of the
	// security signal rules that restrict a person
	// (elitea_runtime.security_signal_responses: throttle_user and
	// require_approval, at most one active per kind and person, always
	// bounded by a day), the engine's evaluations of the derived signals and
	// its cursor, and the throttle_user action and response_id column of the
	// triage reviews when 0361's table exists (issues 2416 and 2676, ADR-0058
	// E5.14a and E5.14b). No permission.
	//
	// 380: shared/0380_audit_export_sink_secrets.sql, the sealed secrets of
	// the administrator export sinks (elitea_runtime.audit_export_sink_secrets:
	// one AES-256-GCM ciphertext per sink and secret name, bound to sink id,
	// name and key version, deleted with the sink) and the created_by and
	// updated_by columns of elitea_runtime.audit_export_sinks (issue 2390,
	// ADR-0058 E4.3a). Guarded on the table. No permission.
	//
	// 381: shared/0381_audit_tables_append_only.sql, the audit tables
	// append-only for the app role (issue 3486): the chain trigger and the
	// erasure functions of 0345 become SECURITY DEFINER with a fixed
	// search_path, the new elitea_runtime.audit_events_retention_batch runs
	// one retention batch as the owner, elitea_runtime.audit_tables_append_only
	// revokes UPDATE, DELETE and TRUNCATE on centry.audit_events and every
	// write on the chain side tables, and grant_app_role (0374's body renamed
	// grant_app_role_dml) calls it after the DML grant. No table, no
	// permission.
	//
	// 383: shared/0383_security_signal_project_content.sql, the per-project
	// excerpt switch of the security signal export
	// (elitea_runtime.security_signal_project_content: one row per project,
	// excerpt_enabled default off, the author cleared on account delete;
	// issue 2430, ADR-0058 E7.2a). 0382 is claimed by an open pull request;
	// a gap costs nothing: the runner applies every version the
	// ledger does not hold, not only those above its head (runner.go), so a
	// lower number that merges later is still applied. No permission: the
	// route uses models.project_settings.edit.
	//
	// 384: shared/0384_execution_suspended_cancel_reason.sql, the
	// cancel_reason execution_suspended of a run a new suspension cancels
	// (issue 2681, ADR-0058 E6.9), which the cancellation projection turns
	// into EXECUTION_SUSPENDED with the suspended blocked notice. No table,
	// no permission.
	//
	// 385: shared/0385_audit_export_cursor_ack_state.sql, the nullable
	// ack_state jsonb of elitea_runtime.audit_export_cursors: the batch a
	// splunk_hec sink with ack: required sent and the indexer has not
	// acknowledged yet, so a restarted relay resumes polling or sends it
	// again on a new channel after the bound (issue 2394, ADR-0058 E4.7).
	// Never a secret. No permission.
	//
	// 386: shared/0386_audit_export_sink_health.sql, the health of an export
	// sink (health ok or paused, paused_reason, paused_since,
	// last_error_class, last_error_at, last_success_at) and the re-drive
	// mark of a dead letter (redrive_requested_at): a refused credential
	// pauses a sink and dead letters can be re-driven (issue 2572,
	// ADR-0058 E4.16). No permission: the re-drive route uses
	// security.export.manage.
	//
	// 388: shared/0388_egress_proxy_undelivered_signals.sql, the egress
	// proxy's per-process count of refusal signals it could not deliver
	// (elitea_runtime.egress_proxy_undelivered_signals: one row per process
	// and signal type, with Main's observation), from which Main raises
	// platform.signal_dropped once per increase (issue 3648, ADR-0058
	// section 3). 0387 is claimed by an open pull request; a gap costs
	// nothing (see 383). No permission.
	//
	// 389: shared/0389_audit_retention_scheduler_role.sql, elitea-scheduler's
	// own database role (issue 3579): elitea_runtime.scheduler_role() records
	// it, grant_scheduler_role grants it the app role's rights and alone
	// EXECUTE on audit_events_retention_batch (taken from the app role;
	// audit_tables_append_only now follows the record), forget_scheduler_role
	// clears the record; a trigger on elitea_runtime.retention_policy refuses
	// a write of the platform admin_audit row to every role but the owner; the
	// erasure functions of 0345 refuse an account that still exists, and
	// elitea_runtime.audit_deleted_accounts (written by an owner trigger on
	// public.auth_core__user) keeps a deleted account id from coming back.
	// No permission.
	//
	// 390: shared/0390_security_audit_catchup_start.sql, data only: an
	// existing security_audit export position still at 0 moves to the start
	// a new one takes (after the partition's rows older than its sink, never
	// after a row still pending in the outbox), now that a sink behind the
	// outbox catches up from the durable store (issue 3628, ADR-0058
	// section 6). No table, no permission.
	//
	// 391: shared/0391_audit_export_positions_owner_functions.sql, export
	// positions move through owner functions only (issue 3673):
	// audit_export_position_start, _advance, _ack_state and _rewind, and
	// audit_export_security_position_advance; audit_tables_append_only now
	// revokes INSERT, UPDATE and TRUNCATE on audit_export_cursors and grants
	// the functions to every role but the recorded scheduler role; the
	// retention_policy trigger of 0389 guards the platform security_audit row
	// too. No permission.
	//
	// 392: shared/0392_audit_export_sink_release_owner_functions.sql,
	// releasing a sink's hold goes through owner functions (issue 3683):
	// audit_export_sink_disable, _delete, audit_export_positions_release
	// (each only with a security audit event about the sink written by the
	// same transaction), audit_export_sink_enable and
	// audit_export_release_gone_partitions; audit_tables_append_only now
	// revokes DELETE on audit_export_cursors, and DELETE and UPDATE of
	// enabled on audit_export_sinks. No permission.
	//
	// 393: shared/0393_shared_chat_links_nullable_expiry.sql, a share link may
	// have no expiry when the administrator allows it (issue 3749):
	// elitea_chat.shared_chat_links.expires_at drops NOT NULL. No permission.
	//
	// 394: shared/0394_execution_steering_target_call.sql, adds nullable
	// target_call_id (1..128 safe call/agent id bytes), updates the injected
	// constraint so child-targeted steering injects without a root chat message
	// group, and adds the partial claim lookup index.
	//
	// 395: shared/0395_external_condition_waits.sql, a run waits for an
	// external condition (ADR-0045 Amendment 1, issues 4120 and 4121):
	// execution_interrupts.kind gains external_condition (action continue
	// only); execution_interrupt_wakes gains kind (fanout_wake or
	// condition_resume) and wait_id with a per-kind derived key;
	// run_chain_links gains the kind condition_resume and `counted`; new
	// tables external_condition_targets, external_condition_rate_budgets and
	// external_waits. No permission.
	//
	// 396: shared/0396_end_of_inherit_tokens.sql, every personal access token
	// with admin_access `inherit` becomes `none` (ADR-0059 R4.2, issue 2548).
	// The CHECK constraint keeps admitting `inherit` so a replica of the
	// previous release can still write during a rolling upgrade. No permission.
	//
	// 397: shared/0397_legacy_permission_names_removal.sql, replaces every grant
	// of runtime.plugins and configuration.governance with the narrow set and
	// deletes the two names (ADR-0059 R4.7).
	// 399: shared/0399_audit_events_chain_form_v4.sql, chain form v4 of
	// centry.audit_events recorded after the head and every earlier cut-over:
	// eight nullable columns (via, mcp_client, tool, plan_id, approval_id,
	// critical_apply, conversation_id, turn_id) hashed by v4, two CHECKs, a
	// refresh of the cached plans of the routines that read the table (issue
	// 3806, ADR-0064 F.3). 0396 and 0397 sit just below it. No permission.
	// 400: shared/0400_external_wait_check_requests.sql, Check now and the
	// webhook re-check (issues 4122 and 4123): external_waits gains
	// check_requested_at and external_condition_targets recheck_requested_at,
	// the two compare-and-set timestamps of the per-minute and per-30-second
	// limits. No permission.
	// 401: shared/0401_scheduled_evaluations.sql, the scheduler's memory and
	// claim for the evaluation of an agent's default version (issue 4162):
	// elitea_lifecycle.scheduled_evaluations. No data, no permission.
	// 402: shared/0402_gateway_request_log_client_session.sql, the session
	// label a client gives its model calls (issue 4298):
	// gateway.llm_request_logs.client_session, nullable. No permission.
	// 403: shared/0403_native_client_kind.sql, the `mcp` kind of a registered
	// native client (issue 3811, ADR-0064 M0.2): native_clients gains kind and
	// metadata_document_url, native_authorizations and native_sessions gain
	// resource and scopes, and revoke_reason admits setting_off. Every existing
	// client reads as `app`. No permission.
	// 404: shared/0404_credential_governance_mode.sql, the runtime mode of
	// credential governance (ADR-0039 Amendment 2, issue 4224): the state and
	// history tables with their constraint trigger, the would-deny aggregate,
	// and the two permissions models.credential_governance.mode.manage and
	// .approve, granted to super_admin and admin in the administration mode.
	// Empty with the flag off.
	//
	// 405: shared/0405_native_default_project.sql, the default project of a
	// model endpoint sign-in (ADR-0064 A2.8, issue 4274): native_authorizations
	// and native_sessions gain default_project_id, NULL for every existing row.
	// No permission.
	//
	// 406: shared/0406_admin_plans.sql, the plan store of the admin MCP tools
	// (ADR-0064, issue 3820): elitea_auth.admin_plans, admin_plan_payloads and
	// admin_plan_receipts, empty after the migration. No permission.
	//
	// 407: shared/0407_project_and_team_guids.sql, centry.project.uuid and
	// elitea_chat.agent_teams.uuid (random default, unique, not null) and
	// elitea_runtime.guid_check, the record of the last GUID check (issue
	// 4470). No permission.
	//
	// 408: shared/0408_storage_guid_copies.sql, the state of the storage copy to
	// names with GUIDs: elitea_storage.guid_projects and guid_copies, empty
	// after the migration (issue 4471). No permission.
	//
	// 409: shared/0409_credential_would_deny_event_time.sql,
	// credential_would_deny.last_event_at: when the audit event of a would-deny
	// group was last written, so a group writes one event per 24 hours
	// (ADR-0039 Amendment 2, A2.2; issue 4224). No permission.
	//
	// 410: shared/0410_agent_monitoring.sql, the consent record
	// (elitea_lifecycle.monitoring_consents, append-only), the watch list
	// (elitea_lifecycle.monitored_agents) and the four permissions
	// models.applications.evaluation.monitoring.read, .manage, .consent and
	// .analyze (ADR-0040 Amendment 1, story 1; issue 4129).
	//
	// 411: shared/0411_retention_class_monitoring_evidence.sql, the retention
	// class monitoring_evidence, 180 days by default, a project may only shorten
	// it (ADR-0040 Amendment 1, A1.7; issue 4131).
	//
	// 412: shared/0412_admin_plan_confirmations.sql, the confirmation of a plan
	// by its person (ADR-0064, issue 3821): admin_plan_confirmations, and the
	// target and reach columns of admin_plan_payloads. No permission.
	//
	// 413: shared/0413_admin_elicitation_states.sql, the state of an elicitation
	// of the administration MCP endpoint (ADR-0064, issue 3823):
	// elitea_auth.admin_elicitation_states. No permission.
	//
	// 414: shared/0414_admin_plan_slots.sql, the credential slots of a plan
	// (ADR-0064, issue 3824): elitea_auth.admin_plan_slots, sealed and deleted with
	// the plan payload, and the outbox of its audit rows. No permission.
	//
	// 415: shared/0415_inventory_refresh_sources.sql, the memory of the
	// Inventory auto-refresh poller (issue 4213): elitea_runtime.
	// inventory_refresh_sources and inventory_refresh_scan, empty after the
	// migration (the default is off). No permission.
	//
	// 416: shared/0416_vector_guid_keys.sql, the state of the pass that adds the
	// GUID keys to the vector store: elitea_runtime.vector_guid_pass and
	// vector_guid_projects, empty after the migration (issue 4472). No
	// permission.
	//
	// 417: shared/0417_chat_templates.sql, a project's chat templates (issue
	// 4237): elitea_chat.chat_templates (the slot column and its unique key
	// are the limit of five, a partial unique index the one default) and
	// chat_template_participants, which store ids, not names. No permission:
	// the project settings write and the project read already exist.
	//
	// 418: shared/0418_sandbox_dependency_cache.sql, project-scoped
	// content-addressed dependency bundle cache index:
	// elitea_runtime.sandbox_dependency_cache, with TTL expiry, per-project
	// quota eviction, and fenced two-phase garbage collection. No permission:
	// access is strictly bound to an active verified execution claim.
	//
	// 419: shared/0419_inbound_webhook_directory.sql, which project owns an
	// inbound webhook (ADR-0069, issue 4550): elitea_runtime
	// .inbound_webhook_directory, written with the webhook row of tenant 0272.
	// No permission.
	//
	// 431: shared/0431_execution_platform_upgrade_cancel_reason.sql, the
	// cancel_reason platform_upgrade of a run that the switch to GUIDs ends
	// (ADR-0068, issue 4481), which the cancellation projection turns into
	// PLATFORM_UPGRADED. The number is taken on the integration branch and is
	// renumbered when the branch merges. No table, no permission.
	//
	// 432: shared/0432_audit_guid_chains.sql, the hash chains of the audit under
	// GUID partitions and what an old chain is closed to (issue 4480). No
	// permission.
	//
	// 433: shared/0433_ledger_guid_chains.sql, the same for the security
	// signal ledger and the step records of a run: GUID columns, a partition
	// that may be a GUID, what an old partition is closed to (issue 4480). No
	// permission.
	//
	// 434: shared/0434_notification_held_guid.sql, centry.notification_held for
	// a project that is a GUID (ADR-0068). No table, no permission.
	//
	// 435: shared/0435_object_guid_columns.sql, a uuid column on the other
	// object tables, seq (the internal order) on the tables read by their
	// number, and guid and lookup_no on the tokens (ADR-0068, issue 4673).
	// No permission.
	//
	// 436: shared/0436_user_guid_evidence.sql, the GUID of the person beside the
	// number in the sealed audit and ledger tables, the chain form v6, the
	// erasure and the legal hold by GUID, and a scope id of 80 characters in the
	// budget ledger (ADR-0068 Amendment 3, issue 4674). No permission.
	//
	// 437: shared/0437_release_guid_and_orphan_erasure.sql, a uuid column on the
	// objects 0435 left out, the erasure of the events of removed people by GUID
	// and the order columns of the release tables (ADR-0068, issues 4682 and
	// 4683). No permission.
	//
	// 438: shared/0438_webhook_manage_permission.sql, the permission to see and
	// manage every webhook of a project, granted to the project role admin
	// (ADR-0069 decision 12, issue 4554).
	//
	// 439: shared/0439_object_project_keys.sql, the project keys of the encryption
	// of private files, the record of destroyed keys and the classes that are
	// closed to plaintext (ADR-0063, issue 4515). No permission.
	//
	// 440: shared/0440_execution_delegated_launches.sql, immutable Main-owned
	// receipts for dynamically admitted Orchestrator Stage 3 delegated launches
	// backing the orchestrator_launch saved-child scope family (Track D1a).
	// No permission.
	//
	// 441: shared/0441_index_registry_target.sql, the target and the branch an
	// index run read, kept on the registry row so a scheduled run reads them
	// again (ADR-0044 amendment 2, issue 4593). No permission.
	//
	// 442: shared/0442_webhook_grant_ledger.sql, the ledger reason webhook_grant
	// and the webhook and the target of the call on a ledger row (ADR-0069
	// decision 14, issues 4560 and 4588). No permission.
	//
	// 443: shared/0443_version_revision_origin.sql, who wrote a draft revision and what
	// the apply of an agent file recorded (ADR-0070, issue 4565).
	//
	// 444: shared/0444_approval_ledger_resolved_target.sql, the target a call goes
	// to, on the ledger row (ADR-0044 amendment 2, issue 4592). No permission.
	//
	// 445: shared/0445_fresh_authentications.sql, the table of the fresh sign-in
	// primitive: one row per request to sign in again now, completed once and
	// consumed once, never a browser session (ADR-0064, issue 3835). No permission.
	//
	// 446: shared/0446_plan_approvals.sql, the approval of a critical plan from a
	// client: the person signed in again and approved this content, consumed once
	// by the apply that takes the lease (ADR-0064, issues 3836 and 3837). No
	// permission.
	//
	// 447: shared/0447_widen_depth6_and_member_path_1024.sql, widen
	// execution_saved_child_definitions.member_path CHECK to 1024 bytes and
	// ephemeral_agents_depth CHECK to depths 1 through 6. No permission.
	//
	// 448: shared/0448_admin_assistant.sql, the hidden project of the admin
	// assistant and the 15-minute execution grant of one of its turns, revoked by
	// triggers in the transaction of the event that ends it (ADR-0064 section 4,
	// issue 3829). No permission.
	//
	// 449: shared/0449_end_sessions_of_the_old_console_mcp_address.sql, ends the
	// sign-in requests and sessions issued for the console's MCP endpoint at its
	// previous path, with the reason of the setting that switches it off. No
	// permission.
	//
	// 450: shared/0450_console_assistant_panels.sql, the panel of the console
	// assistant and the turns it starts (the fifteen minutes count from the
	// panel's opening). No permission.
	//
	// 451: shared/0451_project_backups.sql, the journal of project backups and
	// restores, the archives the server keeps for 7 days, and the permissions
	// project.backup.create, project.backup.download and project.restore.apply for
	// the project role admin (issue 3920).
	//
	// 452: shared/0452_platform_texts_permissions.sql, platform.texts.view and
	// platform.texts.manage for super_admin and admin: a write of an AI
	// instruction (service_prompt) or a display setting (environment_settings)
	// takes platform.texts.manage.
	//
	// 453: shared/0453_command_outbox_claim.sql, the nullable claimed_until
	// column the agent publisher leases the rows it lists with, so Main
	// replicas take different commands (ADR-0074, issue 4839).
	// 454: shared/0454_agent_admission_bounded_count.sql, the admission guard
	// counts up to the limit and stops (ADR-0074, issue 4840).
	//
	// 456: shared/0456_processed_event_ids_processed_at_index.sql, the index
	// on gateway.processed_event_ids (processed_at) that the dedup ledger's
	// retention sweep needs (issue 4872).
	//
	// 457: shared/0457_schedule_pass_cursor.sql, elitea_runtime.
	// schedule_pass_cursors: where the next pipeline schedule pass starts, so
	// a pass that is cut at its budget does not start at the same tenant again
	// (issue 4875).
	//
	// 458: shared/0458_native_auth_retention_indexes.sql, the partial indexes the
	// native sign-in retention sweeper reads (ADR-0078, issue 4877).
	//
	// 459: shared/0459_native_sessions_revoked_index.sql, the partial index of
	// the sessions, in a file of its own after 0458.
	//
	// 460: shared/0460_execution_nested_agents.sql, the saved agents a run was
	// given as sub-agents, so that stopping an agent also stops the runs that
	// hold it as a sub-agent.
	//
	// 463: shared/0463_project_keys_outlive_the_project_row.sql, the foreign key of
	// the project keys goes, so the delete of a project destroys its key as its
	// last step, and a column for the record of the destroyed key outside the
	// database (ADR-0063, issue 4522). No permission. 461 and 462 are free.
	//
	// 470: shared/0470_tenant_clone_recipe.sql, the recipe that a new project is
	// copied from, so its creation does not read the whole catalog (issue 5011).
	//
	// 475: shared/0475_toolkit_launch_receipts.sql, the kind toolkit in the receipts
	// of delegated launches (ADR-0080, issue 5041).
	require.EqualValues(t, 475, Head(shared))

	tenant, err := LoadManifest(platformmigrations.Files, ScopeTenant)
	require.NoError(t, err)
	// 125: tenant/0125_entity_tool_mapping_entity_id.sql.
	//
	// 126: tenant/0126_chat_folders_and_selected_conversations.sql, which gives
	// the ledgered corpus the conversation-folder objects that until now existed
	// only in the dev bootstrap — chat_conversation_folders,
	// chat_conversations.folder_id and attachment_participant_id, and
	// chat_selected_conversations. 0123 declared a chat_conversations that was a
	// strict SUBSET of the deployed one because it mirrored the sqlc COMPILER
	// projection, which is a projection of the queries and not of the schema.
	// The corpus could therefore not rebuild the shape every deployment runs,
	// and the repository test template — built from the corpus alone — could not
	// execute a single line of folder SQL.
	//
	// 127: tenant/0127_chat_message_attachment_items.sql, which takes ownership
	// of chat_messages_attachment (#606). Its absence was why an uploaded chat
	// attachment was conversation-scoped only, with no association to the
	// message it was sent with: it never rendered inline in the transcript, and
	// the legacy per-message attachment cleanup had nothing to iterate.
	//
	// 128: tenant/0128_owner_id_column_meanings.sql, which writes what
	// `owner_id` and `author_id` mean onto the columns themselves (#533). The
	// one name holds a PROJECT in `elitea_tools` and a USER in
	// `chat_conversation_folders`, and no foreign key catches either, so a join
	// written on the wrong assumption returns rows that look valid. The file
	// adds no constraint: a project column would reference `centry.project`,
	// which shared/0071, 0073 and 0098 each refuse for the same reason, and a
	// user column would reference a legacy table that a corpus-only database
	// does not have. It records the disagreement over `applications.owner_id`
	// rather than hiding it.
	//
	// 129: tenant/0129_chat_canvas_tables.sql, which takes ownership of
	// chat_messages_canvas, chat_canvas_versions and
	// chat_canvas_version_authors. ConversationsRepo referenced the first two
	// and nothing created either, so POST
	// /elitea_core/canvases/prompt_lib/{projectID} — a registered route behind
	// a permission shared/0068 seeds — answered 42P01 on every deployment the
	// legacy runtime never touched, and GetMessageByUUID's unconditional LEFT
	// JOIN would have done the same for every message read once its GET was
	// bound, which the same session did.
	//
	// 130: tenant/0130_eval_dimensions.sql, the evaluation dimension library —
	// the FIRST and, for now, the ONLY Agent Evaluation table. The baseline UI
	// spans 19 `eval_*` path families; the library is the one with no
	// orchestrator, judge model or code sandbox behind it, so it is the one
	// that can ship correct while the run engine is unbuilt. `eval_suites`,
	// `eval_bindings`, `eval_datasets`, `eval_dataset_cases`, `eval_runs`,
	// `eval_results` and `eval_human_scores` are deliberately absent and must
	// arrive with the code that reads them.
	//
	// 131: tenant/0131_owner_id_meanings_and_guards.sql, the second half of
	// issue #533. 0128 wrote the meanings onto the columns and added no
	// constraint, so `applications.owner_id` stayed DISPUTED: the legacy
	// runtime reads it as a project and every writer here stored a user. 0131
	// settles it as the PROJECT, repairs the rows that hold a user id, and
	// gives the PROJECT-kind columns a FOREIGN KEY to centry.project(id). It
	// also states the meaning of both `prompt_collections` columns, which 0128
	// deliberately left blank, and it replaces the NO ACTION foreign key that
	// 0130 put on eval_dimensions.application_id with the same key ON DELETE
	// CASCADE, so an agent with a dimension can still be deleted.
	//
	// 132: tenant/0132_eval_datasets_runs.sql, Agent Evaluation slice 2 — the
	// four tables the smallest end-to-end slice needs: eval_datasets,
	// eval_dataset_cases, eval_runs and eval_results. 0130's header listed all
	// seven remaining tables as "must arrive with the code that reads them";
	// this file brings four of them with that code. eval_suites, eval_bindings
	// and eval_human_scores stay absent, and the run carries a per-run
	// `snapshot` instead of a suite: a dimension is editable, so a scorecard
	// that re-read the live library would silently re-scale a finished run
	// (the normalisation divides by the scale range and flips on polarity).
	//
	// Every foreign key to `applications` is ON DELETE CASCADE from the start,
	// which is 0131's decision applied rather than re-litigated: 0130's NO
	// ACTION key made an agent carrying an evaluation row undeletable and
	// stopped a project delete on the same row, and 0131 had to repair it.
	// `ON DELETE SET NULL` is not the alternative here, because a NULL
	// application_id means "a project-wide dataset" — SET NULL would promote
	// one agent's dataset into the whole project's library.
	//
	// 133: tenant/0133_pipeline_triggers_and_schedules.sql, the storage for the
	// two unattended pipeline entry points the legacy runtime had and this stack did not —
	// an inbound signed trigger (issue 192) and a per-pipeline cron (issue
	// 193). It introduces NO permission, so it has no shared sibling: the read
	// is `models.applications.version.details` and every write is
	// `models.applications.version.update`, both already seeded.
	//
	// 134: tenant/0134_application_updated_at.sql, the `updated_at` column
	// `applications` never had. The API has always answered the field — the
	// domain struct declares it and `omitempty` is inert on a time.Time — so
	// every agent every client ever listed carried "0001-01-01T00:00:00Z" as
	// its last-modified date. It introduces NO permission and no table, so it
	// has no shared sibling.
	//
	// 135: tenant/0135_chat_message_feedback.sql, the like/dislike +
	// optional-comment control on a chat message (#880). A new table rather
	// than a bent-shape reuse of `social_feedbacks`: that table has no
	// unique constraint on (entity_name, entity_id, user_id) — a second
	// CreateFeedback call inserts a duplicate row instead of replacing the
	// first — a 1-5 `rating` shape rather than binary like/dislike, and an
	// `entity_id INTEGER` that cannot hold chat_message_group's real
	// identifier (its uuid). `chat_message_feedback` is one row per
	// (message, user), UNIQUE-constrained so the route can upsert instead of
	// de-duplicating on read, and CASCADE-deleted with its message. It
	// introduces NO permission (the route reuses
	// `models.chat.messages.details`, the same string GetMessage already
	// declares — reading a message's feedback is not a wider claim than
	// reading the message), so it has no shared sibling.
	//
	// 136: tenant/0136_skill_version_lineage.sql, which gives skill_versions a
	// nullable `parent_version_id` (ON DELETE SET NULL). #874 gives a skill
	// multiple named skill_versions rows the way application_versions already
	// gives an agent — CreateVersion clones a version's content into a new
	// named row and RestoreVersion copies a named version's content back onto
	// `base` — and this column is where each write records which version it
	// came from. No new table and no permission, so no shared sibling.
	// 137: tenant/0137_personal_memory_entries.sql, persistent
	// cross-conversation personal memory (#870). One row per remembered
	// fact, scoped to (project, user_id) the same way chat_message_feedback
	// (135) is. `user_id` is not a foreign key (same reason as 135).
	// `source_conversation_uuid` deliberately carries no foreign key and no
	// ON DELETE action, so a memory outlives the conversation it was
	// captured from. It introduces NO permission (the CRUD routes reuse
	// `models.chat.conversation.details` for reads and
	// `models.chat.conversation.update` for writes), so it has no shared
	// sibling.
	// 138: tenant/0138_pipeline_trigger_auth_mode.sql, the provider SIGNATURE
	// mode an inbound pipeline trigger had no way to express (#970). 0133
	// gives a trigger one credential shape — a bearer secret compared against
	// `token_hash` — and a GitHub repository webhook cannot send one: it signs
	// the raw body and sends `X-Hub-Signature-256`. Three columns rather than
	// a jsonb blob (the table has none, and all three are read on the inbound
	// path), each with a DEFAULT that keeps every existing row on the bearer
	// mode, and a CHECK on each vocabulary so an unknown value cannot fall
	// through to the weaker branch. It introduces NO permission and no table,
	// so it has no shared sibling.
	// 139: tenant/0139_pipeline_trigger_gitlab_modes.sql, GitLab webhooks
	// for an inbound pipeline trigger (legacy issue 6664). It widens 0138's
	// three CHECK constraints: the `gitlab` provider (its secret token is
	// the bearer secret sent in X-Gitlab-Token), the `standard_webhooks_hmac`
	// mode (what a GitLab signing token sends), and the signature-header rule
	// to every mode but `token`. No table and no permission, so no shared
	// sibling.
	// 140: tenant/0140_pipeline_trigger_deliveries.sql, the signed
	// deliveries an inbound trigger has admitted, keyed by the delivery's
	// signed identity (Standard Webhooks `webhook-id`, or the HMAC-signed raw
	// body), so a replay or a provider retry answers the first run instead of
	// starting a second (PR #1027 review). A table and no permission, so no
	// shared sibling.
	// 141: tenant/0141_eval_dataset_case_excluded.sql, an `excluded` flag on
	// an evaluation dataset case (legacy issue 6700). A run start freezes the
	// active cases into its snapshot. One column and no permission (the case
	// write reuses `models.applications.evaluation.dataset.update`), so no
	// shared sibling.
	// 142: tenant/0142_pipeline_trigger_agent_controls.sql, three facts the
	// inbound trigger needs once it starts AGENT versions (legacy issue
	// 6656): the kind the credential was issued for (`target_kind`, so a
	// trigger on a version edited from a pipeline into an agent is refused),
	// the provider events it admits (`event_filter`), and whether a caller
	// may re-value the agent's variables (`allow_variable_overrides`).
	// Columns and no permission, so no shared sibling.
	// 143: tenant/0143_strip_llm_settings_webhook_secret.sql, a data-only
	// migration that removes the plaintext `webhook_secret` the agent
	// editor's dead "Webhook secret" model setting wrote into
	// `application_versions.llm_settings`. No table and no permission, so no
	// shared sibling.
	// 144: tenant/0144_chat_sync.sql, incremental sync for conversations and
	// messages (ADR-0025 WP6): a trigger-maintained `sync_at` stamp on
	// chat_conversations and chat_message_group (internal; `updated_at` keeps
	// its wire meaning), throttled child -> parent bumps from groups, items,
	// text and participant mappings, and chat_sync_tombstones for deletions
	// and lost access. No permission, so no shared sibling (shared 0144 is the
	// notification half, not a grant). Authored as tenant 0142 and renumbered
	// at merge: main landed 0141-0143 while this branch was open.
	// 145: tenant/0145_chat_conversation_activity.sql, a new message group
	// stamps its conversation's `updated_at` (throttled to one per second),
	// so the list's "last modified" order and age follow chat activity
	// (Agent Zefir E2E DEF-R7). A trigger and no permission, so no shared
	// sibling.
	// 146: tenant/0146_eval_run_resume_count.sql, `eval_runs.resume_count`
	// counts the sweep's resumes of a run whose process died, so the sweep
	// fails a run that keeps dying after MaxResumes and not after a fixed age.
	// A column and no permission, so no shared sibling.
	// 147: tenant/0147_chat_canvas_versions_newest_index.sql, an index on
	// chat_canvas_versions (canvas_item_id, created_at DESC, id DESC) for the
	// "newest version of this canvas" lookup the turn resolvers now make for
	// every canvas on every turn (canvas text in chat history, #1097). An
	// index and no permission, so no shared sibling.
	// 148: tenant/0148_chat_message_group_author_newest_index.sql, an index on
	// chat_message_group (author_participant_id, created_at DESC) for the
	// "user's previous turn" lookup memory recall makes on every turn
	// (ADR-0029 decision 8). An index and no permission, so no shared sibling.
	// 149: tenant/0149_chat_conversation_memory_taint_cleanup.sql, an AFTER
	// DELETE trigger on chat_conversations that removes the conversation's
	// personal-memory taint (shared/0166, worker unit M9) on every delete path.
	// 150: tenant/0150_chat_conversation_activity_utc.sql, 0145's activity
	// bump writes chat_conversations.updated_at as the UTC wall clock (now()
	// AT TIME ZONE 'UTC'), like every Go writer of the naive chat columns. A
	// function body and no permission, so no shared sibling.
	// 151: tenant/0151_chat_conversation_archives.sql, the project's
	// conversation archive (client contract 1.10), one row per archived
	// conversation with a cascading key to chat_conversations. Its routes
	// reuse models.chat.conversation.details, so no shared sibling.
	// 152: tenant/0152_chat_messages_attachment_object_index.sql, an index on
	// chat_messages_attachment (bucket, name) for the deletes' "another row
	// still names this object" probe (a fork can share an object). An index,
	// no permission.
	// 153: tenant/0153_chat_conversation_reads.sql, the per-user read
	// markers of the conversation list's `unread` (client contract 1.12),
	// the turn-only conversation sync bump, and the newest-group and paused
	// indexes the list's `activity` reads. markConversationRead reuses
	// models.chat.conversation.details, so no shared sibling.
	// 154: tenant/0154_strip_toolkit_pgvector_configuration.sql, removes the
	// retired `pgvector_configuration` key from elitea_tools.settings (#1359).
	// Data only, no permission, so no shared sibling.
	// 155: tenant/0155_chat_conversation_fork_id_index.sql, a partial index on
	// chat_conversations (author_id, meta->'forked_from'->>'fork_id') for the
	// fork's fork_id replay lookup (#1420). An index, no permission.
	// 156: tenant/0156_chat_conversation_local_child_index.sql, two partial
	// indexes on chat_conversations WHERE source = 'local_child' for the
	// cloud child turn's poll (child/parent execution id) and its start's
	// replay lookup (parent execution id, idempotency key) (#1239). Indexes,
	// no permission.
	// 157: tenant/0157_chat_participant_mapping_conversation_cascade.sql,
	// chat_participant_mapping.conversation_id's key to chat_conversations
	// becomes ON DELETE CASCADE, the shape the dev bootstrap always had
	// (#1429). No data, no permission.
	// 158: tenant/0158_unattended_run_mandates.sql, the attached mandate of
	// a governed pipeline schedule, pipeline trigger (`mandate_id`) and index
	// schedule (index_schedule_mandates), and the three governed schedule
	// skips in last_result (#1122). NULL and empty with the flag off. No
	// data, no permission.
	// 159: tenant/0159_workspace_thread_targets.sql, the workspace_thread
	// target of a pipeline schedule and an inbound trigger (ADR-0045
	// decision 9, #1440): target_kind on the schedule, the thread, prompt
	// and grant columns on both tables, the trigger's last_execution_id and
	// the skip skipped_thread_busy. No data, no permission.
	// 160: tenant/0160_application_version_soul.sql, the nullable
	// application_versions.soul jsonb column (ADR-0050 decision 1a, issue
	// 1604). No data, no permission.
	// 161: tenant/0161_chat_message_group_parked_index.sql, the partial index
	// of message groups parked on fan-out cards and chat_group_meta_paused
	// with the park (FU-284), so "needs you" counts a parked fan-out. No data,
	// no permission.
	//
	// 162: tenant/0162_chat_participant_kinds.sql, chat_participants.kind,
	// chat_participant_mapping.persona and chat_message_group's author_kind,
	// addressed_to, visibility and cause, their insert triggers and a
	// backfill from entity_name and sent_to_id (ADR-0050 decision 7a and 7b,
	// issue 1605). No permission.
	//
	// 163: tenant/0163_agent_memory_entries.sql, an agent's own memory per
	// project: agent_memory_entries, agent_memory_entry_versions and
	// agent_memory_subject_optouts (ADR-0050 decision 1b, issue 1607). No
	// data, no permission.
	//
	// 164: tenant/0164_legacy_built_tenant_shape.sql, the columns and tables a
	// schema the legacy runtime built lacks and Main reads: elitea_tools
	// owner_id (backfilled with the schema's project), env_vars and uuid,
	// index_meta and social_likes, each as create_tenant_schema declares it.
	// No permission.
	//
	// 165: tenant/0165_application_version_avatar_pack.sql, the nullable
	// application_versions.avatar_pack jsonb column (ADR-0050 decision 6,
	// issue 1619). No data, no permission.
	//
	// 166: tenant/0166_agent_heartbeat_settings.sql, the heartbeat state of
	// each proactive agent and the project switch proactive_agents_enabled
	// (ADR-0050 decision 2, issue 1618). No data, no permission.
	//
	// 167: tenant/0167_chat_message_context_views.sql, the view each agent
	// answer was given: reader, mode, window, digest and the projected
	// message ids with why each was dropped (ADR-0050 decision 9, issue
	// 1669). No data, no permission.
	//
	// 169: tenant/0169_chat_message_context_view_frames.sql, an answer's view
	// stored as a delta against the reader's previous one: the immutable
	// chat_message_context_view_frames chain (keyframe every 64) and
	// chat_message_context_views.frame_id (issue 1893). Rows written before
	// it keep their full entries. No data, no permission.
	//
	// 170: tenant/0170_chat_message_subagent_lanes.sql, one row per
	// sub-agent lane (chat_message_subagent_lanes), replacing the
	// whole-array rewrite of chat_message_group.meta.subagents_v1 (#1823
	// follow-up, issue 1923). No data, no permission.
	//
	// 171: tenant/0171_agent_memory_orphans.sql, when an agent's memory
	// lost its agent, so the retention sweep can purge it after the
	// retention period (ADR-0042, issue 1658). No data, no permission.
	//
	// 172: tenant/0172_entity_name_description_limits.sql, entity
	// descriptions truncated to 2000 characters and names to 128, with CHECK
	// constraints where only the handlers write (issue 1968). No permission.
	//
	// 244: tenant/0244_eval_suites_human_scores.sql, eval_suites (run
	// settings and limits), the append-only eval_human_scores and the
	// eval_runs.limit_reached column (issues 2008, 2013). The
	// tenant history is numbered with the shared one at merge. No permission.
	//
	// 246: tenant/0246_eval_runtime_plane.sql, the runtime_plane execution
	// mode and its per-case limits on eval_suites, and eval_case_runs, the
	// execution each case ran as (issues 2011 step B, 2013 step 2). No
	// permission.
	//
	// 247: tenant/0247_project_entity_folders.sql, project_folders and
	// project_folder_items, the shared per-kind folders of the Agents,
	// Pipelines, Skills, Toolkits and MCPs lists (issue 2048). No permission.
	//
	// 248: tenant/0248_agent_memory_vector_trigger.sql, the trigger that
	// writes the shared agent memory vector journal when an entry changes,
	// and the one-time enqueue of the active entries (issue 1657). No
	// permission.
	//
	// 249: tenant/0249_project_folder_item_order_and_pins.sql, the order of an
	// entity inside its project folder and the personal Pinned group of the
	// Agents, Pipelines, Skills, Toolkits and MCPs lists (issue 1628). No
	// permission.
	//
	// 250: tenant/0250_skill_trust.sql, skill_trust: a project's trust in one
	// revision of a skill written in another project, so its text reaches the
	// model as an instruction and not as quoted untrusted data (ADR-0051
	// amendment 1, skills epic 2169 story S1). No permission.
	//
	// 251: tenant/0251_conversation_skills.sql, conversation_skills: the skills
	// (or Marketplace listing versions, by reference) pinned to a conversation
	// (ADR-0050 amendment 1, skills epic 2169 story S3). No permission.
	//
	// 252: tenant/0252_delegation_grants.sql, delegation_grants: one pinned
	// grant per composition edge (caller, callee, edge kind), the set the
	// worker reads as G(Y to X) (ADR-0044 amendment 1, delegation epic 2156
	// story S2a). No permission.
	//
	// 253: tenant/0253_delegation_drift.sql, delegation_grants.drift and
	// closure, and delegation_drift_notices, the once-per-edge-and-digest
	// notice record (delegation epic 2156 story S4). No permission.
	//
	// 254: tenant/0254_delegation_migration.sql, delegation_migration_runs, the
	// record that the one-time migration of existing compositions to pending
	// legacy grants ran for the project, and the queue index (delegation epic
	// 2156 story S6). No permission.
	//
	// 255: tenant/0255_chat_conversation_client_request_id_index.sql, a
	// partial index on chat_conversations (author_id,
	// meta->>'client_request_id') for the idempotent create (#3077). No
	// permission.
	//
	// 256: tenant/0256_skill_package_files_and_spec.sql, skill_version_files,
	// skill_file_content_refs, and skill_versions.{manifest_sha256,
	// frontmatter_json, run_settings} for skill package bundles and Agent
	// Skills Spec frontmatter. No permission.
	//
	// 257: tenant/0257_builder_changesets.sql, builder_changesets for durable
	// fingerprint-deduplicated proposals and atomic single-use apply claims
	// of the unified elitea_core/builder MCP category (#7383, #7214). No permission.
	//
	// 258: tenant/0258_pipeline_draft_sessions.sql, pipeline_draft_sessions
	// for tenant-scoped 1h TTL stateful multi-step pipeline authoring with
	// optimistic expected_revision CAS and bounded draft JSONB size. No permission.
	//
	// 259: tenant/0259_canonical_tool_mapping_entity_type.sql, a data-only
	// rewrite of entity_tool_mapping rows stored under an entity_type other
	// than `agent` (a `pipeline` sent to the relation route, the `application`
	// the import and the fork wrote) to the one type a run reads; a row that
	// would collide with an existing `agent` row is deleted (#3349). No table,
	// no permission, so no shared sibling.
	//
	// 260: tenant/0260_conversation_skill_settings.sql,
	// conversation_skill_settings: a conversation's "Let the model use project
	// skills", one row per conversation that changed it, no row being on
	// (ADR-0050 amendment 3, issue 3642). No permission.
	//
	// 261: tenant/0261_pipeline_schedule_timezone.sql,
	// pipeline_schedules.timezone: an IANA zone for the cron, NULL meaning
	// UTC as before (issue 3782). No permission.
	//
	// 262: tenant/0262_eval_runs_limit_unchecked.sql,
	// eval_runs.limit_unchecked: 'cost' when a run's cost limit could not be
	// checked because a model call has no catalogue price (issue 4143). No
	// permission.
	//
	// 263: tenant/0263_pipeline_trigger_external_condition_recheck.sql,
	// pipeline_triggers.target_kind admits `external_condition_recheck`, the
	// optional webhook that only moves a waiting target's next poll to now
	// (ADR-0045 Amendment 1, A1.7; issue 4123). No permission.
	//
	// 264: tenant/0264_chat_message_group_answering_version.sql,
	// chat_message_group.answering_version_id and answering_release_id: the
	// agent version (and release) that answered a chat turn, written at
	// admission; NULL for every turn before it (ADR-0040 Amendment 1, story
	// 0; issue 4131). No permission.
	//
	// 265: tenant/0265_monitoring_runs_and_turn_results.sql, monitoring_runs
	// and monitoring_turn_results: runs that score stored chat turns, with the
	// conversation key the erase uses and no turn text (ADR-0040 Amendment 1,
	// story 2; issue 4131). No permission; the monitoring permissions are
	// story 1's shared migration.
	//
	// 266: tenant/0266_object_guids.sql, no NULL in the uuid column of chats,
	// agents, agent versions, toolkits, skills and skill versions (issue 4470).
	// No permission.
	//
	// 267: tenant/0267_eval_expected_path.sql, eval_dataset_cases.expected_path
	// (the rules of a case's tool path) and the built-in platform dimension
	// "Expected path" with the `path` engine (issue 4135). No permission.
	//
	// 268: tenant/0268_eval_suite_overrides.sql, eval_suites.dimension_overrides
	// and excluded_case_ids: the weight and target of a dimension, and the
	// cases left out, for runs of one suite only (issues 4140, 4148). No
	// permission.
	//
	// 269: tenant/0269_delegation_grants_second_approver.sql,
	// delegation_grants.second_approver_required and its CHECK that the approver
	// of such a grant is not its proposer (ADR-0039 Amendment 2, A2.9; issue
	// 4134). Every existing row reads false. No permission.
	//
	// 270: tenant/0270_monitoring_run_outcome.sql, monitoring_runs.outcome
	// (passed, warning or failed), the status the list of watched agents shows
	// (ADR-0040 Amendment 1, A1.6; issue 4129). No permission.
	//
	// 271: tenant/0271_monitoring_run_reservation.sql, monitoring_runs
	// .reserved_count and one running run per agent (issue 4131). No
	// permission.
	//
	// 272: tenant/0272_inbound_webhooks.sql, inbound_webhooks and
	// inbound_webhook_deliveries (ADR-0069, issue 4550): a webhook is a resource
	// of its own with a uuid id, an owner and a state. No permission.
	//
	// 273: tenant/0273_chat_tombstone_group_number.sql,
	// chat_sync_tombstones.group_id, the number of a deleted message group, so
	// the tombstone keeps it when entity_id becomes a uuid (ADR-0068). No
	// permission.
	//
	// 274: tenant/0274_object_guid_columns.sql, the same for the project
	// tables (ADR-0068, issue 4673). No permission.
	//
	// 275: tenant/0275_chat_order_by_seq.sql, the chat indexes end in seq in
	// place of id (ADR-0068, issue 4679). No permission.
	//
	// 276: tenant/0276_index_guid_and_evaluation_order.sql, the uuid column
	// of index_meta and seq of eval_human_scores and monitoring_turn_results
	// (ADR-0068, issues 4681 and 4680). No permission.
	//
	// 277: tenant/0277_inbound_webhook_limits_and_run_version.sql, the limit
	// of runs that wait for an approval on a webhook, and the version and the
	// release of each delivery's run (ADR-0069, issue 4557). No permission.
	//
	// 278: tenant/0278_inbound_webhook_owner_change.sql, the request to change
	// the owner of a webhook while it waits for the new owner (ADR-0069
	// decision 7a, issue 4554). No permission.
	//
	// 279: tenant/0279_eval_path_dimensions_by_rule.sql, eval_dimensions.path_rule
	// and the one-row-per-rule index of the three built-in path dimensions
	// (issue 4135). No permission.
	//
	// 280: tenant/0280_monitoring_analyses.sql, the count of the analyses of chat
	// history, no text (issue 4130). No permission.
	//
	// 281: tenant/0281_eval_not_applicable_and_analysis_attempts.sql, the
	// not_applicable result status, the digest of the instructions a monitoring
	// run judged and the state of an analysis slot (issues 4135 and 4130). No
	// permission.
	//
	// 282: tenant/0282_inbound_webhook_grants.sql, the grant of "run without
	// asking" of a webhook with its counters and project switch, and delivery
	// keys that live as long as the secret (ADR-0069 decision 14, issues 4559 and
	// 4560). No permission.
	//
	// 283: tenant/0283_agent_key.sql, the stable key of an agent and the lock that keeps a
	// new webhook out of an apply of an agent file (ADR-0070, issues 4562 and 4565).
	//
	// 284: tenant/0284_restored_run_history.sql, the table that holds the run
	// history that a project restore brings back, as history only (issue 3920).
	// No permission.
	//
	// 285: tenant/0285_keep_ready.sql, "Keep ready" on the link between a version and a
	// toolkit (ADR-0073, issue 4812).
	// 286: tenant/0286_pipeline_trigger_conversation_indexes.sql, the partial
	// indexes of the conversations that schedules and triggers made (ADR-0078,
	// issue 4877).
	//
	// 291: tenant/0291_discovery_clearances.sql, what a person allowed in one
	// chat for the tools the model found, the questions of a turn, and the mark
	// of a toolkit that Auto-discovery attached (ADR-0080, issue 5040). 287 to
	// 290 belong to other changes. No permission.
	require.EqualValues(t, 291, Head(tenant))

	// The agentstate scope is this branch's, and it is counted separately: the
	// native runtime's ADK sessions and graph checkpoints live in their own
	// database, so its ledger advances independently of the tenant one.
	// 14: agentstate/0014_sandbox_dispatch_submission_marker.sql, the
	// submission_pending marker that tells a hydration-phase lease loss apart
	// from a submitted Code job (#1084).
	// 15: agentstate/0015_sandbox_failure_detail.sql, the bounded stderr a
	// failed sandbox run keeps for the model (#2223).
	// 16: agentstate/0016_sandbox_run_failure_detail.sql, the durable copy of
	// the output a failed Code node ends its run with, so a worker restart
	// before the terminal keeps it (#2234).
	// 17: agentstate/0017_widen_checkpoint_thread_ids_1024.sql, widens native
	// checkpoint and session writer thread_id ceilings to 1024 UTF-8 bytes so
	// 6-tier nested checkpoint paths persist cleanly.
	// 18: agentstate/0018_worker_role.sql, elitea_runtime.grant_worker_role:
	// the worker's narrow role, DML on the agent-state tables only (issue
	// 2966).
	// 19: agentstate/0019_sandbox_skill_outputs.sql, durable cross-replica
	// staging for inspected /workspace/out skill-script artifacts before
	// committing Phase::Completed and reaping containers/Pods.
	// 20: agentstate/0020_project_guid_columns.sql, the project columns become
	// uuid: the session tables are emptied, the sandbox tables keep their rows
	// for the upgrade to convert (ADR-0068).
	// 21: agentstate/0021_checkpoint_writer_run_root_thread.sql, stamps nullable
	// run_root_thread_id, budget_origin_execution_id, and budget_settled_at plus a
	// partial index on agent_graph_checkpoint_writers for live origin-scoped
	// MAX_CHILD_THREADS checks.
	// 22: agentstate/0022_session_capacity_counters.sql, the digest of a session
	// event and the event count and stored bytes of a session, so that an event
	// write neither compares the whole stored payload nor scans the session
	// (ADR-0074, issue 4896).
	// 23: agentstate/0023_drop_duplicate_descending_indexes.sql, drops the two
	// descending indexes that repeat a UNIQUE constraint of the checkpoint and
	// the session event tables (ADR-0074, issue 4838).
	agentState, err := LoadManifest(platformmigrations.Files, ScopeAgentState)
	require.NoError(t, err)
	require.EqualValues(t, 23, Head(agentState))
}
