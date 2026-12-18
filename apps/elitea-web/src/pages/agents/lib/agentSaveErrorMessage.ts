import { applicationServerErrorMessage } from '@/features/agents';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

/**
 * The text of a save banner (the agent create and edit pages). A 4xx is a
 * refusal of what was sent, so its `error` text shows, as the pipeline editor
 * shows it: a 422 (OUTPUT_CONTRACT_INVALID, RUN_CAP_ABOVE_TIER, …), a 400 soul
 * or avatar pack refusal (ADR-0050), any other coded 400. Issue 4110: an
 * avatar pack refusal used to show only the fallback, so the person could not
 * tell why the save failed. A 5xx, a network failure or a 4xx whose body
 * says nothing readable shows `fallback`: a 5xx body is a diagnostic, not
 * advice. The support reference shows beside the banner (`EditApplicationNotices`).
 */
export function agentSaveErrorMessage(error: unknown, fallback: string): string {
  if (isInstalledRefusal(error)) {
    return t(
      'pages.agents.origin.saveRefused',
      'This agent is installed from the Marketplace. Its definition is read-only. Fork it to change the definition.',
    );
  }
  return isActionableRefusal(error) ? applicationServerErrorMessage(error, fallback) : fallback;
}

/** The `error` key of an installed-agent refusal (ADR-0051): the definition is the listing version's and cannot be saved. */
function errorCode(body: unknown): unknown {
  return typeof body === 'object' && body !== null ? (body as Record<string, unknown>)['error'] : undefined;
}

function isInstalledRefusal(error: unknown): boolean {
  return (
    error instanceof EliteaApiError &&
    error.failure.kind === 'http' &&
    error.failure.status === 409 &&
    errorCode(error.failure.body) === 'installed_definition_read_only'
  );
}

function isActionableRefusal(error: unknown): boolean {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http') return false;
  return error.failure.status >= 400 && error.failure.status < 500;
}

/** A save refused for one run cap (422 RUN_CAP_ABOVE_TIER or RUN_CAP_INVALID): the `meta.run_caps` key and the server's text. */
export interface RunCapRefusalText {
  readonly cap: string;
  readonly message: string;
}

const RUN_CAP_CODES: ReadonlySet<string> = new Set(['RUN_CAP_ABOVE_TIER', 'RUN_CAP_INVALID']);

/**
 * The run cap a save refusal names (`cap: max_tool_calls`), so the Run caps
 * section shows the server's text under that field; `undefined` for any other
 * failure, which only the banner reports.
 */
export function runCapRefusal(error: unknown): RunCapRefusalText | undefined {
  if (!(error instanceof EliteaApiError) || error.failure.kind !== 'http' || error.failure.status !== 422) return undefined;
  const body = error.failure.body;
  if (typeof body !== 'object' || body === null) return undefined;
  const { code, cap, error: message } = body as Record<string, unknown>;
  if (typeof code !== 'string' || !RUN_CAP_CODES.has(code) || typeof cap !== 'string') return undefined;
  return { cap, message: typeof message === 'string' && message !== '' ? message : code };
}
