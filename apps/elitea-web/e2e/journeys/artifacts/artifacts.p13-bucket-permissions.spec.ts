/**
 * P13 rejudge — `artifacts/bucket-permissions` folder (ELITEA-2479, 2481,
 * 2482, 2483), extended by the wave-1 tail package T1c with the folder's
 * four remaining cases (ELITEA-2484/2485/2486/2487 — Read & write
 * enforcement, API-level enforcement for No-access and Read-only, and the
 * no-exception-row default). See `e2e/journeys/artifacts/artifacts.bucket-access.spec.ts`
 * (J20h/i/j) for the core mechanics this file builds on: the exceptions
 * dialog, an authored exception reaching the server, and a stored exception
 * changing what the server allows. This file covers ground J20h/i/j do not:
 * editing/removing an EXISTING exception through the dialog's own controls,
 * and what a restricted member SEES in the UI (sidebar visibility, preview/
 * download/upload).
 *
 * `BucketAccessDialog.tsx`'s real shape differs from the onetest source's
 * guessed UI in two ways worth recording up front (each test below notes its
 * own):
 *   - There is no separate "Add exception" sub-modal with its own header/
 *     description text — one dialog holds an inline Users autocomplete, a
 *     permission Select, and an "Add exception" button (ELITEA-2478 is
 *     COVERED-EXISTING against `bucket-access.spec.ts`'s J20i on this basis).
 *   - There is no bulk-select/bulk-edit machinery at all (ELITEA-2480 is NA —
 *     no checkbox, no "Select All", no bulk Edit icon anywhere in the
 *     component).
 *   - Editing an existing row is a single inline `Select` per row (not a
 *     pencil icon opening its own modal), AND the row also carries a real
 *     Delete icon — so ELITEA-2481's "there is no separate Delete button"
 *     claim is false on this build; the REMOVE-VIA-Read/write behaviour it
 *     also describes is real, and that is what this file asserts.
 *
 * ## Every test owns its own bucket AND writes exceptions cooperatively —
 * neither is optional under `fullyParallel`
 *
 * `PUT /artifacts/bucket_permissions/{projectId}` is NOT a per-bucket
 * upsert: the repo (`artifact_bucket_permissions.go`) `DELETE`s every OTHER
 * bucket this user has an exception for that is NOT named in the request,
 * then upserts each bucket the request DOES name — i.e. it REPLACES the
 * caller's entire exception set for that user. Only two personas can log in
 * at all (`e2e-member`/`e2e-admin`), so every test in this file necessarily
 * sets an exception for the SAME user row — a naive "read nothing, write
 * just my bucket" call would silently DELETE whatever exception a
 * concurrently-running sibling test just wrote for ITS OWN bucket, on the
 * SAME user. `setExceptionMerged`/`clearExceptionMerged` below always
 * read-merge-write the FULL current map (never blind-overwrite) and confirm
 * their own bucket landed before returning, retrying the whole cycle if a
 * concurrent writer's own read-merge-write raced ahead of this one.
 *
 * That is not enough on its own: a sibling that READ before this test's write
 * can still PUT after it was confirmed and delete it, and an enforcement
 * check then passes for the wrong reason. So each test also holds the
 * `member-bucket-exceptions` named lock (`fixtures/mutex.ts`) for its whole
 * life, shared with `artifacts.bucket-access.spec.ts`, the other writer of
 * this user's map.
 */
import { randomInt } from 'node:crypto';

import { expect, test, type APIRequestContext, type Page } from '@playwright/test';

import { BASE_URL, STORAGE_STATE } from '../../../playwright.config';
import { acquireNamedLock } from '../../fixtures/mutex';
import { testGuid } from '../../../scripts/lib/test-guids.mjs';

/** The cross-worker lock over e2e-member's bucket-exception map (`fixtures/mutex.ts`). */
const MEMBER_EXCEPTIONS_LOCK = 'member-bucket-exceptions';


const FILE_BODY = 'p13 bucket permission fixture';
const MEMBER_EMAIL = 'e2e-member@autotest.local';
const ARTIFACTS_URL = `${BASE_URL}/app/artifacts`;

/** Run-unique AND test-unique: two tests (or two `--repeat-each` copies of the same test) must never share a bucket. */
function uniqueBucket(tag: string): string {
  return `autotest-p13-bp-${tag}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
}

/**
 * A synthetic exception TARGET — not a real login. `PUT bucket_permissions` does not validate that
 * `user_id` names a real project member (measured directly: it accepts and stores any GUID), and
 * `BucketAccessDialog.tsx` renders a nameless row as `#<userId>` — everything ELITEA-2479/2481 need
 * (an EXISTING exception row whose Select they edit) works identically. Using one of these per test,
 * instead of the one real `e2e-member` id, means these two tests' own UI-driven writes (the dialog's
 * `onSetAccess` mutation, which read-merge-writes the FULL map from the CLIENT's own cached read, not
 * from a fresh server read) never collide with each other OR with ELITEA-2482/2483's real `e2e-member`
 * row — those two never trigger that mutation at all (no permission-editing UI action), so their own
 * setup/cleanup writes go through `setExceptionMerged`'s safe read-merge-write-confirm cycle alone.
 */
function syntheticUserId(): string {
  return testGuid(randomInt(900_000_000, 999_999_999));
}

async function openArtifacts(page: Page): Promise<void> {
  const response = await page.goto(ARTIFACTS_URL);
  expect(response?.status(), 'the artifacts page must be served at /app/artifacts').toBeLessThan(400);
}

async function reenterArtifacts(page: Page, url: string = ARTIFACTS_URL): Promise<void> {
  await page.waitForLoadState('networkidle');
  const response = await page.goto(url);
  expect(response?.status()).toBeLessThan(400);
  await page.waitForURL('**/artifacts**', { timeout: 15_000 });
}

async function selectedProjectId(page: Page): Promise<string> {
  const id = await page.evaluate(() => localStorage.getItem('el.project.id'));
  expect(id, 'app-shell must have persisted a selected project').not.toBeNull();
  return id as string;
}

async function seedBucket(request: APIRequestContext, projectId: string, bucket: string, fileName: string): Promise<void> {
  const created = await request.post(`/api/v2/artifacts/buckets/${projectId}`, { data: { name: bucket } });
  expect([200, 201, 409]).toContain(created.status());
  const uploaded = await request.post(`/api/v2/artifacts/objects/${projectId}/${bucket}?overwrite=true`, {
    multipart: { file: { name: fileName, mimeType: 'text/plain', buffer: Buffer.from(FILE_BODY) } },
  });
  expect(uploaded.status(), await uploaded.text()).toBe(201);
}

async function memberUserId(request: APIRequestContext, projectId: string): Promise<string> {
  const response = await request.get(`/api/v2/console/users/default/${projectId}?limit=100&offset=0`);
  expect(response.status(), await response.text()).toBe(200);
  const body = (await response.json()) as { rows: Array<{ id: string; email: string }> };
  const member = body.rows.find((row) => row.email === MEMBER_EMAIL);
  expect(member, `${MEMBER_EMAIL} must be a member of project ${projectId}`).toBeDefined();
  return (member as { id: string }).id;
}

/** This user's full current exception map — the read half of every read-merge-write below. */
async function readOwnMap(
  request: APIRequestContext,
  projectId: string,
  userId: string,
): Promise<Record<string, readonly string[]>> {
  const response = await request.get(`/api/v2/artifacts/bucket_permissions/${projectId}`);
  expect(response.status(), await response.text()).toBe(200);
  const body = (await response.json()) as {
    rows: Array<{ user_id: string; bucket_permissions: Record<string, readonly string[]> }>;
  };
  const found = body.rows.find((row) => row.user_id === userId)?.bucket_permissions;
  return found === undefined ? {} : { ...found };
}

/**
 * Sets (or removes, when `access` is `undefined`) exactly ONE bucket's exception for this user,
 * read-merge-writing the user's FULL map so a concurrent sibling test's own exception (a different
 * bucket, same user row) is never blown away — and retries the whole read→merge→write→confirm cycle
 * if a concurrent writer raced ahead between this call's read and write. See file header.
 */
async function setExceptionMerged(
  request: APIRequestContext,
  projectId: string,
  userId: string,
  bucket: string,
  access: readonly string[] | undefined,
): Promise<void> {
  for (let attempt = 0; attempt < 8; attempt += 1) {
    const current = await readOwnMap(request, projectId, userId);
    const merged = { ...current };
    if (access === undefined) delete merged[bucket];
    else merged[bucket] = access;

    const put = await request.put(`/api/v2/artifacts/bucket_permissions/${projectId}`, {
      data: { user_id: userId, bucket_permissions: merged },
    });
    expect(put.status(), await put.text()).toBe(200);

    const after = await readOwnMap(request, projectId, userId);
    const landed = access === undefined
      ? !Object.prototype.hasOwnProperty.call(after, bucket)
      : Array.isArray(after[bucket]) && [...(after[bucket] ?? [])].sort().join(',') === [...access].sort().join(',');
    if (landed) return;
    await new Promise((resolve) => setTimeout(resolve, 100 + attempt * 100));
  }
  throw new Error(`setExceptionMerged: exception for bucket "${bucket}" never confirmed after retries`);
}

test.describe('bucket permission exceptions: edit/remove/enforcement (ELITEA-2479/2481/2482/2483/2484/2485/2486/2487)', () => {
  // Every test here writes e2e-member's exception map, and a PUT REPLACES that
  // whole map: a sibling's read-merge-write that read before this test's write
  // deletes this test's entry after it was confirmed, and the enforcement
  // check then passes for the wrong reason (200 instead of 403, CI run
  // 40688617060). artifacts.p13-bucket-permissions.spec.ts and
  // artifacts.bucket-access.spec.ts take the same lock for each test's life.
  let releaseExceptions: (() => Promise<void>) | undefined;
  test.beforeEach(async () => {
    // Queueing behind siblings counts against the test's budget; stay above
    // the mutex's own 240 s outer bound, as the other lock holders do.
    test.setTimeout(280_000);
    releaseExceptions = await acquireNamedLock(MEMBER_EXCEPTIONS_LOCK);
  });
  test.afterEach(async () => {
    await releaseExceptions?.();
    releaseExceptions = undefined;
  });

  /* onetest: ELITEA-2479 — editing an existing exception changes its stored permission. The real
   * control is an inline per-row Select (no pencil icon, no separate Edit modal): changing it fires
   * the same write J20i already proved lands, this test just proves it also lands for an EXISTING row. */
  test('ELITEA-2479: changing an existing exception\'s Select updates its stored permission', async ({
    page,
    request,
  }) => {
    const bucket = uniqueBucket('2479');
    const fileName = `${bucket}.txt`;
    const userId = syntheticUserId();
    await openArtifacts(page);
    const projectId = await selectedProjectId(page);
    await seedBucket(request, projectId, bucket, fileName);
    await setExceptionMerged(request, projectId, userId, bucket, ['read']);

    try {
      await reenterArtifacts(page);
      await page.getByLabel(`Manage access to ${bucket}`).click();
      await expect(page.getByTestId('bucket-access-dialog')).toBeVisible();

      const permissionSelect = page.getByLabel(/^Permissions for /);
      await expect(permissionSelect).toHaveText('Read-only');

      await permissionSelect.click();
      await Promise.all([
        page.waitForResponse(
          (response) =>
            response.url().includes('/api/v2/artifacts/bucket_permissions/') &&
            response.request().method() === 'PUT',
          { timeout: 15_000 },
        ),
        page.getByRole('option', { name: 'No access' }).click(),
      ]);

      await expect(permissionSelect).toHaveText('No access');

      await expect
        .poll(async () => (await readOwnMap(request, projectId, userId))[bucket], { timeout: 10_000 })
        .toEqual([]);
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2481 — selecting "Read/write (default)" on an existing exception removes it from
   * the Exceptions table (restores default access) rather than storing `["read","write"]`. The case's
   * "no separate Delete button" claim does not hold on this build (a real per-row Delete icon exists
   * too) — this test asserts only the remove-via-default-access behaviour, which is real. */
  test('ELITEA-2481: setting an existing exception to Read/write removes it from Exceptions', async ({
    page,
    request,
  }) => {
    const bucket = uniqueBucket('2481');
    const fileName = `${bucket}.txt`;
    const userId = syntheticUserId();
    await openArtifacts(page);
    const projectId = await selectedProjectId(page);
    await seedBucket(request, projectId, bucket, fileName);
    await setExceptionMerged(request, projectId, userId, bucket, ['read']);

    try {
      await reenterArtifacts(page);
      await page.getByLabel(`Manage access to ${bucket}`).click();
      await expect(page.getByTestId('bucket-access-dialog')).toBeVisible();

      // Auto-retrying, not a one-shot read: the dialog's own list query can still be in flight the
      // instant it becomes visible, and a one-shot `textContent()` here caught that transient "– 0".
      await expect(page.getByText(/^Exceptions – \d+$/)).toHaveText('Exceptions – 1', { timeout: 10_000 });

      const permissionSelect = page.getByLabel(/^Permissions for /);
      await permissionSelect.click();
      await Promise.all([
        page.waitForResponse(
          (response) =>
            response.url().includes('/api/v2/artifacts/bucket_permissions/') &&
            response.request().method() === 'PUT',
          { timeout: 15_000 },
        ),
        page.getByRole('option', { name: 'Read/write (default)' }).click(),
      ]);

      await expect(page.getByLabel(/^Permissions for /)).toHaveCount(0);
      await expect(page.getByText('Exceptions – 0')).toBeVisible();

      await expect
        .poll(
          async () => Object.prototype.hasOwnProperty.call(await readOwnMap(request, projectId, userId), bucket),
          { timeout: 10_000 },
        )
        .toBe(false);
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2482 — a "No access" exception hides the bucket from the restricted member's
   * sidebar, and a direct URL to it is refused server-side too (the UI has no per-bucket path segment
   * — `?bucket=` is a query param — so "direct URL" here is that query param). */
  test('ELITEA-2482: a "No access" exception hides the bucket and refuses direct access', async ({
    browser,
    request,
  }) => {
    const bucket = uniqueBucket('2482');
    const fileName = `${bucket}.txt`;
    // A sibling bucket with no exception: the member sees it, so its row in
    // the sidebar is the positive proof the sidebar rendered before the
    // blocked bucket's absence is asserted.
    const visibleBucket = uniqueBucket('2482v');
    const adminCtx = await browser.newContext({ storageState: STORAGE_STATE.admin });
    const adminPage = await adminCtx.newPage();
    await openArtifacts(adminPage);
    const projectId = await selectedProjectId(adminPage);
    await seedBucket(request, projectId, bucket, fileName);
    await seedBucket(request, projectId, visibleBucket, `${visibleBucket}.txt`);
    const userId = await memberUserId(request, projectId);
    await adminCtx.close();

    await setExceptionMerged(request, projectId, userId, bucket, []);

    try {
      const memberCtx = await browser.newContext({ storageState: STORAGE_STATE.member });
      const memberPage = await memberCtx.newPage();
      // ONE navigation, straight to the direct URL, settled on the bucket
      // listing's own answer. This test used to open `/app/artifacts`, assert
      // the bucket ABSENT from the sidebar (which an absence assertion grants
      // at once, before the app has booted) and then navigate again: the
      // twin of the ELITEA-2483/2484 race below. WebKit cancelled the first
      // document's boot traffic, the second document lost `config.js`
      // ("System env missing") and the context's next request went out with
      // NO session cookie, so the blocked read answered 401 instead of 403
      // (CI run 45478984064: `cookie_count: 0` in the server log).
      const listingPath = `/api/v2/artifacts/buckets/${projectId}`;
      const listed = memberPage.waitForResponse(
        (response) => {
          const url = new URL(response.url());
          return url.pathname === listingPath && response.request().method() === 'GET';
        },
        { timeout: 15_000 },
      );
      const direct = await memberPage.goto(`${ARTIFACTS_URL}?bucket=${bucket}`);
      expect(direct?.status(), 'the shell route itself is still served').toBeLessThan(400);
      await memberPage.waitForURL('**/artifacts**', { timeout: 15_000 });
      const listing = await listed;
      expect(listing.status(), 'the member must read the bucket listing').toBe(200);
      const listedText = await listing.text();
      expect(listedText, 'the member must be listed the bucket it may open').toContain(visibleBucket);
      expect(listedText, 'a "No access" bucket must not be listed to the member').not.toContain(`"${bucket}"`);
      await expect(memberPage.getByText(visibleBucket, { exact: true })).toBeVisible({ timeout: 15_000 });
      await expect(memberPage.getByLabel(`Manage access to ${bucket}`)).toHaveCount(0);
      // No access: the file table for THIS bucket never renders — the row this
      // bucket's own seed created must stay invisible to the restricted member.
      await expect(memberPage.getByRole('row').filter({ hasText: fileName })).toHaveCount(0, { timeout: 10_000 });

      const blockedRead = await memberCtx.request.get(`/api/v2/artifacts/objects/${projectId}/${bucket}`);
      expect(blockedRead.status()).toBe(403);

      await memberCtx.close();
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2483 — a "Read-only" exception still lets the restricted member preview/download,
   * but an upload attempt is refused with an error shown on the page. The onetest source guesses the
   * exact wording ("You have read-only permission for this bucket"); the real message
   * (`useArtifactUpload.ts`) is generic — `Failed to upload: <name>.` — this test asserts the real one. */
  test('ELITEA-2483: a "Read-only" exception allows preview/download but blocks upload', async ({
    browser,
    request,
  }) => {
    const bucket = uniqueBucket('2483');
    const fileName = `${bucket}.txt`;
    const adminCtx = await browser.newContext({ storageState: STORAGE_STATE.admin });
    const adminPage = await adminCtx.newPage();
    await openArtifacts(adminPage);
    const projectId = await selectedProjectId(adminPage);
    await seedBucket(request, projectId, bucket, fileName);
    const userId = await memberUserId(request, projectId);
    await adminCtx.close();

    await setExceptionMerged(request, projectId, userId, bucket, ['read']);

    try {
      const memberCtx = await browser.newContext({ storageState: STORAGE_STATE.member });
      const memberPage = await memberCtx.newPage();
      await openArtifacts(memberPage);
      // Settle before the SECOND navigation, as ELITEA-2484 below does and
      // for the same reason. Without it the `.goto()` fired ~80 ms after the
      // first document started booting: WebKit cancelled that document's
      // in-flight session probe (`/auth/info`, "due to access control
      // checks"), the next document's `config.js` stalled and failed with
      // "WebKit encountered an internal error", and the probe that followed
      // went out with NO session cookie — `{"authenticated":false}`, then the
      // OIDC authorize page. Measured on webkit in CI: 3 of 3 attempts, while
      // the settled twin passed first time beside it.
      await expect(memberPage.getByText(bucket, { exact: true })).toBeVisible({ timeout: 15_000 });
      await memberPage.goto(`${ARTIFACTS_URL}?bucket=${bucket}`);
      await memberPage.waitForURL('**/artifacts**', { timeout: 15_000 });

      const row = memberPage.getByRole('row').filter({ hasText: fileName });
      await expect(row).toBeVisible({ timeout: 15_000 });

      await memberPage.getByRole('button', { name: `Preview ${fileName}`, exact: true }).click();
      await expect(memberPage.getByText(FILE_BODY)).toBeVisible({ timeout: 15_000 });

      // Re-enter (a fresh load, not history back) before Download: the preview
      // pane replaces the file table, exactly as artifacts.lifecycle.spec.ts's
      // J20d documents for this same sequence.
      await reenterArtifacts(memberPage, `${ARTIFACTS_URL}?bucket=${bucket}`);
      await expect(row).toBeVisible({ timeout: 15_000 });

      const [download] = await Promise.all([
        memberPage.waitForEvent('download', { timeout: 15_000 }),
        memberPage.getByRole('button', { name: `Download ${fileName}`, exact: true }).click(),
      ]);
      expect(download.suggestedFilename()).toBe(fileName);

      const uploadName = `${bucket}-upload-attempt.bin`;
      const [chooser] = await Promise.all([
        memberPage.waitForEvent('filechooser', { timeout: 15_000 }),
        memberPage.getByRole('button', { name: 'Upload files' }).click(),
      ]);
      await chooser.setFiles({ name: uploadName, mimeType: 'application/octet-stream', buffer: Buffer.alloc(16, 1) });
      await memberPage.getByRole('button', { name: 'Continue', exact: true }).click();

      await expect(memberPage.getByRole('alert')).toContainText(`Failed to upload: ${uploadName}`, {
        timeout: 15_000,
      });
      await expect(memberPage.getByRole('row').filter({ hasText: uploadName })).toHaveCount(0);

      await memberCtx.close();
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2484 — a "Read & write" exception lets a restricted member preview, download and
   * upload in the bucket (the positive twin of ELITEA-2483 above). The onetest source's remaining two
   * steps, "create a new folder" and "rename the uploaded file", have nothing to drive on this build:
   * Artifacts has no nested-folder concept inside a bucket (`BucketPanelHeader.tsx`'s `NewFolderIcon`
   * decorates CREATE BUCKET, not a folder inside one) and neither `ArtifactTable.tsx` nor
   * `ArtifactGridRow.tsx` offers a per-file rename control. Not asserted; the three real operations
   * are. */
  test('ELITEA-2484: a "Read & write" exception allows preview, download and upload', async ({
    browser,
    request,
  }) => {
    const bucket = uniqueBucket('2484');
    const fileName = `${bucket}.txt`;
    const adminCtx = await browser.newContext({ storageState: STORAGE_STATE.admin });
    const adminPage = await adminCtx.newPage();
    await openArtifacts(adminPage);
    const projectId = await selectedProjectId(adminPage);
    await seedBucket(request, projectId, bucket, fileName);
    const userId = await memberUserId(request, projectId);
    await adminCtx.close();

    await setExceptionMerged(request, projectId, userId, bucket, ['read', 'write']);

    try {
      const memberCtx = await browser.newContext({ storageState: STORAGE_STATE.member });
      const memberPage = await memberCtx.newPage();
      await openArtifacts(memberPage);
      // A settling assertion before the SECOND navigation — the same shape
      // ELITEA-2482/2487 already use above. `openArtifacts` alone does not
      // wait for the first document's own boot traffic (the OIDC session
      // probe) to finish, and firing a second `.goto()` immediately races it:
      // WebKit cancels the in-flight navigation and can leave the frame on
      // the interrupted redirect target (`oidc.localhost/oauth2/authorize`)
      // instead of the app — measured as this exact test's own failure, a
      // `row` that never becomes visible because the frame is still on the
      // identity provider (`artifacts.bucket-access.spec.ts`'s header
      // documents the same WebKit boot-traffic race).
      await expect(memberPage.getByText(bucket, { exact: true })).toBeVisible({ timeout: 15_000 });
      await memberPage.goto(`${ARTIFACTS_URL}?bucket=${bucket}`);
      await memberPage.waitForURL('**/artifacts**', { timeout: 15_000 });

      const row = memberPage.getByRole('row').filter({ hasText: fileName });
      await expect(row).toBeVisible({ timeout: 15_000 });

      await memberPage.getByRole('button', { name: `Preview ${fileName}`, exact: true }).click();
      await expect(memberPage.getByText(FILE_BODY)).toBeVisible({ timeout: 15_000 });

      // Re-enter before Download, same sequencing ELITEA-2483 above documents.
      await reenterArtifacts(memberPage, `${ARTIFACTS_URL}?bucket=${bucket}`);
      await expect(row).toBeVisible({ timeout: 15_000 });

      const [download] = await Promise.all([
        memberPage.waitForEvent('download', { timeout: 15_000 }),
        memberPage.getByRole('button', { name: `Download ${fileName}`, exact: true }).click(),
      ]);
      expect(download.suggestedFilename()).toBe(fileName);

      const uploadName = `${bucket}-rw-upload.txt`;
      const [chooser] = await Promise.all([
        memberPage.waitForEvent('filechooser', { timeout: 15_000 }),
        memberPage.getByRole('button', { name: 'Upload files' }).click(),
      ]);
      await chooser.setFiles({ name: uploadName, mimeType: 'text/plain', buffer: Buffer.from('rw upload ok') });
      await memberPage.getByRole('button', { name: 'Continue', exact: true }).click();

      // The positive case: the upload SUCCEEDS — a real row, no error alert.
      await expect(memberPage.getByRole('row').filter({ hasText: uploadName })).toBeVisible({ timeout: 30_000 });
      await expect(memberPage.getByRole('alert')).toHaveCount(0);

      await memberCtx.close();
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2485 — API-level enforcement for "No access": GET, POST and DELETE all answer
   * 403. The onetest source drives this through a second logged-in Swagger UI tab; that would be a
   * UI test of a third-party API-doc viewer, not of this app, so the same claim is asserted directly
   * against the routes — the same ones ELITEA-2482 above already proves GET refuses — for the two
   * verbs that one does not cover. */
  test('ELITEA-2485: API-level enforcement for "No access" — GET, POST and DELETE all answer 403', async ({
    browser,
    request,
  }) => {
    const bucket = uniqueBucket('2485');
    const fileName = `${bucket}.txt`;
    const adminCtx = await browser.newContext({ storageState: STORAGE_STATE.admin });
    const adminPage = await adminCtx.newPage();
    await openArtifacts(adminPage);
    const projectId = await selectedProjectId(adminPage);
    await seedBucket(request, projectId, bucket, fileName);
    const userId = await memberUserId(request, projectId);
    await adminCtx.close();

    await setExceptionMerged(request, projectId, userId, bucket, []);

    try {
      const memberCtx = await browser.newContext({ storageState: STORAGE_STATE.member });

      const read = await memberCtx.request.get(`/api/v2/artifacts/objects/${projectId}/${bucket}/${fileName}`);
      expect(read.status(), await read.text()).toBe(403);

      const write = await memberCtx.request.post(`/api/v2/artifacts/objects/${projectId}/${bucket}?overwrite=true`, {
        multipart: { file: { name: 'no-access-write.txt', mimeType: 'text/plain', buffer: Buffer.from('x') } },
      });
      expect(write.status(), await write.text()).toBe(403);

      const del = await memberCtx.request.delete(`/api/v2/artifacts/objects/${projectId}/${bucket}/${fileName}`);
      expect(del.status(), await del.text()).toBe(403);

      await memberCtx.close();
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2486 — API-level enforcement for "Read-only": GET succeeds, POST and DELETE both
   * answer 403. Same Swagger-vs-direct-route note as ELITEA-2485 above; this is the "Read-only" twin,
   * building on ELITEA-2483's UI-level upload refusal with the two API verbs it does not cover. */
  test('ELITEA-2486: API-level enforcement for "Read-only" — GET succeeds, POST and DELETE answer 403', async ({
    browser,
    request,
  }) => {
    const bucket = uniqueBucket('2486');
    const fileName = `${bucket}.txt`;
    const adminCtx = await browser.newContext({ storageState: STORAGE_STATE.admin });
    const adminPage = await adminCtx.newPage();
    await openArtifacts(adminPage);
    const projectId = await selectedProjectId(adminPage);
    await seedBucket(request, projectId, bucket, fileName);
    const userId = await memberUserId(request, projectId);
    await adminCtx.close();

    await setExceptionMerged(request, projectId, userId, bucket, ['read']);

    try {
      const memberCtx = await browser.newContext({ storageState: STORAGE_STATE.member });

      const read = await memberCtx.request.get(`/api/v2/artifacts/objects/${projectId}/${bucket}/${fileName}`);
      expect(read.status(), await read.text()).toBe(200);

      const write = await memberCtx.request.post(`/api/v2/artifacts/objects/${projectId}/${bucket}?overwrite=true`, {
        multipart: { file: { name: 'ro-write-attempt.txt', mimeType: 'text/plain', buffer: Buffer.from('x') } },
      });
      expect(write.status(), await write.text()).toBe(403);

      const del = await memberCtx.request.delete(`/api/v2/artifacts/objects/${projectId}/${bucket}/${fileName}`);
      expect(del.status(), await del.text()).toBe(403);

      await memberCtx.close();
    } finally {
      await setExceptionMerged(request, projectId, userId, bucket, undefined);
    }
  });

  /* onetest: ELITEA-2487 — with no exception row at all, a project member gets full default (Read &
   * Write) access to a bucket. Ported as a direct claim on the EXISTING `e2e-member` persona rather
   * than by first provisioning a brand-new user through Admin -> Users (heavy, admin-area setup this
   * file's scope does not own): every OTHER test above already relies on that member's default access
   * before it layers its own exception on top — this test states that baseline outright instead of
   * leaving it implicit. */
  test('ELITEA-2487: a bucket with no exception row grants the default member Read & Write access', async ({
    browser,
    request,
  }) => {
    const bucket = uniqueBucket('2487');
    const fileName = `${bucket}.txt`;
    const adminCtx = await browser.newContext({ storageState: STORAGE_STATE.admin });
    const adminPage = await adminCtx.newPage();
    await openArtifacts(adminPage);
    const projectId = await selectedProjectId(adminPage);
    await seedBucket(request, projectId, bucket, fileName);
    const userId = await memberUserId(request, projectId);
    const before = await readOwnMap(request, projectId, userId);
    expect(before[bucket], 'a freshly created bucket must carry no prior exception for this user').toBeUndefined();
    await adminCtx.close();

    const memberCtx = await browser.newContext({ storageState: STORAGE_STATE.member });
    const memberPage = await memberCtx.newPage();

    /* ONE navigation, straight to the bucket (#3659). This used to open `/app/artifacts` and then
     * `goto` the `?bucket=` URL. The first page picks a bucket of its own and writes it into the
     * address bar by a client-side navigation once the bucket list has loaded (the trace of a passing
     * run shows `?bucket=autotest-j20-acl-art` appear between the two gotos), so the second `goto` was
     * issued while the page was changing its own URL. In one webkit run that failed with
     * "page.goto: WebKit encountered an internal error" and the page behind it was the app's error
     * screen. Nothing here needs the first page: the bucket is named in the one URL. */
    const response = await memberPage.goto(`${ARTIFACTS_URL}?bucket=${bucket}`);
    expect(response?.status(), 'the artifacts page must be served at /app/artifacts').toBeLessThan(400);
    await memberPage.waitForURL('**/artifacts**', { timeout: 15_000 });

    // Visible in the sidebar — the default-access half no exception row can restrict. `first()`: the
    // selected bucket's name is also shown outside the list.
    await expect(memberPage.getByText(bucket, { exact: true }).first()).toBeVisible({ timeout: 15_000 });
    await expect(memberPage.getByRole('row').filter({ hasText: fileName })).toBeVisible({ timeout: 15_000 });

    const read = await memberCtx.request.get(`/api/v2/artifacts/objects/${projectId}/${bucket}/${fileName}`);
    expect(read.status(), await read.text()).toBe(200);
    const write = await memberCtx.request.post(`/api/v2/artifacts/objects/${projectId}/${bucket}?overwrite=true`, {
      multipart: { file: { name: 'default-access-write.txt', mimeType: 'text/plain', buffer: Buffer.from('x') } },
    });
    expect(write.status(), await write.text()).toBe(201);

    await memberCtx.close();
  });
});
