/**
 * Build-time only: `vite.config.ts` uses this to leave the main app's texts
 * out of the admin console. Nothing in the running app imports it.
 *
 * `en.json` is one file for every build target and ships in the initial set,
 * so each string of the main app was also initial bytes of the admin console,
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
