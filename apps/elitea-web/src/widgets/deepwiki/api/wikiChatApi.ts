/**
 * The two provider calls one chat turn makes, as plain async functions.
 *
 * NOT the generated hooks, and the distinction is not stylistic. `orval.config.ts`
 * sets `override.query.useQuery: true`, so EVERY generated operation becomes a
 * query hook — `useInvokeDeepWikiTool` included. Calling that would fire the
 * POST as a query: on mount, again on refocus, and again on reconnect. A
 * question would be asked several times and billed several times, and the
 * screen would look fine. `wikiChatApi.test.ts` asserts this module imports the
 * function and not the hook.
 *
 * That is the house convention rather than a DeepWiki defect — every feature
 * hand-wraps `eliteaFetch` in its own mutation, and
 * `features/settings/api/ai-configuration/api.ts` is the pattern.
 */
import {
  cancelDeepWikiInvocation,
  getDeepWikiInvocation,
  invokeDeepWikiTool,
} from '@/shared/api/generated/deepwiki/deepwiki';
import { serverErrorOf } from '@/shared/api/serverErrorMessage';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { invocationIdFrom } from '@/entities/provider-run';
import type { ChatInvocationPoll, ChatInvokeInput } from '@/features/wiki-chat';
import { wireId, type ProjectId, type ToolkitId } from '@elitea/client-core/ids';

/** elitea-main's refusal of a tool-level model outside the catalogue (providerhost/material). */
const MODEL_REFUSAL = /^model not available/i;

/** What the drawer knows about the toolkit it is asking. */
export interface WikiChatTarget {
  readonly projectId: ProjectId;
  readonly toolkitId: ToolkitId;
  readonly toolkitName: string;
  readonly toolkitType: string;
  readonly settings: Readonly<Record<string, unknown>>;
  readonly repoIdentifierOverride?: string | undefined;
  readonly analysisKeyOverride?: string | undefined;
  /**
   * The wiki version the reader has OPEN. It pins an attachment: the provider
   * resolves `context_paths` against this version's manifest and refuses a
   * page that is not published there, so a question asked against the version
   * on screen cannot be answered from a newer one that landed mid-read.
   */
  readonly wikiVersionId?: string | undefined;
  /**
   * Wiki page IDS attached to the next question. Never page text: the bodies
   * are resolved server-side from this project's own artifacts, which is what
   * keeps the browser from being able to choose what the server reads.
   */
  readonly contextPaths?: readonly string[] | undefined;
  /**
   * Small text files the reader attached to the next question (#873). The
   * OPPOSITE of `contextPaths`: this carries CONTENT, already read off the
   * reader's own machine by `WikiFileAttach` — there is nothing on the
   * server for the client to name here, so there is no identifier to send.
   */
  readonly attachments?: readonly { readonly name: string; readonly content: string }[] | undefined;
  /**
   * The model the reader chose for the next question (issue 3990); absent or
   * '' for the toolkit's own. elitea-main admits it only when it is in the
   * project's model catalogue, and names it in the engine's callback block.
   */
  readonly llmModel?: string | undefined;
}

/**
 * The one setting the request cannot be built without.
 *
 * The legacy drawer threw here with this sentence, and the throw is the
 * behaviour: an invocation sent with no model is accepted by the facade and
 * fails inside the provider, where the user is told nothing useful.
 */
export function requireLlmModel(settings: Readonly<Record<string, unknown>>): string {
  // `llm_model` is the platform's key — the facade reads it, the generation
  // panel sends it, the seed writes it. The `toolkit_configuration_` prefix
  // is the legacy drawer's spelling, kept for a toolkit saved by the old app.
  const model = settings['llm_model'] ?? settings['toolkit_configuration_llm_model'];
  if (typeof model !== 'string' || model === '') {
    throw new Error('Toolkit settings missing llm_model. Configure it in toolkit settings first.');
  }
  return model;
}

/** The provider's invocation envelope for one question. */
export function buildInvokeRequest(target: WikiChatTarget, input: ChatInvokeInput) {
  // A chosen model needs no toolkit model behind it; with none chosen, the
  // toolkit's is required as before.
  const llmModel = target.llmModel ? target.llmModel : requireLlmModel(target.settings);
  const maxTokens = target.settings['max_tokens'] ?? target.settings['toolkit_configuration_max_tokens'];

  return {
    configuration: { parameters: { ...target.settings } },
    parameters: {
      question: input.question,
      chat_history: input.history,
      // The overrides are OMITTED rather than sent empty: the provider's merge
      // rule takes a tool argument over a configuration value only when it is
      // truthy, so an empty string would be ignored anyway and a null would
      // widen the envelope for nothing.
      ...(target.repoIdentifierOverride ? { repo_identifier_override: target.repoIdentifierOverride } : {}),
      ...(target.analysisKeyOverride ? { analysis_key_override: target.analysisKeyOverride } : {}),
      // Both keys or neither. The provider refuses `context_paths` without a
      // version pin, so sending the selection alone would turn every attached
      // question into an error the reader cannot act on.
      ...(target.contextPaths && target.contextPaths.length > 0 && target.wikiVersionId
        ? {
            context_paths: [...target.contextPaths],
            context_wiki_version_id: target.wikiVersionId,
          }
        : {}),
      // extra_context (#873): OMITTED, not sent empty, for the same reason
      // as the overrides above — an empty list is a no-op on the engine
      // side too, so sending it would only widen the envelope.
      ...(target.attachments && target.attachments.length > 0
        ? { extra_context: target.attachments.map((file) => ({ name: file.name, content: file.content })) }
        : {}),
      ...(input.capability === 'research'
        ? { research_type: 'general', enable_subagents: true }
        : {}),
      llm_model: llmModel,
      llm_settings: { max_tokens: maxTokens ?? 4096, model_name: llmModel },
      stream_id: input.streamId,
      message_id: input.messageId,
    },
  };
}

/**
 * The two headers that tell elitea-main which conversation a question belongs
 * to, so it can file the turn it is about to record.
 *
 * HEADERS AND NOT BODY FIELDS, and the reason is on the other side of the
 * hop: the body is an SPI envelope that travels to the provider almost
 * verbatim, so a key put there for the platform's own bookkeeping would be
 * forwarded to a service that has no idea what it means. The facade reads
 * these two and DELETES them before forwarding (its `WrapInvoke`).
 *
 * The toolkit is sent because the body cannot supply it: `Wikis` names a code
 * toolkit, `wikis_query` names a Wikis toolkit and `wiki_query` names nothing
 * at all, so there is no one field that means "the wiki I am looking at".
 */
function wikiChatHeaders(
  target: WikiChatTarget,
  conversationKey: string,
): Record<string, string> {
  return {
    'X-Elitea-Wiki-Chat': conversationKey,
    'X-Elitea-Wiki-Toolkit': String(target.toolkitId),
  };
}

/**
 * Start one invocation and return its id.
 *
 * `unwrapBody` because `eliteaFetch` resolves the transport ENVELOPE, not the
 * body: reading `invocation_id` off the envelope yields undefined on a 200, and
 * the drawer then polls `undefined` for ever with the spinner still turning
 * (issue #132's shape).
 */
export async function startWikiChat(
  target: WikiChatTarget,
  input: ChatInvokeInput,
  conversationKey?: string,
): Promise<string> {
  let response: unknown;
  try {
    response = await invokeDeepWikiTool(
      wireId(target.projectId),
      target.toolkitName,
      input.toolName,
      buildInvokeRequest(target, input),
      conversationKey ? { headers: wikiChatHeaders(target, conversationKey) } : undefined,
    );
  } catch (error) {
    // A chosen model outside the project's catalogue (issue 3990): say what
    // to do rather than the server's diagnostic.
    if (MODEL_REFUSAL.test(serverErrorOf(error) ?? '')) {
      throw new Error(
        t(
          'widgets.deepwiki.chat.modelRefused',
          'The chosen model is not available in this project. Choose another model, or use the toolkit default.',
        ),
      );
    }
    throw error;
  }
  return invocationIdFrom(
    unwrapBody(response),
    'The provider accepted the question but returned no invocation to follow.',
  );
}

/** Stop one running invocation (the composer's Stop, issue 3990). */
export async function cancelWikiChat(target: WikiChatTarget, toolName: string, invocationId: string): Promise<void> {
  await cancelDeepWikiInvocation(wireId(target.projectId), target.toolkitName, toolName, invocationId);
}

/** Poll one invocation. */
export async function pollWikiChat(
  target: WikiChatTarget,
  toolName: string,
  invocationId: string,
): Promise<ChatInvocationPoll | undefined> {
  const response = await getDeepWikiInvocation(
    wireId(target.projectId),
    target.toolkitName,
    toolName,
    invocationId,
  );
  return unwrapBody(response) as ChatInvocationPoll | undefined;
}
