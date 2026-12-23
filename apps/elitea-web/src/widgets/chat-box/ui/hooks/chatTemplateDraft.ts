/**
 * One chat per template, not one per click (issue 4237).
 *
 * A "New chat" click with a default template creates the conversation on the server at once, so clicking and leaving
 * would leave an empty chat each time. This module keeps, per project and per tab (session storage, so it survives a
 * reload), the chat the person last got from the template, and answers it again while it is still untouched:
 *
 * - it has no message, still has the name it was made with, and holds exactly the participants the template put there
 *   (a participant added or removed by hand makes it the person's chat, and it is never reused);
 * - the default template is the same version (id and `updated_at`); a changed template makes a new chat.
 *
 * A second click while the first chat is still being filled joins it: one start per project runs at a time, and every
 * click gets its outcome. Nothing here deletes a conversation. Another tab or device keeps its own record.
 */
import type { ChatTemplate } from '@/entities/chat-template';
import { createStorage } from '@/shared/lib/storage';

import type { ChatTemplateOutcome } from './applyChatTemplate';
import type { CreatedConversation } from './useAddEntityParticipant.helpers';

/** What the server says of a conversation, as far as this module reads it. */
interface DraftConversationRead {
  readonly name?: string | undefined;
  readonly participants?: readonly { readonly id?: unknown }[] | undefined;
  readonly message_groups?: readonly unknown[] | undefined;
  readonly message_count?: number | undefined;
}

export interface DraftRuntime {
  /** Makes the conversation from the template: creates it and adds the participants. */
  readonly apply: () => Promise<ChatTemplateOutcome>;
  /** Reads a conversation (one message at most); rejects when it cannot be read. */
  readonly read: (conversation: CreatedConversation) => Promise<DraftConversationRead>;
}

interface DraftRecord {
  readonly conversation: CreatedConversation;
  readonly name: string;
  readonly participantIds: readonly string[];
  readonly templateId: number;
  readonly templateUpdatedAt: string;
}

const KEY_PREFIX = 'chat-template-draft.';

function load(project: string): DraftRecord | undefined {
  try {
    return createStorage('session').getJSON<DraftRecord>(KEY_PREFIX + project) ?? undefined;
  } catch {
    return undefined;
  }
}

function store(project: string, record: DraftRecord | undefined): void {
  try {
    if (record === undefined) createStorage('session').remove(KEY_PREFIX + project);
    else createStorage('session').setJSON(KEY_PREFIX + project, record);
  } catch {
    // Storage that cannot be written only means no reuse.
  }
}

const idsOf = (read: DraftConversationRead): string[] => (read.participants ?? []).map((participant) => String(participant.id)).sort();
/** A chat whose messages cannot be told apart from none (the read carried neither field) counts as having one: it is never reused. */
const hasMessage = (read: DraftConversationRead): boolean =>
  (read.message_count ?? 0) > 0 || read.message_groups === undefined || read.message_groups.length > 0;

/** The record's conversation when it is still the untouched chat of this version of the template. */
async function untouched(project: string, template: ChatTemplate, runtime: DraftRuntime): Promise<CreatedConversation | undefined> {
  const record = load(project);
  if (record === undefined) return undefined;
  if (record.templateId === template.id && record.templateUpdatedAt === template.updated_at) {
    try {
      const read = await runtime.read(record.conversation);
      const same = idsOf(read).join(',') === [...record.participantIds].sort().join(',');
      if (!hasMessage(read) && read.name === record.name && same) return record.conversation;
    } catch {
      // Gone or unreadable: a new chat.
    }
  }
  store(project, undefined);
  return undefined;
}

/** Remembers the chat the template just made, as the server now holds it. */
async function remember(project: string, template: ChatTemplate, created: CreatedConversation, runtime: DraftRuntime): Promise<void> {
  try {
    const read = await runtime.read(created);
    store(project, {
      conversation: created,
      name: read.name ?? '',
      participantIds: idsOf(read),
      templateId: template.id,
      templateUpdatedAt: template.updated_at,
    });
  } catch {
    store(project, undefined);
  }
}

const running = new Map<string, Promise<ChatTemplateOutcome>>();

/** The chat a "New chat" click opens from `template`: the one being made, the untouched one from before, or a new one. */
export function startFromTemplate(project: string, template: ChatTemplate, runtime: DraftRuntime): Promise<ChatTemplateOutcome> {
  const joined = running.get(project);
  if (joined !== undefined) return joined;
  const start = (async (): Promise<ChatTemplateOutcome> => {
    const again = await untouched(project, template, runtime);
    if (again !== undefined) return { created: again, skipped: [] };
    const outcome = await runtime.apply();
    if (outcome.created !== undefined) await remember(project, template, outcome.created, runtime);
    return outcome;
  })().finally(() => { running.delete(project); });
  running.set(project, start);
  return start;
}
