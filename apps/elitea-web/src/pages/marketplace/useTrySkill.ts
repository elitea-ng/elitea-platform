/**
 * **Try** a skill (ADR-0051 amendment 1, A1.3): a new conversation with that one skill pinned, opened in the chat.
 *
 * It is a plain conversation: the skill is a conversation skill (ADR-0050 amendment 1), applied to whichever model
 * or agent answers, through the worker's own skill loading. There is no skill runner. A skill from a listing that is
 * not in the project is pinned by reference, so nothing is forked; it is untrusted, and the chat's Skills section
 * says so. The conversation carries `meta.origin = "skill_try"`.
 *
 * It opens on the project's default model and no tools (A1.3), so the first message just works. The default is
 * resolved as the new-chat screen resolves it: the model marked `default`, else the first the project can run. The
 * model rides on the conversation's model responder (the `dummy` participant's `llm_settings`), exactly as a chat
 * started from the composer carries it: Main answers a turn there and refuses one addressed to an `llm` participant.
 *
 * Issue 3360: with no model to start on (none in the project, or the catalogue could not be read) no conversation is
 * created, because it could not answer its first message; the caller shows why instead.
 */
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useNavigate } from '@tanstack/react-router';

import { conversationSkillKeys } from '@/entities/conversation-skill';
import { listModels, type ConfigModel } from '@/shared/api/configurationsApi';
import { pinConversationSkill } from '@/shared/api/generated/chat/chat';
import { eliteaFetch } from '@/shared/api/generated/mutator';
import type { PinConversationSkillRequest } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { ChatParticipantType } from '@/shared/lib/chat';
import { useSelectedProjectId } from '@/pages/skills/lib/useSelectedProjectId';

const JSON_HEADERS = { 'Content-Type': 'application/json' } as const;

interface TrySkillTarget {
  readonly name: string;
  /** What to pin: a project skill, or a listing version by reference. */
  readonly pin: PinConversationSkillRequest;
  /** `try` (the default) is the labelled preview; `use` is a plain new chat that carries the skill (A1.4). */
  readonly kind?: 'try' | 'use';
}

export interface TrySkill {
  /** Starts the conversation for one skill; undefined while no project is selected. */
  readonly start: ((target: TrySkillTarget) => void) | undefined;
  readonly isStarting: boolean;
  readonly isError: boolean;
  /** What the reader is told when the start failed: why, and what to do. Undefined when it did not fail. */
  readonly errorMessage: string | undefined;
  /** Clears the failure, for a toast's close. */
  readonly dismissError: () => void;
}

/** The project has no model a Try could start on (issue 3360). */
class NoModelForTryError extends Error {
  constructor() {
    super('No model is available to start the chat on');
    this.name = 'NoModelForTryError';
  }
}

/** The sentence a failed start shows. */
export function trySkillErrorMessage(error: unknown): string {
  if (error instanceof NoModelForTryError) {
    return t('skills.try.noModel', 'No model is available in this project, so the chat was not started. Ask an administrator to share a model with this project, then try again.');
  }
  return t('skills.try.failed', 'The chat could not be started. Try again.');
}

/** The model the new-chat screen starts on: the one marked default, else the first. */
export function resolveDefaultModel(items: readonly ConfigModel[]): ConfigModel | undefined {
  return items.find((model) => model.default === true) ?? items[0];
}

/**
 * The participant a Try starts on: the conversation's model responder carrying the default model and the project
 * it lives in (a shared one is not the chat's). A `llm` participant is not something Main runs a turn for.
 */
export function modelParticipant(model: ConfigModel): Record<string, unknown> {
  return {
    entity_name: ChatParticipantType.Dummy,
    entity_meta: {},
    entity_settings: { llm_settings: { model_name: model.name, model_project_id: Number(model.project_id) } },
  };
}

/** The default model's participant. Throws `NoModelForTryError` when there is none, or the catalogue cannot be read. */
async function defaultParticipants(project: string): Promise<readonly Record<string, unknown>[]> {
  let model: ConfigModel | undefined;
  try {
    model = resolveDefaultModel((await listModels({ projectId: project, include_shared: true })).items);
  } catch (error) {
    // A failed read (403, timeout) is treated as no model: either way the chat could not answer.
    console.warn('[useTrySkill] the model catalogue could not be read; the Try is not started', error);
  }
  if (model === undefined) throw new NoModelForTryError();
  return [modelParticipant(model)];
}

/** Every entry point of a skill shares this one starter; each `start` names its own skill. */
export function useTrySkill(): TrySkill {
  const projectId = useSelectedProjectId();
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const mutation = useMutation({
    mutationFn: async ({ project, target }: { readonly project: string; readonly target: TrySkillTarget }): Promise<string> => {
      // Resolved first: with no model there is nothing to create (issue 3360).
      const participants = await defaultParticipants(project);
      const created = await eliteaFetch<{ data: { readonly id?: string | number } }>(
        `/elitea_core/conversations/prompt_lib/${project}`,
        {
          method: 'POST',
          body: JSON.stringify({
            name: target.kind === 'use' ? target.name : t('skills.try.name', 'Try: {{name}}', { name: target.name }),
            participants,
            ...(target.kind === 'use' ? {} : { meta: { origin: 'skill_try' } }),
          }),
          headers: JSON_HEADERS,
        },
      );
      const conversationId = created.data.id;
      if (conversationId === undefined) throw new Error('The conversation was not created');
      try {
        await pinConversationSkill(project, String(conversationId), target.pin);
      } catch (error) {
        // The listing may have been yanked since the page loaded: do not leave an empty "Try" conversation behind.
        await eliteaFetch(`/elitea_core/conversation/prompt_lib/${project}/${String(conversationId)}`, { method: 'DELETE' }).catch(() => undefined);
        throw error;
      }
      return String(conversationId);
    },
    onSuccess: (conversationId) => {
      void queryClient.invalidateQueries({ queryKey: ['folder', 'list'] });
      if (projectId !== undefined) void queryClient.invalidateQueries({ queryKey: conversationSkillKeys.all(projectId) });
      void navigate({ to: '/chat/$conversationId', params: { conversationId } });
    },
  });

  return {
    start: projectId === undefined ? undefined : (target) => mutation.mutate({ project: projectId, target }),
    isStarting: mutation.isPending,
    isError: mutation.isError,
    errorMessage: mutation.isError ? trySkillErrorMessage(mutation.error) : undefined,
    dismissError: () => mutation.reset(),
  };
}
