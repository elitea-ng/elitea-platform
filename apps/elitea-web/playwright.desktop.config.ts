/**
 * The desktop shell's journeys (`e2e/desktop`), against its dev harness: the
 * desktop build's entry served by Vite (`--mode desktop`) and opened at
 * `/?harness`, which mounts the shell with the in-memory host fakes and canned
 * API answers (`src/entries/desktop/devHarness.tsx`). No compose stack, no
 * Tauri host, no deployment: the host's own side is D0's Rust tests.
 *
 * Kept apart from playwright.config.ts, whose webServer brings the E2E stack
 * up: these journeys need none of it. CI: ci-web.yml's `desktop-journeys`.
 *
 *   npx playwright test -c playwright.desktop.config.ts --project desktop-harness
 *
 * Two projects: `desktop-harness` (the journeys) and `desktop-visual` (`*.visual.spec.ts`, the shell's screenshots, #3075).
 * The screenshots run only in ci-web-e2e.yml's `visual` job, inside the pinned Playwright container, and their baselines
 * are written only by that workflow's `update_visual_baselines` dispatch (e2e/visual/README.md says why).
 */
import { defineConfig, devices } from '@playwright/test';

const PORT = Number(process.env['DESKTOP_HARNESS_PORT'] ?? 5179);
const VISUAL_SPECS = /\.visual\.spec\.ts$/;
const harnessUse = {
  ...devices['Desktop Chrome'],
  viewport: { width: 1280, height: 860 },
  ...(process.env['DESKTOP_HARNESS_CHANNEL'] === undefined ? {} : { channel: process.env['DESKTOP_HARNESS_CHANNEL'] }),
};

export default defineConfig({
  testDir: './e2e/desktop',
  testMatch: /.+\.spec\.ts/,
  fullyParallel: true,
  // 4 on CI, one per CPU the job has: an eng-runner pod's cgroup gives 4 while `os.cpus()` reports the node's cores, so
  // Playwright's default (half of those) ran 8 workers, 8 Chromiums each on Vite's dev build, on 4 CPUs. Twice
  // oversubscribed, a send's chain of renders took 12 s to reach the host and one `page.evaluate` 21 s, past every
  // expect timeout (#3442's run). A hosted ubuntu-latest has 4 CPUs too; a local run keeps the default.
  workers: process.env['CI'] === undefined ? undefined : 4,
  forbidOnly: process.env['CI'] !== undefined,
  retries: 0,
  reporter: process.env['CI'] === undefined ? 'list' : [['list'], ['html', { open: 'never', outputFolder: 'playwright-report-desktop' }]],
  outputDir: 'test-results-desktop',
  // The shell's screenshots live beside the web suite's, so the baseline dispatch uploads them in the same artifact.
  snapshotDir: 'e2e/snapshots/desktop',
  // The harness is Vite's dev build (unbundled modules, React's dev runtime): on a CI runner a send's chain of renders
  // to the host's start takes seconds (about 2 s at an 8x CPU throttle, 3 s with the Participants tab open, which the
  // composer chip opens since #3081). 5 s, the default, failed four journeys on a loaded runner; a wait ends on the
  // first match, so a longer one costs a passing journey nothing.
  expect: { timeout: 20_000 },
  use: {
    baseURL: `http://localhost:${String(PORT)}`,
    trace: 'retain-on-failure',
  },
  // `DESKTOP_HARNESS_CHANNEL=chrome`: an installed Chrome instead of Playwright's own Chromium (a local run without the download).
  projects: [
    { name: 'desktop-harness', testIgnore: VISUAL_SPECS, use: harnessUse },
    { name: 'desktop-visual', testMatch: VISUAL_SPECS, use: harnessUse },
  ],
  webServer: {
    command: `npx vite --mode desktop --port ${String(PORT)} --strictPort`,
    url: `http://localhost:${String(PORT)}/?harness`,
    reuseExistingServer: process.env['CI'] === undefined,
    timeout: 180_000,
  },
});
