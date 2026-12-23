/**
 * Journey: the project administrator (ADR-0059 R3.13b, issue 2618).
 *
 * The persona holds `project_administrator` alone ("Project administrator
 * (all projects)", `e2e/fixtures/adminPersonas.ts`). It reaches Home, does
 * its main task in a project it is NOT a member of, and is refused one item
 * outside its role:
 *
 *  1. Home shows its areas (People and access, Projects, Models and spend).
 *  2. On Admin › Projects it adds a person to a scratch project, which is
 *     provisioned for this test with the platform-admin, member and viewer
 *     personas as its members and never this one (`fixtures/scratchProject`).
 *     The member route accepts `projects.members.manage` centrally (R0.6).
 *  3. It changes a guarded setting of the same project, Send to cloud (the
 *     cloud executor switch, one of the five guarded settings of decision 2),
 *     and the change survives a reload.
 *  4. The refusal: a typed `/configuration` shows the access-denied page,
 *     and the persona's own session reading a Configuration section answers
 *     403 from the server.
 *
 * The scratch project is this test's alone, so both engines run it at once.
 * No limited sign-in: the persona's shared session is only read and written
 * through, never renewed.
 */
import { test, expect } from '@playwright/test';

import { clickNavItem } from '../../fixtures/adminNavViews';
import { API_BASE } from '../../fixtures/api';
import { expectForbidden, expectTypedUrlRefused } from '../../fixtures/personaRefusal';
import { createScratchProject, deleteScratchProject, type ScratchProject } from '../../fixtures/scratchProject';
import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';

test.use({ storageState: STORAGE_STATE.personas.project_administrator });

/** A seeded account with no administration role, and not a member of a scratch project. */
const NEW_MEMBER = 'e2e-chat@autotest.local';
const PERSONA_EMAIL = 'e2e-project-administrator@autotest.local';

interface MemberRow {
  readonly email: string;
}

let project: ScratchProject | undefined;

test.afterEach(async () => {
  await deleteScratchProject(project);
  project = undefined;
});

test('the project administrator adds a member and changes a guarded setting of a project it is not in', async ({
  page,
}) => {
  test.setTimeout(240_000);
  project = await createScratchProject('persona_project_admin');
  const projectId = project.id;
  const membersUrl = `${API_BASE}/admin/users/administration/${projectId}?limit=200&offset=0`;
  const memberEmails = async (): Promise<string[]> => {
    const listed = await page.request.get(membersUrl);
    expect(listed.status(), await listed.text()).toBe(200);
    const body = (await listed.json()) as { rows?: MemberRow[] } | MemberRow[];
    const rows = Array.isArray(body) ? body : (body.rows ?? []);
    return rows.map((row) => row.email.toLowerCase());
  };
  // The premise: the persona is not a member of the project it administers.
  expect(await memberEmails()).not.toContain(PERSONA_EMAIL);
  expect(await memberEmails()).not.toContain(NEW_MEMBER);

  /* ── Home ──────────────────────────────────────────────────────────── */
  await page.goto(`${BASE_URL}/admin/app/`, { waitUntil: 'domcontentloaded' });
  await expect(page.getByTestId('admin-home')).toBeVisible({ timeout: 30_000 });
  for (const view of ['people_projects', 'models_spend']) {
    await expect(page.getByTestId(`admin-home-view-${view}`)).toBeVisible();
  }
  await expect(page.getByTestId('admin-home-view-platform')).toHaveCount(0);

  /* ── the member ────────────────────────────────────────────────────── */
  await page.getByTestId('admin-home-view-link-people_projects').click();
  await clickNavItem(page, 'projects');
  await expect(page).toHaveURL(/\/admin\/app\/projects/);
  // The search is applied by the server, and while the filtered page loads the
  // grid is replaced by its empty state: a row seen before the answer is a row
  // about to be detached, and a click on it is swallowed. Settle on the answer.
  const searchTerm = project.name;
  const searched = page.waitForResponse(
    (r) =>
      r.url().includes('/admin/projects/') &&
      new URL(r.url()).searchParams.get('search') === searchTerm &&
      r.request().method() === 'GET' &&
      r.ok(),
    { timeout: 30_000 },
  );
  await page.getByTestId('admin-projects-search').fill(project.name);
  await searched;
  const row = page.getByRole('row').filter({ hasText: project.name });
  await expect(row).toHaveCount(1, { timeout: 30_000 });

  const manageMember = row.getByRole('button', { name: 'Manage project member' });
  // Disabled while the capability document is still unknown or view only.
  await expect(manageMember).toBeEnabled({ timeout: 30_000 });
  await manageMember.click();
  const memberDialog = page.getByRole('dialog', { name: 'Manage project member' });
  await expect(memberDialog).toBeVisible();
  await memberDialog.getByLabel('User email').fill(NEW_MEMBER);
  const add = memberDialog.getByRole('button', { name: 'Add user' });
  await expect(add).toBeEnabled({ timeout: 20_000 });
  const [added] = await Promise.all([
    page.waitForResponse(
      (r) => r.url().includes(`/admin/users/administration/${projectId}`) && r.request().method() === 'POST',
    ),
    add.click(),
  ]);
  expect(added.status(), await added.text()).toBeLessThan(300);
  await expect(memberDialog.getByText('User added to the project.')).toBeVisible();
  await memberDialog.getByRole('button', { name: 'Cancel' }).click();
  // From the server, not from the dialog's own state.
  expect(await memberEmails()).toContain(NEW_MEMBER);
  expect(await memberEmails(), 'adding someone else never adds the persona').not.toContain(PERSONA_EMAIL);

  /* ── the guarded setting ───────────────────────────────────────────── */
  const switchUrl = `${API_BASE}/admin/project_cloud_executor/administration/${projectId}`;
  const before = await page.request.get(switchUrl);
  expect(before.status(), await before.text()).toBe(200);
  expect(((await before.json()) as { explicit: boolean | null }).explicit, 'a new project follows the default').toBeNull();

  await row.getByRole('button', { name: 'Send to cloud (cloud executor)' }).click();
  const cloud = page.getByTestId('cloud-executor-switch');
  await expect(cloud).toBeVisible({ timeout: 20_000 });
  // The radios are controlled by the server's state: a choice shows checked
  // only once the PUT answers, so `check()` (which wants the state changed by
  // the click itself) races the save. Click, wait for the save, then for the
  // settled state.
  const off = cloud.getByRole('radio', { name: 'Off', exact: true });
  const [saved] = await Promise.all([
    page.waitForResponse((r) => r.url().includes(switchUrl.replace(API_BASE, '')) && r.request().method() === 'PUT'),
    off.click(),
  ]);
  expect(saved.status(), await saved.text()).toBe(200);
  await expect(off).toBeChecked({ timeout: 20_000 });

  await page.reload({ waitUntil: 'domcontentloaded' });
  const after = await page.request.get(switchUrl);
  expect(after.status(), await after.text()).toBe(200);
  expect(await after.json()).toMatchObject({ explicit: false, source: 'explicit', enabled: false });

  /* ── the refusal ───────────────────────────────────────────────────── */
  await expectTypedUrlRefused(page, '/configuration', 'configuration', 'Platform administrator');
  await expectForbidden(page.request, 'GET', `${API_BASE}/admin/plugin_config_values/administration/credential_review`);
});
