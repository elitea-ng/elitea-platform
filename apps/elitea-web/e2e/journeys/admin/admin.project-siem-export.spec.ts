/**
 * Journey: a project administrator sends the project's events to its own
 * SIEM (ADR-0058 section 6 "Project sinks", E4.13b issue 2664).
 *
 * The platform setting `security_signals.project_sinks_enabled` is turned
 * on for the journey (the security_signals Configuration section) and back
 * off by the last journey out, inside the platform-flag lock
 * (`fixtures/platformFlags.ts`): it is one row for the whole deployment, and
 * while it is on every project's Settings › General shows the section.
 *
 * In a scratch project it administers, the administrator opens Settings ›
 * General › SIEM export, reads the receiver notice, creates a webhook sink
 * to a local receiver (`oidc.localhost`, the one host of the stack's target
 * allowlist, deploy/e2e-audit-export), sees its identity mode start at
 * pseudonymous, and sends a test event. The receiver's address is private,
 * and a project sink never reaches a private address, so the egress guard
 * refuses the send and the row shows that outcome.
 */
import { expect, test, type APIRequestContext } from '@playwright/test';

import { API_BASE, AUTOTEST_PREFIX } from '../../fixtures/api';
import { withPlatformFlagLock } from '../../fixtures/platformFlags';
import { ensureProjectSelected } from '../../fixtures/project';
import { createScratchProject, deleteScratchProject, type ScratchProject } from '../../fixtures/scratchProject';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.admin });

const SECTION = `${API_BASE}/admin/plugin_config_values/administration/security_signals`;
const RECEIVER = 'http://oidc.localhost:8099/in';
/** Plain http needs the sink's own egress allowlist to name its host. */
const RECEIVER_HOST = 'oidc.localhost';
const FLAG_GROUP = 'project-sinks';

async function setProjectSinks(request: APIRequestContext, enabled: boolean): Promise<void> {
  const read = await request.get(SECTION);
  expect(read.ok(), `the security_signals section must be readable: ${(await read.text()).slice(0, 300)}`).toBe(true);
  const values = ((await read.json()) as { values: Record<string, unknown> }).values;
  if (values['project_sinks_enabled'] === enabled) return;
  // A section save is a per-key upsert: only this key is written.
  const saved = await request.put(SECTION, { data: { values: { project_sinks_enabled: enabled } } });
  expect(saved.status(), `the security_signals section must be saved: ${(await saved.text()).slice(0, 300)}`).toBe(200);
}

let project: ScratchProject | undefined;

test.afterEach(async () => {
  await deleteScratchProject(project);
  project = undefined;
});

test('a project administrator creates a sink and sends a test event to the receiver', async ({ page }) => {
  // The flag lock's arithmetic (up to 90 s to take the writer, 90 s to drain
  // the readers) plus the journey.
  test.setTimeout(270_000);
  project = await createScratchProject('siem_export');
  const projectId = project.id;
  const projectName = project.name;
  const name = `${AUTOTEST_PREFIX}team_${String(Date.now()).slice(-8)}`;

  await withPlatformFlagLock(
    async () => {
      await setProjectSinks(page.request, true);
      await page.goto(`${BASE_URL}/app/`, { waitUntil: 'domcontentloaded' });
      await ensureProjectSelected(page, projectName);
      await page.goto(`${BASE_URL}/app/settings/project-general`, { waitUntil: 'domcontentloaded' });

      const section = page.getByTestId('project-siem-export');
      await expect(section).toBeVisible({ timeout: 30_000 });
      await expect(section.getByTestId('project-siem-notice')).toContainText(
        'Pseudonymous data is still personal data',
      );

      await section.getByTestId('project-siem-add').click();
      const dialog = page.getByTestId('sink-dialog');
      const mode = dialog.getByTestId('sink-identity-mode');
      await expect(mode).toHaveAttribute('data-mode', 'pseudonymous', { timeout: 20_000 });
      await dialog.getByTestId('sink-name').fill(name);
      await dialog.getByTestId('sink-target').fill(RECEIVER);
      await dialog.getByTestId('sink-egress-allowlist').fill(RECEIVER_HOST);
      await dialog
        .getByTestId('sink-secret-hmac_keys-input')
        .fill(`e2e-project-${String(Date.now())}-secret-of-32-bytes`);
      await dialog.getByRole('button', { name: 'Save' }).click();

      const row = section.getByTestId(`project-siem-sink-${name}`);
      await expect(row).toBeVisible({ timeout: 20_000 });
      await expect(row.getByTestId('project-siem-format')).toContainText('Pseudonymous');
      await row.getByTestId('project-siem-test').click();
      const result = row.getByTestId('project-siem-test-result');
      await expect(result).toHaveAttribute('data-outcome', 'failed', { timeout: 20_000 });
      await expect(result).toContainText('the egress guard refused the destination');

      const sinks = `${API_BASE}/projects/${projectId}/audit_export/sinks`;
      const listed = (await (await page.request.get(sinks)).json()) as { sinks: { id: string; name: string }[] };
      const created = listed.sinks.find((sink) => sink.name === name);
      if (created !== undefined) await page.request.delete(`${sinks}/${created.id}`);
    },
    {
      group: FLAG_GROUP,
      onLastExit: async () => {
        await setProjectSinks(page.request, false).catch(() => {});
      },
    },
  );
});
