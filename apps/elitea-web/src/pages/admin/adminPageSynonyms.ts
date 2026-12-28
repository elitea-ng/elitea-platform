/**
 * The plain words that find a console page besides its name (issue 4615):
 * "invite" finds Users, "SSO" finds Identity providers, "stop" the Kill switch.
 *
 * One line per page, keyed by the server's item id, translated with the page's
 * label. A line is a short list of words or phrases; the palette matches a
 * query against the label and these words together
 * (`./adminPaletteMatch.ts`). A page with no line here is still found by its
 * name, and `adminConsoleLabels.test.ts` fails on a page without one.
 */
import { t } from '@/shared/i18n';

/** The separators of a synonym list: Latin, fullwidth, ideographic and Arabic commas. */
const SEPARATOR = /[,，、،؛;]\s*/u;

/** The synonym lines, by item id, in the language of the page. */
export function pageSynonymLines(): Readonly<Record<string, string>> {
  return {
    users: t('pages.admin.console.synonyms.users', 'invite, add user, new user, accounts, people'),
    access: t('pages.admin.console.synonyms.access', 'roles, permissions, administrators, tokens'),
    'identity-providers': t('pages.admin.console.synonyms.identity-providers', 'SSO, login, sign in, single sign-on, OIDC'),
    scim: t('pages.admin.console.synonyms.scim', 'provisioning, directory, user sync, groups'),
    projects: t('pages.admin.console.synonyms.projects', 'workspaces, teams, new project'),
    'app-requests': t('pages.admin.console.synonyms.app-requests', 'approve project, approve app, moderation, new project request'),
    'providers-models': t('pages.admin.console.synonyms.providers-models', 'connections, API keys, endpoints, add model'),
    'models-pricing': t('pages.admin.console.synonyms.models-pricing', 'price, cost, rates, per token'),
    'tool-prices': t('pages.admin.console.synonyms.tool-prices', 'tool cost, price, billing, tools'),
    usage: t('pages.admin.console.synonyms.usage', 'spend, cost, consumption, reports, status'),
    logs: t('pages.admin.console.synonyms.logs', 'requests, calls, history, model calls'),
    'llm-governance': t('pages.admin.console.synonyms.llm-governance', 'limits, rate limit, guardrails, allowlist, quota'),
    'budgets-alerts': t('pages.admin.console.synonyms.budgets-alerts', 'budget, spending limit, cost alert, cap'),
    'agent-registry': t('pages.admin.console.synonyms.agent-registry', 'agents, identities, grants, mandates'),
    'connector-requests': t('pages.admin.console.synonyms.connector-requests', 'connectors, approve connector, connection requests'),
    'delegation-review': t('pages.admin.console.synonyms.delegation-review', 'delegation, hand over, second approver, review'),
    toolkits: t('pages.admin.console.synonyms.toolkits', 'tools, toolkit types, integrations'),
    'credential-inventory': t('pages.admin.console.synonyms.credential-inventory', 'agent keys, secrets, permission trimming, least privilege'),
    'kill-switch': t('pages.admin.console.synonyms.kill-switch', 'stop, stop agents, halt, emergency, pause'),
    'agent-policies': t('pages.admin.console.synonyms.agent-policies', 'restrictions, sandbox, web search, code execution, tool approval'),
    'security-signals': t('pages.admin.console.synonyms.security-signals', 'alerts, incidents, threats, SIEM, abuse'),
    'audit-trail': t('pages.admin.console.synonyms.audit-trail', 'audit log, who did what, changes, access history'),
    'break-glass': t('pages.admin.console.synonyms.break-glass', 'emergency access, elevation, temporary admin, urgent access'),
    'data-retention': t('pages.admin.console.synonyms.data-retention', 'delete old data, purge, keep, how long, privacy'),
    configuration: t('pages.admin.console.synonyms.configuration', 'settings, features, options, switches'),
    branding: t('pages.admin.console.synonyms.branding', 'logo, colors, theme, appearance'),
    email: t('pages.admin.console.synonyms.email', 'SMTP, mail, notifications, sender'),
    'platform-texts': t('pages.admin.console.synonyms.platform-texts', 'prompts, AI instructions, service prompts, sender name, toast, display settings, environment'),
    'schedules-tasks': t('pages.admin.console.synonyms.schedules-tasks', 'cron, jobs, scheduled, background tasks'),
    'service-descriptors': t('pages.admin.console.synonyms.service-descriptors', 'services, definitions, descriptors'),
    secrets: t('pages.admin.console.synonyms.secrets', 'passwords, keys, vault, credentials'),
    'client-applications': t('pages.admin.console.synonyms.client-applications', 'desktop, mobile, apps, updates, clients'),
  };
}

/** The words of one page's synonyms. */
export function pageSynonyms(itemId: string, lines: Readonly<Record<string, string>> = pageSynonymLines()): readonly string[] {
  return (lines[itemId] ?? '')
    .split(SEPARATOR)
    .map((word) => word.trim())
    .filter((word) => word !== '');
}
