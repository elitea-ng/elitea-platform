import type { NavTab } from '../nav-types';

/** The Home tab — see `../nav.ts` for how this is assembled and enforced. */
export const homeTab: NavTab = {
  kind: 'tab',
  title: 'Home',
  groups: [
    {
      kind: 'group',
      title: 'Welcome',
      pages: [
        { kind: 'page', slug: '', title: 'Elitea AI Docs' },
        { kind: 'page', slug: 'home/introduction', title: 'Overview of the Elitea platform' },
        { kind: 'page', slug: 'home/onboarding-tips', title: 'Onboarding tips' },
      ],
    },
    {
      kind: 'group',
      title: 'Key concepts',
      pages: [
        { kind: 'page', slug: 'home/key-concepts', title: 'Key concepts' },
        { kind: 'page', slug: 'home/glossary', title: 'Glossary' },
      ],
    },
    {
      kind: 'group',
      title: 'Platform overview',
      pages: [
        { kind: 'page', slug: 'menus/overview', title: 'Platform overview' },
        { kind: 'page', slug: 'menus/page-layout', title: 'Page layout' },
        { kind: 'page', slug: 'menus/chat', title: 'Chat' },
        { kind: 'page', slug: 'menus/agents', title: 'Agents' },
        { kind: 'page', slug: 'menus/pipelines', title: 'Pipelines' },
        { kind: 'page', slug: 'menus/skills', title: 'Skills' },
        { kind: 'page', slug: 'menus/toolkits', title: 'Toolkits' },
        { kind: 'page', slug: 'menus/applications', title: 'Applications' },
        { kind: 'page', slug: 'menus/credentials', title: 'Credentials' },
        { kind: 'page', slug: 'menus/artifacts', title: 'Artifacts' },
        { kind: 'page', slug: 'menus/marketplace', title: 'Marketplace' },
        { kind: 'page', slug: 'menus/deepwiki-and-inventory', title: 'DeepWiki and Inventory' },
      ],
    },
    {
      kind: 'group',
      title: 'Help',
      pages: [
        { kind: 'page', slug: 'menus/help-and-support', title: 'Help and support' },
      ],
    },
    {
      kind: 'group',
      title: 'Settings',
      pages: [
        { kind: 'page', slug: 'menus/settings/settings-overview', title: 'Settings overview' },
        { kind: 'page', slug: 'menus/settings/project-settings', title: 'Project settings' },
        { kind: 'page', slug: 'menus/settings/ai-providers', title: 'AI Providers' },
        { kind: 'page', slug: 'menus/settings/analytics-and-usage', title: 'Analytics and usage' },
        { kind: 'page', slug: 'menus/settings/monitoring', title: 'Monitoring' },
        { kind: 'page', slug: 'menus/settings/personal-settings', title: 'Personal settings' },
        { kind: 'page', slug: 'menus/settings/memory', title: 'Memory' },
        { kind: 'page', slug: 'menus/settings/personal-tokens', title: 'Personal tokens' },
        { kind: 'page', slug: 'menus/settings/notifications', title: 'Notifications' },
        { kind: 'page', slug: 'menus/settings/desktop-account-menu', title: 'Desktop account menu' },
      ],
    },
    {
      kind: 'group',
      title: 'Chat internal tools',
      pages: [
        { kind: 'page', slug: 'menus/internal-tools', title: 'Internal tools' },
      ],
    },
    {
      kind: 'group',
      title: 'Reference',
      pages: [
        { kind: 'page', slug: 'what-is-new', title: 'What\'s new' },
        { kind: 'page', slug: 'support/faqs', title: 'Frequently asked questions' },
        { kind: 'page', slug: 'support/troubleshooting', title: 'Troubleshooting' },
        { kind: 'page', slug: 'reference/toolkit-catalogue', title: 'Toolkit catalogue' },
        { kind: 'page', slug: 'reference/pipeline-node-reference', title: 'Pipeline node reference' },
        { kind: 'page', slug: 'reference/agent-file-format', title: 'Agent and team file format' },
        { kind: 'page', slug: 'reference/object-ids', title: 'Object ids and client contract 2.0' },
        { kind: 'page', slug: 'reference/audit-event-schema', title: 'Audit event schema' },
        { kind: 'page', slug: 'reference/security-signal-types', title: 'Security signal types' },
        { kind: 'page', slug: 'reference/untrusted-envelope-grammar', title: 'Untrusted envelope grammar' },
      ],
    },
  ],
};
