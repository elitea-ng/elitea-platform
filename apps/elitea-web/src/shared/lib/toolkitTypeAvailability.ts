/**
 * Whether the deployment's agent worker can run a toolkit TYPE, read from the
 * server's toolkit type catalogue (GET `/elitea_core/toolkits/prompt_lib/{projectId}`).
 *
 * The server is the one source: `type_catalogue.go` writes `metadata.unavailable`
 * and `metadata.unavailable_reason` onto every type the worker capability
 * snapshot does not list, built-in SDK types and provider types alike
 * (`provider_capability.go`, #3982). Nothing here names a type, so a type the
 * worker learns to run (the DeepWiki/Inventory bridge, #3992) loses its mark
 * the moment the server stops sending it.
 *
 * It lives in `shared/` because four slices need the same answer (the agent
 * toolkit picker, the agent tool card, the chat "+" menu, the chat participant
 * list) and `entities/toolkit`'s public API is at its export budget.
 */
import { t } from '@/shared/i18n';

function metadataOf(schema: unknown): Readonly<Record<string, unknown>> | undefined {
  if (typeof schema !== 'object' || schema === null) return undefined;
  const metadata = (schema as Readonly<Record<string, unknown>>)['metadata'];
  return typeof metadata === 'object' && metadata !== null ? (metadata as Readonly<Record<string, unknown>>) : undefined;
}

/**
 * The sentence to show for a toolkit whose type the worker cannot run, or
 * `undefined` when it can (or when the catalogue has not loaded, or does not
 * know the type: absence is never read as "unavailable").
 *
 * `unavailable` is the gate; the reason only explains it, so a verdict without
 * a sentence still gates, with a generic line.
 */
export function toolkitTypeUnavailableReason(
  schemas: Readonly<Record<string, unknown>> | undefined,
  toolkitType: string | undefined,
): string | undefined {
  if (schemas === undefined || toolkitType === undefined || toolkitType === '') return undefined;
  const metadata = metadataOf(schemas[toolkitType]);
  if (metadata?.['unavailable'] !== true) return undefined;
  const reason = metadata['unavailable_reason'];
  return typeof reason === 'string' && reason.trim() !== ''
    ? reason
    : t('shared.toolkitTypeAvailability.unavailable', 'This toolkit is not available on this deployment.');
}
