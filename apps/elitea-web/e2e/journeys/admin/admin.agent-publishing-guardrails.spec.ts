/**
 * Admin › Features › Agent Publishing — the exception whitelist, and the
 * default OFF state / persistence across a reload.
 *
 * Ported by use case from the w1-admin-portal package's
 * `admin-portal/agent-publishing-guardrails` cases (ELITEA-0015, ELITEA-0016,
 * ELITEA-0017, ELITEA-0019). What this file does NOT re-prove:
 *
 *  - ELITEA-0018 ("Reload required" indicator + toast wording) is NA, not
 *    ported, and re-asserted here as the thing this platform does instead
 *    (F5's own brief: "assert live enforcement instead and say so"). This
 *    platform enforces the guardrail LIVE off the same write — there is no
 *    elitea_core plugin to reload and no "reload required" concept at all.
 *    `admin.features.spec.ts`'s J36c already PUTs the flag and reads a 403 on
 *    the very next request, no reload step anywhere in between; this file's
 *    own "ELITEA-0015 + ELITEA-0020" test below does the identical thing
 *    (write, then immediately probe `POST /publish` with no intervening
 *    reload/restart of anything) for the exception-list shape specifically.
 *    The save toast this app actually shows is the generic
 *    `admin-configuration-saved` ("Configuration saved."), already asserted by
 *    J36c/J36g rather than re-asserted here.
 *  - ELITEA-0016 (a project-NAME picker with Team/Private/Public filtering,
 *    replacing a raw integer-id list) is NOW REAL (F5) —
 *    `ConfigurationListEditor.tsx`'s plain integer-id rows are replaced by
 *    `ProjectListEditor.tsx` for exactly this field (and its skill-publishing
 *    twin), a name-searchable multi-select `Autocomplete` with a "Show"
 *    type filter (All/Team/Private/Public — Public computed client-side
 *    against `VITE_PUBLIC_PROJECT_ID`, since the admin projects listing
 *    itself only distinguishes team/personal). Still stores plain project
 *    ids on the wire — ported below.
 *  - ELITEA-0020 (publish blocked, empty whitelist) is exactly
 *    `admin.features.spec.ts`'s J36c — recorded DUP, not repeated.
 *  - ELITEA-1694 through ELITEA-1698 (the PGVector Configuration dropdown on
 *    the agent/toolkit form) are a different area entirely, and the field
 *    they cover (`pgvector_configuration`) has since been removed from the
 *    product: toolkit indexes are kept in the platform vector store and need
 *    no configuration. Recorded DROPPED.
 *
 * ─────────────────────────────────────────────────────────────────────────────
 * WHY THE EXCEPTION CASE IS ASSERTED AT THE GUARDRAIL, NOT THROUGH A REAL
 * AGENT VERSION
 * ─────────────────────────────────────────────────────────────────────────────
 * `Handler.Publish` (`internal/api/v2/eliteacore/handler.go`) checks the
 * guardrail FIRST, "before the body is decoded and before the version is
 * looked up" (the handler's own comment) — a blocked deployment must answer
 * 403 for every caller whose PROJECT PERMISSION check already passed. That
 * ordering is what makes the exception case answerable without a real
 * agent or a real draft version: the guardrail's own `allows(projectID)`
 * (`platform_flags.go`) is a pure membership test against
 * `publish_whitelist_project_ids`, decided before the version is looked up
 * at all. It is NOT the first thing the ROUTE checks, though — measured
 * below: `router.go`'s `requirePublish` project-permission middleware runs
 * ahead of the handler, so a project id this caller has no membership in at
 * all is refused by THAT check first ("insufficient permissions"), and
 * never reaches the guardrail. A SECOND real project the admin persona DOES
 * hold publish permission on (90500, seeded for the publish journeys) is
 * what lets the guardrail's own refusal be observed, and a project id that
 * IS on the whitelist gets past the guardrail to whatever the next check
 * says — which is the observable difference ELITEA-0015 is about ("Publish
 * stays enabled in exception projects, disabled elsewhere"), read the way
 * this suite prefers: through the server's own decision, not through
 * a menu's enabled/disabled pixel.
 *
 * Every write below goes through `page.request` (an `APIRequestContext` bound
 * to the admin session cookie), never `page.evaluate` — the ELITEA-0019 test
 * writes before ever navigating anywhere, and a relative `fetch` inside
 * `page.evaluate` on `about:blank` has no origin to resolve against
 * (`admin.guardrails.spec.ts`'s file header states the same trap).
 */
import { expect, test as adminTest, type APIRequestContext, type Page } from '@playwright/test';

import { testGuid } from '../../../scripts/lib/test-guids.mjs';
import { API_BASE } from '../../fixtures/api';
import { DEFAULT_PROJECT_ID } from '../../fixtures/project';
import { withPlatformFlagLock } from '../../fixtures/platformFlags';
import { openMuiSelect } from '../../fixtures/muiSelect';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

adminTest.use({ storageState: STORAGE_STATE.admin });

/** The seeded project `e2e-publish-author` (number 90500 in the seed), and one that does not exist. */
const PUBLISH_AUTHOR_ID = testGuid(90500);
const UNKNOWN_PROJECT_ID = testGuid(990004);

const SECTION_URL = `${API_BASE}/admin/plugin_config_values/administration/agent_publishing`;

async function putAgentPublishing(
  request: APIRequestContext,
  values: Record<string, unknown>,
): Promise<{ status: number; body: string }> {
  const response = await request.put(SECTION_URL, { data: { values } });
  return { status: response.status(), body: await response.text() };
}

async function getAgentPublishing(request: APIRequestContext): Promise<Record<string, unknown>> {
  const response = await request.get(SECTION_URL);
  expect(response.status(), 'reading the section back must succeed').toBe(200);
  // The raw body is `{values: {...}}` (`adminConfigurationApi.ts`'s
  // `useAdminConfigValues` peels the SAME envelope through `unwrapBody`) —
  // not the values themselves.
  const body = (await response.json()) as { values?: Record<string, unknown> };
  return body.values ?? {};
}

/** Keeps trying until the server both accepts the restore write and the write actually lands — the same discipline `admin.features.spec.ts`'s `restoreSection` documents in full. */
async function restoreAgentPublishing(request: APIRequestContext): Promise<void> {
  const deadline = Date.now() + 6_000;
  let last = { status: 0, body: 'no attempt was made' };
  for (;;) {
    last = await putAgentPublishing(request, { is_publish_blocked: false, publish_whitelist_project_ids: [] });
    if (last.status === 200) return;
    if (Date.now() > deadline) break;
    await new Promise((resolve) => setTimeout(resolve, 500));
  }
  expect(
    last.status,
    `agent_publishing was NOT restored, so the guardrail is left ON for every other journey. Last response: ${last.status} ${last.body}`,
  ).toBe(200);
}

/** `POST /elitea_core/publish/prompt_lib/{projectID}/{versionID}` — a version id that names nothing, deliberately (see file header: the guardrail decides before the lookup). */
async function attemptPublish(
  request: APIRequestContext,
  projectId: string,
): Promise<{ status: number; body: string }> {
  const response = await request.post(`${API_BASE}/elitea_core/publish/prompt_lib/${projectId}/${testGuid(990099)}`, {
    data: { version_name: 'e2e-agent-publishing-guardrail-probe' },
  });
  return { status: response.status(), body: await response.text() };
}

async function openFeatures(page: Page): Promise<void> {
  // Agent Publishing is a setting of the Agent rules page (#4788).
  const response = await page.goto(BASE_URL + '/admin/app/agent-policies?tab=content', { waitUntil: 'domcontentloaded' });
  expect(response?.status(), 'the admin SPA must serve the Agent rules route, not 404').toBeLessThan(400);
  await expect(page.getByTestId('admin-section-agent_publishing').getByRole('switch', { name: 'Block publishing' })).toBeVisible({ timeout: 15_000 });
}

adminTest.afterEach(async ({ request }) => {
  // A net for a test that failed inside its own window and never reached its
  // `finally` — see `admin.guardrails.spec.ts`'s identical net for the full
  // reasoning. Unconditional, because every test in this file is inside
  // `withPlatformFlagLock` for the whole of its write.
  await restoreAgentPublishing(request).catch(() => undefined);
});

/*
 * ELITEA-0019: the section renders with its guardrail OFF by default, and no
 * exception editor showing while it is off.
 */
adminTest(
  'the Block Agent Publishing section starts OFF, with no exception list shown',
  async ({ page, request }) => {
    // The lock's own arithmetic (see `admin.features.spec.ts`): up to
    // STALE_MS (90 s) to take the writer, up to STALE_MS again for the
    // readers to drain, and about 30 s of assertions after that.
    adminTest.setTimeout(210_000);
    await withPlatformFlagLock(async () => {
      await restoreAgentPublishing(request);
      await openFeatures(page);

      const toggle = page.getByTestId('admin-section-agent_publishing').getByRole('switch', { name: 'Block publishing' });
      await expect(toggle).toBeVisible();
      await expect(toggle, 'the default-restored state is OFF').not.toBeChecked();
      await expect(page.getByTestId('admin-config-list-publish_whitelist_project_ids')).toHaveCount(0);
    });
  },
);

/*
 * ELITEA-0016: the exception list is a project-NAME picker (still storing
 * plain ids on the wire), not a raw integer-id list — see this file's own
 * header for the widget swap this proves.
 */
adminTest(
  'ELITEA-0016: the exception list is searched and picked by project NAME, and still saves the plain id',
  async ({ page, request }) => {
    // See the timeout note on the file's first test above — same lock
    // arithmetic. Measured hard failure without it: "Test timeout of 30000ms
    // exceeded" from inside this lock, run 35147649157 (webkit-1of2).
    adminTest.setTimeout(210_000);
    await withPlatformFlagLock(async () => {
      try {
        await restoreAgentPublishing(request);
        await openFeatures(page);
        await page.getByTestId('admin-section-agent_publishing').getByRole('switch', { name: 'Block publishing' }).click();

        const editor = page.getByTestId('admin-config-list-publish_whitelist_project_ids');
        await expect(editor).toBeVisible();

        // No raw-integer text row anywhere — the reference's own defect this
        // control replaces (a bare id list an operator has to look up
        // elsewhere, with no name and no way to filter by project type).
        await expect(editor.getByRole('textbox', { name: /Allowed projects/ })).toHaveCount(0);

        // 90500 ('e2e-publish-author') is a real, seeded, admin-visible team
        // project this file's own ELITEA-0015 test already relies on — the
        // one non-default project this admin persona holds publish
        // permission on.
        const combobox = editor.getByRole('combobox', { name: /Allowed projects/ });
        await combobox.fill('e2e-publish-author');
        await page.getByRole('option', { name: 'e2e-publish-author' }).click();
        // `disableCloseOnSelect` (module doc) keeps the popper OPEN after a
        // multi-select pick — by design, so the operator can keep adding
        // projects without reopening it — and the input clears back to the
        // full, unfiltered option list underneath. On webkit specifically,
        // that still-open popper sits over the Save button's screen
        // position closely enough that Playwright's actionability check
        // never resolves it as clickable, and the click retries for the
        // rest of the test's budget (reproduced locally: the popper visibly
        // covers the panel below it in the failure screenshot). Chromium
        // dismisses cleanly enough not to hit this; Escape is the same
        // close path a real keyboard user has, and it is unambiguous here
        // regardless of engine.
        await page.keyboard.press('Escape');
        await expect(page.getByRole('listbox')).toHaveCount(0);

        await page.getByTestId('admin-section-agent_publishing').getByRole('button', { name: /^Save/ }).click();
        await expect(page.getByTestId('admin-configuration-saved')).toBeVisible({ timeout: 10_000 });

        // The NAME was picked; the wire still carries the plain project id —
        // a GUID string, per the schema — not a name.
        const stored = await getAgentPublishing(request);
        expect(stored['publish_whitelist_project_ids']).toEqual([PUBLISH_AUTHOR_ID]);

        // The Team/Private/Public filter narrows the picker's OWN options,
        // and does not disturb what is already selected.
        await page.reload({ waitUntil: 'domcontentloaded' });
        await openFeatures(page);
        await expect(editor.locator('.MuiChip-root')).toHaveCount(1);
        await openMuiSelect(editor.getByRole('combobox', { name: 'Show' }));
        await page.getByRole('option', { name: 'Public' }).click();
        // mui-select-click-ok: the project picker is an Autocomplete; it opens by click and has no opening-mouseup path
        await combobox.click();
        await expect(page.getByRole('option', { name: 'e2e-publish-author' })).toHaveCount(0);
      } finally {
        await restoreAgentPublishing(request);
      }
    });
  },
);

/*
 * ELITEA-0015 + ELITEA-0020 (0020 is the same 403, DUP of J36c) — an
 * exception project publishes past the guardrail; a non-exception project is
 * refused, with the guardrail's own sentence.
 */
adminTest(
  'ELITEA-0015: blocking publishing with a project exception lets that project through and refuses every other one',
  async ({ request }) => {
    // See the timeout note on the file's first test above — same lock arithmetic.
    adminTest.setTimeout(210_000);
    await withPlatformFlagLock(async () => {
      try {
        const saved = await putAgentPublishing(request, {
          is_publish_blocked: true,
          publish_whitelist_project_ids: [DEFAULT_PROJECT_ID],
        });
        expect(saved.status, saved.body).toBe(200);

        // The write landed under the RIGHT keys — reading the section back is
        // the server's own confirmation, not an assumption about the PUT.
        const stored = await getAgentPublishing(request);
        expect(stored['is_publish_blocked']).toBe(true);
        expect(stored['publish_whitelist_project_ids']).toEqual([DEFAULT_PROJECT_ID]);

        // Project 1 is the exception: the guardrail must let it through — a
        // 403 with the guardrail's own body would be the regression this
        // proves against.
        const exceptionAttempt = await attemptPublish(request, DEFAULT_PROJECT_ID);
        expect(
          exceptionAttempt.status,
          `project 1 is whitelisted; a 403 here means the exception was not honoured: ${exceptionAttempt.body}`,
        ).not.toBe(403);

        // A project NOT on the list is refused, with the guardrail's own
        // sentence. Project 90500 rather than an arbitrary/nonexistent id:
        // the publish ROUTE is also gated by a project-scoped PERMISSION
        // middleware (`router.go`'s `requirePublish`), ahead of the
        // guardrail itself, so a project the caller has no membership in at
        // all (e.g. `999999`) is refused by THAT check first
        // ("insufficient permissions") and never reaches the guardrail —
        // measured, not assumed. 90500 is the one project (besides the
        // default) this admin persona holds
        // `models.applications.publish.post` on
        // (`scripts/e2e-stack.sh`'s "publish journeys' project-private
        // model" seed), so the guardrail is the FIRST and only reason this
        // call can be refused.
        const blockedAttempt = await attemptPublish(request, PUBLISH_AUTHOR_ID);
        expect(blockedAttempt.status).toBe(403);
        expect(blockedAttempt.body).toContain('publishing is blocked');
      } finally {
        await restoreAgentPublishing(request);
      }

      // And the exception is gone once the guardrail is cleared — project
      // 90500 must no longer be refused BY THE GUARDRAIL specifically (some
      // other check may still refuse it, but not with this sentence).
      const afterRestore = await attemptPublish(request, PUBLISH_AUTHOR_ID);
      expect(afterRestore.body).not.toContain('publishing is blocked');
    });
  },
);

/*
 * ELITEA-0017: the toggle and the exception list persist across a page
 * refresh — nothing about this section's storage is scoped to one browser
 * tab.
 */
adminTest(
  'ELITEA-0017: the guardrail toggle and exception list persist across a reload',
  async ({ page, request }) => {
    // See the timeout note on the file's first test above — same lock arithmetic.
    adminTest.setTimeout(210_000);
    await withPlatformFlagLock(async () => {
      try {
        const saved = await putAgentPublishing(request, {
          is_publish_blocked: true,
          publish_whitelist_project_ids: [DEFAULT_PROJECT_ID, UNKNOWN_PROJECT_ID],
        });
        expect(saved.status, saved.body).toBe(200);

        await openFeatures(page);
        await expect(page.getByTestId('admin-section-agent_publishing').getByRole('switch', { name: 'Block publishing' })).toBeChecked();
        // F5/ELITEA-0016: the row editor is gone — `ProjectListEditor`'s
        // Autocomplete renders one chip per stored id (its real name when the
        // admin projects listing resolves it, else `Project {id}` — either
        // way, one chip per stored id, which is what persistence is about
        // here). The API-level assertion below (`getAgentPublishing`) is what
        // actually pins the ids; this just proves the UI reflects them.
        const editor = page.getByTestId('admin-config-list-publish_whitelist_project_ids');
        await expect(editor.locator('.MuiChip-root')).toHaveCount(2);
        expect((await getAgentPublishing(request))['publish_whitelist_project_ids']).toEqual([DEFAULT_PROJECT_ID, UNKNOWN_PROJECT_ID]);

        // The refresh a browser session or logout/login round trip both
        // amount to: a fresh load of the same server-stored section.
        await page.reload({ waitUntil: 'domcontentloaded' });
        await openFeatures(page);
        await expect(page.getByTestId('admin-section-agent_publishing').getByRole('switch', { name: 'Block publishing' })).toBeChecked();
        await expect(editor.locator('.MuiChip-root')).toHaveCount(2);
      } finally {
        await restoreAgentPublishing(request);
      }
    });
  },
);
