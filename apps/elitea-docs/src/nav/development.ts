import type { NavTab } from '../nav-types';

/** The Development tab (local development environment) — see `../nav.ts`
 * for how this is assembled and enforced. */
export const developmentTab: NavTab = {
  kind: 'tab',
  title: 'Development',
  groups: [
    {
      kind: 'group',
      title: 'Set up',
      pages: [
        { kind: 'page', slug: 'development/overview', title: 'Set up a development environment' },
      ],
    },
    {
      kind: 'group',
      title: 'Run the platform',
      pages: [
        { kind: 'page', slug: 'development/standalone-stack', title: 'Run the standalone stack' },
        { kind: 'page', slug: 'development/e2e-stack', title: 'Run the browser test stack' },
        { kind: 'page', slug: 'development/kind', title: 'Run a local Kubernetes cluster' },
      ],
    },
    {
      kind: 'group',
      title: 'Work on the code',
      pages: [
        { kind: 'page', slug: 'development/frontend', title: 'elitea-web development' },
        { kind: 'page', slug: 'development/backend', title: 'Backend services and workers' },
        { kind: 'page', slug: 'development/browser-tools', title: 'The browser tool contract' },
        { kind: 'page', slug: 'development/browser-driver-macos', title: 'The macOS browser driver' },
        {
          kind: 'page',
          slug: 'development/browser-driver-windows-linux',
          title: 'The Windows and Linux browser drivers',
        },
        { kind: 'page', slug: 'development/desktop-control', title: 'Desktop control driver' },
        { kind: 'page', slug: 'development/browser-session', title: 'The cloud browser session agent' },
        { kind: 'page', slug: 'development/load-test', title: 'Load test building blocks' },
        { kind: 'page', slug: 'development/docs-site', title: 'Work on the documentation' },
        { kind: 'page', slug: 'development/brands', title: 'Brands' },
        { kind: 'page', slug: 'development/build-your-own-brand', title: 'Build your own brand' },
      ],
    },
  ],
};
