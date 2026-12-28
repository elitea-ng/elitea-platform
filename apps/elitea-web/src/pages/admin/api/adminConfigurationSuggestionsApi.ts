/**
 * The suggestion pickers of the Configuration fields (`GET
 * /console/plugin_config_suggestions/console/{source}`), split out of
 * `./adminConfigurationApi.ts` for the file-size gate.
 */
import { useQuery } from '@tanstack/react-query';

import { eliteaFetch } from '@/shared/api/generated/mutator';
import { unwrapBody } from '@/shared/api/unwrap';
import { CONSOLE_MODE } from '@/shared/config/consoleBase';

const ADMIN_MODE = CONSOLE_MODE;

/**
 * `GET /console/plugin_config_suggestions/console/{source}`.
 *
 * The pickers behind the Guardrails fields. The endpoint answers
 * `{values, labels}`; only `values` is read here, because for both toolkit
 * sources the identifier IS the display text and the server sends `labels`
 * empty rather than inventing prettified names.
 *
 * ## Why a failure is not surfaced as an error
 *
 * Every control that uses these is FREE-SOLO: the operator can type a toolkit or
 * tool name the registry does not know, and must be able to — `blocked_tools`
 * legitimately names types the pinned snapshot does not declare, and
 * `sensitive_tools` uses the `*` wildcard, which is not a toolkit name at all.
 * So a 501 or a network fault degrades to "no suggestions", never to a blocked
 * field. `retry: false` keeps a deployment whose registry is unwired from
 * re-asking on every keystroke-driven remount.
 */
function suggestionsUrl(source: string, toolkit?: string): string {
  const base = `/console/plugin_config_suggestions/${ADMIN_MODE}/${encodeURIComponent(source)}`;
  return toolkit === undefined ? base : `${base}?toolkit=${encodeURIComponent(toolkit)}`;
}

async function fetchSuggestions(source: string, toolkit?: string): Promise<readonly string[]> {
  const body = unwrapBody(await eliteaFetch<unknown>(suggestionsUrl(source, toolkit))) as
    | { values?: unknown }
    | undefined;
  const values = body?.values;
  if (!Array.isArray(values)) return [];
  return values.filter((entry): entry is string => typeof entry === 'string');
}

/** Suggestions for a source that takes no parameter (`toolkit_names`, `projects`). */
export function useConfigSuggestions(source: string | undefined): readonly string[] {
  const query = useQuery({
    queryKey: ['admin', 'configuration', 'suggestions', source ?? ''],
    enabled: source !== undefined && source !== '',
    retry: false,
    staleTime: 5 * 60 * 1000,
    queryFn: async () => fetchSuggestions(source ?? ''),
  });
  return query.data ?? [];
}

/**
 * Suggestions for `toolkit_tools`, which is scoped to one toolkit.
 *
 * Disabled while the toolkit is blank or is the `*` wildcard: there is no such
 * toolkit to enumerate tools for, and asking would spend a request to be told an
 * empty list. The wildcard row therefore offers no tool suggestions, which is
 * honest — a wildcard entry applies to every toolkit, so no single toolkit's
 * tool list is the right one to offer.
 */
export function useToolkitToolSuggestions(
  source: string | undefined,
  toolkit: string,
): readonly string[] {
  const trimmed = toolkit.trim();
  const query = useQuery({
    queryKey: ['admin', 'configuration', 'suggestions', source ?? '', trimmed],
    enabled: source !== undefined && source !== '' && trimmed !== '' && trimmed !== '*',
    retry: false,
    staleTime: 5 * 60 * 1000,
    queryFn: async () => fetchSuggestions(source ?? '', trimmed),
  });
  return query.data ?? [];
}
