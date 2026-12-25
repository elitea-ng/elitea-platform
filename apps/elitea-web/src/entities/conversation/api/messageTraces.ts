import { eliteaFetch } from '@/shared/api/generated/mutator';
import type { MessageTraceStep } from '@/shared/api/generated/model';
import { unwrapList } from '@/shared/api/unwrap';
import { hasId, idOrNone, parseObjectId, type ChatId, type ProjectId } from '@elitea/client-core/ids';

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null ? value as Record<string, unknown> : undefined;
}

function messageRows(payload: unknown): readonly unknown[] | undefined {
  try { return unwrapList<unknown>(payload, 'conversation.messageList'); }
  catch { return undefined; } // Keep invalid-envelope handling at the existing caller boundary.
}

async function fetchTracePage(projectId: ProjectId, conversationId: ChatId, groupIds: readonly string[], offset: number, signal?: AbortSignal): Promise<MessageTraceStep[]> {
  const query = new URLSearchParams({ message_group_ids: groupIds.join(','), limit: '500', offset: String(offset) });
  const response = await eliteaFetch<{ data: { rows: MessageTraceStep[] } }>(
    `/elitea_core/message_traces/prompt_lib/${String(projectId)}/${String(conversationId)}?${query.toString()}`,
    signal ? { signal } : {},
  );
  return response.data.rows;
}

// The trace routes take the conversation that the message rows name.
function traceConversationIdentity(rows: readonly unknown[], requested: string): ChatId | undefined {
  const parsed = rows.map(row => record(row)?.['conversation_id']).filter(id => id != null).map(parseObjectId);
  const ids = [...new Set(parsed)];
  if (ids.length > 1) return undefined;
  return (ids.length === 1 ? ids[0] : parseObjectId(requested)) ?? undefined;
}

/** Read light summaries for this message page. Heavy detail stays behind the step endpoint. */
export async function attachMessageTraces(payload: unknown, projectId: ProjectId, conversationId: ChatId, signal?: AbortSignal): Promise<unknown> {
  const rows = messageRows(payload);
  if (!rows) return payload;
  const ids = [...new Set(rows.map(row => idOrNone(record(row)?.['id'])).filter(hasId))];
  if (ids.length === 0) return payload;
  const byGroup = new Map<string, MessageTraceStep[]>();
  const traceConversationId = traceConversationIdentity(rows, conversationId);
  let failed = false;
  try {
    if (traceConversationId === undefined) {
      throw new Error('The message page has no unique conversation id.');
    }
    await collectTracePages(projectId, traceConversationId, ids, byGroup, signal);
  } catch (error) {
    if (signal?.aborted) throw error;
    failed = true;
  }
  return enrichPayload(payload, rows, byGroup, String(projectId), String(traceConversationId ?? conversationId), failed);
}

async function collectTracePages(projectId: ProjectId, traceConversationId: ChatId, ids: readonly string[], byGroup: Map<string, MessageTraceStep[]>, signal?: AbortSignal): Promise<void> {
    for (let start = 0; start < ids.length; start += 200) {
      const groupIds = ids.slice(start, start + 200);
      for (let offset = 0; ; offset += 500) {
        const steps = await fetchTracePage(projectId, traceConversationId, groupIds, offset, signal);
        for (const step of steps) {
          if (!groupIds.includes(step.message_group_id)) continue;
          const group = byGroup.get(step.message_group_id) ?? [];
          group.push(step);
          byGroup.set(step.message_group_id, group);
        }
        if (steps.length < 500) break;
      }
    }
}

function enrichPayload(payload: unknown, rows: readonly unknown[], byGroup: ReadonlyMap<string, MessageTraceStep[]>, projectId: string, conversationId: string, failed: boolean): unknown {
  const enriched = rows.map(row => {
    const value = record(row);
    const id = idOrNone(value?.['id']);
    const steps = (id === undefined ? undefined : byGroup.get(id)) ?? [];
    if (!value || id === undefined || (!failed && steps.length === 0)) return row;
    return { ...value, persisted_trace: { projectId: String(projectId), conversationId: String(conversationId), messageGroupId: id, steps, failed } };
  });
  if (Array.isArray(payload)) return enriched;
  const envelope = record(payload) ?? {};
  return { ...envelope, [Array.isArray(envelope['items']) ? 'items' : 'rows']: enriched };
}
