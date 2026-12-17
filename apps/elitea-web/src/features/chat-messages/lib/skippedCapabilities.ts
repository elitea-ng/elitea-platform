/**
 * What a turn was configured with but could not serve: the parsing and the
 * #3931 called-tool filter live in `@elitea/client-core/stream` (mobile shows
 * the same notice, #4044); this file adds what reads web's message shapes.
 */
import {
  parseSkippedCapabilities,
  type CalledTool,
  type SkippedCapabilities,
} from '@elitea/client-core/stream';

import type { ChatMessage } from './convertMessagesToChatHistory.types';

export {
  parseSkippedCapabilities,
  withoutUncalledTools,
  type SkippedCapabilities,
  type SkippedCapability,
} from '@elitea/client-core/stream';

/** The turn's skipped capabilities: the live final frame first, the persisted copy otherwise. */
export function skippedCapabilitiesOf(message: Pick<ChatMessage, 'responseMetadata' | 'skippedCapabilities'>): SkippedCapabilities {
  const live = parseSkippedCapabilities(message.responseMetadata?.['skipped_capabilities']);
  return live.items.length > 0 ? live : parseSkippedCapabilities(message.skippedCapabilities);
}

function textOf(value: unknown): string | undefined {
  return typeof value === 'string' && value.trim() !== '' ? value : undefined;
}

function recordOf(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

/**
 * The turn's tool calls: the live or rebuilt actions, and the persisted trace
 * steps a reloaded reply may carry instead of actions.
 */
export function calledToolsOf(actions: readonly unknown[], persistedTrace: unknown): readonly CalledTool[] {
  const calls: CalledTool[] = [];
  for (const raw of actions) {
    const action = recordOf(raw);
    const name = textOf(action?.['name']);
    if (!action || !name || (action['type'] !== undefined && action['type'] !== 'tool')) continue;
    calls.push({ name, toolkit: textOf(recordOf(action['toolMeta'])?.['toolkit_name']) });
  }
  const steps = recordOf(persistedTrace)?.['steps'];
  for (const raw of Array.isArray(steps) ? (steps as readonly unknown[]) : []) {
    const step = recordOf(raw);
    const name = textOf(step?.['tool_name']);
    if (!step || !name || step['kind'] !== 'tool_call') continue;
    calls.push({ name, toolkit: textOf(recordOf(recordOf(step['attrs'])?.['metadata'])?.['toolkit_name']) });
  }
  return calls;
}
