/**
 * Journey INV-010: the ask drawer answers a question through `investigate`,
 * and its citations are clickable.
 *
 * ## What this stack can and cannot prove
 *
 * `investigate` is declared on the `inventory_search` family and NOWHERE else,
 * so this journey is also the only assertion in the suite that the facade
 * routes a second family for the same toolkit. Sending it to `inventory` is an
 * unknown tool, refused as invalid input — which on screen is an error banner
 * rather than a wrong answer, so a mis-addressed drawer fails here loudly.
 *
 * What it cannot prove is that an AGENT reasoned: the fixture matches the
 * question against entity ids, names and file paths and reports what it hit.
 * The path around that — the invocation, the read-once progress events, the
 * `answer`/`citations` document, the citation click — is production code. The
 * fixture answers the engine's own citation shape: entities by NAME, then
 * each distinct source file.
 *
 * ## Why the assertions are shaped this way
 *
 * "The drawer opened" and "a bubble appeared" are both true of a drawer whose
 * invocation 403'd, because the failure renders in the same transcript. So the
 * answer is asserted BY ITS CONTENT: the fixture echoes the question back
 * inside its answer, and lists the entities it matched by name and file path.
 * A fabricated or empty answer cannot contain either.
 *
 * The answer is MARKDOWN: the fixture's matches are a list, so the answer must
 * hold list items — raw text would show the `- ` markers instead.
 *
 * The citations are asserted by COUNT and then by what clicking one OPENED. A
 * citation rendered as text rather than a link still reads correctly and does
 * nothing — the same defect class the graph journey's neighbour walk catches —
 * and the only way to tell is to click it and look at the entity pane.
 */
import { expect, test } from '@playwright/test';

import { STORAGE_STATE } from '../../../playwright.config';
import { openReadOnlyWorkspace, SEEDED } from './helpers';

/**
 * The question, and what the fixture's matcher does with it.
 *
 * "checkout" hits four of the six entities — three whose id or file path
 * carries it, and the guide named after it — and misses the two payment ones.
 * A question that matched everything would make the citation assertions
 * indistinguishable from "the drawer cited the whole graph".
 */
const QUESTION = 'checkout';
/** The entity chips, by the NAME the answer cites. */
const CITED = ['CheckoutService', 'place_order', 'Order', 'Checkout guide'];
/** The file chips: one per distinct source file of the four. */
const CITED_FILES = [
  'code › src/checkout/service.py',
  'code › src/checkout/models.py',
  'docs › docs/checkout.md',
];
/** The citation INV-010 follows, and the entity that must then be open. */
const FOLLOWED = SEEDED.graph.neighbour;

test.describe('Inventory ask', () => {
  test.use({ storageState: STORAGE_STATE.member });
  test.describe.configure({ timeout: 120_000 });

  test('INV-010: the ask drawer answers through investigate and cites entities', async ({
    page,
  }) => {
    await openReadOnlyWorkspace(page);

    await page.getByTestId('inventory-open-ask').click();
    const panel = page.getByTestId('inventory-ask-panel');
    await expect(panel).toBeVisible({ timeout: 30_000 });
    // Nothing has been asked, so the empty state is the honest screen — and its
    // presence here is what makes the answer below a change rather than a
    // constant.
    await expect(page.getByTestId('inventory-ask-empty')).toBeVisible();

    await page.getByTestId('inventory-ask-input').fill(QUESTION);
    await page.getByTestId('inventory-ask-send').click();

    const answer = page.getByTestId('inventory-ask-answer');
    await expect(answer).toBeVisible({ timeout: 90_000 });
    // The provider echoed the question back INSIDE the answer, so this rules
    // out a bubble rendered from the composer's own text.
    // Python's repr of the question (single quotes), as every Inventory
    // fixture runner writes it; the Go runner wrote Go's %q until #1108.
    await expect(answer).toContainText(`Answer to '${QUESTION}'`);
    // …and named what it matched, by entity name and file path — values that
    // exist only in the graph the provider read.
    await expect(answer).toContainText('CheckoutService');
    await expect(answer).toContainText('src/checkout/service.py');
    // The two entities the matcher must MISS. An answer that cited the whole
    // graph would satisfy every assertion above.
    await expect(answer).not.toContainText('PaymentClient');
    // Rendered, not raw: the four matches are list items.
    await expect(answer.getByRole('listitem')).toHaveCount(CITED.length);
    // The question is its own block, not the answer's first line.
    await expect(page.getByTestId('inventory-ask-question')).toHaveText(QUESTION);

    // The citations the document carried in `citations`: entity chips by
    // name, and one chip per source file.
    const entities = page.locator('[data-testid="inventory-ask-citation"][data-citation-kind="entity"]');
    await expect(entities).toHaveCount(CITED.length);
    for (const name of CITED) {
      await expect(entities.filter({ hasText: new RegExp(`^${name}$`) })).toHaveCount(1);
    }
    const files = page.locator('[data-testid="inventory-ask-citation"][data-citation-kind="file"]');
    await expect(files).toHaveCount(CITED_FILES.length);
    for (const label of CITED_FILES) {
      await expect(files.filter({ hasText: label })).toHaveCount(1);
    }

    // Following one. It must open the entity on the Graph tab — a citation
    // that changed a selection on a tab the user cannot see reads as having
    // done nothing. On this wide viewport the panel is DOCKED beside the
    // canvas (issue 3972), so it stays open: the conversation is kept, and the
    // entity opens beside it in the inspector.
    await page
      .locator(`[data-testid="inventory-ask-citation"][data-entity-name="${FOLLOWED.name}"]`)
      .click();

    await expect(page.getByTestId('inventory-workspace')).toHaveAttribute('data-tab', 'graph', { timeout: 30_000 });
    await expect(panel).toBeVisible();
    await expect(page).toHaveURL(new RegExp(`[?&]entity=${encodeURIComponent(FOLLOWED.id)}`));
    const detail = page.getByTestId('inventory-entity-detail');
    await expect(detail).toBeVisible({ timeout: 60_000 });
    await expect(page.getByTestId('inventory-entity-id')).toHaveText(FOLLOWED.id);
    await expect(detail).toContainText(FOLLOWED.name);
    // Read for THIS id: the file path is the entity's own and differs from
    // every other entity the answer cited.
    await expect(page.getByTestId('inventory-entity-file')).toHaveText(FOLLOWED.filePath);
  });
});

/**
 * Journey INV-011 (issue 3973): an Ask conversation is SAVED. It survives a
 * reload, resumes with its turns, takes a follow-up in the same conversation,
 * and can be deleted.
 *
 * The question carries a stamp so the session is this run's own: the member
 * account is shared with INV-010 and with earlier runs against the same stack.
 * Each answer is asserted by CONTENT (the fixture echoes the question), so a
 * resumed transcript rendered from the composer's own text cannot pass.
 */
test.describe('Inventory ask sessions', () => {
  test.use({ storageState: STORAGE_STATE.member });
  test.describe.configure({ timeout: 240_000 });

  test('INV-011: an ask is saved, resumed after a reload, continued and deleted', async ({ page }) => {
    const stamp = Date.now();
    const first = `checkout session ${String(stamp)}`;
    const followUp = `place-order follow-up ${String(stamp)}`;

    await openReadOnlyWorkspace(page);
    await page.getByTestId('inventory-open-ask').click();
    await page.getByTestId('inventory-ask-input').fill(first);
    await page.getByTestId('inventory-ask-send').click();
    await expect(page.getByTestId('inventory-ask-answer').last()).toContainText(`Answer to '${first}'`, {
      timeout: 90_000,
    });

    // A reload loses the in-memory transcript; the server's copy is what
    // brings it back.
    await page.reload();
    await expect(page.getByTestId('inventory-workspace')).toBeVisible({ timeout: 30_000 });
    await page.getByTestId('inventory-open-ask').click();
    await expect(page.getByTestId('inventory-ask-empty')).toBeVisible({ timeout: 30_000 });

    await page.getByTestId('inventory-ask-sessions-button').click();
    const options = page.getByTestId('inventory-ask-session-option');
    await options.filter({ hasText: first }).click();
    const answers = page.getByTestId('inventory-ask-answer');
    await expect(answers).toHaveCount(1, { timeout: 30_000 });
    await expect(answers.first()).toContainText(`Answer to '${first}'`);

    // The follow-up joins the SAME conversation: still one row for it.
    await page.getByTestId('inventory-ask-input').fill(followUp);
    await page.getByTestId('inventory-ask-send').click();
    await expect(answers).toHaveCount(2, { timeout: 90_000 });
    await expect(answers.last()).toContainText(`Answer to '${followUp}'`);

    await page.getByTestId('inventory-ask-sessions-button').click();
    await expect(options.filter({ hasText: first })).toHaveCount(1);
    await expect(options.filter({ hasText: followUp })).toHaveCount(0);

    // Delete it, confirmed; the panel starts afresh and the row is gone.
    await options.filter({ hasText: first }).getByTestId('inventory-ask-session-delete').click();
    await page
      .getByTestId('inventory-ask-session-delete-modal')
      .getByRole('button', { name: 'Delete', exact: true })
      .click();
    await expect(page.getByTestId('inventory-ask-empty')).toBeVisible({ timeout: 30_000 });
    const button = page.getByTestId('inventory-ask-sessions-button');
    if ((await button.count()) > 0) {
      await button.click();
      await expect(page.getByTestId('inventory-ask-session-option').filter({ hasText: first })).toHaveCount(0);
    }
  });
});

/**
 * Journey INV-012 (issue 3971): Ask answers with the model the user chose.
 *
 * The picker offers "Default (<the toolkit's model>)" first and then the
 * project's model catalogue. The default sends no `llm_model`; any other
 * choice sends that model's name, which elitea-main checks against the
 * catalogue. The request body is the evidence: a picker that changed its
 * label and sent nothing would pass any on-screen assertion.
 */
/** The model the seed puts in project 90300's catalogue. */
const CATALOGUE_MODEL = 'E2E-INVENTORY-MODEL';

test.describe('Inventory ask model', () => {
  test.use({ storageState: STORAGE_STATE.member });
  test.describe.configure({ timeout: 120_000 });

  test('INV-012: the chosen model goes with the question; the default sends none', async ({ page }) => {
    const sent: Record<string, unknown>[] = [];
    page.on('request', (request) => {
      if (request.method() === 'POST' && request.url().includes('/inventory_search/investigate/invoke')) {
        const body = request.postDataJSON() as { parameters?: Record<string, unknown> } | null;
        sent.push(body?.parameters ?? {});
      }
    });

    await openReadOnlyWorkspace(page);
    await page.getByTestId('inventory-open-ask').click();
    const picker = page.getByTestId('inventory-ask-model').getByTestId('model-selector-name');
    await expect(picker).toContainText('Default', { timeout: 30_000 });

    // The default first: no llm_model.
    await page.getByTestId('inventory-ask-input').fill('checkout default');
    await page.getByTestId('inventory-ask-send').click();
    await expect(page.getByTestId('inventory-ask-answer').last()).toContainText("Answer to 'checkout default'", {
      timeout: 90_000,
    });
    expect(sent[0]).not.toHaveProperty('llm_model');

    // Then the catalogue model the seed gives project 90300
    // (`e2e-inventory-model-llm` in scripts/e2e-stack.sh), chosen by name.
    await picker.click();
    const chosen = page.getByRole('menuitemradio', { name: CATALOGUE_MODEL });
    await expect(chosen).toBeVisible({ timeout: 30_000 });
    await chosen.click();
    await expect(picker).toContainText(CATALOGUE_MODEL);

    await page.getByTestId('inventory-ask-input').fill('checkout chosen');
    await page.getByTestId('inventory-ask-send').click();
    await expect(page.getByTestId('inventory-ask-answer').last()).toContainText("Answer to 'checkout chosen'", {
      timeout: 90_000,
    });
    // The chosen model's name is what goes on the wire.
    expect(sent[1]?.['llm_model']).toBe(CATALOGUE_MODEL);
    // The follow-up carried the first exchange as history.
    expect(sent[1]?.['history']).toEqual([
      { role: 'user', content: 'checkout default' },
      expect.objectContaining({ role: 'assistant' }),
    ]);
  });
});
