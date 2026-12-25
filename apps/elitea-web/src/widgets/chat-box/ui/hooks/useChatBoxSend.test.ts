/**
 * Regression cover for the execution-contract defect in `useChatBoxSend`.
 *
 * DEFECT — the contract was picked from a page flag no caller sets.
 * `startStreamedExecution` chose
 * `isAgentsPage ? contracts.application : contracts.adhoc`, and the sole
 * `<ChatBox>` render (`pages/chat/index.tsx`) passes no `isAgentsPage`. So
 * `agent.execute.application.v1` was unreachable and EVERY turn — including
 * one addressed to an agent participant — went out as
 * `agent.execute.adhoc.v1`, whose resolver joins on
 * `target_participant.entity_name = 'dummy'` (`internal/db/queries/
 * agent_chat.sql`). An agent participant matches no row, so the route answered
 * `422 unsupported_agent_execution`.
 *
 * The one-line ternary swap alone would not have helped: the two contracts are
 * validated differently in `internal/api/v2/agentexecution/route.go`. The
 * application branch requires `ParticipantID > 0` AND `absentJSON(LLMSettings)`
 * — and `buildStartBody` always emitted an `llm_settings` object — so the
 * application contract would have 422'd on its own body shape.
 */
import { describe, expect, it } from 'vitest';

import { conversationApi } from '@/entities/conversation';

import { buildRegenerateBody, buildStartBody, resolveSendLlmSettings, resolveSendModelName, resolveStartContract, resolveTargetParticipant, stickyAgentParticipantId } from './useChatBoxSend.helpers';

const agent = { id: '00000042-0000-4000-8001-000000000000', entity_name: 'application' };
const pipeline = { id: '00000043-0000-4000-8001-000000000000', entity_name: 'pipeline' };
const model = { id: '00000007-0000-4000-8001-000000000000', entity_name: 'llm' };
const dummy = { id: '00000002-0000-4000-8001-000000000000', entity_name: 'dummy' };
const toolkit = { id: '00000025-0000-4000-8001-000000000000', entity_name: 'toolkit' };

describe('resolveSendModelName', () => {
  it('uses picker settings before the saved default', () => {
    expect(resolveSendModelName({ model_name: 'eu.anthropic.claude-haiku' }, 'default-model'))
      .toBe('eu.anthropic.claude-haiku');
  });

  it('retains the saved default before an explicit model is selected', () => {
    expect(resolveSendModelName(undefined, 'default-model')).toBe('default-model');
    expect(resolveSendModelName({ model_name: '' }, 'default-model')).toBe('default-model');
    expect(resolveSendModelName({ model_name: 7 }, 'default-model')).toBe('default-model');
  });

  it('falls back to default when configured model is retired from available models', () => {
    expect(
      resolveSendModelName(
        { model_name: 'retired-haiku' },
        'global.openai.gpt-6-luna',
        [{ name: 'global.openai.gpt-6-luna', project_id: '00000001-0000-4000-8001-000000000000', supports_reasoning: true }],
      ),
    ).toBe('global.openai.gpt-6-luna');
  });
});

describe('resolveSendLlmSettings (UI-PD-2)', () => {
  it('names the project of a default model shared from project 1', () => {
    expect(resolveSendLlmSettings({ temperature: 0.6 }, { name: 'gpt-shared', projectId: '00000001-0000-4000-8001-000000000000' }))
      .toStrictEqual({ temperature: 0.6, model_project_id: '00000001-0000-4000-8001-000000000000' });
  });

  it('keeps a configured model and its project unchanged', () => {
    const settings = { model_name: 'mine', model_project_id: '00000077-0000-4000-8001-000000000000' };
    expect(resolveSendLlmSettings(settings, { name: 'gpt-shared', projectId: '00000001-0000-4000-8001-000000000000' })).toBe(settings);
  });

  it('adds nothing when no default model is resolved', () => {
    const settings = { temperature: 0.6 };
    expect(resolveSendLlmSettings(settings, null)).toBe(settings);
    expect(resolveSendLlmSettings(settings, { name: 'x' })).toBe(settings);
    expect(resolveSendLlmSettings(undefined, { name: 'x', projectId: undefined })).toBeUndefined();
  });

  it('sends the picker project for a configured model saved with no project id', () => {
    expect(resolveSendLlmSettings({ model_name: 'gpt-4o' }, null, '00000001-0000-4000-8001-000000000000'))
      .toStrictEqual({ model_name: 'gpt-4o', model_project_id: '00000001-0000-4000-8001-000000000000' });
  });

  it('never overrides a configured model project id', () => {
    const settings = { model_name: 'gpt-4o', model_project_id: '00000003-0000-4000-8001-000000000000' };
    expect(resolveSendLlmSettings(settings, null, '00000001-0000-4000-8001-000000000000')).toBe(settings);
    const bare = { model_name: 'gpt-4o' };
    expect(resolveSendLlmSettings(bare, null, undefined)).toBe(bare);
  });

  it('falls back from a retired model and strips incompatible temperature/reasoning_effort', () => {
    expect(
      resolveSendLlmSettings(
        { model_name: 'retired-haiku', model_project_id: '00000009-0000-4000-8001-000000000000', temperature: 0.6, max_tokens: 2048 },
        { name: 'global.openai.gpt-6-luna', projectId: '00000001-0000-4000-8001-000000000000', supportsReasoning: true },
        undefined,
        [{ name: 'global.openai.gpt-6-luna', project_id: '00000001-0000-4000-8001-000000000000', supports_reasoning: true }],
      ),
    ).toStrictEqual({
      model_name: 'global.openai.gpt-6-luna',
      model_project_id: '00000001-0000-4000-8001-000000000000',
      max_tokens: 2048,
    });

    expect(
      resolveSendLlmSettings(
        { model_name: 'retired-reasoning', model_project_id: '00000001-0000-4000-8001-000000000000', reasoning_effort: 'medium' },
        { name: 'gpt-4o', projectId: '00000007-0000-4000-8001-000000000000', supportsReasoning: false },
        undefined,
        [{ name: 'gpt-4o', project_id: '00000007-0000-4000-8001-000000000000', supports_reasoning: false }],
      ),
    ).toStrictEqual({
      model_name: 'gpt-4o',
      model_project_id: '00000007-0000-4000-8001-000000000000',
    });

    expect(
      resolveSendLlmSettings(
        { temperature: 0.6 },
        { name: 'global.openai.gpt-6-luna', projectId: '00000001-0000-4000-8001-000000000000', supportsReasoning: true },
      ),
    ).toStrictEqual({ model_project_id: '00000001-0000-4000-8001-000000000000' });

    // Empty catalog preserves configured settings rather than treating models as retired while loading.
    expect(
      resolveSendModelName({ model_name: 'gpt-4o', model_project_id: '00000001-0000-4000-8001-000000000000' }, 'fallback', []),
    ).toBe('gpt-4o');
    expect(
      resolveSendLlmSettings({ model_name: 'gpt-4o', model_project_id: '00000001-0000-4000-8001-000000000000', temperature: 0.6 }, { name: 'fallback', projectId: '00000009-0000-4000-8001-000000000000' }, undefined, []),
    ).toStrictEqual({ model_name: 'gpt-4o', model_project_id: '00000001-0000-4000-8001-000000000000', temperature: 0.6 });

    // Cross-project isolation: same model name in a different project must not substitute across projects.
    expect(
      resolveSendModelName(
        { model_name: 'shared-model', model_project_id: '00000099-0000-4000-8001-000000000000' },
        'fallback',
        [{ name: 'shared-model', project_id: '00000001-0000-4000-8001-000000000000' }],
      ),
    ).toBe('shared-model');
    expect(
      resolveSendLlmSettings(
        { model_name: 'shared-model', model_project_id: '00000099-0000-4000-8001-000000000000', temperature: 0.6 },
        { name: 'fallback', projectId: '00000001-0000-4000-8001-000000000000' },
        undefined,
        [{ name: 'shared-model', project_id: '00000001-0000-4000-8001-000000000000' }],
      ),
    ).toStrictEqual({ model_name: 'shared-model', model_project_id: '00000099-0000-4000-8001-000000000000', temperature: 0.6 });
  });
});

describe('resolveStartContract', () => {
  it('sends an agent turn under the application contract', () => {
    expect(resolveStartContract(agent)).toBe(conversationApi.contracts.application);
    expect(resolveStartContract(pipeline)).toBe(conversationApi.contracts.application);
  });

  it('sends a plain model turn under the ad-hoc contract', () => {
    expect(resolveStartContract(model)).toBe(conversationApi.contracts.adhoc);
    expect(resolveStartContract(undefined)).toBe(conversationApi.contracts.adhoc);
    expect(resolveStartContract(dummy, true)).toBe(conversationApi.contracts.orchestrator);
    expect(resolveStartContract(dummy, false)).toBe(conversationApi.contracts.adhoc);
    expect(resolveStartContract(agent, true)).toBe(conversationApi.contracts.application);
  });
});

describe('resolveTargetParticipant', () => {
  it('prefers an addressable explicit selection', () => {
    expect(resolveTargetParticipant(agent, [dummy])).toBe(agent);
  });

  it('addresses the conversation’s only agent when nothing is selected', () => {
    expect(resolveTargetParticipant(undefined, [model, agent])).toBe(agent);
  });

  it('stays unresolved when the conversation holds more than one agent and none was addressed', () => {
    // The server then refuses with agent_target_required (issue 1602), never the plain model.
    expect(resolveTargetParticipant(undefined, [agent, pipeline])).toBeUndefined();
  });

  it('addresses the sticky agent when several agents are present and nothing is selected', () => {
    expect(resolveTargetParticipant(undefined, [agent, pipeline], String(pipeline.id))).toBe(pipeline);
  });

  it('ignores a sticky id that is not one of the conversation agents', () => {
    expect(resolveTargetParticipant(undefined, [agent, pipeline], '999999')).toBeUndefined();
  });

  it('lets an explicit selection win over the sticky agent', () => {
    expect(resolveTargetParticipant(agent, [agent, pipeline], String(pipeline.id))).toBe(agent);
  });

  it('routes explicit null ("Switch to model") to dummy rather than falling back to single agent or sticky', () => {
    expect(resolveTargetParticipant(null, [agent, dummy], String(agent.id))).toBe(dummy);
    expect(resolveTargetParticipant(null, [agent])).toBeNull();
  });
});

describe('stickyAgentParticipantId', () => {
  it('returns the newest history row addressed to an agent', () => {
    const history = [
      { participantId: String(agent.id) },
      { participantId: String(pipeline.id) },
      { participantId: String(dummy.id) },
      {},
    ];
    expect(stickyAgentParticipantId(history.slice(0, 2), [agent, pipeline, dummy])).toBe(String(pipeline.id));
  });

  it('follows a later turn addressed to the model explicitly', () => {
    const history = [{ participantId: String(agent.id) }, { participantId: String(dummy.id) }, {}];
    expect(stickyAgentParticipantId(history, [agent, pipeline, dummy])).toBe(String(dummy.id));
    expect(resolveTargetParticipant(undefined, [agent, pipeline, dummy], String(dummy.id))).toBe(dummy);
  });

  it('is undefined when no row names an agent or the model', () => {
    expect(stickyAgentParticipantId([{ participantId: '999' }], [agent, pipeline, dummy])).toBeUndefined();
    expect(stickyAgentParticipantId(undefined, [agent])).toBeUndefined();
  });

  it('routes a stale toolkit or model selection through the ad-hoc model participant', () => {
    expect(resolveTargetParticipant(toolkit, [dummy, toolkit])).toBe(dummy);
    expect(resolveTargetParticipant(model, [dummy, model])).toBe(dummy);
  });
});

const commonBody = {
  conversationUuid: 'conv-uuid-1',
  projectId: '00000001-0000-4000-8001-000000000000',
  payload: { question: 'hi', question_id: 'q-1' },
  llmSettings: { temperature: 0.7, steps_limit: 25 },
  modelName: 'gpt-4o',
};

function startPayload(body: Record<string, unknown> | undefined): Record<string, unknown> {
  return (body?.['payload'] ?? {}) as Record<string, unknown>;
}

describe('buildStartBody', () => {
  it('omits llm_settings entirely for an application turn', () => {
    const body = buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000' });
    // `absentJSON(body.LLMSettings)` — a present key, even an empty object,
    // is answered 422.
    expect(body).toBeDefined();
    expect(Object.hasOwn(body ?? {}, 'llm_settings')).toBe(false);
    expect(body?.['participant_id']).toBe('00000042-0000-4000-8001-000000000000');
  });

  it('carries the unattended grant when unattended mode is on, on both contracts (ADR-0045)', () => {
    const unattended = { grant_id: 'g-1', continue_step_limit: true, continue_output_limit: true, sensitive_tools: [{ toolkit_name: 'github', tool_name: 'delete_branch' }] };
    expect(buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000', unattended })?.['unattended']).toEqual(unattended);
    expect(buildStartBody({ ...commonBody, isApplicationTurn: false, participantId: '00000002-0000-4000-8001-000000000000', unattended })?.['unattended']).toEqual(unattended);
  });

  it('sends no unattended key while unattended mode is off', () => {
    expect(Object.hasOwn(buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000' }) ?? {}, 'unattended')).toBe(false);
    expect(Object.hasOwn(buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000', unattended: undefined }) ?? {}, 'unattended')).toBe(false);
  });

  it('sends the picked project skills as ids only, on an application turn', () => {
    const payload = { ...commonBody.payload, projectSkillIds: ['00000009-0000-4000-8001-000000000000', 8, '00000008-0000-4000-8001-000000000000', '00000009-0000-4000-8001-000000000000', 'x', 0, -3] };
    const body = buildStartBody({ ...commonBody, payload, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000' });
    expect(startPayload(body)['skills']).toEqual([
      { source: 'project', id: '00000009-0000-4000-8001-000000000000' },
      { source: 'project', id: '00000008-0000-4000-8001-000000000000' },
    ]);
  });

  it('sends no skills key when none was picked, and the picks on a model chat too (skills epic 2169)', () => {
    const none = buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000' });
    expect(Object.hasOwn(startPayload(none), 'skills')).toBe(false);
    const payload = { ...commonBody.payload, projectSkillIds: ['00000009-0000-4000-8001-000000000000'] };
    const adhoc = buildStartBody({ ...commonBody, payload, isApplicationTurn: false, participantId: undefined });
    expect(startPayload(adhoc)['skills']).toEqual([{ source: 'project', id: '00000009-0000-4000-8001-000000000000' }]);
  });

  it('refuses to build an application body with no addressable participant', () => {
    // `ParticipantID <= 0` is an instant 422, so no body is better than one
    // that cannot pass; the caller falls back to the socket instead.
    expect(buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: undefined })).toBeUndefined();
  });

  it('keeps the llm_settings object and names no participant for an ad-hoc turn', () => {
    const body = buildStartBody({ ...commonBody, isApplicationTurn: false, participantId: undefined });
    expect(Object.hasOwn(body ?? {}, 'participant_id')).toBe(false);
    expect(body?.['llm_settings']).toEqual({ temperature: 0.7, model_name: 'gpt-4o', stream: true });
    expect(Object.hasOwn(body ?? {}, 'orchestrator')).toBe(false);
  });

  it('attaches orchestrator flag on unpinned turns when enabled or explicitly toggled off', () => {
    const enabled = buildStartBody({ ...commonBody, isApplicationTurn: false, participantId: undefined, orchestratorEnabled: true });
    expect(enabled?.['orchestrator']).toEqual({ enabled: true });

    const disabled = buildStartBody({ ...commonBody, isApplicationTurn: false, participantId: undefined, orchestratorEnabled: false });
    expect(disabled?.['orchestrator']).toEqual({ enabled: false });

    const pinned = buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000', orchestratorEnabled: true });
    expect(Object.hasOwn(pinned ?? {}, 'orchestrator')).toBe(false);
  });

  it('keeps the agent loop bound out of the provider settings', () => {
    const body = buildStartBody({ ...commonBody, isApplicationTurn: false, participantId: undefined });
    const modelSettings = body?.['llm_settings'] as Record<string, unknown> | undefined;
    expect(modelSettings?.['steps_limit']).toBeUndefined();
  });

  it('sends project_id and participant_id as GUID text', () => {
    const body = buildStartBody({ ...commonBody, isApplicationTurn: false, participantId: '00000007-0000-4000-8001-000000000000' });
    expect(body?.['project_id']).toBe('00000001-0000-4000-8001-000000000000');
    expect(body?.['participant_id']).toBe('00000007-0000-4000-8001-000000000000');
  });

  /*
   * #984: THE @MENTIONS USED TO STOP HERE.
   *
   * The composer resolves an `@` into `isSendingToUser`/`userIds` and puts
   * them on its payload; this builder emitted `user_input` and `attachments`
   * alone, so every mention made through the UI reached the start route as an
   * ordinary message and notified nobody. The server half has parsed
   * `user_ids` at the TOP level of the body since #977.
   */
  it('carries the composer @mentions as top-level user_ids', () => {
    const body = buildStartBody({
      ...commonBody,
      payload: { question: 'hi', question_id: 'q-1', isSendingToUser: true, userIds: ['00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000'] },
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
    });
    expect(body?.['user_ids']).toEqual(['00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000']);
    expect(body?.['is_mentioning_everyone']).toBeUndefined();
  });

  it('asks the server to resolve @everyone rather than sending its own list as the answer', () => {
    const body = buildStartBody({
      ...commonBody,
      payload: {
        question: 'hi', question_id: 'q-1',
        isSendingToUser: true, userIds: ['00000011-0000-4000-8001-000000000000'], isMentioningEveryone: true,
      },
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
    });
    expect(body?.['is_mentioning_everyone']).toBe(true);
  });

  it('drops an id that cannot name a user rather than failing the turn with it', () => {
    const body = buildStartBody({
      ...commonBody,
      payload: { question: 'hi', question_id: 'q-1', isSendingToUser: true, userIds: ['0', 'abc', '11', '00000011-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000'] },
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
    });
    expect(body?.['user_ids']).toEqual(['00000011-0000-4000-8001-000000000000']);
  });

  it('emits no mention keys for an ordinary message', () => {
    const body = buildStartBody({ ...commonBody, isApplicationTurn: true, participantId: '00000042-0000-4000-8001-000000000000' });
    expect(Object.hasOwn(body ?? {}, 'user_ids')).toBe(false);
    expect(Object.hasOwn(body ?? {}, 'is_mentioning_everyone')).toBe(false);
  });
});

describe('buildRegenerateBody', () => {
  const commonRegeneration = {
    conversationUuid: '00000000-0000-4000-8000-000000000001',
    projectId: '00000001-0000-4000-8001-000000000000',
    responseMessageId: '00000000-0000-4000-8000-000000000002',
    questionId: '00000000-0000-4000-8000-000000000003',
    question: 'try again',
    llmSettings: { temperature: 0.4 },
    modelName: 'gpt-4o',
  };

  it('builds nothing for a chat with no project', () => {
    expect(buildRegenerateBody({ ...commonRegeneration, projectId: undefined, isApplicationTurn: false, participantId: undefined })).toBeUndefined();
  });

  it('builds the current ad-hoc route body with a fresh generation', () => {
    const body = buildRegenerateBody({
      ...commonRegeneration,
      isApplicationTurn: false,
      participantId: undefined,
    });

    expect(body).toMatchObject({
      project_id: '00000001-0000-4000-8001-000000000000',
      conversation_uuid: commonRegeneration.conversationUuid,
      question_id: commonRegeneration.questionId,
      message_id: commonRegeneration.responseMessageId,
      stream_id: commonRegeneration.responseMessageId,
      updated_items: [],
      payload: {
        user_input: 'try again',
        attachments_info: [],
        mcp_tokens: {},
        llm_settings: { temperature: 0.4, model_name: 'gpt-4o', stream: true },
      },
    });
    expect(Object.hasOwn(body ?? {}, 'participant_id')).toBe(false);
    expect(body?.['regeneration_id']).toEqual(expect.any(String));
  });

  it('omits model settings for an application regeneration', () => {
    const body = buildRegenerateBody({
      ...commonRegeneration,
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
    });

    expect(body?.['participant_id']).toBe('00000042-0000-4000-8001-000000000000');
    expect(Object.hasOwn((body?.['payload'] as object | undefined) ?? {}, 'llm_settings')).toBe(false);
  });

  /* issue 980: an EDITED question regenerates through this same route. The body
   * used to be refused here (`return undefined`) because the server refused the
   * field; both ends accept it now, and the body must carry the edit AND run
   * from it — `user_input` and `updated_items` describing two different
   * questions would answer one and store the other. */
  it('carries an edited question and runs from its text', () => {
    const updatedItems = [
      { uuid: '00000000-0000-4000-8000-00000000000a', content: 'the rewritten question', item_type: 'text_message' },
    ];
    const body = buildRegenerateBody({
      ...commonRegeneration,
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
      updatedItems,
    });

    expect(body).toMatchObject({
      updated_items: updatedItems,
      payload: { user_input: 'the rewritten question' },
    });
  });

  it('runs a retry from the stored question, with no items', () => {
    const body = buildRegenerateBody({
      ...commonRegeneration,
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
    });

    expect(body).toMatchObject({ updated_items: [], payload: { user_input: 'try again' } });
  });

  /* A shape this client should not be building — the route admits exactly one
   * `text_message` entry — falls back to the stored question rather than
   * silently sending half an edit. */
  it('ignores an items array it cannot read as one edited question', () => {
    const body = buildRegenerateBody({
      ...commonRegeneration,
      isApplicationTurn: true,
      participantId: '00000042-0000-4000-8001-000000000000',
      updatedItems: [{ content: 'edited' }, { content: 'also edited' }],
    });

    expect(body).toMatchObject({ payload: { user_input: 'try again' } });
  });
});
