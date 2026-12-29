import { join } from 'node:path';

import type { StorybookConfig } from '@storybook/react-vite';

/**
 * spec §2.5 / §6.4 — Storybook 11 on the `@storybook/react-vite` framework.
 *
 * The old app (`apps/elitea-ui/.storybook/main.js:19`) imported
 * `@storybook/addon-a11y/preview` but never registered the addon here, and
 * set `a11y: { test: 'todo' }` in preview — so a real accessibility
 * violation could never fail a run. Both defects are fixed below: the addon
 * is registered, `addon-vitest` drives `npm run test:storybook`, and
 * `a11y.test` is `'error'` (set in `preview.tsx`, the project-level home for
 * parameters).
 *
 * Docgen is left to Storybook's default. TypeScript 7.0 has no compiler API,
 * so Storybook 11 keeps its docgen server off and falls back to the
 * babel-based `react-docgen` builder docgen, the mode this config used to
 * pin with `typescript.reactDocgen` (deprecated in Storybook 11). Storybook
 * 11 no longer installs `react-docgen` itself, so package.json pins it as a
 * devDependency; without it Controls and the Docs args table show no props.
 * D2 residual risk 3, `react-docgen-typescript` against TypeScript 7, still
 * never applies.
 */
const config: StorybookConfig = {
  stories: ['../src/shared/ui/**/*.stories.@(ts|tsx)', '../src/widgets/**/*.stories.@(ts|tsx)', '../src/features/agent-lifecycle/**/*.stories.@(ts|tsx)', '../src/features/agents/**/*.stories.@(ts|tsx)', '../src/features/settings/**/*.stories.@(ts|tsx)', '../src/features/notifications/**/*.stories.@(ts|tsx)', '../src/features/project-backup/**/*.stories.@(ts|tsx)', '../src/pages/admin/**/*.stories.@(ts|tsx)'],
  addons: ['@storybook/addon-vitest', '@storybook/addon-a11y'],
  framework: {
    name: '@storybook/react-vite',
    options: {
      builder: {
        viteConfigPath: join(import.meta.dirname, '../vite.config.ts'),
      },
    },
  },
  // `vite.config.ts` leaves the console's texts out of the main app and stops the build when a module names one.
  // Storybook has stories of both, so it takes the whole catalogue, as the story tests do (`vitest.config.ts`).
  viteFinal: (config) => ({
    ...config,
    plugins: (config.plugins ?? []).flat().filter((plugin) => !(plugin && 'name' in plugin && plugin.name === 'elitea:compact-i18n-catalogue')),
  }),
  core: {
    disableWhatsNewNotifications: true,
  },
  staticDirs: [],
  // The foundation pages come first, in the order a reader takes them. The other stories keep their order.
  storySorts: [{ order: ['Foundation', ['About', 'Colours', 'Typography', 'Spacing, radius, shadow', 'Page and layout', 'Actions', 'Fields and selection', 'Messages and states', 'Dialogs and menus', 'Data']] }],
};

export default config;
