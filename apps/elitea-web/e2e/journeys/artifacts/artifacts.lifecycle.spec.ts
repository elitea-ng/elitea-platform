/**
 * Journey 20: Artifacts: create bucket → upload → preview → download → ZIP multi-download → delete (JRNY-020)
 *
 * Spec §8.5 acceptance (from parity/manifest/artifacts.json JRNY-020).
 * Acceptance: each step behaves as in the baseline including the direct storage upload;
 * errors at any step are surfaced without corrupting the bucket view.
 *
 * ─────────────────────────────────────────────────────────────────────────────
 * STATE OF THIS JOURNEY (verified against the running E2E stack, 2026-08-08)
 *
 * All six tests pass on chromium and webkit. J20b-J20e carried
 * `test.fail()` until issue #138 was fixed: the client addressed the LEGACY
 * legacy-runtime artifact URLs (`/artifacts/s3/...`,
 * `/artifacts/artifact/default/...`, `/artifacts/buckets/default/{projectId}`)
 * while elitea-main serves only `/api/v2/artifacts/{buckets,objects,grants}`
 * (`mountArtifactRoutes`, router.go:255-311), so no bucket, file table,
 * preview, download or ZIP was reachable at all; and a collapsing
 * `FormHelperText` on the create-bucket form moved the button row 22.9 px on
 * the blur that the first click itself produced, so that click never landed.
 *
 * Artifacts are ENABLED in the E2E stack — `ELITEA_ARTIFACTS_ENABLED` is only
 * read at `services/elitea-main/cmd/elitea-main/main.go:103` (`!= "false"`)
 * and `deploy/docker-compose.e2e-standalone.yml` never sets it, so
 * elitea-main boots with a live rustfs-backed object store.
 *
 * JRNY-020's final "delete" step IS asserted, in J20d. It used to be
 * unassertable: `apps/elitea-web/scripts/e2e-stack.sh` seeded only
 * `configuration.artifacts.{artifacts,buckets}.{create,view}`, never `.edit`
 * or `.delete`, so every destructive artifact route 403'd for both personas —
 * an E2E-stack gap, not an app defect. The seed now grants all four
 * `configuration.artifacts.artifacts.*` strings that
 * `mountArtifactRoutes` (router.go:255-262) gates on; measured before/after,
 * DELETE /api/v2/artifacts/buckets/00000001-0000-4000-8001-000000000000/<name> went 403 -> 204.
 *
 * The two buckets this spec touches still use FIXED names and are reused
 * across runs (rather than one per run): `seedBucketWithFiles` is idempotent
 * and re-uploads the objects J20d deletes, so J20e still finds them.
 *
 * J20f was added with #194: `GET /elitea_core/chat_config/prompt_lib/
 * {projectID}` — the only server input this feature has — answered 404 in
 * every deployment, and no journey covered it, so every upload silently used
 * the client's 150 MB fallback instead of the project's configured limit.
 * ─────────────────────────────────────────────────────────────────────────────
 */
import { mkdir, truncate, writeFile } from 'node:fs/promises';
import path from 'node:path';

import { test, expect, type APIRequestContext, type Page } from '@playwright/test';
import JSZip from 'jszip';

import { checkA11y } from '../../fixtures/axe';
import { BASE_URL } from '../../../playwright.config';
import {
  RIG_SEEDED_CHAT_LIMITS,
  isLiveTarget,
  nonDiscriminatingOutcome,
  uploadLimitPlan,
} from '../../../scripts/lib/e2e-live-assumptions.mjs';

/**
 * Fixed, reused bucket names. `AUTOTEST_PREFIX` ('autotest_') is deliberately
 * NOT used: `CreateBucket.tsx:17`'s `BUCKET_NAME_PATTERN`
 * (/^[a-zA-Z][a-zA-Z0-9-]*$/) rejects the underscore, which is what left the
 * previous revision of this spec clicking a permanently-disabled submit
 * button for 30 s. `autotest-` keeps the sweepable prefix within the S3 naming
 * rules the app (correctly) enforces. `-art` suffix per the run convention.
 */
const READ_BUCKET = 'autotest-j20-art';
const FORM_BUCKET = 'autotest-j20-form-art';
const FILE_NAME = 'j20-art.txt';
/** 25 bytes — the table must render "25 B", a value only the backend can supply. */
const FILE_BODY = 'E2E artifact test content';
const SECOND_FILE_NAME = 'j20-second-art.txt';
const SECOND_FILE_BODY = 'second artifact for the ZIP';

/** The project the app itself selected, read from the store the app writes. */
async function selectedProjectId(page: Page): Promise<string> {
  const id = await page.evaluate(() => localStorage.getItem('el.project.id'));
  expect(id, 'app-shell must have persisted a selected project').not.toBeNull();
  return id as string;
}

/** Idempotent backend fixture: bucket + two objects with known bytes. */
async function seedBucketWithFiles(request: APIRequestContext, projectId: string): Promise<void> {
  // 200 on create, 409 when a previous run already created it — both mean
  // "the bucket exists", which is the only postcondition this helper promises.
  const created = await request.post(`/api/v2/artifacts/buckets/${projectId}`, {
    data: { name: READ_BUCKET },
  });
  expect([200, 201, 409]).toContain(created.status());

  // `overwrite=true` (objects.go:301) so a re-run replaces the object instead
  // of 409-ing — this spec cannot delete anything (see the header note).
  for (const [name, body] of [[FILE_NAME, FILE_BODY], [SECOND_FILE_NAME, SECOND_FILE_BODY]] as const) {
    const uploaded = await request.post(`/api/v2/artifacts/objects/${projectId}/${READ_BUCKET}?overwrite=true`, {
      multipart: { file: { name, mimeType: 'text/plain', buffer: Buffer.from(body) } },
    });
    expect(uploaded.status(), await uploaded.text()).toBe(201);
    expect((await uploaded.json()).size_bytes).toBe(body.length);
  }
}

/**
 * Enter the artifacts route a SECOND time, once the first document has
 * stopped working.
 *
 * `page.goto` resolves on `load`, and this app keeps working after that: it
 * pulls its lazy route chunks and issues its boot calls. A navigation started
 * inside that traffic is cancelled by WebKit and reported as
 * `page.goto: Frame load interrupted` — reproduced on the first webkit run of
 * this set, at J20d's re-entry with the bucket in the query string, which is
 * the flake recorded against J20d in #545.
 *
 * J20c already carries this wait, with the measurement behind it
 * (reload-while-booting failed 9 of 24 webkit runs, a plain second `goto` 13,
 * waiting first 0). This is that wait, named, so the two journeys share one
 * copy of the reasoning instead of only one of them having it.
 *
 * No assertion is weakened. The wait ends BEFORE the navigation begins, so
 * everything after it still judges a fresh document.
 *
 * WHY IT WAS CANCELLED (traced later): not the boot calls. WebKit cancels a
 * lazy route chunk still loading when the next navigation begins, and TanStack
 * Router answered that chunk error with `window.location.reload()`, which
 * replaced the `goto`. `src/shared/lib/chunk-load-guard.ts` removes that
 * reload — and the wait is STILL load-bearing. With the guard in place, PR
 * #1142's webkit run lost J20f's first attempt (and ELITEA-2483, every
 * attempt) to a second `goto` fired into boot traffic: the cancelled boot
 * calls failed "due to access control checks", the next document's
 * `config.js` failed with "WebKit encountered an internal error", and its
 * session probe went out WITHOUT the session cookie, so the app sent the
 * browser to the OIDC authorize page. Every second entry here goes through
 * this helper.
 */
async function reenterArtifacts(page: Page, url: string): Promise<void> {
  await page.waitForLoadState('networkidle');
  await page.goto(url);
  await page.waitForURL('**/artifacts**', { timeout: 15_000 });
}

/**
 * The footer total AS THE SERVER REPORTS IT, formatted by the same rule the
 * app applies (`formatArtifactSize`, entities/artifact/model/selectors.ts:11 —
 * 1024-based, one decimal above bytes).
 *
 * J20g's last assertion used to compare the post-reload footer against a
 * STRING CAPTURED BEFORE THE RELOAD. That total is PROJECT-WIDE — it sums
 * `size_bytes` over every bucket in the project — and six other artifacts
 * specs create and delete buckets in this same project, on four parallel
 * workers. So any bucket another file created or removed inside that window
 * changed the total legitimately and failed this test for a fact it does not
 * own (observed on both engines in CI). Anchoring on the server's own sum AT
 * THE MOMENT OF THE CHECK keeps exactly the claim the test is for — what the
 * user sees is what the server already said — without asserting that no other
 * test may touch the project.
 */
async function serverTotalSize(request: APIRequestContext, projectId: string): Promise<string> {
  const response = await request.get(`/api/v2/artifacts/buckets/${projectId}`);
  expect(response.ok(), await response.text()).toBeTruthy();
  const body = (await response.json()) as { buckets?: readonly { size_bytes?: number }[] };
  const bytes = (body.buckets ?? []).reduce((sum, bucket) => sum + (bucket.size_bytes ?? 0), 0);
  if (bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB'] as const;
  const unitIndex = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  const size = bytes / Math.pow(1024, unitIndex);
  return `${size.toFixed(unitIndex === 0 ? 0 : 1)} ${units[unitIndex]}`;
}

/** Drain a Playwright download into a Buffer. */
async function readDownload(download: { createReadStream: () => Promise<NodeJS.ReadableStream> }): Promise<Buffer> {
  const stream = await download.createReadStream();
  const chunks: Buffer[] = [];
  for await (const chunk of stream) chunks.push(chunk as Buffer);
  return Buffer.concat(chunks);
}

test.describe('J20 artifacts lifecycle', () => {
  /*
   * Serial, because these five tests share two FIXED bucket names and a fixed
   * set of object keys (see the header note). That design is deliberate, but it
   * only works in a defined order: J20d DELETES `j20-art.txt`, and the header's
   * own reasoning — "seedBucketWithFiles is idempotent and re-uploads the
   * objects J20d deletes, so J20e still finds them" — is a statement about
   * sequence. The root config sets `fullyParallel: true`, which parallelises
   * tests WITHIN a file too, so on CI's 4 workers J20d and J20e raced over the
   * same object: J20d's download and its :batchDelete both timed out, at a
   * different point on each of the three attempts.
   *
   * Invisible locally because the documented local command is `--workers=1`,
   * which serialises the file by accident. This makes the ordering the spec
   * already depends on explicit instead of accidental. No assertion changes.
   */
  test.describe.configure({ mode: 'serial' });

  /**
   * The create-bucket screen is a real form, not scaffolding.
   *
   * Every assertion here is something a stub page cannot satisfy: the Name
   * field arrives PREFILLED with `new-bucket` (CreateBucket.tsx:32), and the
   * live validator (CreateBucket.tsx:19-26) both disables submit and prints
   * its exact message for a name that violates the S3 bucket-name rule.
   * Deliberately no `getByRole('heading')` anywhere — a bare heading is
   * precisely what a stub renders.
   */
  test('J20a: the create-bucket form is real — prefilled name and live validation', async ({ page }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    await checkA11y(page);

    // Production affordance: BucketSidebar's icon button (BucketSidebar.tsx:58).
    await page.getByRole('button', { name: /^create bucket$/i }).first().click();
    await page.waitForURL('**/artifacts/create-bucket**', { timeout: 15_000 });

    // The FIRST assertion after a navigation carries its own budget (#545).
    // `expect` defaults to 5 s and nothing in playwright.config.ts raises it,
    // while the SPA still has to fetch the lazy route chunk for
    // /artifacts/create-bucket and render the form. Measured while answering
    // #545: this line failed 1 run in 8 on a loaded machine, and the file is
    // `mode: 'serial'`, so it took every later J20 test with it. The budget of
    // the `waitForURL` above is the right size for the same wait.
    //
    // Nothing is softened. A form that never prefills still fails here, one
    // line later than before.
    const name = page.getByRole('textbox', { name: /^name$/i });
    await expect(name).toHaveValue('new-bucket', { timeout: 15_000 });
    // The server's bucket rule is `^[a-z][a-z0-9-]{1,62}$`: 63 characters at most.
    await expect(name).toHaveAttribute('maxlength', '63');

    const submit = page.getByRole('button', { name: /^create bucket$/i });
    await expect(submit).toBeEnabled();

    // A name that breaks the pattern must disable submit AND print the
    // validator's exact sentence. A stub renders neither.
    await name.fill('9-starts-with-a-digit');
    await name.blur();
    await expect(page.getByText('Start with a letter and use only lowercase letters, numbers, and hyphens.')).toBeVisible();
    await expect(submit).toBeDisabled();

    // …and recovering restores it, proving the validator is live, not a
    // one-shot render.
    await name.fill(FORM_BUCKET);
    await expect(submit).toBeEnabled();
    await checkA11y(page);
  });

  /**
   * A single click on "Create bucket" must submit the form.
   *
   * The regression this guards: `CreateBucket.tsx`'s `helperText` used to
   * become '' on blur, collapsing FormHelperText and moving the button row up
   * 22.9 px (measured: y=204.03 -> y=181.13). The user's very first click
   * after typing IS the blur, so mousedown landed on the button and mouseup
   * 23 px below it — no `click` event, no submit, no feedback (#138).
   */
  test('J20b: one click on Create bucket submits the form', async ({ page, request }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);

    await page.getByRole('button', { name: /^create bucket$/i }).first().click();
    await page.waitForURL('**/artifacts/create-bucket**', { timeout: 15_000 });

    const name = page.getByRole('textbox', { name: /^name$/i });
    await name.fill(FORM_BUCKET);

    // Exactly one click — the whole point of the test. No blur() first.
    //
    // waitForRESPONSE, not waitForRequest: the next step lists the buckets from
    // the API, and "the request was issued" says nothing about the row having
    // been written. Observed twice locally — the POST fired, the listing came
    // back `[]`, and the failure read as if the click had not landed, which is
    // the exact symptom this test exists to detect (#138). CI's two retries
    // were absorbing it. Waiting for the server's own answer removes the race
    // without weakening anything: the click assertion is unchanged and the
    // status is now checked too.
    const submitted = page.waitForResponse(
      (res) => res.request().method() === 'POST'
        && res.url().endsWith(`/api/v2/artifacts/buckets/${projectId}`),
      { timeout: 10_000 },
    );
    await page.getByRole('button', { name: /^create bucket$/i }).click();
    const created = await submitted;
    expect([200, 201, 409], await created.text()).toContain(created.status());

    // Backend-derived confirmation: the bucket is in the API's own list.
    const listed = await request.get(`/api/v2/artifacts/buckets/${projectId}`);
    expect(listed.status()).toBe(200);
    expect((await listed.json()).buckets.map((b: { name: string }) => b.name)).toContain(FORM_BUCKET);
  });

  /**
   * The bucket sidebar must list the buckets the backend actually holds.
   *
   * The assertions are backend-derived on purpose: a bucket name that only
   * exists because this test POSTed it, addressed through the row's own
   * `aria-label="Delete <name>"` (BucketSidebar.tsx). A stub page cannot
   * produce either. Before #138 this listed nothing at all — the client asked
   * `/artifacts/s3/?project_id=…` (404) and
   * `/artifacts/buckets/default/{projectId}` (403, the literal `default`
   * eaten as `{projectID}`).
   */
  test('J20c: the sidebar lists a bucket that exists on the backend', async ({ page, request }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);
    await seedBucketWithFiles(request, projectId);

    /*
     * Let the first load FINISH before asking for a second one.
     *
     * `page.goto` resolves on `load`, and this app keeps working after that: it
     * pulls ~50 lazy route chunks and issues its boot calls (`/auth/
     * info`, `/social/author`, the permission list, the project list). Reloading
     * into that traffic made WebKit cancel its own fresh navigation and start it
     * again, which Playwright reports on the FIRST attempt as
     * `page.reload: Frame load interrupted` — the CI failure this line repairs.
     * The page always recovered; only the call's first navigation was lost.
     *
     * Measured on the E2E stack, webkit, 24 runs each: reload-while-booting
     * failed 9 times and a plain second `goto` 13 times; waiting first failed 0.
     * The wait costs 0.7-1.6 s and settles well before the default timeout —
     * the notification SSE stream stays open across it and does not hold it.
     *
     * No assertion is weakened: the three below still judge a FRESH document.
     *
     * The cancellation itself was TanStack Router's chunk-error reload, not the
     * boot calls: WebKit cancels a lazy route chunk still in flight, and the
     * router reloaded on that error, replacing this reload/goto. Fixed in
     * `src/shared/lib/chunk-load-guard.ts`; see `reenterArtifacts` above for
     * why the wait is kept for now.
     */
    await page.waitForLoadState('networkidle');

    /*
     * The backend's own bucket listing, asserted BEFORE the sidebar (#545).
     *
     * The two assertions below read the sidebar. A sidebar row is the END of a
     * chain — the server answers, the client unwraps the envelope, the sidebar
     * renders — and a bare `toBeVisible` on it says only that the chain did not
     * finish inside the timeout. That is the whole ambiguity #545 records for
     * this journey: "did the assertion read too early, or is the write not
     * visible to the next read".
     *
     * Reading the listing here separates the two for good. A backend that lost
     * the POSTed bucket fails HERE, on the list; a sidebar that failed to render
     * a bucket the backend serves fails BELOW, on the row. Neither failure can
     * be mistaken for the other, and nothing is weakened — the row assertions
     * are unchanged.
     */
    const listed = await request.get(`/api/v2/artifacts/buckets/${projectId}`);
    expect(listed.status(), await listed.text()).toBe(200);
    expect(
      ((await listed.json()) as { buckets: { name: string }[] }).buckets.map((b) => b.name),
      'the backend must list the bucket this test created',
    ).toContain(READ_BUCKET);

    await page.reload();
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });

    await expect(page.getByRole('button', { name: `Delete ${READ_BUCKET}`, exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole('button', { name: `Pin ${READ_BUCKET}`, exact: true })).toBeVisible();
    // Symptom check, kept last so it never masks the two assertions above.
    await expect(page.getByText('Failed to load buckets.')).toHaveCount(0);
  });

  /**
   * Open the bucket, see the uploaded file with its real size, download it,
   * and get the exact bytes back.
   *
   * The object is seeded through the API here; the UI is only asked to READ
   * it, which is the weakest possible form of this assertion. "25 B" is
   * `formatArtifactSize` (entities/artifact/model/selectors.ts:11) applied to
   * the backend's own `size_bytes`, and the download assertion compares the
   * file's real content — neither is renderable by a stub.
   */
  test('J20d: the file table shows the real size and Download returns the real bytes', async ({ page, request }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);
    await seedBucketWithFiles(request, projectId);

    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${READ_BUCKET}`);

    // The row itself, addressed by the file's own name.
    const row = page.getByRole('row').filter({ hasText: FILE_NAME });
    await expect(row).toBeVisible({ timeout: 15_000 });
    await expect(row).toContainText(`${FILE_BODY.length} B`);

    // Preview pane opens on the file's own preview affordance
    // (ArtifactTable.tsx:280) and renders the file's actual text.
    await page.getByRole('button', { name: `Preview ${FILE_NAME}`, exact: true }).click();
    await expect(page.getByText(FILE_BODY)).toBeVisible({ timeout: 15_000 });
    await checkA11y(page);

    // Download must deliver the exact bytes that were uploaded.
    //
    // Re-enter the bucket by URL rather than `page.goBack()`: the step needs
    // the file table, not the previous history entry, and waiting for the row
    // states that precondition instead of assuming the view has settled.
    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${READ_BUCKET}`);
    await expect(row).toBeVisible({ timeout: 15_000 });
    const [download] = await Promise.all([
      page.waitForEvent('download', { timeout: 15_000 }),
      page.getByRole('button', { name: `Download ${FILE_NAME}`, exact: true }).click(),
    ]);
    expect(download.suggestedFilename()).toBe(FILE_NAME);
    expect((await readDownload(download)).toString()).toBe(FILE_BODY);

    // Dismiss the MUI tooltip the Download button just opened, before touching
    // the Delete button sitting immediately to its right.
    //
    // This is what made J20d fail on BOTH engines in CI, deterministically, on
    // all three attempts (issue #154, runs 31329658116 and 31330333209). The
    // failure snapshot ends with:
    //
    //     - tooltip "Download" [ref=f2e274]
    //
    // — a portal-rendered popper still mounted over its neighbour, with
    // `Download j20-art.txt` still `[active]` and no confirm dialog open. The
    // Delete click never passed Playwright's hit-target check, so it retried
    // silently until the :batchDelete wait timed out, and the timeout error
    // pointed at the response wait rather than at the click that was stuck.
    //
    // Invisible locally: the pointer ends up elsewhere and the tooltip has
    // closed by the time the next click is issued. Moving the pointer off the
    // control and waiting for the popper to unmount is what the app's own user
    // does implicitly.
    await page.mouse.move(0, 0);
    await expect(page.getByRole('tooltip')).toBeHidden({ timeout: 15_000 });

    // ── JRNY-020's final "delete" step, now that the E2E seed grants
    // `configuration.artifacts.artifacts.delete` (e2e-stack.sh) and the route
    // no longer 403s. Driven entirely through the UI: the row's own Delete
    // affordance (ArtifactTable.tsx:295-300) opens the confirm dialog
    // (Artifacts.tsx:298-314), and only the dialog's Delete issues the call.
    // The wire call is POST `.../objects/{projectID}/{bucket}:batchDelete`
    // (keys in a JSON body), NOT a DELETE verb — `removeArtifacts`
    // (artifactsApi.ts:146-149) routes every deletion, single or multi,
    // through the batch endpoint.
    const [deleteResp] = await Promise.all([
      page.waitForResponse((r) => /\/api\/v2\/artifacts\/objects\/.*:batchDelete/.test(r.url()), { timeout: 15_000 }),
      (async () => {
        await page.getByRole('button', { name: `Delete ${FILE_NAME}`, exact: true }).click();
        await page.getByRole('button', { name: 'Delete', exact: true }).click();
      })(),
    ]);
    expect(deleteResp.status(), await deleteResp.text()).toBe(200);

    // The row is gone from the table…
    await expect(row).toBeHidden({ timeout: 15_000 });
    // …and gone from the BACKEND, not just from a client-side cache: a fresh
    // API listing must no longer contain it.
    const listing = await request.get(`/api/v2/artifacts/objects/${projectId}/${READ_BUCKET}`);
    expect(listing.status()).toBe(200);
    expect(await listing.text()).not.toContain(FILE_NAME);
  });

  /**
   * "Download selected" over a multi-select must produce a real ZIP whose
   * entries are the real objects.
   *
   * The ZIP is assembled client-side by `useZipDownload` (jszip), so the
   * archive is unzipped here and its ENTRY NAMES and CONTENT are compared
   * against the bytes this test uploaded — a stub cannot fabricate either,
   * and the archive name `<bucket>.zip` (useZipDownload.ts:42) is the
   * backend's own bucket name.
   */
  test('J20e: Download selected produces a ZIP containing the real objects', async ({ page, request }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);
    await seedBucketWithFiles(request, projectId);

    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${READ_BUCKET}`);

    await expect(page.getByRole('row').filter({ hasText: FILE_NAME })).toBeVisible({ timeout: 15_000 });
    await page.getByRole('checkbox', { name: 'Select all artifacts' }).check();

    const [zip] = await Promise.all([
      page.waitForEvent('download', { timeout: 30_000 }),
      page.getByRole('button', { name: 'Download selected', exact: true }).click(),
    ]);
    expect(zip.suggestedFilename()).toBe(`${READ_BUCKET}.zip`);

    const archive = await JSZip.loadAsync(await readDownload(zip));
    expect(Object.keys(archive.files).sort()).toEqual([FILE_NAME, SECOND_FILE_NAME].sort());
    expect(await archive.file(FILE_NAME)!.async('string')).toBe(FILE_BODY);
    expect(await archive.file(SECOND_FILE_NAME)!.async('string')).toBe(SECOND_FILE_BODY);
  });

  /**
   * The artifacts upload limit must come from the SERVER's chat config, not
   * from the client's fallback constant.
   *
   * `GET /elitea_core/chat_config/prompt_lib/{projectID}` answered 404 in every
   * deployment: its only registration sat inside the never-assigned
   * `ChatService` gate on the prototype eliteacore handler, and the current
   * implementation (`promptcontextreads`) was composable only under
   * ELITEA_PROMPT_CONTEXT_READS_ENABLED → ELITEA_CONFIGURATIONS_ENABLED, which
   * no deployment sets, AND was mounted only by the production router, which
   * NewRouter never reaches. `features/artifacts`' `chatConfigApi` has been
   * querying it on every artifacts page load for the whole life of the gate,
   * silently degrading `useArtifactUpload`'s `maxFileSize` to its own 150 MB
   * `DEFAULT_MAX_FILE_SIZE` (#194).
   *
   * No journey covered the path, which is why the 404 went unnoticed. This one
   * is deliberately NOT "a request was made": `e2e-stack.sh` seeds
   * `chat_max_file_upload_size_mb = 1` into the ADMIN vault (see the seed for
   * why not project 1's), a value chosen because it differs from the reader's
   * own default, so a client that receives the config rejects a file one MiB
   * over the served limit (2 MiB on the rig) and a client that does not
   * accepts it. The sizes are derived from what the server serves
   * (`uploadLimitPlan`, `scripts/lib/e2e-live-assumptions.mjs`), so the same
   * journey runs against a deployment with its own limits — and is skipped,
   * saying why, on one that serves the client's own defaults. The rejection
   * sentence is `buildArtifactUploadPlan`'s (`useArtifactUpload.ts:45`).
   *
   * Mutation-checked: adding `page.route('**\/chat_config/**', abort)` — the
   * browser-side equivalent of the 404 this endpoint used to return — makes
   * `useChatConfig` fall back to 150 MB, the 2 MiB file is accepted, and the
   * rejection assertion in step 2 fails. (Step 1 goes through the `request`
   * fixture and is unaffected by a page route, by design: the two steps fail
   * for different causes.)
   */
  test('J20f: the upload limit comes from the server chat config, not the client default', async ({ page, request }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);
    await seedBucketWithFiles(request, projectId);

    // 1. The route is served at all, with every key of the contract
    //    `readUploadLimit` reads as a positive integer. The limits are READ
    //    from the server, not repeated here: the rig seeds 1/2/6/4/5 into the
    //    admin vault (exercising `lookupCurrentChatInteger`'s admin-regular
    //    fallback), but a deployed instance serves whatever its operators set,
    //    and the claim under test — the client enforces what the server
    //    served — does not depend on which numbers those are.
    const config = await request.get(`/api/v2/elitea_core/chat_config/prompt_lib/${projectId}`);
    expect(config.status(), await config.text()).toBe(200);
    const served: unknown = await config.json();
    // On the rig the body is asserted EXACTLY, every key: all five seeded
    // values differ from the reader's defaults (10/150/150/10/3), so a body
    // the admin-regular fallback did not reach — on any one key — fails here.
    if (!isLiveTarget(process.env)) expect(served).toEqual(RIG_SEEDED_CHAT_LIMITS);
    const plan = uploadLimitPlan(served);
    if (!plan.ok) throw new Error(plan.reason);
    // A served file limit the client's own 150 MB fallback would enforce just
    // the same (150, or more) cannot tell a client that read the config from
    // one that did not, so steps 2-3 have nothing to prove. A live deployment
    // there is skipped, saying why; on the rig (and in live triage) it is a
    // FAILURE — the rig seeds 1 MB for exactly this reason.
    if (!plan.discriminating) {
      if (nonDiscriminatingOutcome(process.env) === 'skip') {
        test.skip(true, `deployment: chat_config: ${plan.reason}`);
        return;
      }
      throw new Error(`chat_config cannot discriminate on this target: ${plan.reason}`);
    }

    // 2. The artifacts feature ACTS on it. One MiB over the served limit and
    //    under the client's 150 MB fallback, so only a client that received
    //    the config rejects this file.
    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${READ_BUCKET}`);
    await expect(page.getByRole('row').filter({ hasText: SECOND_FILE_NAME })).toBeVisible({ timeout: 15_000 });

    const oversizedName = 'j20f-oversized-art.bin';
    if (plan.oversizedViaFile) {
      // Playwright refuses a buffer of 50 MiB or more; a file by path has no
      // such cap. Sparse, so a large limit costs no real disk.
      const oversizedPath = test.info().outputPath(oversizedName);
      await mkdir(path.dirname(oversizedPath), { recursive: true });
      await writeFile(oversizedPath, '');
      await truncate(oversizedPath, plan.oversizedBytes);
      await page.locator('input[type="file"]').setInputFiles(oversizedPath);
    } else {
      await page.locator('input[type="file"]').setInputFiles({
        name: oversizedName,
        mimeType: 'application/octet-stream',
        buffer: Buffer.alloc(plan.oversizedBytes, 7),
      });
    }
    // The upload-path dialog is the real flow: nothing is planned until it is
    // confirmed (Artifacts.tsx:278-284).
    await page.getByRole('button', { name: 'Continue', exact: true }).click();

    await expect(page.getByRole('alert').filter({ hasText: oversizedName })).toHaveText(
      `${oversizedName}: File exceeds the upload size limit.`,
      { timeout: 15_000 },
    );
    // …and it never reached the backend.
    const afterReject = await request.get(`/api/v2/artifacts/objects/${projectId}/${READ_BUCKET}`);
    expect(afterReject.status()).toBe(200);
    expect(await afterReject.text()).not.toContain(oversizedName);

    // 3. The complement: a file UNDER the same limit is accepted and uploaded,
    //    so step 2 is a limit being enforced rather than uploading being broken.
    const acceptedName = 'j20f-small-art.bin';
    await page.locator('input[type="file"]').setInputFiles({
      name: acceptedName,
      mimeType: 'application/octet-stream',
      buffer: Buffer.alloc(plan.acceptedBytes, 3),
    });
    await page.getByRole('button', { name: 'Continue', exact: true }).click();
    await expect(page.getByRole('row').filter({ hasText: acceptedName })).toBeVisible({ timeout: 30_000 });

    const afterAccept = await request.get(`/api/v2/artifacts/objects/${projectId}/${READ_BUCKET}`);
    expect(afterAccept.status()).toBe(200);
    expect(await afterAccept.text()).toContain(acceptedName);

    // Housekeeping: this bucket is reused across runs, and J20e asserts the
    // ZIP contains EXACTLY the two seeded objects.
    const removed = await request.post(
      `/api/v2/artifacts/objects/${projectId}/${READ_BUCKET}:batchDelete`,
      { data: { keys: [acceptedName] } },
    );
    expect(removed.status(), await removed.text()).toBe(200);
  });

  /**
   * Two defects at once, both of them only reachable once the bucket is NOT
   * empty — which is why every earlier test in this file missed them.
   *
   *  1. THE ONLY UPLOAD AFFORDANCE. `ArtifactTableEmpty`'s button disappears
   *     the moment the bucket holds a file, so from the second upload on the
   *     toolbar's icon button is the whole of "upload". Every other test here
   *     calls `setInputFiles` on the hidden input directly, so none of them
   *     touches a button at all; a toolbar button that opened nothing would
   *     leave a populated bucket permanently unable to take another file, and
   *     the suite would stay green.
   *
   *  2. THE FOOTER TOTAL. The buckets panel sums `size_bytes` from the BUCKET
   *     list. The page used to answer a finished upload with
   *     `files.refetch()`, which refreshes the object list only, so the total
   *     stayed at its pre-upload value until the next full page load. The
   *     reload at the end is the anchor: what the user sees immediately has to
   *     be what the server already said.
   */
  test('J20g: the toolbar button uploads into a NON-EMPTY bucket and the size total follows', async ({ page, request }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);
    await seedBucketWithFiles(request, projectId);

    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${READ_BUCKET}`);
    await expect(page.getByRole('row').filter({ hasText: FILE_NAME })).toBeVisible({ timeout: 15_000 });
    // The precondition the whole test rests on: the empty state, and with it
    // its own upload button, is gone.
    await expect(page.getByText('No files in this bucket')).toHaveCount(0);

    const footerSize = page.getByText('Size:', { exact: true }).locator('xpath=following-sibling::*[1]');
    const sizeBefore = (await footerSize.textContent())?.trim();
    expect(sizeBefore, 'the footer must report a total before the upload').toBeTruthy();

    // Clicking the button must OPEN the picker. `waitForFileChooser` fails the
    // test if it does not, which `setInputFiles` on the hidden input never
    // could.
    const extraName = 'j20g-toolbar-art.bin';
    const [chooser] = await Promise.all([
      page.waitForEvent('filechooser', { timeout: 15_000 }),
      page.getByRole('button', { name: 'Upload files' }).click(),
    ]);
    await chooser.setFiles({
      name: extraName,
      mimeType: 'application/octet-stream',
      // 400 KiB: large enough that the project total's rendered string cannot
      // stay the same, whatever the other buckets already hold.
      buffer: Buffer.alloc(400 * 1024, 5),
    });
    await page.getByRole('button', { name: 'Continue', exact: true }).click();

    await expect(page.getByRole('row').filter({ hasText: extraName })).toBeVisible({ timeout: 30_000 });

    // Housekeeping is a `finally`, not a tail: J20e asserts the ZIP holds
    // EXACTLY the two seeded objects, and this bucket's name is FIXED and
    // reused across runs and across the serial group's own retries. When this
    // object survived a failure here, every later attempt of J20e unzipped
    // THREE entries and failed on a mess this test left behind — which is how
    // one flake here turned into two red tests.
    try {
      // No reload between here and the upload.
      await expect.poll(async () => (await footerSize.textContent())?.trim(), { timeout: 20_000 }).not.toBe(sizeBefore);

      // The footer total is PROJECT-WIDE, and other artifacts specs write to
      // this project on parallel workers. Before a reload the page has no
      // reason to read that total again, so comparing it with the server here
      // is a race the test does not own (a webkit run saw footer 400.4 KB,
      // server 6.4 MB: another spec had written 6 MB meanwhile). The claim
      // before the reload is only that the footer FOLLOWED the upload; the
      // reload below holds it to the server's own total.

      // The reload makes the page read the total once; another spec may
      // write between that read and our poll, so every server total seen
      // from just before the reload counts.
      const seen = new Set<string>([await serverTotalSize(request, projectId)]);
      await page.reload();
      await expect(page.getByRole('row').filter({ hasText: extraName })).toBeVisible({ timeout: 30_000 });
      await expect
        .poll(
          async () => {
            seen.add(await serverTotalSize(request, projectId));
            const shown = (await footerSize.textContent())?.trim() ?? '';
            return seen.has(shown) ? 'equal' : `footer ${shown}, server ${[...seen].join(' / ')}`;
          },
          { timeout: 20_000 },
        )
        .toBe('equal');
    } finally {
      const removed = await request.post(
        `/api/v2/artifacts/objects/${projectId}/${READ_BUCKET}:batchDelete`,
        { data: { keys: [extraName] } },
      );
      expect(removed.status(), await removed.text()).toBe(200);
    }
  });
});

/* ─────────────────────────────────────────────────────────────────────────────
 * J20k — a MULTI-FILE artifact set: files at the bucket root AND under a
 * sub-path, all listed and all downloadable.
 *
 * Ported from the legacy public suite
 * (`qa/elitea-testing-public/automation/tests/ui/artifacts/
 * test_artifacts_multi_file.py::TestArtifactMultiFileDownload::
 * test_agent_creates_files_at_root_and_in_subfolder`, ELITEA-1327).
 *
 * ## What changed in the port, and why it still tests the same defect
 *
 * The legacy body asks an AGENT to write six files through the Artifact
 * toolkit in one turn, then checks that all six survived. The regression it
 * guards is that only the LAST file written survived when a toolkit created
 * several in one call. That is a STORAGE fact — six distinct object keys,
 * three of them multi-segment, all readable afterwards — and the agent is how
 * the legacy suite happened to produce them. `deploy/docker-compose.e2e-standalone.yml`
 * has no worker and no model, so the turn cannot run here; the six objects are
 * written over the same artifacts API the toolkit itself writes through, which
 * is what the assessment's own reproduction did.
 *
 * The half that is NOT reproducible without the agent — the file CARDS the
 * toolkit renders inside the answer bubble — is not asserted, and is not
 * silently dropped either: it belongs to a chat turn and would need the
 * `chat-stream` project's stack.
 *
 * ## Why its own bucket, and its own describe
 *
 * The J20 block above shares two FIXED buckets in a defined order. This set
 * needs a bucket whose whole content it controls (a stray object from another
 * test would sit in the same table and in the same folder listing), and it
 * needs nothing from that ordering — so it takes a bucket of its own and
 * deletes it afterwards. `autotest-` and not `AUTOTEST_PREFIX`: the bucket
 * name pattern (`CreateBucket.tsx`'s `BUCKET_NAME_PATTERN`) rejects the
 * underscore, the same reason the constants above give.
 * ────────────────────────────────────────────────────────────────────────── */

const MULTI_BUCKET = 'autotest-j20k-art';
const MULTI_FOLDER = 'output';
/** Distinct bodies, so a download that returned the wrong object cannot pass. */
const MULTI_ROOT_FILES = [
  ['report1.txt', 'Report 1 content'],
  ['report2.txt', 'Report 2 content'],
  ['report3.txt', 'Report 3 content'],
] as const;
const MULTI_SUB_FILES = [
  ['a.txt', 'Content A'],
  ['b.txt', 'Content B'],
  ['c.txt', 'Content C'],
] as const;

/** Every key the set writes, in the shape the store holds them. */
const MULTI_KEYS = [
  ...MULTI_ROOT_FILES.map(([name]) => name),
  ...MULTI_SUB_FILES.map(([name]) => `${MULTI_FOLDER}/${name}`),
];

test.describe('J20k artifacts: a multi-file set at the root and under a sub-path', () => {
  let multiProjectId = '';

  test.afterAll(async ({ browser }) => {
    // Best effort, in its own context: a test that ended on its own timeout
    // has no page left to clean up with, and a bucket left behind would make
    // the next run's "the folder holds exactly three files" read a table this
    // one filled.
    if (multiProjectId === '') return;
    const context = await browser.newContext();
    try {
      await context.request
        .delete(`/api/v2/artifacts/buckets/${multiProjectId}/${MULTI_BUCKET}`)
        .catch(() => {});
    } finally {
      await context.close();
    }
  });

  test('J20k: every file an agent writes — root and sub-path — is listed and downloadable', async ({
    page,
    request,
  }) => {
    await page.goto(BASE_URL + '/app/artifacts');
    await page.waitForURL('**/artifacts**', { timeout: 15_000 });
    const projectId = await selectedProjectId(page);
    multiProjectId = projectId;

    // ── seed: one bucket, six objects, three of them multi-segment ─────────
    const created = await request.post(`/api/v2/artifacts/buckets/${projectId}`, {
      data: { name: MULTI_BUCKET },
    });
    expect([200, 201, 409]).toContain(created.status());

    for (const [name, body] of [
      ...MULTI_ROOT_FILES.map(([n, b]) => [n, b] as const),
      ...MULTI_SUB_FILES.map(([n, b]) => [`${MULTI_FOLDER}/${n}`, b] as const),
    ]) {
      const uploaded = await request.post(
        `/api/v2/artifacts/objects/${projectId}/${MULTI_BUCKET}?overwrite=true`,
        { multipart: { file: { name, mimeType: 'text/plain', buffer: Buffer.from(body) } } },
      );
      expect(uploaded.status(), await uploaded.text()).toBe(201);
    }

    /*
     * THE STORE HOLDS SIX DISTINCT KEYS — asserted here, before any UI.
     *
     * This is the ELITEA-1327 regression itself, and it is also the one place
     * a multi-segment key can quietly stop being one: the upload takes the
     * key from the raw `Content-Disposition` filename precisely so that
     * `output/a.txt` is not reduced to `a.txt` by `filepath.Base`
     * (`internal/api/v2/artifacts/objects.go`). A client or a server that
     * flattened them would leave three keys here, and the folder assertions
     * below would then fail for a reason that reads like a broken table.
     */
    const listing = await request.get(`/api/v2/artifacts/objects/${projectId}/${MULTI_BUCKET}`);
    expect(listing.status(), await listing.text()).toBe(200);
    const stored = (await listing.json()) as { objects?: readonly { key?: string }[] };
    expect(
      (stored.objects ?? []).map((object) => object.key).sort(),
      'every file written in one run must survive as its own object',
    ).toEqual([...MULTI_KEYS].sort());

    // ── the bucket root: three files and one folder ────────────────────────
    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${MULTI_BUCKET}`);

    for (const [name, body] of MULTI_ROOT_FILES) {
      const row = page.getByRole('row').filter({ hasText: name });
      await expect(row, `${name} is missing from the bucket root`).toBeVisible({ timeout: 15_000 });
      // The real size, which only the backend can supply.
      await expect(row).toContainText(`${body.length} B`);
    }

    // The sub-path renders as a FOLDER, derived by `getItemsAtCurrentLevel`
    // from the keys — not as three more rows at the root.
    const folderRow = page.getByRole('row').filter({ hasText: MULTI_FOLDER });
    await expect(folderRow).toBeVisible({ timeout: 15_000 });
    for (const [name] of MULTI_SUB_FILES) {
      await expect(
        page.getByRole('row').filter({ hasText: name }),
        `${name} must live inside ${MULTI_FOLDER}/, not at the root`,
      ).toHaveCount(0);
    }

    await checkA11y(page);

    // ── into the folder ────────────────────────────────────────────────────
    // The folder ROW is the navigation affordance (`ArtifactGridRow`'s
    // `onClick` is bound for folders only), and it writes the prefix into the
    // query string — so the URL is part of the assertion.
    await folderRow.click();
    await expect(page).toHaveURL(new RegExp(`folder=${MULTI_FOLDER}`), { timeout: 15_000 });

    for (const [name, body] of MULTI_SUB_FILES) {
      const row = page.getByRole('row').filter({ hasText: name });
      await expect(row, `${name} is missing from ${MULTI_FOLDER}/`).toBeVisible({ timeout: 15_000 });
      await expect(row).toContainText(`${body.length} B`);
    }

    // ── downloads: one from the sub-path, one from the root ────────────────
    // The legacy body spot-checks that the bytes are non-empty; the exact
    // content is asserted instead, which is what tells "the six keys are all
    // there" from "the six rows all point at the same object".
    const [subName, subBody] = MULTI_SUB_FILES[0];
    const [subDownload] = await Promise.all([
      page.waitForEvent('download', { timeout: 15_000 }),
      page.getByRole('button', { name: `Download ${subName}`, exact: true }).click(),
    ]);
    expect(subDownload.suggestedFilename()).toBe(subName);
    expect((await readDownload(subDownload)).toString()).toBe(subBody);

    // The tooltip the download button just opened sits over its neighbour —
    // the same popper that made J20d's next click miss (issue #154).
    await page.mouse.move(0, 0);
    await expect(page.getByRole('tooltip')).toBeHidden({ timeout: 15_000 });

    await reenterArtifacts(page, `${BASE_URL}/app/artifacts?bucket=${MULTI_BUCKET}`);
    const [rootName, rootBody] = MULTI_ROOT_FILES[0];
    await expect(page.getByRole('row').filter({ hasText: rootName })).toBeVisible({
      timeout: 15_000,
    });
    const [rootDownload] = await Promise.all([
      page.waitForEvent('download', { timeout: 15_000 }),
      page.getByRole('button', { name: `Download ${rootName}`, exact: true }).click(),
    ]);
    expect(rootDownload.suggestedFilename()).toBe(rootName);
    expect((await readDownload(rootDownload)).toString()).toBe(rootBody);
  });
});
