/**
 * Build-time only: `vite.config.ts` uses this to leave the main app's texts
 * out of the console. Nothing in the running app imports it.
 *
 * `en.json` is one file for every build target and ships in the initial set,
 * so each string of the main app was also initial bytes of the console,
 * which never shows it. Measured 2026-12-24: about half of the catalogue is
 * out of reach of the admin entry, and the console was at 512.7 of 512 KiB
 * gzip because of strings of the agent and pipeline editors.
 *
 * Only the largest groups are listed. A group that is not listed still ships,
 * so forgetting one costs bytes and never a text. The other direction is
 * checked: `omittedPrefixIn` reads every module of the admin build, and the
 * build fails when one names a group that is left out.
 */
export const ADMIN_OMITTED_PREFIXES = [
  'entities.inboundWebhook',
  'features.agentEvaluation',
  'features.agentWorkforce',
  'features.agents',
  'features.chatMessages',
  'features.toolkits',
  'pages.agents',
  'pages.pipelines',
  'pipelines.flowEditor',
  'pipelines.graphExtensions',
] as const;

/**
 * The console's own texts. `pages.admin` is a third of the bytes of a
 * language (measured 2026-12-28: 89 of 267 KiB gzip in `ru`), and no module
 * of the main app or the desktop client names it, so their builds leave it
 * out of `en.json` and of every language file. The console is the one entry
 * that loads it. The same check as above fails a build that names it.
 */
export const APP_OMITTED_PREFIXES = [
  'pages.admin.access',
  'pages.admin.accessDenied',
  'pages.admin.accessHistory',
  'pages.admin.accessLink',
  'pages.admin.adoptModels',
  'pages.admin.agentGovernance',
  'pages.admin.agentIdentities',
  'pages.admin.agentMandates',
  'pages.admin.agentPlan',
  'pages.admin.agentPlanSlot',
  'pages.admin.agentPolicies',
  'pages.admin.agentRegistry',
  'pages.admin.appRequests',
  'pages.admin.assistant',
  'pages.admin.branding',
  'pages.admin.breakGlass',
  'pages.admin.budgets',
  'pages.admin.clientApplications',
  'pages.admin.configuration',
  'pages.admin.connectorRequests',
  'pages.admin.console',
  'pages.admin.credentialGovernance',
  'pages.admin.credentialGrants',
  'pages.admin.credentialInventory',
  'pages.admin.criticalReplay',
  'pages.admin.dangerous',
  'pages.admin.delegationReview',
  'pages.admin.email',
  'pages.admin.features',
  'pages.admin.governance',
  'pages.admin.home',
  'pages.admin.identityProviders',
  'pages.admin.identityTrust',
  'pages.admin.itemDenied',
  'pages.admin.killSwitch',
  'pages.admin.llmLogs',
  'pages.admin.llmProviders',
  'pages.admin.llmProxy',
  'pages.admin.mcpServers',
  'pages.admin.microsoftApps',
  'pages.admin.nativeClients',
  'pages.admin.nav',
  'pages.admin.noAccess',
  'pages.admin.pager',
  'pages.admin.palette',
  'pages.admin.permissionTrimming',
  'pages.admin.platformDefault',
  'pages.admin.platformModels',
  'pages.admin.projectActivity',
  'pages.admin.projects',
  'pages.admin.providersModels',
  'pages.admin.retention',
  'pages.admin.roles',
  'pages.admin.schedules',
  'pages.admin.schedulesTasks',
  'pages.admin.scimClients',
  'pages.admin.scimGroups',
  'pages.admin.secrets',
  'pages.admin.securityRoutes',
  'pages.admin.securityRules',
  'pages.admin.serviceDescriptors',
  'pages.admin.signIn',
  'pages.admin.tasks',
  'pages.admin.toolkitSettings',
  'pages.admin.toolkitTargets',
  'pages.admin.toolkitTypes',
  'pages.admin.unavailable',
  'pages.admin.users',
  'pages.admin.webProviders',
  'pages.admin.workerEgress',
] as const;

/** The groups a build leaves out of its catalogue: the console's, or the main app's. */
export function omittedPrefixesFor(mode: string): readonly string[] {
  return mode === 'admin' ? ADMIN_OMITTED_PREFIXES : APP_OMITTED_PREFIXES;
}

/** The catalogue without the keys under `prefixes`. */
export function omitPrefixes(
  flat: Readonly<Record<string, string>>,
  prefixes: readonly string[],
): Record<string, string> {
  return Object.fromEntries(
    Object.entries(flat).filter(([key]) => !prefixes.some((prefix) => key.startsWith(`${prefix}.`))),
  );
}

/** A line that is only a comment, or the inside of a block comment. */
const COMMENT_LINE = /^\s*(?:\/\/|\/\*|\*)/;

/**
 * The first of `prefixes` that `code` names in a string: `'features.agents.x'`,
 * a template that starts with it, or the bare prefix a key is built from.
 * Comment lines do not count: they often quote a key of another page.
 */
export function omittedPrefixIn(code: string, prefixes: readonly string[]): string | undefined {
  const named = prefixes.filter((prefix) => code.includes(prefix));
  if (named.length === 0) return undefined;
  const statements = code
    .split('\n')
    .filter((line) => !COMMENT_LINE.test(line))
    .join('\n');
  return named.find((prefix) => new RegExp(`['"\`]${prefix.replaceAll('.', '\\.')}(?![A-Za-z0-9_])`).test(statements));
}
