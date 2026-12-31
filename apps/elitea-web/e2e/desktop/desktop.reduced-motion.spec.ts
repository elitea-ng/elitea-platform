/**
 * The brand durations under reduced motion (ADR-0062 Amendment 6, item 2), on the desktop shell's dev harness: it mounts
 * the web theme and its `MuiCssBaseline` with no backend. The rule wins by the order and the weight of the style sheets
 * that MUI inserts, so only a browser shows it: with the selector `:root` in place of `:root:root` the time stays 120 ms.
 */
import { expect, test, type Page } from '@playwright/test';

// A cold Vite server compiles the whole shell on the first load.
test.setTimeout(180_000);

const DURATIONS = ['fast', 'base', 'handoff'] as const;

/** The computed time of a transition that reads each brand duration, as a component does with `theme.vars.brandMotion.*`. */
async function computedTimes(page: Page): Promise<string[]> {
  return page.evaluate((names) => {
    const probe = document.createElement('div');
    document.body.append(probe);
    const times = names.map((name) => {
      probe.style.transition = `opacity var(--el-brandMotion-${name}) ease`;
      return getComputedStyle(probe).transitionDuration;
    });
    probe.remove();
    return times;
  }, DURATIONS);
}

test('the brand durations are 0 when a person asks for less motion', async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.goto('/?harness&at=/settings/trusted-folders');
  await expect(page.getByRole('heading', { level: 1, name: 'Trusted folders', exact: true })).toBeVisible({ timeout: 150_000 });
  expect(await computedTimes(page)).toEqual(['0.12s', '0.2s', '0.4s']);

  await page.emulateMedia({ reducedMotion: 'reduce' });
  expect(await computedTimes(page)).toEqual(['0s', '0s', '0s']);
});
