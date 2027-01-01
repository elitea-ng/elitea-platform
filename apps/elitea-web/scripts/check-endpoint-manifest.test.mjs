import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, expect, it } from 'vitest';

/**
 * CLI-level RED/GREEN proof for check-endpoint-manifest.mjs (unit S4, the
 * R-A5 enforcement mechanism) — spawns the REAL script (same technique
 * check-gates-selftest.mjs uses for the other gate scripts), so this test
 * fails if the script's argument parsing, exit code, or fs wiring regress,
 * not just its imported logic (endpoint-manifest-core.test.mjs covers
 * that separately).
 */

const SCRIPT_DIR = dirname(fileURLToPath(import.meta.url));
const APP_ROOT = join(SCRIPT_DIR, '..');
const SCRIPT = join(SCRIPT_DIR, 'check-endpoint-manifest.mjs');
const REAL_GENERATED_DIR = join(APP_ROOT, 'src', 'shared', 'api', 'generated');
const REAL_PARITY_DIR = join(APP_ROOT, 'parity', 'manifest');

let dirs = [];

function makeTempDir() {
  const dir = mkdtempSync(join(tmpdir(), 's4-check-endpoint-manifest-'));
  dirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of dirs) rmSync(dir, { recursive: true, force: true });
  dirs = [];
});

/**
 * Every fixture below holds one or two entries, which is far under the
 * manifest floor issue #528 added. `--min-entries 0` is the deliberate opt-out
 * for exactly that case: a fixture is a NAMED subject of a known size, not a
 * manifest that collapsed. CI passes no flag and gets the real floor, and the
 * "RED — an empty manifest" case below proves that floor still bites.
 */
function run(manifestPath, extraArgs = []) {
  return spawnSync(
    process.execPath,
    [
      SCRIPT, '--manifest', manifestPath, '--generated-dir', REAL_GENERATED_DIR,
      '--parity-dir', REAL_PARITY_DIR, '--min-entries', '0', ...extraArgs,
    ],
    { encoding: 'utf8' },
  );
}

function fixture(dir, name, doc) {
  const file = join(dir, name);
  writeFileSync(file, JSON.stringify(doc, null, 2));
  return file;
}

describe('RED — rule (a): source:generated with no operationId', () => {
  it('exits 1 and names rule (a)', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'red-a.json', {
      version: 1,
      endpoints: [
        { id: 'test.a', method: 'GET', path: '/x', operationId: null, source: 'generated', responseSchema: null, fixture: null, usedBy: [] },
      ],
    });
    const result = run(file);
    expect(result.status).toBe(1);
    expect(result.stdout).toContain('has no operationId (rule a)');
    expect(result.stdout).toContain('check-endpoint-manifest: FAIL');
  });
});

describe('RED — rule (b): operationId not in the generated set', () => {
  it('exits 1 and names rule (b)', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'red-b.json', {
      version: 1,
      endpoints: [
        {
          id: 'test.b',
          method: 'GET',
          path: '/x',
          operationId: 'thisOperationDoesNotExistAnywhere',
          source: 'generated',
          responseSchema: null,
          fixture: null,
          usedBy: [],
        },
      ],
    });
    const result = run(file);
    expect(result.status).toBe(1);
    expect(result.stdout).toContain('is not in the generated set (rule b)');
    expect(result.stdout).toContain('check-endpoint-manifest: FAIL');
  });
});

describe('RED — duplicate ids', () => {
  it('exits 1', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'red-dup.json', {
      version: 1,
      endpoints: [
        { id: 'dup', method: 'GET', path: '/a', operationId: 'roleList', source: 'generated', responseSchema: null, fixture: null, usedBy: [] },
        { id: 'dup', method: 'GET', path: '/b', operationId: 'userList', source: 'generated', responseSchema: null, fixture: null, usedBy: [] },
      ],
    });
    const result = run(file);
    expect(result.status).toBe(1);
    expect(result.stdout).toContain('duplicate id "dup"');
  });
});

/**
 * Issue #528. `"endpoints": []` used to print "check-endpoint-manifest: OK".
 * Nothing floored the manifest side, so an emptied file read as a clean one.
 */
describe('RED — an empty manifest', () => {
  it('exits 2 rather than reporting OK over nothing', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'red-empty.json', { version: 1, endpoints: [] });
    const result = spawnSync(
      process.execPath,
      [SCRIPT, '--manifest', file, '--generated-dir', REAL_GENERATED_DIR, '--parity-dir', REAL_PARITY_DIR],
      { encoding: 'utf8' },
    );
    expect(result.status).toBe(2);
    expect(result.stderr).toContain('the subject set is empty or too small');
    expect(result.stdout).not.toContain('check-endpoint-manifest: OK');
  });

  it('a manifest just under the floor is refused too, not only an empty one', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'red-thin.json', {
      version: 1,
      endpoints: [
        { id: 'only.one', method: 'GET', path: '/x', operationId: null, source: 'handwritten', responseSchema: null, fixture: null, usedBy: [] },
      ],
    });
    const result = spawnSync(
      process.execPath,
      [SCRIPT, '--manifest', file, '--generated-dir', REAL_GENERATED_DIR, '--parity-dir', REAL_PARITY_DIR, '--min-entries', '2'],
      { encoding: 'utf8' },
    );
    expect(result.status).toBe(2);
    expect(result.stderr).toContain('1 entries in');
  });

  it('--min-entries rejects a value that is not a whole count', () => {
    const result = spawnSync(process.execPath, [SCRIPT, '--min-entries', 'lots'], { encoding: 'utf8' });
    expect(result.status).toBe(2);
    expect(result.stderr).toContain('--min-entries needs a whole number');
  });
});

describe('GREEN — a handwritten entry with operationId:null is legal', () => {
  it('exits 0', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'green-handwritten.json', {
      version: 1,
      endpoints: [
        { id: 'credentials.createSecret', method: 'POST', path: '/x', operationId: null, source: 'handwritten', responseSchema: 'SecretSchema', fixture: null, usedBy: [] },
      ],
    });
    const result = run(file);
    expect(result.status).toBe(0);
    expect(result.stdout).toContain('check-endpoint-manifest: OK');
  });
});

/**
 * The two counts below are deliberately hardcoded rather than derived: a test
 * that recomputes them from the same source it is checking asserts nothing.
 * They are a tripwire — regenerating the client or appending to the manifest is
 * expected to bump them, and doing so consciously is the point.
 *
 * 92 -> 102 when the artifacts/objects + transfer-grant operations landed with
 * this branch's v2.yaml expansion.
 * 102 -> 109 when #151 added the seven `secrets` paths, a domain v2.yaml had
 * never described — which is why nothing generated or contract-tested caught
 * the URL divergence #137 codified.
 * 109 -> 104 when #126 retired the prototype indexer transport: five spec
 * operations lost the routes behind them (`getPipelineTrigger`,
 * `updatePipelineTrigger`, `generateAgentDraft`, `webchatSync`,
 * `getChatConfig`) and were removed from v2.yaml. This is a DELIBERATE
 * downward bump — the first one — and the tripwire firing is it working.
 * 180 -> 179 in the same change: `chat.webchatSync` was dropped (its
 * operation, its route and its callers are all gone); the other four flipped
 * to `source: handwritten` rather than disappearing, because the app still
 * issues those exact requests.
 * 104 -> 106 when issue #251 added the social-avatar routes: two new spec
 * operations (`getCurrentSocialAvatar`, `uploadCurrentSocialAvatar`) landed
 * in v2.yaml alongside internal/api/v2/social/avatar.go. Neither is
 * in the endpoint manifest yet (it stays handwritten, not yet landed, same
 * as most P1 API-* items), so MANIFEST_ENTRY_COUNT is unchanged.
 * 106 -> 117 when issue #249 added skill-level publishing: eleven new spec
 * operations (publishSkill, unpublishSkill, validateSkillForPublish,
 * listPublicSkills, getPublicSkill, getPublicSkillVersion, attachPublicSkill,
 * listSkillCategories, exportSkillFork, exportSkillVersionFork,
 * listAgentsWithSkill) landed in v2.yaml alongside
 * internal/api/v2/skillpublish. None is in the endpoint manifest yet — that
 * PR ships no UI — so MANIFEST_ENTRY_COUNT is again unchanged.
 * 117 -> 120 when issue #252 added the MCP surface: three new spec operations
 * (listRegisteredMcpServers, callRegisteredMcpServerTool,
 * getInternalMcpPatStatus) landed in v2.yaml alongside
 * internal/api/v2/mcp. The MCP protocol endpoints that change also adds
 * (/app/{project_id}/mcp and its variants) are JSON-RPC and deliberately not
 * in v2.yaml, so they do not count. No UI ships with it, so
 * MANIFEST_ENTRY_COUNT is unchanged.
 * 120 -> 129 when issue #255 added the admin & tenancy parity surface: nine new
 * spec operations (listUserModeRoles, assignUserModeRole, removeUserModeRole,
 * inviteUserGlobally, getUserProjectPermissions, updateUserProjectPermissions,
 * addProjectGroup, removeProjectGroup, listAdminPublishedAgents) landed in
 * v2.yaml alongside internal/api/v2/admin, internal/api/v2/projects and
 * internal/api/v2/eliteacore. `putProjectGroups` was already counted — that PR
 * reshapes it (it stopped echoing the request body) without adding an
 * operation. No UI ships with it, so MANIFEST_ENTRY_COUNT is unchanged.
 * 129 -> 142 when issue #246 ported the budgets/quotas/usage domain: thirteen
 * new spec operations (getProjectBudget, getProjectBudgetAdmin,
 * setProjectBudget, listProjectBudgets, getMemberBudget, getMemberBudgetAdmin,
 * setMemberBudget, listMemberBudgets, listMemberBudgetsAdmin, getProjectUsage,
 * getProjectQuota, setProjectQuota, getProjectStatistics) landed in v2.yaml
 * alongside internal/api/v2/budgets and internal/api/v2/projects/quota.go, and
 * with them the spec's first `budgets` tag. No UI ships with it (#80 tracks the
 * settings page), so MANIFEST_ENTRY_COUNT is unchanged.
 * 142 -> 145 when issue #253 added the cost breakdown and the two chat
 * execution-step trace reads: three new spec operations (getAnalyticsCosts,
 * listMessageTraces, getMessageTrace) landed in v2.yaml alongside
 * internal/api/v2/analytics/costs.go and internal/api/v2/messagetraces, and
 * with them the spec's first `chat` tag. No UI ships with it — the old app's
 * trace-pin fetch is recorded as unported in
 * a since-deleted transcript pager (issue 852) — so MANIFEST_ENTRY_COUNT is
 * unchanged.
 * 145 -> 151 when issue #250 added the tracing ingest surface: six new spec
 * operations (collectTracesUngated, collectTraces, proxyOtlpTracesUngated,
 * proxyOtlpTraces, getTracingStatusForProject, getTracingStatusAdmin) landed
 * in v2.yaml alongside internal/api/v2/tracing, and with them the spec's
 * first `tracing` tag. No UI ships with it (the routes exist for the OTel
 * collector proxy and elitea-main's own span export, not for a settings
 * page), so MANIFEST_ENTRY_COUNT is unchanged.
 * 151 -> 152 when issue #336 added the expanded version read: one new spec
 * operation (getApplicationVersionDetailExpanded, a body-less PATCH that reads
 * the secret-resolved version detail) landed in v2.yaml alongside
 * internal/api/v2/applications/handler.go's GetVersionExpanded. Only elitea-sdk
 * calls it, and it needs the `X-SECRET` header, so no UI ships with it and
 * MANIFEST_ENTRY_COUNT is unchanged.
 * 152 -> 153 when the secrets domain's `administration` mode was documented:
 * one new spec operation (`createSecretInMode`, POST
 * /secrets/secret/{mode}/{projectID}/{name}) landed in v2.yaml. The route has
 * existed since internal/api/v2/secrets/admin.go's AdminCreate; only the spec
 * was missing it, which is why the admin Secrets page had to hand-roll its
 * client. No new UI ships with it, so MANIFEST_ENTRY_COUNT is unchanged.
 *
 * 179 -> 180: `analytics.getAnalyticsCosts`. The operation was generated all
 * along and had NO manifest entry and no caller anywhere outside generated code
 * — the only /analytics_* route backed by a real table, unread, while the
 * Analytics page displayed a cost KPI of 0 from the usage endpoint's hardcoded
 * literal. GENERATED_OPERATION_COUNT is unchanged because the operation is not
 * new; only its registration is.
 *
 * 153 -> 157 AND 180 -> 184 together, when the in-app support assistant was
 * ported: four new spec operations (listSupportConversations,
 * createSupportConversation, getSupportConversation, startSupportTurn) landed
 * in v2.yaml alongside internal/api/v2/supportassistant.
 *
 * BOTH COUNTS MOVE, which is the unusual half and the point of recording it:
 * every entry above this one moved GENERATED_OPERATION_COUNT alone, because
 * those PRs shipped a backend with no UI. This one ships the widget too
 * (widgets/support-assistant, mounted by widgets/app-shell), so each operation
 * acquires a manifest entry in the same change — and every one of them has a
 * real caller, which is why the count is four rather than seven.
 *
 * A first pass declared SEVEN, adding deleteSupportConversation,
 * clearSupportConversationMessages and uploadSupportAttachments. All three were
 * removed before merge: nothing in the widget called any of them, and two could
 * not have worked (see the note where their handlers used to live in
 * internal/api/v2/supportassistant/conversations.go). The manifest's `usedBy`
 * claimed the widget used all three, which is exactly the kind of entry this
 * file's count is meant to make somebody justify.
 *
 * `getSupportAssistantConfig` is counted in neither delta: it and its
 * `admin.getSupportAssistantConfig` entry both already existed, back when the
 * route was a static {"enabled": false} stub.
 *
 * 184 -> 186 when issue #440 wired the toolkit tool-discovery reads:
 * `toolkits.availableTools` and `toolkits.discoverTools`. Both are
 * handwritten, so GENERATED_OPERATION_COUNT is unchanged. The tripwire was
 * left at 184 by that change and this file was RED on the branch until
 * issue #528 measured it again — which is the tripwire doing its job, only
 * later than it should have been read.
 *
 * 157 -> 159, MANIFEST_ENTRY_COUNT unchanged, when the SAME two reads were
 * described in v2.yaml (listToolkitAvailableTools, discoverToolkitTools).
 * elitea-main's TestSpecRouterConformance/manifest_reverse_check demands a
 * spec entry for every endpoint the app calls, and #440 gave it two it could
 * not find. Describing them makes orval generate a hook for each, which is
 * the whole of this delta. The app still calls both through the hand-written
 * src/entities/toolkit/api/toolkitToolsApi.ts, so no manifest entry is added
 * and none changes source — the two existing entries only gain the
 * `operationId` the reverse check matches on.
 *
 * 159 -> 162, MANIFEST_ENTRY_COUNT 186 -> 189, when the stored
 * model-connection checks landed (checkStoredConfigurationConnection,
 * batchCheckStoredConfigurationConnections, revalidateConfiguration). The
 * same reverse-check pressure as the 157 -> 159 step: elitea-main's
 * conformance gate demanded spec coverage for the three endpoints the app
 * now calls, describing them makes orval generate a hook each, and the app
 * keeps calling through the hand-written
 * src/features/credentials/api/configurations.ts — so the three manifest
 * entries are handwritten, carrying operationIds for the reverse check.
 *
 * 162 -> 163, MANIFEST_ENTRY_COUNT unchanged, when issue #194 served
 * POST /elitea_core/predict_llm/prompt_lib/{projectId} in elitea-main and
 * described it as `predictLLM`. Exactly the same reverse-check pressure as the
 * two steps above, only sharper: THREE manifest entries sit on that one path
 * (agents.generateContentBlocking, pipelines.generateContentStreaming,
 * chatMessages.generateContentBlocking) and the elitea-main allowlist was
 * already at its cap, so two of them were failing that gate outright.
 * Describing the endpoint makes orval generate one hook; the app keeps calling
 * through the hand-written features/agents/api/aiEdit.ts and
 * features/chat-messages/api/canvasQuickFix.ts, so all three entries stay
 * `handwritten` and only gain the operationId the reverse check matches on.
 *
 * 163 -> 167, MANIFEST_ENTRY_COUNT unchanged, when the DeepWiki facade landed
 * (ADR-0022 P2): getDeepWikiSlots, invokeDeepWikiTool, getDeepWikiInvocation
 * and cancelDeepWikiInvocation. Describing them in v2.yaml makes orval
 * generate a hook each, which is the whole of this delta.
 *
 * MANIFEST_ENTRY_COUNT does NOT move, and the reason is the one the 151 -> 152
 * step gives: no elitea-web UI ships with them. The DeepWiki UI is the
 * VENDORED SPA in apps/deepwiki-ui, which is a separate bundle with its own
 * plain `fetch` calls and no generated client — it is interim by declaration
 * (decision 8), and the native elitea-web feature that replaces it is the
 * change that will add manifest entries.
 *
 * 167 -> 169, MANIFEST_ENTRY_COUNT unchanged, when the brand pack's database
 * layer landed (ADR-0024 WP1): getBrandingSettings and saveBrandingSettings,
 * the typed admin editor behind the Branding page. Described in v2.yaml so
 * orval generates the hooks WP4's page calls; nothing in the app calls them
 * yet, so the manifest is unchanged.
 *
 * 169 -> 171, MANIFEST_ENTRY_COUNT unchanged, when brand asset upload landed
 * (ADR-0024 WP2): uploadBrandingAsset (admin, multipart) and
 * getBrandingAsset (the public content-addressed download). Same reason as
 * the step above: described for the generated client, not yet called.
 *
 * 171 -> 172, MANIFEST_ENTRY_COUNT unchanged, when branded outbound e-mail
 * landed (ADR-0024 WP7): sendBrandingTestEmail, the Branding page's "send a
 * test e-mail" action. Described for the generated client the page calls.
 *
 * 172 -> 176, MANIFEST_ENTRY_COUNT unchanged, when the branding package
 * landed (ADR-0024 WP9): exportBrandingPackage, importBrandingPackage,
 * listBrandingPackageVersions and restoreBrandingPackageVersion — the
 * Branding page's download/import/rollback actions.
 *
 * 176 -> 178, MANIFEST_ENTRY_COUNT unchanged, when per-project and per-user
 * budgets became clearable (gap G4): clearProjectBudget and clearMemberBudget,
 * the DELETE twins of the two PUT routes that already existed. Described for
 * the generated client the admin Budgets page calls.
 *
 * 178 -> 182, MANIFEST_ENTRY_COUNT unchanged, when the spec-truth pass landed
 * (issue 621, plus issue 36 items 9 and 11). Four operations arrived:
 * getProjectInfo and updateProjectInfo (the project-info path, whose GET now
 * answers 501 with a machine-readable `code` when ELITEA_PROJECT_INFO_ENABLED
 * is off, and whose refusal no client could see because the path was in no
 * document at all), listConfigurations and listConfigurationModels (the two
 * `/configurations/*` reads that four separate elitea-web slices had each
 * hand-written).
 *
 * MANIFEST_ENTRY_COUNT does not move, for the reason every step above gives:
 * the app still calls all four through its hand-written clients
 * (entities/project/api/projectContextApi.ts,
 * features/credentials/api/configurations.ts and configurationConnections.ts).
 * The operations are described so a generated client exists to migrate those
 * files onto; the migration is the change that moves the manifest.
 */

/*
 * 182 -> 185 when fix/ci-wave-reds described the three Inventory facade
 * operations in v2.yaml (invokeInventoryTool, getInventoryInvocation,
 * cancelInventoryInvocation) so that elitea-main's manifest reverse-check
 * could find a spec entry for the `inventory.*` manifest ids the Inventory UI
 * unit added. orval generates a hook for each, which is the whole delta; the
 * app keeps calling them through entities/inventory/api, so
 * MANIFEST_ENTRY_COUNT is unchanged. The tripwire was left at 182 by that
 * fix and read RED on the wave head — the same late reading as the #440 case.
 */

/*
 * 185 -> 188, when the three AI-draft endpoints were routed (#254 P1):
 * generateApplicationDraft, generateSkillDraft and generateProjectContextDraft.
 * They are the last three routes of router.go's NOTE(#126) tombstone, now
 * served by internal/api/v2/drafts and described in v2.yaml, so orval
 * generates a hook and a zod model for each.
 *
 * Worth recording beside the number, because it is what this ledger exists to
 * make somebody justify: the three MANIFEST entries do not move by three. Two
 * already existed as `handwritten` with `operationId: null`
 * (applications.generateAgentDraft, skills.generateDraft) and only gain the
 * operationId elitea-main's TestSpecRouterConformance/manifest_reverse_check
 * matches on — which is what lets both ids be DELETED from
 * internal/api/oapiserver/testdata/reverse_check_allowlist.txt, 78 -> 76. The
 * app keeps calling all three through its hand-written modules, because orval
 * shapes every write endpoint as a `useQuery` gated by `enabled` and these are
 * click-to-generate buttons.
 */
/*
 * 188 -> 189, when canvas editor presence was served over the project SSE plane
 * (#622): heartbeatCanvasPresence, POST
 * /elitea_core/canvas/prompt_lib/{project_id}/{canvas_id}/presence. orval
 * generates a hook and three zod models (CanvasPresence, CanvasPresenceRequest,
 * CanvasEditor) for it.
 */
/*
 * 189 -> 190: `setSkillRelation`, the PATCH the lifecycle unit's
 * agentSkills.setSkillRelation manifest entry named all along. Splitting the
 * fused manifest objects (205 -> 206) made elitea-main's reverse check see the
 * entry again, and the allowlist may only shrink, so the operation is now
 * described. MANIFEST_ENTRY_COUNT is unchanged: the entry existed.
 */
/*
 * 190 -> 203 and 206 -> 219, when Agent Evaluation slice 2 landed (#617): the
 * dataset, the run and the read-only scorecard.
 *
 * BOTH NUMBERS MOVE TOGETHER, which most entries above this one do not, and the
 * reason is worth the line. The thirteen operations are described in
 * api/openapi/v2.yaml AND called from a UI that ships in the same change, so
 * each one produces a generated operation and a manifest entry.
 *
 * The four DIMENSION routes of slice 1 move neither number, and still do not.
 * They are served, and their client is hand-written, and they are absent from
 * the manifest on purpose: elitea-main's
 * TestSpecRouterConformance/manifest_reverse_check refuses a manifest entry the
 * spec does not describe, and the allowlist that would excuse one is at its cap
 * and may only shrink. Describing them is additive and separate; when it
 * happens, both numbers move by four.
 *
 * WRITTEN AS 189 -> 202 AND REBASED. The setSkillRelation entry above landed
 * first and moved the base to 190; both streams counted correctly from where
 * they stood, and only the merge can add them up.
 */
/*
 * 203 -> 211 and 219 -> 227, when a pipeline got the two UNATTENDED ways to
 * start it: an inbound signed trigger (issue 192) and a cron schedule (issue
 * 193).
 *
 * BOTH NUMBERS MOVE, and by DIFFERENT amounts, which is the part worth the
 * line. Eight operations are described in api/openapi/v2.yaml; SEVEN of them
 * are called from the pipeline settings tab that ships in the same change, and
 * the eighth — `runPipelineInboundTrigger` — has no first-party client and
 * never will. It is the door an EXTERNAL system calls with the pipeline's own
 * secret; the SPA shows the URL and does not call it.
 *
 * That eighth one STILL gets a manifest entry, with an empty `usedBy` and a
 * `$comment` saying why. The alternative would be an allowlist entry, and the
 * allowlist is at its cap and may only shrink — but more to the point, "no
 * first-party caller" is a FACT about this endpoint rather than an omission to
 * excuse, and the manifest is where that fact belongs. So the manifest moves by
 * eight as well.
 */
/*
 * 211 -> 212, when the "Test tool" run finally got a description. The entry
 * below recorded the route as "Not in v2.yaml", and the Go reverse check
 * (TestSpecRouterConformance/manifest_reverse_check) refused that: the
 * allowlist that holds undescribed endpoints is at its cap of 76 and may only
 * shrink, so a NEW manifest endpoint the spec does not cover fails the gate by
 * design. `testToolkitTool` is the operation, and orval generates one client
 * for it, so this number moves by one.
 *
 * MANIFEST_ENTRY_COUNT does NOT move. The endpoint already had its entry; the
 * entry gained an `operationId` and a real `responseSchema`. It also stays
 * `source: 'handwritten'`, because the caller
 * (features/toolkits/api/toolkitTestRun.ts) folds six status codes into one
 * settled-outcome union and never rejects — orval's hook hands back a thrown
 * error instead, so switching to it would move that mapping into every call
 * site rather than delete it.
 */
/*
 * 212 -> 215 and 228 -> 231, when a bucket got a per-bucket ACCESS LIST — the
 * surface the artifacts plugin calls `bucket_permissions`.
 *
 * BOTH NUMBERS MOVE BY THREE, which is the simple case: the three operations
 * (list, replace one member's map, remove one entry) are described in
 * api/openapi/v2.yaml AND all three are called from the Artifacts page's
 * "Manage access" dialog that ships with them, so each produces a generated
 * operation and a manifest entry.
 */
/*
 * 215 -> 217 and 231 -> 233, when Console › Tasks got the union read and the
 * cancel (`listBackgroundJobs`, `cancelBackgroundJob`).
 *
 * BOTH NUMBERS MOVE BY TWO, the simple case again: both operations are
 * described in api/openapi/v2.yaml AND both are called from the Console › Tasks
 * page that ships with them.
 */
/*
 * 217 -> 231 and 233 -> 247, when the four undescribed route families of issue
 * 36 items 1, 5, 6 and 7 were described: the skill icon gallery (five
 * operations), the project icon gallery (three), personal access tokens (four)
 * and the two Help Center reads (`getResourcesConfigValues`, `getSystemInfo`).
 *
 * THE TWO NUMBERS MOVE BY DIFFERENT AMOUNTS, and both differences are facts
 * about callers rather than rounding.
 *
 * Fourteen operations are described, so GENERATED_OPERATION_COUNT moves by
 * fourteen. Only TWELVE of them have a first-party caller, and the two that do
 * not get no manifest entry:
 *
 *   - `getSystemInfo` answers 501 in every deployment and always will while
 *     this service loads no plugins. `pages/help-center`'s useResourcesConfig
 *     deliberately does not call it, because a request whose only possible
 *     answer is a refusal buys nothing and puts a 501 in the network log of
 *     every visit. It is described so a generated client carries the refusal
 *     instead of inventing a shape.
 *   - `getPersonalToken` (the single-token read) is served and has no screen:
 *     the settings page lists and creates and revokes, and never reads one
 *     token by uuid.
 *
 * MANIFEST_ENTRY_COUNT nevertheless moves by FOURTEEN, not twelve, because two
 * entries arrive that are not new operations at all: `projectInfo.get` and
 * `projectInfo.update` were described back in issue 621 and had no manifest
 * entry, because the app still called them through a hand-written module. It
 * calls them through the generated client now, so the entries land with the
 * migration rather than with the description.
 *
 * None of the fourteen appears in
 * internal/api/oapiserver/testdata/reverse_check_allowlist.txt, so that list is
 * unchanged: it holds ids the manifest carries and the spec does not describe,
 * and these four families were absent from the manifest entirely rather than
 * excused on it.
 */
/*
 * 231 -> 232, when the admin cross-project bulk membership invite was described
 * (`bulkInviteMembers`, issue 247). It replaces two console pages of the legacy
 * runtime, invites_bulkusers and invites_bulkprojects, which are the same cross
 * product with one side pinned, so ONE operation replaces two forms.
 *
 * The budget half of the same package moves NEITHER number by an operation:
 * `warning_active` is a new FIELD on BudgetState, not a new operation, and
 * every route that carries it was already described.
 */
/*
 * 232 -> 234, when the tag WRITE verbs were described (`createTag`,
 * `deleteTag`). Both routes have been mounted since the tags family landed and
 * neither did anything: the create echoed the request back with 201 and an
 * `id` of 0, the delete wrote 204 and returned, and the only way a tag row
 * ever appeared was as a side effect of a version save. They store and remove
 * rows now, so the contract describes them.
 *
 * The `entity_coverage` filter that arrives with them moves NEITHER number: it
 * is a query PARAMETER on the existing `listTags`, not a new operation.
 *
 * MANIFEST_ENTRY_COUNT is unchanged. No UI ships with this change — the tag
 * rail still reads the list alone — so neither operation acquires a caller,
 * which is the same case as every backend-only step above.
 *
 * 234 -> 235, when conversation export was built (issue 851). One new spec
 * operation, `exportConversation`, landed in v2.yaml alongside
 * internal/api/v2/conversations/export.go. The rail's row menu has rendered an
 * "Export" entry since the feature was ported: disabled, with two children
 * labelled `Option1`/`Option2` wired to nothing, because no route existed at
 * all. Both halves ship together here, so MANIFEST_ENTRY_COUNT moves with it —
 * see the note beside that number for why the entry is `handwritten` even
 * though the operation is described.
 *
 * 235 -> 243, at the gap-fix merge (#876, #871, #868, #867, #881 cherry-
 * picked together onto feat/embedded-docs). Eight new operations, from the
 * three picks that each add v2.yaml routes and regenerate the client:
 *
 *   - Five webhook CRUD operations (#876): listWebhooks, createWebhook,
 *     getWebhook, updateWebhook, deleteWebhook — orval's new
 *     generated/webhooks/webhooks.ts tag file.
 *   - One run-history operation (#868): listConversations — reused by the
 *     new Run History tab (entities/run-history), not new to v2.yaml.
 *   - Two project-request operations (#871): createProjectRequest,
 *     listMyProjectRequests — the self-service "request a project" flow's
 *     new admin.ts hooks, called directly (not through the `use*` hook) by
 *     features/project-requests/ui/RequestProjectDialog.tsx.
 *
 * #867 (chat composer "Create new" wiring) adds no generated operation: it
 * wires existing create routes to existing editors, described already.
 *
 * 243 -> 245, wiring the webhook Dispatcher to real producers (#876's
 * second half). Two new operations, from the delivery-log routes v2.yaml
 * gained alongside the CRUD five: `listWebhookDeliveries` (the "Recent
 * deliveries" panel's GET) and `redeliverWebhookDelivery` (its Redeliver
 * action's POST) — both in the same generated/webhooks/webhooks.ts tag
 * file the five CRUD operations already live in.
 *
 * 245 -> 260 (#874, skill versioning). MEASURED against the committed
 * generated tree at the base commit: the real count there was 248, three
 * above this constant's prior value — pre-existing drift this file did not
 * carry, not something #874 introduced. The +12 this change actually adds:
 * getSkill, getSkillVersion, updateSkill, updateSkillVersion,
 * createSkillVersion, deleteSkill, deleteSkillVersion, setDefaultVersion,
 * restoreSkillVersion, importSkill, exportSkill, exportSkillVersion — the
 * eleven ids that came off testdata/reverse_check_allowlist.txt on the Go
 * side plus restoreSkillVersion, the one genuinely NEW operation (the
 * rollback the issue's title names; skills had no such route before).
 *
 * 260 -> 261: the "three above" drift the note directly above already
 * caught was never identified by name, and a FOURTH went unflagged
 * entirely. Checking out 1dc57f1f (the commit that set this constant to
 * 245, the last point it was verified exact) and measuring the real
 * generated-hook count there gives exactly 245 — no drift at that commit.
 * Between 1dc57f1f and 884ec9d6 (the commit that wrote 245 -> 260 above),
 * two features landed real generated operations with no ledger entry of
 * their own: getMessageFeedback/setMessageFeedback/deleteMessageFeedback
 * (#880, three operations — the "three above" 245 that produced the
 * "real count was 248" measurement) and getRuntimeCapabilities (#865/#866,
 * one operation, landed in the same window but never measured against at
 * all). 248 + 12 (skill versioning, above) = 260, the number this file
 * carried; the actual count on disk at 884ec9d6 was 261, one higher,
 * because the skills note's "248" baseline had already silently absorbed
 * the message-feedback three but not the runtime-capabilities one.
 *
 * 261 -> 266 (#870, persistent personal memories). Five new operations —
 * listMemories, createMemory, updateMemory, deleteMemory, clearMemories —
 * landed in api/openapi/v2.yaml alongside internal/api/v2/conversations'
 * memory routes. Settings > Memory management
 * (features/settings/ui/memory/LongTermMemoryManagement.tsx) and the chat
 * composer's "Remember this" action
 * (features/chat-messages/ui/chat-box/RememberMemoryAction.tsx) both call
 * them through the generated hooks, so each is `source: 'generated'` in
 * the manifest (see MANIFEST_ENTRY_COUNT's own note on this step).
 *
 * 266 -> 267 (issue 940/A5, the Indexes tab's "Save" / "Save & Reindex"
 * split). ONE new operation, saveIndexConfiguration, describing the PUT that
 * persists an index's configuration without starting a run
 * (services/elitea-main/internal/api/v2/indexing/index_meta_configuration.go).
 * The generated hook is a BYPRODUCT here and has no caller: orval emits a
 * `useQuery` for every operation (orval.config.ts's global
 * `query.useQuery: true`), which is the wrong shape for a PUT, so
 * features/toolkits' `saveIndexConfiguration` calls `eliteaFetch` directly
 * and its manifest entry stays `source: 'handwritten'` — the same reason
 * agents.generateContentBlocking and the message-feedback trio already
 * record below. The operation is in the spec because
 * testdata/reverse_check_allowlist.txt may only shrink: a NEW hand-written
 * endpoint has to be described, not allowlisted.
 *
 * 267 -> 268 (#978, the SDK's by-filepath artifact read). ONE new operation,
 * downloadArtifactByPath, describing
 * `GET /artifacts/artifact/default/{projectID}/{bucket}/{key}` — the url
 * `elitea-sdk`'s `download_artifact` builds and elitea-main did not serve, so
 * every toolkit that turns a `/{bucket}/{filename}` argument into bytes
 * answered "Resource not found". The generated hook is a BYPRODUCT with no
 * caller, the same as saveIndexConfiguration above: this route is spoken by
 * the SDK worker, not by the browser, and the web's own downloads go through
 * the `/artifacts/objects/...` plane (#138). It is in the spec because
 * describing it let `artifacts.getArtifactContent` — a manifest entry on this
 * exact path — come OFF testdata/reverse_check_allowlist.txt, which may only
 * shrink.
 *
 * 268 -> 269 (#970, the inbound trigger's provider signature mode). ONE new
 * operation, runPipelineInboundTriggerForProvider, describing
 * `POST /pipeline_trigger/{project_id}/{token_id}/{provider}` — the URL a
 * GitHub-preset trigger hands out, which chi cannot match against the bare
 * inbound pattern and which is therefore a second registration of the same
 * handler. The generated hook is a BYPRODUCT with no caller, like the two
 * notes above: this route is spoken by a third-party webhook sender, never by
 * the browser. The create/rotate operation grew a request body in the same
 * change without changing this count.
 */
// 266 -> 269: exchangeMcpOAuthGrant, registerMcpOAuthClient, and
// deleteProjectContext. Existing handwritten callers keep the manifest count unchanged.
// Combined main and Rust branch contract surface after the September integration.
//
// 274 -> 276 (legacy issues 6667, 6677, 6816 and 6817, per-run analytics). TWO
// new operations: getExecutionAnalytics
// (`GET /elitea_core/analytics_execution/prompt_lib/{project_id}/{execution_id}`)
// and getEvaluationRunAnalytics
// (`GET /elitea_core/eval_run_analytics/prompt_lib/{project_id}/{run_id}`). The
// generated hooks have no caller yet: the Run History and evaluation analytics
// screens that read them land in their own change.
// 276 -> 278 (ADR-0025 WP1): getClientDiscovery (`GET /.well-known/elitea-client`,
// path-level `servers: [{url: /}]`) and getBrandingPackJSON
// (`GET /branding/pack.json`). Both are for native clients; the web app reads
// its brand through bootstrap.js, so neither has a browser caller and the
// manifest count is unchanged.
// 278 -> 284 (ADR-0025 WP2): authorizeNativeClient, exchangeNativeToken and
// revokeNativeToken (native public clients only; the browser never calls
// them) and listNativeClients, saveNativeClient and deleteNativeClient (the
// native_clients admin registry, whose web editor does not exist yet). No
// browser caller, so the manifest count is unchanged.
// 284 -> 288 (ADR-0025 WP3): listNativeDevices, revokeNativeDevice,
// listNativeDevicesAdministration and revokeNativeDeviceAdministration (the
// device registry; its Settings and admin screens are follow-up web work).
// No browser caller yet, so the manifest count is unchanged.
// 288 -> 303 (ADR-0025 WP5): the native client contract describes fifteen
// operations the web app already calls through hand-written clients —
// createConversation, getConversation, deleteConversation,
// listConversationMessages, sendChatMessage, regenerateChatMessage,
// continueChatExecution, uploadConversationAttachment,
// streamExecutionEvents, listNotifications, markNotificationsSeen,
// deleteNotifications, markNotificationSeen, deleteNotification and
// streamNotificationEvents. Their manifest entries stay `handwritten` (the
// web callers are not migrated in this change), so the manifest count is
// unchanged; thirteen ids came off the reverse-check allowlist.
// 303 -> 307 (client contract 1.1, native chat enrichment):
// addConversationParticipants and deleteConversationParticipant (the web
// already calls both through hand-written clients, so their manifest entries
// stay `handwritten` and two ids came off the reverse-check allowlist),
// listParticipantCandidates and downloadConversationAttachment (native client
// reads; no browser caller yet). The manifest count is unchanged.
// 307 -> 308 (client contract 1.3): cancelChatExecution describes the
// agent-execution stop the web already calls through a hand-written client
// (pipelines.stopLlmTask stays `handwritten`; its id came off the
// reverse-check allowlist). The fourteen operations 1.3 only tags `client`
// were already counted. The manifest count is unchanged.
// 308 -> 309 (client contract 1.4): updateConversation describes the
// conversation PUT the web already sends through a hand-written client
// (conversation.edit stays `handwritten`; its id came off the reverse-check
// allowlist). pinEntity and unpinEntity, which 1.4 only tags `client`, were
// already counted. The manifest count is unchanged.
// 309 -> 311 (client contract 1.5, ADR-0029 decision 5c): startLocalTurn and
// commitLocalTurn, the desktop local turn operations. No browser caller (a
// browser session is refused), so the manifest count is unchanged.
// 311 -> 312 (client contract 1.6, ADR-0029 decision 5a):
// resolveApplicationVersion, the desktop's resolved agent definition. The web
// app does not call it, so the manifest count is unchanged.
// 312 -> 313 (client contract 1.6, ADR-0029 decision 5b):
// executeRemoteToolkitTool, the desktop's remote toolkit call. Token callers
// only (a browser session is refused), so the manifest count is unchanged.
// 313 -> 315 (per-interrupt HITL ledger, Point 5 Track M2):
// listExecutionInterrupts and decideExecutionInterrupt. Main registers them
// with the agent runtime; no web code calls them yet (the Web caller lands with
// 2a-2 task 11), so the manifest count is unchanged.
// 315 -> 317 (shared theme preference): getCurrentAuthorTheme and
// updateCurrentAuthorTheme, the per-user theme mode the web and desktop apps
// both read and write. Their manifest entries are `handwritten` (see
// MANIFEST_ENTRY_COUNT's 273 -> 275 note).
// 317 -> 330 (client contract 1.8, ADR-0034): the thirteen desktop-to-cloud
// handoff and workspace store operations (begin, state, erase, complete,
// reclaim, reclaim request, release, upload grant, upload completion,
// publish, fetch plan, and the streaming facade's PUT and GET). The desktop
// calls them; no web code does yet, so the manifest count is unchanged.
// 330 -> 331 (client contract 1.8, ADR-0034 amendment of 2026-10-15):
// getWorkspaceHandoffPolicy, the effective policy the desktop's send dialog
// reads. The manifest count is unchanged.
// 331 -> 335 (ADR-0034 decision 11, owner decision 2026-10-19): a project's
// Send to cloud switch, read and written from the project settings page
// (getProjectCloudExecutor, setProjectCloudExecutor) and from the admin
// Projects page for any project (getAdminProjectCloudExecutor,
// setAdminProjectCloudExecutor). Their manifest entries land with the pages
// that call them (see MANIFEST_ENTRY_COUNT).
// 335 -> 337 (client contract 1.10): archiveConversation and
// unarchiveConversation, the per-user conversation archive the chat lists
// of the web, desktop and mobile apps share. Their manifest entries land
// with the screens that call them (see MANIFEST_ENTRY_COUNT).
// 337 -> 338 (client contract 1.11): forkConversation, "Fork from here" in
// the chat and Local work views of the web, desktop and mobile apps. Its
// manifest entries land with the screens that call it.
// 338 -> 339 (client contract 1.12): markConversationRead, the per-user
// read marker behind the unread state of the chat and Local work lists of
// the web, desktop and mobile apps. Its manifest entries land with the
// screens that call it.
// 339 -> 340 (issue 1057): resetBrandingSettings, the server-side Reset of
// Console › Branding (DELETE of the section's rows). Admin routes are not in
// the manifest, so its count is unchanged.
// 340 -> 341 (client contract 1.14, issue 1062): deleteConversationAttachment,
// one uploaded file's delete for the native composers. No web code calls it
// yet, so the manifest count is unchanged.
// 341 -> 342 (client contract 1.15, issue 1060):
// updateConversationInternalTools, the narrow write of a conversation's
// meta.internal_tools for the native settings sheets. No web code calls it
// yet (the web still PUTs the whole meta), so the manifest count is
// unchanged.
// 342 -> 344 (issue 1369): listPlatformRoutines and updatePlatformRoutine,
// the routine registry behind Console › Schedules. Admin routes are not in
// the manifest, so its count is unchanged.
// 344 -> 346 (client contract 1.23, issue 1239): startLocalChildTurn and
// readLocalChildTurn, the cloud child turns of a desktop local turn. Only
// the desktop host calls them (over its own HTTP client), so the manifest
// count is unchanged.
// 346 -> 347 (client contract 1.24): generateConversationName, a chat's
// title from its first exchange. The manifest count is unchanged.
// 347 -> 349 (client contract 1.26, issue 1187): getWorkspaceHandoffChanges
// and getWorkspaceHandoffDiff, the Files changed view of a cloud thread in
// the web chat (pages/chat). Generated; the manifest gains both.
// 349 -> 353 (client contract 1.27): steerChatExecution,
// listChatExecutionSteering, updateChatExecutionSteering and
// removeChatExecutionSteering, the steering queue of a running chat turn.
// 353 -> 354 (client contract 1.27): handOffChatExecutionSteering, the
// hand-off of the turn_ended steering messages as the next message. The
// manifest count is unchanged.
// 354 -> 356 (client contract 1.28, ADR-0037): generateApplicationDraftStream
// and getAgentSchema, the conversational agent builder's streamed draft and
// the published agent schemas.
// 356 -> 357 (client contract 1.29, ADR-0034 decision 10 amended):
// setWorkspaceHandoffPullRequestCredential, the GitHub or GitLab configuration a cloud
// thread opens pull requests through, chosen from the cloud notice of the
// web chat (pages/chat). Generated; the manifest gains it.
// 357 -> 367 (issue 1112, ADR-0039): listAgentIdentityBindings,
// createAgentIdentityBinding, approve/suspend/revokeAgentIdentityBinding,
// listMandates, createMandate and approve/suspend/revokeMandate, the agent
// identity binding and mandate admin API. Admin routes are not in the
// manifest, so its count is unchanged.
// 367 -> 372 (issue 1116, ADR-0039): listCredentialUseGrants,
// proposeCredentialUseGrant and approve/suspend/revokeCredentialUseGrant, the
// project credential use grant admin API.
// 372 -> 379 (issue 1151, ADR-0039): listExternalAgentIdentities,
// createExternalAgentIdentity and provision/activate/suspend/resume/
// retireExternalAgentIdentity, the external agent identity admin API. Admin
// routes are not in the manifest, so its count is unchanged.
// 379 -> 380 (issue 1120, ADR-0039): probeCredentialReference, the
// governed credential probe. No web code calls it yet, so the manifest
// count is unchanged.
// 380 -> 381 (issue 1154, ADR-0039): listExternalAgentIdentityDriftFindings,
// the agent identity reconcile loop's open drift findings.
// 381 -> 383 (issue 1121, ADR-0039): startCredentialConsent and
// completeCredentialConsent, the provider OAuth consent flow. No web code
// calls any of the three yet, so the manifest count is unchanged.
// 383 -> 389 (issue 1122, ADR-0039): attach/detachPipelineScheduleMandate,
// attach/detachPipelineTriggerMandate and attach/detachIndexScheduleMandate,
// the mandate attachments of unattended runs. Admin routes are not in the
// manifest, so its count is unchanged.
// 389 -> 397 (issue 1124, ADR-0039): listCredentialReferences,
// getCredentialReference, activate/retire/attach/detachCredentialReference
// and pin/unpinAgentToolkit, the credential reference lifecycle and agent
// toolkit binding admin API. Admin routes are not in the manifest, so its
// count is unchanged.
// 397 -> 399 (issues 1482 and 1462, ADR-0039): createCredentialReference,
// staging a reference from scratch, and repinAgentIdentityBinding, the
// re-pin of a binding to its version's computed definition digest. Admin
// routes are not in the manifest, so its count is unchanged.
// 399 -> 406 (issue 1495, ADR-0042 decision 4): listRetentionPolicies,
// setPlatformRetentionPolicy, set/deleteProjectRetentionOverride,
// listLegalHolds, createLegalHold and releaseLegalHold, the data retention
// and legal hold admin API. Admin routes are not in the manifest, so its
// count is unchanged.
// 406 -> 412 (issue 1493, ADR-0041): list/create/resumeExecutionSuspension
// and list/create/resumeProjectExecutionSuspension, the kill switch of the
// console and of the agent page.
// 412 -> 413 (issue 1490, ADR-0044 decision 2): listWorkerEgressHosts, the
// admin view of the hosts runs reached, to seed a worker egress allowlist.
// Admin routes are not in the manifest, so its count is unchanged.
// 413 -> 417 (issue 1492, ADR-0040 decision 2): listApplicationReleases,
// getApplicationRelease, rollbackApplicationRelease and
// listVersionRevisions, the agent releases and draft revisions. No web
// code calls them yet, so the manifest count is unchanged.
// 417 -> 421 (issue 1497, ADR-0040 decision 4): listReleaseGateSuites,
// putReleaseGateSuite, listReleaseGates and getReleaseGate, the evaluation
// release gate. No web code calls them yet, so the manifest count is
// unchanged.
// 421 -> 436 (issue 1497, ADR-0040 decisions 1, 3, 5 and 6): the agent
// registry (getAgentRegistry, updateAgentRegistry, markAgentDue,
// listAdminAgentRegistry), change requests (listAgentChangeRequests,
// createAgentChangeRequest, getAgentChangeRequest,
// submitAgentChangeRequest, approveAgentChangeRequest,
// rejectAgentChangeRequest, withdrawAgentChangeRequest,
// overrideAgentChangeRequestGate) and attestations
// (listAgentAttestations, recordAgentAttestation, revokeAgentAttestation).
// The web app now calls 16 of them (see MANIFEST_ENTRY_COUNT below).
// 436 -> 441 (issue 1499, ADR-0042): listRunSteps, verifyRunSteps,
// getRunStepContent and listConversationRuns (the step records of a run), and
// verifyAuditChain (the centry.audit_events hash chain). No web code calls
// the first four yet and admin routes are not in the manifest, so the
// manifest count is unchanged.
// 441 -> 451 (issue 1501, ADR-0044 decision 1): the connector catalogue
// (getConnectorCatalogue), the project's connector requests
// (listConnectorRequests, createConnectorRequest, getConnectorRequest,
// submitConnectorRequest, withdrawConnectorRequest) and the approval queue
// (listAdminConnectorRequests, getAdminConnectorRequest,
// approveConnectorRequest, rejectConnectorRequest).
// 441 -> 448 (issue 1501, ADR-0044 decision 5): exportEntitlements (the
// admin entitlement export), listCredentialInventory,
// revokeInventoryCredential, listAdminPermissionTrimming and
// removeAdminPermissionTrimmingItem (admin routes, not in the manifest), and
// listProjectPermissionTrimming and removeProjectPermissionTrimmingItem.
// The two changes merged together: 441 + 10 + 7 = 458.
// 458 -> 460 (issue 1501, ADR-0044 decision 1): the on-ramp to
// approved_only, getConnectorInventory and createConnectorInventoryRequests
// (admin routes, not in the manifest).
// 460 -> 461 (issue 1498, ADR-0041 decision 3): createRunCapOverride, the
// run cap override that the chat answer's CapOverrideAction calls.
// 461 -> 462 (PR 1553, the account menu): administrationPermissionList, the
// caller's own administration-mode permissions that gate "Console".
// 462 -> 463 (issue 1505, ADR-0039): rotateCredentialReference, the
// secret rotation of an active credential reference (an admin route, not in
// the manifest).
// 463 -> 464 (issue 1505 review): cancelCredentialReferenceRotation, which
// clears a pending rotation and retires its secret version (an admin route,
// not in the manifest).
// 464 -> 466 (issue 1564, ADR-0045 decision 11): getRunBrief and
// checkRunGoal, the run brief and the goal check of a desktop chain. The
// desktop host calls them, so the web manifest count is unchanged.
// 466 -> 469 (issue 1437, ADR-0045 decision 6): getPushConfig,
// createPushSubscription and deletePushSubscription, web push opt-in.
// 469 -> 470 (FU-250): getMcpAuthorizationChallenge, the consent metadata a
// fan-out sign-in card reads before it opens the sign-in dialog. Like the
// other MCP sign-in calls, it is not in the manifest.
// 470 -> 471 (issue 1597, ADR-0049 decision 6): viewBrowserSession, the
// cloud browser view WebSocket. The web viewer is a later story (issue
// 1598), so it is not in the manifest yet.
// 471 -> 472 (issue 1585, ADR-0047 decision 9): uploadLocalTurnScreenshot,
// a computer use screenshot the desktop host uploads when the project opted
// in. The desktop host calls it, so the web manifest count is unchanged.
// 472 -> 478 (issue 1607, ADR-0050 decision 1b): listAgentMemory,
// clearAgentMemory, getAgentMemoryEntry, updateAgentMemoryEntry,
// deleteAgentMemoryEntry and setAgentMemoryOptOut, an agent's Memory routes.
// The Memory tab is a later story (issue 1608), so they are not in the
// manifest yet.
// 478 -> 485 (issue 1620, ADR-0050 decision 8): listAgentTeams,
// createAgentTeam, getAgentTeam, updateAgentTeam, deleteAgentTeam,
// createAgentTeamFromConversation and startAgentTeamConversation, saved
// teams. All seven are in the manifest (features/agent-teams).
// 485 -> 488 (issue 1619, ADR-0050 decision 6): uploadAgentMedia,
// generateAgentMedia and getAgentMedia, an agent's avatar pack media. The
// agent editor's Avatar tab calls the first two (see MANIFEST_ENTRY_COUNT);
// getAgentMedia is an <img>/<video> source, never a fetch, so it is not in
// the manifest.
// 488 -> 493 (issue 1615, ADR-0050 decisions 5a and 1): listAgentProposals,
// getAgentProposal, dismissAgentProposal, markAgentProposalCreated and
// copyAgentMemory, the agent proposals inbox and Copy to project.
// 493 -> 498 (issue 1618, ADR-0050 decision 2): getAgentHeartbeat,
// saveAgentHeartbeat, listAgentHeartbeats, getProjectProactivity and
// setProjectProactivity, the heartbeat of a proactive agent. The agent
// editor's Heartbeat panel calls the first three.
// 498 -> 511 (issue 1616, ADR-0050 decisions 5b and 5g-5m): getAgentWorkforce,
// listAgentScorecards, getAgentWorkforceImpact, reinstateAgent,
// listAgentWorkforceProposals, proposeAgentWorkforceStage,
// getAgentWorkforceProposal, approve/reject/askOwner/comment/appeal
// AgentWorkforceProposal and decideAgentWorkforceAppeal, the agent workforce.
// 511 -> 517 (issue 1617, ADR-0050 decisions 5c and 5k): get/set
// AgentWorkforcePolicy, listAgentAutomaticActions, undoAgentAutoHire,
// keepAgentAutoHire and objectAgentAutomaticAction, the automatic hiring and
// dismissal policy.
// 517 -> 518 (issue 1669, ADR-0050 decision 9): getMessageContextView, the
// "What the agent saw" inspector on an agent answer (see MANIFEST_ENTRY_COUNT).
// 518 -> 520 (issue 1963): getCurrentAuthorLanguage and updateCurrentAuthorLanguage, the account's
// language preference.
// 520 -> 521 (issue 2015): moveObject, the artifact file rename.
// 521 -> 527 (issues 2008 and 2013): list/create/update/deleteEvalSuite (run limits) and
// list/recordEvalHumanScore.
// 527 -> 528 (issue 2009): enhanceEvalRun, Enhance with AI on a finished evaluation run.
// 528 -> 529 (issue 2012): listRunGuardrailNotices, the chat notice of a
// blocked, redacted or warned message (see MANIFEST_ENTRY_COUNT).
// 529 -> 534 (issue 2048): list/create/update/deleteEntityFolder and moveEntityToFolder, the project
// folders of the agents, pipelines, skills, toolkits and MCPs lists.
// 534 -> 540 (issue 1629, ADR-0051 M3): searchMarketplaceListings, get/updateMarketplaceListing,
// setMarketplaceVersionState, hireMarketplaceListing and getMarketplaceOrigin.
// 540 -> 542 (issue 1629): getMarketplaceBindings and setMarketplaceBindings, the bindings editor of a hired agent.

// 534 -> 535 (issue 1628): setEntityPin, the personal Pinned group.
// 535 -> 543 (issue 1629): the eight Marketplace operations above.
// 543 -> 548 (issue 1630, ADR-0051 M4): getMarketplaceUpgradePlan, upgradeMarketplaceAgent,
// setMarketplaceUpgradePolicy, getMarketplaceUpstreamReview and proposeMarketplaceUpstreamMerge.
// 548 -> 552 (issue 1631, ADR-0051 M5): getMarketplaceFeedback, saveMarketplaceReview,
// saveMarketplaceWorkforceReport and actOnMarketplaceFeedback.
// 552 -> 558 (issues 2170 and 2172, skills epic 2169): list/pin/unpinConversationSkill, the skills
// pinned to a conversation, and getSkillTrust, trustSkillRevision and revokeSkillTrust, a project's
// trust in skill text from another project. MANIFEST_ENTRY_COUNT is unchanged (the UI lands next).
// 558 -> 564 (issue 2165, delegation epic 2156): list/propose DelegationGrant, getDelegationGrant,
// approveDelegationGrant, revokeDelegationGrant and previewDelegationGrant. No UI ships with them
// (stories S3 and S5), so MANIFEST_ENTRY_COUNT is unchanged.
// 564 -> 566 (issue 2162, delegation epic 2156 story S6): getDelegationReview and scanDelegationReview,
// the Delegations awaiting review page. Like the other admin queues they are not in the manifest, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 566 -> 574 (issue 2267, epic 2254 story S1b): the Microsoft Default app registry. Seven admin
// operations (list, create, update, disable, enable, test, settings) and the project-facing offers
// read a credential form uses. Like the other admin editors they are not in the manifest, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 574 -> 577 (issue 2268, epic 2254 story S1c): the Microsoft sign-in start, callback and
// redeem. The shared web feature that calls them is story S1d, so none is in the manifest yet and
// MANIFEST_ENTRY_COUNT is unchanged.
// 577 -> 578 (issue 2963): rotateWebhookSecret, the write-only webhook signing secret's rotation.
// The Webhooks settings page calls it, so MANIFEST_ENTRY_COUNT moves too.
// 578 -> 580 (issue 2574, ADR-0059 R0.8b): listAdminAuthUsers and adminAuthUsersAction, the admin
// Users page routes that were hand-written until the contract described them. Like the other admin
// operations they are not in the manifest, so MANIFEST_ENTRY_COUNT is unchanged.
// 580 -> 582 (issue 2588, ADR-0059 R0.10b): listAdministrationRoleHolders and
// listAdministrationRoleHistory, the Access reads. The Access page that calls them is R3.9, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 582 -> 583 (issue 2495, ADR-0059 R0.6a): administrationUserDelete, the Remove of the admin
// console's Manage project member dialog. Like the other admin operations it is not in the manifest,
// so MANIFEST_ENTRY_COUNT is unchanged.
// 583 -> 585 (issue 2531, ADR-0059 R3.1a): getAdminConsoleDocument and getAdminConsoleItem, the
// console capability document and its item route. The web consumer is R3.1b (issue 2611), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 585 -> 588 (issues 2507/2593, ADR-0059 R1.3a/R1.3b): getPersonalTokenAdminScopeOffer,
// setPersonalTokenAdminScopes and listAdministrationAccessTokens. The offer is consumed by the
// token screen, so MANIFEST_ENTRY_COUNT 394 -> 395 (tokens.adminScopeOffer).
// 588 -> 593 (5d-1 HTTP actions): listHttpActionRules, createHttpActionRule, getHttpActionRule,
// updateHttpActionRule, listHttpActionRuleNames.
// 593 -> 594 (issue 3010): importTeam, the Workshop Import of a team zip (all agents and the
// saved team in one transaction). The import dialog calls it, so MANIFEST_ENTRY_COUNT moves too.
// 594 -> 596 (issues 2610/2528, ADR-0059 R2.17/R2.14a, 2026-11-25): listSealedCredentials and
// getAccessPosture, two Access reads. The Access page that consumes them is R3.9 (issue 2540), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 596 -> 598 (issue 2540, ADR-0059 R3.9a, 2026-11-25): getAccessRoleDefinitions and
// compareAccessRoleDefinitions, what a role can do and two roles side by side.
// 598 -> 604 (issue 2596, ADR-0059 R2.2b): createElevationRequest, listElevations,
// getOwnElevationRequest, listPendingElevationRequests, approveElevationRequest and
// denyElevationRequest, the break-glass request routes. The console pages that call them are
// R3.10 (issue 2541), so MANIFEST_ENTRY_COUNT is unchanged.
// 604 -> 606 (issue 3063, ADR-0061 decision 3c, 2026-11-25): handLocalFloor and
// skipLocalFloorHands, the desktop host's hand-off routes. Only the Rust host calls them, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 606 -> 610 (issue 2523, ADR-0059 R2.9a, 2026-11-26): getElevationReview, reviewElevation,
// listElevationReverts and markElevationRevertHandled, the review after use. The review page is
// R3.11 (issue 2542), so MANIFEST_ENTRY_COUNT is unchanged.
// 610 -> 611 (issue 2604, ADR-0059 R2.9c, 2026-11-26): acknowledgeElevation, the
// acknowledgement of an elevation nobody could review. The review page is R3.11 (issue 2542),
// so MANIFEST_ENTRY_COUNT is unchanged.
// 611 -> 613 (issue 3137, ADR-0051 amendment, 2026-11-26): publishMarketplaceTeam and
// hireMarketplaceTeam, saved teams in the Marketplace. The Teams row and the team hire dialog
// call them, so MANIFEST_ENTRY_COUNT moves too.
// 613 -> 614 (issue 3137, 2026-11-26): getAgentRunCaps, the platform's run caps for an agent's
// risk tier. The agent editor's Run caps section calls it, so MANIFEST_ENTRY_COUNT moves too.
// 614 -> 619 (5e-2 DB actions): listDbActionRules, createDbActionRule, getDbActionRule,
// updateDbActionRule, listDbActionRuleNames.
// 619 -> 621 (issue 2597, ADR-0059 R2.2c, 2026-12-01): startElevation and endElevation, the
// break-glass start and end. The console that calls them is R3.10 (issue 2541), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 621 -> 624 (issues 2549 and 2551, ADR-0059 R4.3 and R4.5, 2026-12-01): exportAccessReview,
// listLegacyPermissionRoles and replaceLegacyPermissions. The Access page calls them through
// pages/admin, like the other Access reads, so MANIFEST_ENTRY_COUNT is unchanged.
// 624 -> 625 (issue 2620, ADR-0059 R3.16, 2026-12-02): getAdministratorRoleSuggestion. The
// Access page calls it through pages/admin, like the other Access reads, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 625 -> 630 (skills package files): listSkillFiles, getSkillFile, putSkillFile, renameSkillFile,
// deleteSkillFile; MANIFEST_ENTRY_COUNT moved 408 -> 413 alongside them.
// 630 -> 635 (issue 2477, ADR-0058 E10.5a, 2026-12-06): listAuditSpans, listAuditTraces,
// getAuditSpanHeatmap, getAuditTraceHeatmap and listProjectUserActivity, the Audit Trail
// reads that were served but not in the contract. Admin routes stay out of the manifest
// and the page keeps its hand-written client until E10.5b (issue 2708), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 635 -> 636 (issue 2419, ADR-0058 E5.17, 2026-12-06): exportAuditTrail, the Audit Trail
// export. Admin routes stay out of the manifest, so MANIFEST_ENTRY_COUNT is unchanged.
// 636 -> 639 (issues 2697 and 2556, ADR-0058 E9.1b and E9.10a, 2026-12-07): reportClientError,
// registerNativeAssemblerKey and getNativeAssemblerKey. The web reporter is E9.3 (issue 2460)
// and only the desktop host registers a key, so MANIFEST_ENTRY_COUNT is unchanged.
// 639 -> 640 (issue 2707, ADR-0058 E10.4b, 2026-12-07): getUserActivitySummary, the User
// activity drawer's summary strip. An admin route, so MANIFEST_ENTRY_COUNT is unchanged.
// 640 -> 644 (issue 2404, ADR-0058 E5.2a, 2026-12-07): listSecuritySignals, getSecuritySignal,
// listProjectSecuritySignals and getProjectSecuritySignal, the security signal read API. No
// page calls them yet (the console is E5.3/E5.4a, issues 2405 and 2406; the project view E5.11,
// issue 2413), so MANIFEST_ENTRY_COUNT is unchanged.
// 644 -> 645 (unified builder changeset confirmation): confirmBuilderChangeset.
// 645 -> 648 (issue 2415, ADR-0058 E5.13a, 2026-12-07): listSecuritySignalRules,
// updateSecuritySignalRule and resetSecuritySignalRule, the security signal rules API. Admin
// routes with no page yet (the rules screen is a later story), so MANIFEST_ENTRY_COUNT is
// unchanged.
// 648 -> 650 (issue 2571, ADR-0058 E4.15a, 2026-12-07): listAuditChainState and
// reanchorAuditChain, the audit export chain re-anchor. Admin routes with no page yet, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 650 -> 654 (issue 2668, ADR-0058 E5.2b, 2026-12-07): getSecuritySignalAggregates,
// getProjectSecuritySignalAggregates, resolveSecuritySignalReference and
// resolveProjectSecuritySignalReference, the overview's counts and the notice reference lookup.
// No page calls them yet (the overview is E5.3, issue 2405), so MANIFEST_ENTRY_COUNT is unchanged.
// 654 -> 655 (issue 2466, ADR-0058 E9.9a, 2026-12-07): reportCspViolation, the public route a
// browser posts its content security policy reports to. The app never calls it (the browser
// does), so it adds no manifest entry.
// 655 -> 657 (issue 2407, ADR-0058 E5.5a, 2026-12-09): reviewSecuritySignal and
// actOnSecuritySignal, the triage of a signal. No page calls them yet (the triage UI is E5.5b,
// issue 2670), so MANIFEST_ENTRY_COUNT is unchanged.
// 657 -> 659 (issues 2416 and 2676, ADR-0058 E5.14a/E5.14b, 2026-12-10):
// listSecuritySignalResponses and endSecuritySignalResponse, the throttles and approval
// escalations. No page calls them yet (the responses UI is E5.14c, issue 2677), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 659 -> 661 (issues 2429 and 2430, ADR-0058 E7.1a/E7.2a, 2026-12-11):
// getProjectSecurityContent and setProjectSecurityContent, a project's security signal
// excerpt switch (Settings, General).
// 661 -> 669 (issue 2662, ADR-0058 E4.3b, 2026-12-11): the eight administrator sink
// routes (list, create, read, change, delete, test, backfill, settings). The form is
// E4.17 (issue 2666), so MANIFEST_ENTRY_COUNT is unchanged.
// 669 -> 670 (issue 2572, ADR-0058 E4.16, 2026-12-12): redriveAuditExportSinkDeadLetters,
// the re-drive of a sink's dead letters. The form is E4.17 (issue 2666), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 670 -> 671 (issue 2678, ADR-0058 E5.18, 2026-12-12): getSecuritySignalPosture, the
// posture card's entries. The card is E5.3 (issue 2405), so MANIFEST_ENTRY_COUNT is
// unchanged.
// 671 -> 673 (issue 2682, ADR-0058 E7.1b, 2026-12-12): resolveProjectEvidenceReference and
// resolveCentralEvidenceReference, following an evidence reference. No page calls them yet
// (the evidence panel is E5.4b, issue 2669), so MANIFEST_ENTRY_COUNT is unchanged.
// 673 -> 680 (issue 2400, ADR-0058 E4.13a, 2026-12-13): the seven project export sink
// operations (list, create, get, update, delete, test, settings). The project settings
// page that calls them is a later story, so MANIFEST_ENTRY_COUNT is unchanged.
// 680 -> 681 (issue 2704, ADR-0058 E9.12, 2026-12-13): getClientHealth, the Client health
// card's aggregates. The card sits on the Security signals overview, whose reads have no
// manifest entry (E5.3, issue 2405), so MANIFEST_ENTRY_COUNT is unchanged.
// 681 -> 682 (issue 3642, ADR-0050 amendment 3, 2026-12-13): updateConversationSkillSettings,
// the conversation's "Let the model use project skills" switch. The Skills section that calls
// it has no manifest entry, so MANIFEST_ENTRY_COUNT is unchanged.
// 682 -> 683 (issue 2431, ADR-0058 E7.3, 2026-12-13): reidentifySecuritySignalSubject, the
// security signal drawer's Resolve action. The drawer has no manifest entry of its own, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 683 -> 684 (issue 3646, ADR-0058 E10.8, 2026-12-14): listAuditEventTypes, the Audit Trail
// type filter's vocabulary. The Audit Trail reads have no manifest entry, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 684 -> 685 (issue 2414, ADR-0058 E5.12, 2026-12-14): streamSecuritySignals, the signal
// list's live feed. The list opens it as an EventSource, like the other event streams, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 685 -> 691 (issues 2673 and 2417, ADR-0058 E5.6d/E5.15, 2026-12-14): listSecuritySignalRoutes,
// getSecuritySignalRoute, createSecuritySignalRoute, updateSecuritySignalRoute,
// deleteSecuritySignalRoute (the notification routes editor) and dryRunSecuritySignalRule (the
// rule editor's Dry run). The Rules tab's reads have no manifest entry (E5.13c, issue 2675), so
// MANIFEST_ENTRY_COUNT is unchanged.
// 691 -> 694 (issues 4122 and 4123, ADR-0045 Amendment 1, 2026-12-21): listExternalWaits,
// checkExternalWait and continueExternalWait (the waiting card's list, Check now and Continue now).
// All three have a caller, so MANIFEST_ENTRY_COUNT moves with it.
// 694 -> 698 (issues 4137, 4138 and 4139, 2026-12-21): importEvalDatasetCases, listEvalCaseSources,
// addEvalDatasetCaseFromTurn and generateEvalDimensions
// (features/agent-evaluation/api/evaluationAuthoringApi.ts). All four have a caller, so
// MANIFEST_ENTRY_COUNT moves with it.
// 698 -> 715 (milestone 15, contract 1.149, 2026-12-23): 17 operations. Credential governance mode:
// getCredentialGovernance, its preflight, would-deny and change lists, and propose, confirm, decline
// and cancel. Agent monitoring: getAgentMonitoring, put, delete and run-now of a monitored agent, its
// run and turn reads, the notice and the consent. Evaluation: getAgentDefinitionDigest.
// 715 -> 722 (milestone 11, contract 1.150, 2026-12-23): 7 operations of the pages of an agent's
// administration plan: getAgentPlan, confirmAgentPlan, applyAgentPlan, discardAgentPlan (issue 3821),
// getAgentPlanSlot, fillAgentPlanSlot and emptyAgentPlanSlot (issue 3824). The console's page
// reads and writes have no manifest entry, so MANIFEST_ENTRY_COUNT is unchanged.
// 722 -> 724 (contract 1.151, 2026-12-23): checkSkillNames and checkToolkitImport, the reads behind
// the import dialogs. No caller yet, so MANIFEST_ENTRY_COUNT is unchanged until the dialogs land.
// 724 -> 728 (contract 1.152, 2026-12-23): listChatTemplates, createChatTemplate, updateChatTemplate and
// deleteChatTemplate (issue 4237), called through the entity's own hooks, not through the manifest.
// 728 -> 741 (contract 1.153, 2026-12-23): eleven inbound webhook operations (create, lists, read,
// change, revoke, pause, resume, move to version, rotate, regenerate) and the two public hook routes.
// The webhook screens call eight of them through the manifest, see MANIFEST_ENTRY_COUNT.
// 741 -> 743 (contract 2.0, ADR-0068): getNewAgentRunCaps (the tier of an agent that has no id yet, the one an
// imported agent is checked against) and executePlatformMcpTool (the tool call of a platform MCP server, which
// is no saved toolkit and so has no toolkit id in the path). Both have a server handler and a documented
// reason in v2.yaml; the web calls neither through the manifest, so MANIFEST_ENTRY_COUNT is unchanged.
// 743 -> 750 (issues 4554 and 4555, 2026-12-25): the delivery list and the sample run of an inbound webhook, and
// the read, request, accept, decline and cancel of a change of its owner. No screen calls them yet (issue 4589).
// 750 -> 754 (contract 2.0, 2026-12-25): the global secret vault has its own five operations (listGlobalSecrets,
// showGlobalSecret, createGlobalSecret, updateGlobalSecret, deleteGlobalSecret) in place of createSecretInMode and the
// administration half of the project ones. The admin page keeps its hand-written client.
// 754 -> 755 (issue 4130, 2026-12-25): analyzeMonitoredAgent, Analyze with AI on real traffic. The run dialog calls it.
// 755 -> 757 (issue 4133, 2026-12-25): listGovernanceChoices and listCredentialGrantToolkits, the name pickers of the
// identity, grant and mandate forms. The console calls them through its own hooks, so MANIFEST_ENTRY_COUNT is unchanged.
// 757 -> 760 (issue 4589, 2026-12-26): the project list of webhooks, the grant (make, withdraw, withdraw all,
// settings read and write, candidates, renew) and the waiting runs of the Inbound webhooks page, less the six operations
// of the old per-version trigger.
// 760 -> 762 (issues 4563 and 4565, 2026-12-25): planAgentFile and applyAgentFile, the two routes of the agent file
// (ADR-0070) that the command line calls. No screen calls them, so MANIFEST_ENTRY_COUNT is unchanged.
// 762 -> 767 (contract 2.0, 2026-12-25, ADR-0037 amendment 1): the pipeline drafts: generatePipelineDraft and its
// stream, editPipelineDraft and its stream, and getPipelineSchema. The web part (issue 4579) calls them; the
// manifest count follows it.
// 767 -> 768 (issue 4592, 2026-12-26): getToolkitTargetReport, the report to read before the platform setting
// toolkit_target_scope is turned on. The admin page calls it through its own hook (issue 4596).
// 768 -> 769 (issue 4113, 2026-12-26): planTeamImportSetup, the read of the team import setup step
// 769 -> 771 (issues 3836 and 3837, 2026-12-27): startAgentPlanApproval and completeAgentPlanApproval, the two
// steps of the approval of a critical plan on its page. The console calls them through its own hooks, so
// MANIFEST_ENTRY_COUNT is unchanged.
// 771 -> 772 (epic 4671, contract 2.1, 2026-12-27): getClientSecuritySignal, the signal detail at an address that
// names no console. Only the mobile app calls it, so MANIFEST_ENTRY_COUNT is unchanged.
// 772 -> 785 (issue 3920, 2026-12-27): the 13 operations of project backup and restore, and 785 -> 788 with
// listRestoredRuns and the two others. The screens come with a later change, so MANIFEST_ENTRY_COUNT is unchanged.
// 788 -> 792 (issue 3831): the three console assistant panel routes and getAdminEmailSettings.
// 793 -> 794 (issue 4834): importConversation, the chat import.
// 794 -> 796 (contract 2.7): getProjectChatDiscovery and setProjectChatDiscovery. MANIFEST_ENTRY_COUNT is unchanged.
// 796 -> 798 (contract 2.8): setVersionDiscovery and setToolkitDiscovery. MANIFEST_ENTRY_COUNT is unchanged.
// 798 -> 800 (contract 2.10): listDiscoveryClearances and deleteDiscoveryClearance. No screen calls them yet, so
// MANIFEST_ENTRY_COUNT is unchanged.
const GENERATED_OPERATION_COUNT = 800;
/*
 * 189 -> 191. The canvas mermaid quick-fix added two entries: the blocking
 * `predict_llm` sender (`chatMessages.generateContentBlocking`) and the
 * configuration read its capability gate gets the service prompt from.
 *
 * Worth recording next to the number: the quick-fix control renders in NO
 * build today, because `predict_llm` is unrouted — router.go's NOTE(#126)
 * records the whole Predict/LLM group standing behind a nil RouterConfig
 * .Predictor gate nothing ever assigned, so it 404s everywhere. The manifest
 * entry describes a sender that exists and is gated off, which is why it is
 * counted rather than withheld.
 *
 * 191 -> 199. The admin Budgets page and Settings > Usage (gap G4) call
 * eight budget routes the app never called before: listProjectBudgets,
 * getProjectBudgetAdmin, setProjectBudget, clearProjectBudget,
 * listMemberBudgetsAdmin, setMemberBudget, clearMemberBudget and
 * getProjectUsage. All eight are described in v2.yaml, so the generated
 * count moved by the two DELETE ops only (176 -> 178 above); the other six
 * already existed in the contract with no caller.
 *
 * 199 -> 202. The native Inventory screens call the Inventory facade's three
 * routes — invokeInventoryTool, getInventoryInvocation and
 * cancelInventoryInvocation. NONE of the three is in v2.yaml: the facade
 * mounts them by hand on the router root
 * (internal/api/v2/inventory/inventory.go's SlotsPath/InvokePath/
 * InvocationPath), so orval generates no client for them and the GENERATED
 * count is unchanged. `entities/inventory/api` calls `eliteaFetch` directly,
 * which is exactly the `source: 'handwritten'` case these entries are for.
 *
 * 202 -> 203 at the wave merge: the agent-skills entries (lifecycle unit) and
 * the three Inventory invoke/poll/cancel entries (Inventory UI unit) were
 * counted from different bases; the union holds one more than either side.
 *
 * 203 -> 204, when the AI-draft endpoints were routed (#254 P1). ONE entry,
 * not three: `draft.generate`, the project-context draft. Its call site
 * (entities/project/api/projectContextApi.ts) already carried the
 * `manifest: draft.generate` comment R-A5 requires and the file it names
 * never had the entry — an omission this count could not see, because a
 * MISSING entry lowers the number rather than raising it. The other two draft
 * call sites were already counted here; they change source, not existence.
 */
/*
 * 204 -> 205, with the same change. ONE entry, `canvas.presenceHeartbeat`, and
 * the app calls it through a hand-written sender
 * (features/chat-messages/api/canvasPresence.ts) rather than the generated hook,
 * for the reason that entry's $comment gives: orval shapes every write endpoint
 * as a `useQuery` gated by `enabled`, and this beat is sent from an effect and
 * from a `visibilitychange` listener.
 *
 * Recorded beside the number because it is what this ledger is for: the SSE half
 * of the same feature adds NO entry. It is a subscription to
 * /elitea_core/events/prompt_lib/{projectId}, which is a stream and not an
 * endpoint the manifest describes — no manifest entry has ever covered a
 * `useEventSource` url, including the notifications stream that predates this.
 */
/*
 * 205 -> 206: not a new entry. The wave merge that recorded "202 -> 203" had
 * fused two objects — agentSkills.setSkillRelation's closing brace was lost,
 * so inventory.invokeTool's keys landed inside it and JSON.parse kept the
 * later duplicates: setSkillRelation was effectively missing from the
 * manifest while its file still claimed it. Splitting them back restores the
 * entry the lifecycle unit added.
 */
/* 219 -> 227: the eight pipeline trigger and schedule entries. See the note on
 * GENERATED_OPERATION_COUNT for why the eighth has an empty `usedBy`. */
/*
 * 227 -> 228, when the toolkit "Test tool" action moved off `chat_predict`
 * onto the synchronous REST run (WP16b/platform-parity-wave, `toolkits.
 * testTool`, `POST /elitea_core/test_tool/prompt_lib/{projectId}/{toolId}`).
 * GENERATED_OPERATION_COUNT is unchanged: the route is mounted by hand
 * alongside the other toolkit routes, not described in v2.yaml, so orval
 * generates no client for it — the same `source: 'handwritten'` case the
 * "199 -> 202" Inventory entries above are for.
 */
// See the note above GENERATED_OPERATION_COUNT: both numbers moved together.
/*
 * 233 -> 247: the fourteen entries of issue 36 items 1, 5, 6 and 7. See the
 * note above GENERATED_OPERATION_COUNT for why this number and that one move
 * by the same amount for different reasons.
 */
/*
 * 247 -> 249, and the two entries arrive for different reasons.
 *
 *   - `admin.bulkInviteMembers` is the new operation above, with the Console >
 *     Users bulk-invite dialog calling it. Operation and caller ship together,
 *     so both numbers move by one.
 *   - `budgets.getProjectBudget` is NOT new to the contract. It has been
 *     described since the budgets family landed and called by nothing —
 *     internal/api/v2/admin/config_schemas.go says so of the whole threshold
 *     surface, "the endpoints have existed since #322 with nothing calling
 *     them". widgets/app-shell's budget warning banner (issue 312) is the
 *     caller, so the entry lands with the CALLER rather than with the
 *     description, the same way projectInfo.get and projectInfo.update did.
 *
 * 249 -> 250: `conversation.export` (issue 851). The row menu's Export entry
 * acquires a real handler, and the entity acquires the fetcher behind it, in
 * the same change that describes the route — so both numbers move by one.
 *
 * The entry is `source: "handwritten"` with a null operationId even though
 * v2.yaml describes the operation, which is unusual enough to record: the
 * generated client routes every call through `eliteaFetch`, which reads bodies
 * as text and returns an envelope, so it can neither hand back a Blob nor
 * expose `Content-Disposition` — the two things a download needs.
 * `shared/lib/download.ts` is the sanctioned raw-fetch path for exactly this,
 * and the fetcher still builds its URL with the generated
 * `getExportConversationUrl`. The reverse check is satisfied by PATH coverage
 * rather than by an operationId, so no allowlist line is added.
 *
 * 250 -> 251, at the same gap-fix merge as GENERATED_OPERATION_COUNT's
 * 235 -> 243 note. Despite that note's eight new generated operations, only
 * ONE manifest entry is added: `runHistory.listConversations`, called by the
 * new Run History tab (entities/run-history) — see that note for the exact
 * caller. The other seven (five webhook CRUD ops from #876, two
 * project-request ops from #871) have no manifest entry yet even though
 * both features have real UI callers (pages/settings/Webhooks.tsx,
 * features/project-requests/ui/RequestProjectDialog.tsx) — the manifest is
 * append-only and descriptive, not a completeness gate (see the parity
 * cross-reference note this script prints: most P1 items have no entry
 * either, "expected during Wave 1/2"), so this is a real but pre-existing
 * gap in those two picks' own R-A5 bookkeeping, not something this merge
 * regenerration step is asked to backfill.
 *
 * 251 -> 260, wiring the webhook Dispatcher to real producers (#876's
 * second half). Nine entries: the backfill this file's own note above
 * flagged as missing — the five webhook CRUD operations
 * (webhooks.listWebhooks/createWebhook/getWebhook/updateWebhook/
 * deleteWebhook) and the two project-request operations
 * (admin.createProjectRequest/listMyProjectRequests) — plus the two new
 * delivery-log operations GENERATED_OPERATION_COUNT's own note above
 * describes (webhooks.listWebhookDeliveries/redeliverWebhookDelivery).
 *
 * 260 -> 261 (#874). ONE new entry, `skills.restoreVersion` — the rollback
 * action, genuinely new surface with no prior manifest row. The other
 * eleven skills.* ids this change describes in v2.yaml (see
 * GENERATED_OPERATION_COUNT's own #874 note) already had entries — this
 * change fills in their `operationId` (previously null) rather than adding
 * rows, following skills.generateDraft's own precedent (#254 P1): a
 * hand-written entry keeps `source: "handwritten"` even once the route is
 * described, because features/skills still calls it through
 * `features/skills/api/skillsApi.ts`'s raw eliteaFetch wrappers, not the
 * generated hooks.
 *
 * 261 -> 262: not counted by any note above, and not new here either. The
 * commit that shipped `getRuntimeCapabilities` (#865/#866) added
 * `toolkits.getRuntimeCapabilities` straight to endpoints.manifest.json —
 * `source: "generated"`, real callers (features/agents, features/toolkits)
 * — but nothing updated this file's constants or commentary when it did.
 * Same story as GENERATED_OPERATION_COUNT's own "260 -> 261" note: this is
 * that omission's manifest-side half, recorded now rather than at the time.
 *
 * 262 -> 267 (#870, persistent personal memories). Five entries —
 * memories.listMemories/createMemory/updateMemory/deleteMemory/
 * clearMemories — were likewise added straight to endpoints.manifest.json
 * by the commits that shipped Settings > Memory management and the chat
 * composer's "Remember this" action (see GENERATED_OPERATION_COUNT's
 * "261 -> 266" note for the exact callers), again without this file's
 * commentary tracking the count. All five are `source: "generated"`.
 *
 * 267 -> 270, this reconciliation pass (issue gap-fix wave). Three entries
 * added for message feedback (#880, like/dislike + optional comment on an
 * assistant message) — chat.getMessageFeedback, chat.setMessageFeedback,
 * chat.deleteMessageFeedback — which were genuinely missing, not merely
 * undocumented: the three operations were described in v2.yaml with a
 * real, single caller
 * (features/chat-messages/ui/chat-box/MessageFeedbackControl.tsx, composed
 * into ApplicationAnswer) but had zero manifest bookkeeping until now. All
 * three stay `source: "handwritten"` with a real `operationId`:
 * entities/conversation/api/messageFeedbackApi.ts calls `eliteaFetch`
 * directly rather than the generated per-operation functions, for the same
 * "orval types the response as an error-shape union" reason
 * agents.generateContentBlocking and toolkits.testTool already document
 * above, and because every generated hook here is a `useQuery`
 * (orval.config.ts's global `query.useQuery: true`, no per-operation
 * mutation override) — the wrong shape for a POST/DELETE write.
 *
 * 270 -> 271 (issue 940/A5): toolkits.saveIndexConfiguration, the Save half
 * of the Indexes tab's Save / Save & Reindex split. See
 * GENERATED_OPERATION_COUNT's note above for why it is `handwritten` even
 * though the spec now describes it.
 *
 * 271 -> 273 (voice over HTTPS): voice.synthesizeSpeech and
 * voice.transcribeAudio, the /llm/v1/audio/{speech,transcriptions} data-plane
 * routes shared/api/voiceTransport.ts calls. Both are `handwritten` with no
 * operationId: /llm is elitea-main's proxy to the gateway, not part of the
 * /api/v2 spec, so orval never generates them and GENERATED_OPERATION_COUNT
 * does not move.
 *
 * 273 -> 275 (shared theme preference): social.getThemePreference and
 * social.updateThemePreference. Both `handwritten` with a real operationId:
 * shared/api/themePreference.ts calls `eliteaFetch` directly so both requests
 * can be `background` (a 401 on a theme sync must not open the re-auth
 * window), which the generated functions cannot ask for.
 *
 * 275 -> 277 (ADR-0034 decision 11): admin.getAdminProjectCloudExecutor and
 * admin.setAdminProjectCloudExecutor, the admin Projects page's Send to cloud
 * dialog (pages/admin/AdminProjectCloudExecutorDialog.tsx). Generated.
 *
 * 277 -> 279 (ADR-0034 decision 11): settings.getProjectCloudExecutor and
 * settings.setProjectCloudExecutor, Settings, General's Send to cloud
 * section (features/cloud-executor-switch). Generated.
 *
 * 279 -> 281 (project-level chat archive): conversation.archive and
 * conversation.unarchive, the chat lists' Archive and the Archived chats
 * page's Unarchive (pages/chat-archived). Generated.
 *
 * 281 -> 282 (client contract 1.11): conversation.fork, "Fork" on a chat
 * list row and "Fork from here" on a message, in the web and desktop chat
 * and in the desktop's Local work view. Generated.
 *
 * 282 -> 283 (client contract 1.12): conversation.read, the read marker
 * the open chat moves (features/chat-conversation-list
 * `useMarkConversationReadOnView`, called by the web and desktop chat
 * page). Generated.
 *
 * 283 -> 285 (client contract 1.26, issue 1187):
 * workspaceHandoff.changes and workspaceHandoff.diff, the Files changed
 * view of a cloud thread in the web chat (pages/chat). Generated.
 *
 * 285 -> 286 (client contract 1.28, ADR-0037):
 * applications.generateAgentDraftStream, the streamed agent draft of the
 * Build with AI builder (features/agents `useAgentDraftStream`). Handwritten:
 * an SSE answer to a POST, read through `eliteaFetch`'s `stream` flag.
 *
 * 286 -> 288 (client contract 1.29, ADR-0034 decision 10 amended):
 * workspaceHandoff.setPullRequestCredential, and
 * configurations.listForPullRequests (the GitHub or GitLab configurations it is
 * chosen from), the cloud notice of the web chat (pages/chat). Generated.
 *
 * 288 -> 291 (issue 1493, ADR-0041 decision 1):
 * settings.list/create/resumeProjectExecutionSuspension, the Stop agent
 * action of the agent page (features/kill-switch). Generated.
 *
 * 291 -> 293 (Point 5 2a-2, fixed Parallel): chat.listExecutionInterrupts
 * and chat.decideExecutionInterrupt, the open fan-out cards of a response
 * and their decision (features/chat-messages interruptLedgerApi). Generated.
 *
 * 293 -> 309 (issue 1497, ADR-0040 decisions 1 and 3-6): the agent registry,
 * change requests, attestations and release gate of the agent's Governance
 * dialog and Request publish (features/agent-lifecycle: getAgentRegistry,
 * updateAgentRegistry, list/create/get/submit/approve/reject/withdraw
 * AgentChangeRequest, overrideAgentChangeRequestGate, list/record/revoke
 * AgentAttestation, getReleaseGate) and the dataset's release gate settings
 * (features/agent-evaluation: listReleaseGateSuites, putReleaseGateSuite).
 * Generated. The admin registry (listAdminAgentRegistry) is an admin route
 * and stays out of the manifest.
 *
 * 309 -> 311 (issue 1501, ADR-0044 decision 1): the "Request connector"
 * offer where an unapproved connector is refused (features/connector-requests:
 * listConnectorRequests, createConnectorRequest). Generated. The approval
 * queue (listAdminConnectorRequests, getAdminConnectorRequest,
 * approveConnectorRequest, rejectConnectorRequest) is an admin route and
 * stays out of the manifest.
 *
 * 311 -> 312 (issue 1498, ADR-0041 decision 3): createRunCapOverride, the
 * chat answer's "Allow the next run past this cap" action
 * (features/chat-messages CapOverrideAction). Generated.
 *
 * 312 -> 314 (PR 1553, the account menu): auth.administrationPermissionList,
 * which gates the account menu's "Console" link, and
 * discovery.getClientDiscovery, whose server_version the version line shows.
 *
 * 314 -> 317 (issue 1437, ADR-0045 decision 6): getPushConfig,
 * createPushSubscription and deletePushSubscription, the web push opt-in
 * (features/notifications WebPushToggle) and the sign-out teardown. Generated.
 *
 * 317 -> 323 (issue 1608, ADR-0050 decision 1b): agentMemory.list, get,
 * update, delete, clear and optOut, the agent editor's Memory tab and the
 * chat's "remembered" chip (features/agent-memory). Generated.
 *
 * 323 -> 330 (issue 1620, ADR-0050 decision 8): agentTeams.list, create,
 * get, update, delete, fromConversation and start, the Agents page's Teams
 * tab and the participants panel's "Save as team" (features/agent-teams).
 * Generated.
 *
 * 330 -> 332 (issue 1619, ADR-0050 decision 6):
 * applications.uploadAgentMedia and applications.generateAgentMedia, the
 * agent editor's Avatar tab (pages/agents/lib/agentMediaApi.ts). Generated.
 *
 * 332 -> 337 (issue 1615, ADR-0050 decisions 5a and 1): agentProposals.list,
 * get, dismiss, markCreated and copyMemory, the proposals inbox, the chat's
 * proposal card and Copy to project (features/agent-proposals). Generated.
 *
 * 337 -> 340 (issue 1618, ADR-0050 decision 2): agentHeartbeat.get, save
 * and history, the agent editor's Heartbeat tab
 * (features/agent-heartbeat). Generated.
 *
 * 340 -> 352 (issue 1616, ADR-0050 decisions 5b and 5g-5m): agentWorkforce
 * .agent, scorecards, impact, reinstate, list, propose, approve, reject,
 * askOwner, comment, appeal and decideAppeal, the agent editor's Workforce
 * tab (features/agent-workforce). Generated. The single-proposal read
 * (getAgentWorkforceProposal) is generated but not called.
 *
 * 352 -> 358 (issue 1617, ADR-0050 decisions 5c and 5k): agentWorkforce
 * .policy, setPolicy, automaticActions, undoAutoHire, keepAutoHire and
 * objectAction, Settings › Agent workforce (features/agent-workforce).
 * Generated.
 *
 * 358 -> 359 (issue 1669, ADR-0050 decision 9): chat.getMessageContextView,
 * the "What the agent saw" inspector in an agent answer's ⋯ menu
 * (features/chat-messages/api/contextViewApi.ts). Generated.
 *
 * 359 -> 361 (issue 1963): the account language preference read and write
 * (shared/api/languagePreference.ts). Generated.
 *
 * 361 -> 362 (issue 2015): the artifact file rename (moveObject). Generated.
 *
 * 362 -> 368 (issues 2008 and 2013): the run limits editor (list, create, update and
 * delete a suite) and the human score list and record on the scorecard. Generated.
 *
 * 368 -> 370 (issues 2009 and 2011): evaluation.enhanceRun (the Enhance with AI
 * wizard) and analytics.getEvaluationRunAnalytics (a run's consumption card).
 * Both generated.
 *
 * 370 -> 371 (issue 2012): chat.listRunGuardrailNotices, the guardrail notice
 * under a chat answer (features/chat-messages/api/guardrailNoticesApi.ts).
 * Generated.
 *
 * 371 -> 376 (issue 2048): the five project-folder operations of the entity lists
 * (entityFolder.list, create, update, delete, move). All generated.
 *
 * 376 -> 377 (issue 1629, ADR-0051 M3): marketplace.getOrigin, the origin banner of an installed or forked
 * agent's editor. Generated.
 *
 * 377 -> 382 (issue 1629, ADR-0051 M3): the Marketplace operations the page calls
 * (marketplace.searchListings, getListing, updateListing, setVersionState and
 * hire). All generated.
 *
 * 382 -> 384 (issue 1629): marketplace.getBindings and marketplace.setBindings (the bindings
 * editor on a hired agent's page). Both generated.
 *
 * 384 -> 389 (issue 1630, ADR-0051 M4): marketplace.getUpgradePlan, upgrade, setUpgradePolicy,
 * getUpstreamReview and proposeUpstreamMerge (the Upgrade to... dialog, the policy and the
 * fork's three-way review). All generated.
 *
 * 389 -> 393 (issue 1631, ADR-0051 M5): marketplace.getFeedback, saveReview, saveWorkforceReport and
 * actOnFeedback, the Feedback section of a listing. All generated.
 *
 * 393 -> 394 (issue 2963): webhooks.rotateWebhookSecret, the Webhooks settings page's rotate action
 * now that the signing secret is write-only. Generated.
 *
 * 394 -> 395 (issues 2507/2593, ADR-0059 R1.3a/R1.3b): tokens.adminScopeOffer,
 * consumed by the personal-token screen. Generated.
 *
 * 395 -> 400 (5d-1 HTTP actions): the five HTTP action rule operations for Settings › HTTP Actions.
 *
 * 400 -> 401 (issue 3010): applications.importTeam, the Workshop Import of a team zip. Generated.
 *
 * 401 -> 403 (issue 3137): marketplace.publishTeam and marketplace.hireTeam, saved teams in the
 * Marketplace. Both generated.
 *
 * 403 -> 404 (issue 3137): applications.getAgentRunCaps, the tier's run caps for the agent
 * editor's Run caps section. Generated.
 *
 * 404 -> 408 (5e-2 DB actions): the four DB action rule operations for Settings › DB Actions.
 *
 * 408 -> 413: the five skill package file operations (list, get, put, rename, delete).
 *
 * 413 -> 414 (issue 2460, ADR-0058 E9.3): reportClientError, the web reporter's sender
 * (shared/telemetry/reporter.ts). Generated.
 *
 * 414 -> 416 (issues 2429 and 2430, ADR-0058 E7.1a/E7.2a, 2026-12-11):
 * settings.getProjectSecurityContent and settings.setProjectSecurityContent, Settings,
 * General's security signal excerpt section (features/excerpt-switch). Generated.
 *
 * 416 -> 419 (issues 4122 and 4123, 2026-12-21): listExternalWaits, checkExternalWait and
 * continueExternalWait (features/chat-messages/api/externalWaitApi.ts). Generated.
 *
 * 419 -> 423 (issues 4137, 4138 and 4139, 2026-12-21): importEvalDatasetCases,
 * listEvalCaseSources, addEvalDatasetCaseFromTurn and generateEvalDimensions
 * (features/agent-evaluation/api/evaluationAuthoringApi.ts). Generated.
 *
 * 423 -> 431 (milestone 15, 2026-12-23): agentMonitoring.overview, watch, unwatch, runNow, run,
 * turn, notice and consent. Generated.
 *
 * 431 -> 439 (issues 4552, 4553 and 4556, 2026-12-24): the inbound webhook hooks of
 * entities/inbound-webhook. Generated.
 *
 * 439 -> 440 (issue 4130, 2026-12-25): agentMonitoring.analyze. Generated.
 *
 * 440 -> 445 (issue 4589, 2026-12-26): the project list of webhooks, the grant (make, withdraw,
 * withdraw all, settings read and write, candidates) and the waiting runs of the Inbound
 * webhooks page, and the renewal of a grant, less the list of old triggers. Generated.
 *
 * 445 -> 449 (issue 4579, 2026-12-25): the four pipeline draft routes of Build with AI and Edit with AI
 * (generatePipelineDraft, editPipelineDraft and their streams), called by widgets/pipeline-ai-draft through
 * eliteaFetch like the agent drafts. Hand-written.
 *
 * 449 -> 450 (issue 4834): importConversation, the chat import of the Chats options menu. Generated.
 */
const MANIFEST_ENTRY_COUNT = 450;

describe('GREEN — the real, checked-in manifest', () => {
  it('exits 0 against src/shared/api/endpoints.manifest.json, unmodified', () => {
    const result = spawnSync(process.execPath, [SCRIPT, '--verbose'], { cwd: APP_ROOT, encoding: 'utf8' });
    expect(result.status).toBe(0);
    expect(result.stdout).toContain('check-endpoint-manifest: OK');
    expect(result.stdout).toContain(`generated operations on disk: ${GENERATED_OPERATION_COUNT}`);
    expect(result.stdout).toContain(`manifest entries: ${MANIFEST_ENTRY_COUNT}`);
  });

  it('the same real manifest also passes as --json with ok:true', () => {
    const result = spawnSync(process.execPath, [SCRIPT, '--json'], { cwd: APP_ROOT, encoding: 'utf8' });
    expect(result.status).toBe(0);
    const parsed = JSON.parse(result.stdout);
    expect(parsed.ok).toBe(true);
    expect(parsed.violations).toEqual([]);
    expect(parsed.duplicateIds).toEqual([]);
    expect(parsed.generatedOperationCount).toBe(GENERATED_OPERATION_COUNT);
    expect(parsed.totalEntries).toBe(MANIFEST_ENTRY_COUNT);
  });
});

describe('CLI surface', () => {
  it('--help exits 0 without touching any manifest', () => {
    const result = spawnSync(process.execPath, [SCRIPT, '--help'], { encoding: 'utf8' });
    expect(result.status).toBe(0);
    expect(result.stdout).toContain('usage: check-endpoint-manifest.mjs');
  });

  it('an unknown flag exits 2', () => {
    const result = spawnSync(process.execPath, [SCRIPT, '--bogus-flag'], { encoding: 'utf8' });
    expect(result.status).toBe(2);
  });

  it('a missing/unreadable manifest path exits 2 with a clear message', () => {
    const result = run(join(tmpdir(), 'definitely-does-not-exist-s4.json'));
    expect(result.status).toBe(2);
    expect(result.stderr).toContain('cannot read/parse');
  });

  it('an empty generated set (bad --generated-dir) exits 2 rather than validating against nothing', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'ok.json', { version: 1, endpoints: [] });
    const result = spawnSync(
      process.execPath,
      [SCRIPT, '--manifest', file, '--generated-dir', join(dir, 'no-such-dir'), '--parity-dir', REAL_PARITY_DIR],
      { encoding: 'utf8' },
    );
    expect(result.status).toBe(2);
    expect(result.stderr).toContain('found 0 generated operations');
  });

  it('tolerates a --parity-dir that does not exist (cross-reference just reports 0)', () => {
    const dir = makeTempDir();
    const file = fixture(dir, 'ok.json', { version: 1, endpoints: [] });
    const result = spawnSync(
      process.execPath,
      [SCRIPT, '--manifest', file, '--generated-dir', REAL_GENERATED_DIR, '--parity-dir', join(dir, 'no-such-parity-dir'), '--min-entries', '0'],
      { encoding: 'utf8' },
    );
    expect(result.status).toBe(0);
    expect(result.stdout).toContain('parity cross-reference 0/0');
  });
});
