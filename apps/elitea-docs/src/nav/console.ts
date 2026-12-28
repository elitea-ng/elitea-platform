import type { NavTab } from '../nav-types';

/** The Console tab — see `../nav.ts` for how this is assembled and enforced. */
export const consoleTab: NavTab = {
  kind: 'tab',
  title: 'Console',
  groups: [
    {
      kind: 'group',
      title: 'Console',
      pages: [
        { kind: 'page', slug: 'console/overview', title: 'Console overview' },
        { kind: 'page', slug: 'console/users-and-roles', title: 'Users and roles' },
        { kind: 'page', slug: 'console/projects', title: 'Projects' },
        { kind: 'page', slug: 'console/authentication', title: 'Authentication' },
        { kind: 'page', slug: 'console/llm-proxy', title: 'LLM proxy' },
        { kind: 'page', slug: 'console/budgets-and-governance', title: 'Budgets and LLM governance' },
        { kind: 'page', slug: 'console/features-and-configuration', title: 'Features and configuration' },
        { kind: 'page', slug: 'console/branding', title: 'Branding' },
        { kind: 'page', slug: 'console/ai-instructions', title: 'AI instructions' },
        { kind: 'page', slug: 'console/managed-devices', title: 'Managed devices (MDM)' },
        { kind: 'page', slug: 'console/brand-apps', title: "Allow a brand's apps" },
        { kind: 'page', slug: 'console/microsoft-apps', title: 'Microsoft apps (Default app)' },
        { kind: 'page', slug: 'console/secrets', title: 'Secrets' },
        { kind: 'page', slug: 'console/schedules-and-tasks', title: 'Schedules and tasks' },
        { kind: 'page', slug: 'console/app-requests-and-toolkit-types', title: 'App requests and toolkit types' },
        { kind: 'page', slug: 'console/audit-trail', title: 'Audit trail' },
        { kind: 'page', slug: 'console/break-glass', title: 'Break-glass access' },
        { kind: 'page', slug: 'console/agentic-administration', title: 'Agentic administration' },
      ],
    },
    {
      kind: 'group',
      title: 'Administrative roles',
      pages: [
        { kind: 'page', slug: 'console/roles/global-administrator', title: 'Global administrator' },
        { kind: 'page', slug: 'console/roles/platform-administrator', title: 'Platform administrator' },
        { kind: 'page', slug: 'console/roles/llm-manager', title: 'LLM manager' },
        { kind: 'page', slug: 'console/roles/project-administrator', title: 'Project administrator (all projects)' },
        { kind: 'page', slug: 'console/roles/security-auditor', title: 'Security auditor' },
        { kind: 'page', slug: 'console/roles/emergency-access', title: 'Emergency access' },
      ],
    },
    {
      kind: 'group',
      title: 'Enterprise controls',
      pages: [
        { kind: 'page', slug: 'console/enterprise-controls/overview', title: 'Control catalogue' },
        { kind: 'page', slug: 'console/enterprise-controls/shared-responsibility', title: 'Shared responsibility' },
        { kind: 'page', slug: 'console/enterprise-controls/runtime-safety', title: 'Runtime safety' },
        { kind: 'page', slug: 'console/enterprise-controls/content-controls', title: 'Content controls' },
        { kind: 'page', slug: 'console/enterprise-controls/audit-evidence-and-retention', title: 'Audit evidence and retention' },
        { kind: 'page', slug: 'console/enterprise-controls/erasure-and-standing-exceptions', title: 'Erasure and standing exceptions' },
        { kind: 'page', slug: 'console/enterprise-controls/data-protection', title: 'Data protection' },
        { kind: 'page', slug: 'console/enterprise-controls/client-telemetry', title: 'Client telemetry' },
        { kind: 'page', slug: 'console/enterprise-controls/security-signals', title: 'Security signals' },
        { kind: 'page', slug: 'console/enterprise-controls/least-privilege-and-trust', title: 'Least privilege and trust' },
        { kind: 'page', slug: 'console/enterprise-controls/governed-agents', title: 'Governed agents' },
        { kind: 'page', slug: 'console/enterprise-controls/agent-lifecycle', title: 'Agent lifecycle' },
        { kind: 'page', slug: 'console/enterprise-controls/evidence-guide', title: 'Evidence guide for auditors' },
        { kind: 'page', slug: 'console/enterprise-controls/reconstruct-a-run', title: 'Reconstruct an agent run' },
      ],
      groups: [
        {
          kind: 'group',
          title: 'Guardrail adapters',
          pages: [
            {
              kind: 'page',
              slug: 'console/enterprise-controls/guardrail-adapters/azure-content-safety',
              title: 'Azure AI Content Safety',
            },
            {
              kind: 'page',
              slug: 'console/enterprise-controls/guardrail-adapters/bedrock-guardrails',
              title: 'AWS Bedrock Guardrails',
            },
            {
              kind: 'page',
              slug: 'console/enterprise-controls/guardrail-adapters/model-armor',
              title: 'Google Cloud Model Armor',
            },
            {
              kind: 'page',
              slug: 'console/enterprise-controls/guardrail-adapters/llama-guard',
              title: 'Llama Guard',
            },
            {
              kind: 'page',
              slug: 'console/enterprise-controls/guardrail-adapters/presidio',
              title: 'Presidio',
            },
            {
              kind: 'page',
              slug: 'console/enterprise-controls/guardrail-adapters/prompt-injection',
              title: 'Prompt-injection slot',
            },
          ],
        },
      ],
    },
  ],
};
