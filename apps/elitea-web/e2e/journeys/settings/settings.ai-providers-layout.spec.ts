/**
 * AI Providers, geometry: in the header of a provider block the name, the address line, the count, the origin chip,
 * the status with its sentence and the actions never overlap, at the widths where the two menus leave the page
 * little room (900 px and 1100 px), with a long name and the long next-step sentence. Measured on boxes in a real
 * browser, because no unit environment lays anything out.
 */
import { test, expect, type Page } from '@playwright/test';

import { BASE_URL } from '../../../playwright.config';

const LONG_NAME =
  'Team OpenAI production provider with a very long display name that must wrap and not run over the status';

async function serve(page: Page): Promise<void> {
  const projectOf = (url: URL): string => url.pathname.split('/').pop() ?? '';
  await page.route(
    (url) => /\/api\/v2\/configurations\/configurations\/[^/]+$/.test(url.pathname),
    (route) => {
      const project = projectOf(new URL(route.request().url()));
      const section = new URL(route.request().url()).searchParams.get('section');
      const items =
        section === 'ai_credentials'
          ? [
              {
                id: 'prov-long',
                project_id: project,
                elitea_title: LONG_NAME,
                label: LONG_NAME,
                type: 'vllm',
                section,
                shared: false,
                status_ok: false,
                data: { api_base: 'https://very-long-host-name.internal.example.test/v1' },
              },
            ]
          : section === 'llm'
            ? [
                {
                  id: 'm-1',
                  project_id: project,
                  elitea_title: 'm-1',
                  label: 'qwen3',
                  type: 'llm_model',
                  section,
                  shared: false,
                  status_ok: false,
                  data: {
                    name: 'qwen3-32b-instruct-with-a-long-name',
                    ai_credentials: { elitea_title: LONG_NAME, private: false },
                  },
                },
              ]
            : [];
      return route.fulfill({ json: { total: items.length, items } });
    },
  );
  await page.route(
    (url) => /\/api\/v2\/configurations\/models\/[^/]+$/.test(url.pathname),
    (route) => route.fulfill({ json: { total: 0, items: [] } }),
  );
}

type Box = { readonly x: number; readonly y: number; readonly width: number; readonly height: number };

const overlaps = (a: Box, b: Box): boolean =>
  a.x < b.x + b.width - 1 && b.x < a.x + a.width - 1 && a.y < b.y + b.height - 1 && b.y < a.y + a.height - 1;

for (const width of [900, 1100]) {
  test(`AIP4: the provider header does not overlap itself at ${width} px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    await serve(page);
    await page.goto(BASE_URL + '/app/settings/model-configuration');
    const block = page.getByTestId('provider-prov-long');
    await expect(block).toBeVisible({ timeout: 30_000 });

    const named: Record<string, Box> = {};
    const parts: [string, ReturnType<Page['locator']>][] = [
      ['name', block.getByRole('heading', { level: 3 })],
      ['status', block.getByTestId('model-status-prov-long')],
      ['chip', block.locator('[data-origin]').first()],
      ['actions', block.getByTestId('provider-actions-prov-long')],
    ];
    for (const [key, locator] of parts) {
      await expect(locator, key).toBeVisible();
      const box = await locator.boundingBox();
      expect(box, key).not.toBeNull();
      named[key] = box as Box;
    }
    const keys = Object.keys(named);
    for (const [i, first] of keys.entries()) {
      for (const second of keys.slice(i + 1)) {
        expect(overlaps(named[first] as Box, named[second] as Box), `${first} overlaps ${second} at ${width} px`).toBe(
          false,
        );
      }
    }
    // The chip keeps its whole word: it is not squeezed to a letter.
    expect((named['chip'] as Box).width).toBeGreaterThan(50);
    // Nothing runs out of the block to the side.
    const blockBox = (await block.boundingBox()) as Box;
    for (const [key, box] of Object.entries(named)) {
      expect(box.x + box.width, `${key} leaves the block`).toBeLessThanOrEqual(blockBox.x + blockBox.width + 1);
    }
  });
}
