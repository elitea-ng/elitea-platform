import type { NavTab } from '../nav-types';

/** The Admin tab — see `../nav.ts` for how this is assembled and enforced. */
export const adminTab: NavTab = {
  kind: 'tab',
  title: 'Admin',
  groups: [
    {
      kind: 'group',
      title: 'Admin',
      pages: [
        { kind: 'page', slug: 'admin/overview', title: 'Admin console overview' },
        { kind: 'page', slug: 'admin/users-and-roles', title: 'Users and roles' },
        { kind: 'page', slug: 'admin/projects', title: 'Projects' },
        { kind: 'page', slug: 'admin/authentication', title: 'Authentication' },
        { kind: 'page', slug: 'admin/llm-proxy', title: 'LLM proxy' },
        { kind: 'page', slug: 'admin/budgets-and-governance', title: 'Budgets and LLM governance' },
        { kind: 'page', slug: 'admin/features-and-configuration', title: 'Features and configuration' },
        { kind: 'page', slug: 'admin/branding', title: 'Branding' },
        { kind: 'page', slug: 'admin/managed-devices', title: 'Managed devices (MDM)' },
        { kind: 'page', slug: 'admin/brand-apps', title: "Allow a brand's apps" },
        { kind: 'page', slug: 'admin/microsoft-apps', title: 'Microsoft apps (Default app)' },
        { kind: 'page', slug: 'admin/secrets', title: 'Secrets' },
        { kind: 'page', slug: 'admin/schedules-and-tasks', title: 'Schedules and tasks' },
        { kind: 'page', slug: 'admin/app-requests-and-toolkit-types', title: 'App requests and toolkit types' },
        { kind: 'page', slug: 'admin/audit-trail', title: 'Audit trail' },
        { kind: 'page', slug: 'admin/break-glass', title: 'Break-glass access' },
        { kind: 'page', slug: 'admin/agentic-administration', title: 'Agentic administration' },
      ],
    },
    {
      kind: 'group',
      title: 'Administrative roles',
      pages: [
        { kind: 'page', slug: 'admin/roles/global-administrator', title: 'Global administrator' },
        { kind: 'page', slug: 'admin/roles/platform-administrator', title: 'Platform administrator' },
        { kind: 'page', slug: 'admin/roles/llm-manager', title: 'LLM manager' },
        { kind: 'page', slug: 'admin/roles/project-administrator', title: 'Project administrator (all projects)' },
        { kind: 'page', slug: 'admin/roles/security-auditor', title: 'Security auditor' },
        { kind: 'page', slug: 'admin/roles/emergency-access', title: 'Emergency access' },
      ],
    },
    {
      kind: 'group',
      title: 'Enterprise controls',
      pages: [
        { kind: 'page', slug: 'admin/enterprise-controls/overview', title: 'Control catalogue' },
        { kind: 'page', slug: 'admin/enterprise-controls/shared-responsibility', title: 'Shared responsibility' },
        { kind: 'page', slug: 'admin/enterprise-controls/runtime-safety', title: 'Runtime safety' },
        { kind: 'page', slug: 'admin/enterprise-controls/content-controls', title: 'Content controls' },
        { kind: 'page', slug: 'admin/enterprise-controls/audit-evidence-and-retention', title: 'Audit evidence and retention' },
        { kind: 'page', slug: 'admin/enterprise-controls/erasure-and-standing-exceptions', title: 'Erasure and standing exceptions' },
        { kind: 'page', slug: 'admin/enterprise-controls/data-protection', title: 'Data protection' },
        { kind: 'page', slug: 'admin/enterprise-controls/client-telemetry', title: 'Client telemetry' },
        { kind: 'page', slug: 'admin/enterprise-controls/security-signals', title: 'Security signals' },
        { kind: 'page', slug: 'admin/enterprise-controls/least-privilege-and-trust', title: 'Least privilege and trust' },
        { kind: 'page', slug: 'admin/enterprise-controls/governed-agents', title: 'Governed agents' },
        { kind: 'page', slug: 'admin/enterprise-controls/agent-lifecycle', title: 'Agent lifecycle' },
        { kind: 'page', slug: 'admin/enterprise-controls/evidence-guide', title: 'Evidence guide for auditors' },
        { kind: 'page', slug: 'admin/enterprise-controls/reconstruct-a-run', title: 'Reconstruct an agent run' },
      ],
      groups: [
        {
          kind: 'group',
          title: 'Guardrail adapters',
          pages: [
            {
              kind: 'page',
              slug: 'admin/enterprise-controls/guardrail-adapters/azure-content-safety',
              title: 'Azure AI Content Safety',
            },
            {
              kind: 'page',
              slug: 'admin/enterprise-controls/guardrail-adapters/bedrock-guardrails',
              title: 'AWS Bedrock Guardrails',
            },
            {
              kind: 'page',
              slug: 'admin/enterprise-controls/guardrail-adapters/model-armor',
              title: 'Google Cloud Model Armor',
            },
            {
              kind: 'page',
              slug: 'admin/enterprise-controls/guardrail-adapters/llama-guard',
              title: 'Llama Guard',
            },
            {
              kind: 'page',
              slug: 'admin/enterprise-controls/guardrail-adapters/presidio',
              title: 'Presidio',
            },
            {
              kind: 'page',
              slug: 'admin/enterprise-controls/guardrail-adapters/prompt-injection',
              title: 'Prompt-injection slot',
            },
          ],
        },
      ],
    },
  ],
};
