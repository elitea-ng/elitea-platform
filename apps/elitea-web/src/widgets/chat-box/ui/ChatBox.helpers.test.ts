import { describe, expect, it, vi } from 'vitest';

import type { Participant } from '@/entities/participant';

import {
  buildAgentEditorProps,
  buildCanvasProps,
  buildTtsProps,
  buildUserParticipant,
  deriveChatBoxIds,
  deriveChatBoxInputState,
  flattenChatBoxProps,
  optField,
  pickIdAndUuid,
  resolveConversationStarters,
  toParticipant,
  toParticipants,
} from './ChatBox.helpers';
import { switchToModel } from './switchToModel';

const PARTICIPANT: Participant = { id: '00000001-0000-4000-8001-000000000000', entityName: 'application' };

function baseParams() {
  return {
    participantForEditor: PARTICIPANT,
    activeParticipantDetails: undefined,
    isAgentsPage: false,
    selectSavedOrDefaultModel: undefined,
    onShowParticipantsList: undefined,
    onSelectVersion: () => {},
  };
}

describe('buildAgentEditorProps', () => {
  it('falls back to no-ops for every editor callback when editorCallbacks is undefined (pre-existing, backward-compatible behaviour)', () => {
    const props = buildAgentEditorProps({ ...baseParams(), editorCallbacks: undefined });

    expect(() => props.onShowAgentEditor?.(PARTICIPANT)).not.toThrow();
    expect(() => props.onShowPipelineEditor?.(PARTICIPANT)).not.toThrow();
    expect(() => props.onCloseAgentEditor?.()).not.toThrow();
    expect(() => props.onClosePipelineEditor?.()).not.toThrow();
  });

  it('routes to the real callbacks when editorCallbacks supplies them', () => {
    const onShowAgentEditor = vi.fn();
    const onShowPipelineEditor = vi.fn();
    const onCloseAgentEditor = vi.fn();
    const onClosePipelineEditor = vi.fn();

    const props = buildAgentEditorProps({
      ...baseParams(),
      editorCallbacks: { onShowAgentEditor, onShowPipelineEditor, onCloseAgentEditor, onClosePipelineEditor },
    });

    props.onShowAgentEditor?.(PARTICIPANT);
    props.onShowPipelineEditor?.(PARTICIPANT);
    props.onCloseAgentEditor?.();
    props.onClosePipelineEditor?.();

    expect(onShowAgentEditor).toHaveBeenCalledExactlyOnceWith(PARTICIPANT);
    expect(onShowPipelineEditor).toHaveBeenCalledExactlyOnceWith(PARTICIPANT);
    expect(onCloseAgentEditor).toHaveBeenCalledTimes(1);
    expect(onClosePipelineEditor).toHaveBeenCalledTimes(1);
  });

  it('falls back to a no-op per-field when only some editorCallbacks fields are supplied', () => {
    const onShowAgentEditor = vi.fn();
    const props = buildAgentEditorProps({ ...baseParams(), editorCallbacks: { onShowAgentEditor } });

    props.onShowAgentEditor?.(PARTICIPANT);
    expect(onShowAgentEditor).toHaveBeenCalledExactlyOnceWith(PARTICIPANT);
    expect(() => props.onClosePipelineEditor?.()).not.toThrow();
  });
});


describe('switchToModel', () => {
  it('explicitly switches the active participant to null (model/orchestrator), then picks the model', () => {
    const calls: string[] = [];
    switchToModel(
      (next) => calls.push(`participant:${String(next)}`),
      () => calls.push('model'),
    )();
    expect(calls).toEqual(['participant:null', 'model']);
  });
});

describe('buildUserParticipant', () => {
  it('includes all defined fields', () => {
    expect(buildUserParticipant('u1', 'Alice', 'a.png')).toEqual({ id: 'u1', name: 'Alice', avatar: 'a.png' });
  });

  it('omits undefined fields', () => {
    const result = buildUserParticipant(undefined, 'Bob', undefined);
    expect(result).toEqual({ name: 'Bob' });
    expect('id' in result).toBe(false);
  });
});

describe('pickIdAndUuid', () => {
  it('picks both when present', () => {
    expect(pickIdAndUuid({ id: '00000042-0000-4000-8001-000000000000', uuid: 'abc' })).toEqual({ id: '00000042-0000-4000-8001-000000000000', uuid: 'abc' });
  });

  it('omits undefined fields', () => {
    const result = pickIdAndUuid({ id: '00000001-0000-4000-8001-000000000000' });
    expect('uuid' in result).toBe(false);
  });
});

describe('optField', () => {
  it('returns {key: value} when defined', () => {
    expect(optField('x', 5)).toEqual({ x: 5 });
  });

  it('returns empty when undefined', () => {
    expect(optField('x', undefined)).toEqual({});
  });
});

/*
 * #972 — the server's publication answer has to SURVIVE the wire normaliser.
 *
 * `meta.version_withdrawn` is the whole signal: the client cannot compute it
 * (the version list is not fetched on the chat page, and for a public-project
 * participant it does not exist). A normaliser that silently dropped the key
 * would leave the enrichment writing into a void, with every layer passing its
 * own tests — the "invisible data" shape this app keeps paying for.
 */
describe('toParticipant publication state (#972)', () => {
  it('carries the server’s withdrawn answer and the raw status', () => {
    const p = toParticipant({
      id: '00000001-0000-4000-8001-000000000000',
      entity_name: 'application',
      meta: { name: 'Support', version_withdrawn: true, version_status: 'draft' },
    });
    expect(p?.meta?.versionWithdrawn).toBe(true);
    expect(p?.meta?.versionStatus).toBe('draft');
  });

  it('carries an explicit “not withdrawn” as false, not as absent', () => {
    const p = toParticipant({
      id: '00000001-0000-4000-8001-000000000000',
      entity_name: 'application',
      meta: { version_withdrawn: false, version_status: 'published' },
    });
    expect(p?.meta?.versionWithdrawn).toBe(false);
  });

  /*
   * ABSENT stays ABSENT. The server omits both keys when it could not resolve
   * the version at all (the version is gone — a different state with its own
   * reader). Folding that to `false` would say "resolved, still published"
   * about a version that does not exist.
   */
  it('leaves an unresolved version undefined rather than false', () => {
    const p = toParticipant({ id: '00000001-0000-4000-8001-000000000000', entity_name: 'application', meta: { name: 'Support' } });
    expect(p?.meta?.versionWithdrawn).toBeUndefined();
    expect(p?.meta && 'versionWithdrawn' in p.meta).toBe(false);
  });
});

describe('toParticipant', () => {
  it('returns undefined for non-object or missing id', () => {
    expect(toParticipant(null)).toBeUndefined();
    expect(toParticipant({})).toBeUndefined();
  });

  it('normalizes a valid wire participant', () => {
    expect(toParticipant({ id: '00000001-0000-4000-8001-000000000000', entity_name: 'user' })).toEqual({ id: '00000001-0000-4000-8001-000000000000', entityName: 'user' });
  });

  it('coerces numeric id to string', () => {
    expect(toParticipant({ id: '00000099-0000-4000-8001-000000000000', entity_name: 'llm' })?.id).toBe('00000099-0000-4000-8001-000000000000');
  });

  it('defaults unknown entity_name to dummy', () => {
    expect(toParticipant({ id: '00000001-0000-4000-8001-000000000000', entity_name: 'unknown' })?.entityName).toBe('dummy');
  });

  it('builds entityMeta/meta/entitySettings', () => {
    const result = toParticipant({
      id: '00000001-0000-4000-8001-000000000000', entity_name: 'toolkit',
      entity_meta: { id: 'em', name: 'Tool', project_id: 'p1' },
      meta: { id: 'm1', user_name: 'usr', user_avatar: 'av', is_container: true, mcp: true },
      entity_settings: {
        version_id: '00000002-0000-4000-8001-000000000000', toolkit_type: 'mcp', variables: [1], agent_type: 'pipeline', mcp_server_url: 'https://mcp.example',
      },
    });
    expect(result).toEqual({
      id: '00000001-0000-4000-8001-000000000000',
      entityName: 'toolkit',
      entityMeta: { id: 'em', name: 'Tool', projectId: 'p1' },
      meta: { id: 'm1', userName: 'usr', userAvatar: 'av', isContainer: true, mcp: true },
      entitySettings: {
        versionId: '00000002-0000-4000-8001-000000000000', toolkitType: 'mcp', variables: [1], agentType: 'pipeline', mcpServerUrl: 'https://mcp.example',
      },
    });
  });
});

describe('toParticipants', () => {
  it('returns undefined for undefined input', () => {
    expect(toParticipants(undefined)).toBeUndefined();
  });

  it('filters invalid entries', () => {
    expect(toParticipants([{ id: '00000001-0000-4000-8001-000000000000', entity_name: 'user' }, null, {}])).toHaveLength(1);
  });
});

describe('buildTtsProps', () => {
  it('converts null values to undefined', () => {
    const result = buildTtsProps({
      onAutoSpeak: () => {}, speakingMessageId: null, speakingSegments: null, spokenRange: null,
    });
    expect(result.speakingMessageId).toBeUndefined();
    expect(result.speakingSegments).toBeUndefined();
    expect(result.spokenRange).toBeUndefined();
  });

  it('stringifies numeric speakingMessageId', () => {
    const result = buildTtsProps({
      onAutoSpeak: () => {}, speakingMessageId: '00000042-0000-4000-8001-000000000000', speakingSegments: [], spokenRange: { start: 0, end: 5 },
    });
    expect(result.speakingMessageId).toBe('00000042-0000-4000-8001-000000000000');
  });

  /* issue 974: `autoSpeak` carries SPEAKING MODE to the answers. It was a hardcoded
   * `false`, which made `ApplicationAnswer`'s auto-read effect unreachable. */
  it('issue 974: autoSpeak follows speaking mode', () => {
    const readAloud = {
      onAutoSpeak: () => {}, speakingMessageId: null, speakingSegments: null, spokenRange: null,
    };
    expect(buildTtsProps(readAloud, true).autoSpeak, 'speaking mode must reach the answers').toBe(true);
    expect(buildTtsProps(readAloud, false).autoSpeak).toBe(false);
    expect(buildTtsProps(readAloud).autoSpeak, 'a caller that says nothing means mode off').toBe(false);
  });
});

describe('deriveChatBoxInputState', () => {
  const base = {
    isLoadingConversation: false, isFetchingParticipantDetails: false,
    isUploadingAttachments: false, isUpdatingInternalToolsConfig: false,
    isConversationSending: false, isStreaming: false,
    hasChatInput: true,
    hasPendingHitlInterrupt: false, isActiveParticipantBroken: false,
  };

  it('blocks a new turn while keeping the editor draft available during recovery', () => {
    const paused = deriveChatBoxInputState({ ...base, isEditorTest: true, isStreaming: true, hasPendingNodeRecovery: true });
    expect(paused.disabledSend).toBe(true);
    expect(paused.isInputLoading).toBe(true);
    expect(paused.isDraftInputBusy).toBe(false);
  });

  it('not loading/disabled when all false', () => {
    const r = deriveChatBoxInputState(base);
    expect(r.isInputLoading).toBe(false);
    expect(r.disabledSend).toBe(false);
  });

  it('takes no "#" picker flag, so an open picker never disables Send (#6774)', () => {
    // The old flag kept Send disabled from the "#" keystroke until the "#"
    // was deleted, with no picker on screen to explain it.
    expect(deriveChatBoxInputState({ ...base, isProcessingSymbols: true } as typeof base).disabledSend).toBe(false);
  });

  it('loading when streaming', () => {
    expect(deriveChatBoxInputState({ ...base, isStreaming: true }).isInputLoading).toBe(true);
  });

  /*
   * #972. A withdrawn agent closes the COMPOSER, not only Send.
   *
   * The first version of the gate folded the flag into `disabledSend` alone,
   * which left the text area editable: the reader could type a whole message
   * into a conversation that can never send one, with a greyed button and no
   * statement of why. This asserts both, because either alone reads as the
   * other being an oversight.
   */
  it('closes the composer, not only Send, when the agent was withdrawn', () => {
    const withdrawn = deriveChatBoxInputState({ ...base, isActiveParticipantWithdrawn: true });
    expect(withdrawn.isComposerBusy).toBe(true);
    expect(withdrawn.isDraftInputBusy).toBe(true);
    expect(withdrawn.isComposerLoading).toBe(false);
    expect(withdrawn.disabledSend).toBe(true);
  });

  /*
   * And the flag is OPTIONAL: every existing caller that omits it — and the
   * server that has not been rebuilt with the enrichment — must leave the
   * composer exactly as it was.
   */
  it('leaves the composer alone when nothing says the agent was withdrawn', () => {
    expect(deriveChatBoxInputState({ ...base, isActiveParticipantWithdrawn: false }).isComposerBusy).toBe(false);
    expect(deriveChatBoxInputState(base).isComposerBusy).toBe(false);
  });

  /*
   * A17. A run in flight must NOT take the composer away: the text area stays
   * editable and the send control stays live, because what is sent there is
   * queued ("Waiting messages") rather than put on the wire. This is the whole
   * enabling condition of the feature — with `isStreaming` still folded into
   * `disabledSend`, every interjection is silently dropped by `sendQuestion`'s
   * own guard and the queue can never fill.
   */
  it('leaves the composer live while a turn streams, but still reports the run', () => {
    const streaming = deriveChatBoxInputState({ ...base, isStreaming: true });
    expect(streaming.isComposerBusy).toBe(false);
    expect(streaming.isComposerLoading).toBe(false);
    expect(streaming.disabledSend).toBe(false);
    expect(streaming.isInputLoading).toBe(true);
  });

  it('still blocks the composer for reasons that are not the run', () => {
    const uploading = deriveChatBoxInputState({ ...base, isStreaming: true, isUploadingAttachments: true });
    expect(uploading.isComposerBusy).toBe(true);
    expect(uploading.isComposerLoading).toBe(true);
    expect(uploading.disabledSend).toBe(true);
  });

  it.each(['isLoadingConversation', 'isFetchingParticipantDetails'] as const)(
    'keeps editor Test drafts editable during %s while Send remains blocked', (flag) => {
      const preparing = deriveChatBoxInputState({ ...base, isEditorTest: true, [flag]: true });
      expect(preparing.isDraftInputBusy).toBe(false);
      expect(preparing.isComposerBusy).toBe(true);
      expect(preparing.isComposerLoading).toBe(true);
      expect(preparing.isInputLoading).toBe(true);
      expect(preparing.disabledSend).toBe(true);
      expect(deriveChatBoxInputState({ ...base, [flag]: true }).isDraftInputBusy).toBe(true);
    },
  );

  it.each(['isUploadingAttachments', 'isUpdatingInternalToolsConfig', 'isConversationSending'] as const)(
    'reports active composer loading during %s', (flag) => {
      expect(deriveChatBoxInputState({ ...base, [flag]: true }).isComposerLoading).toBe(true);
    },
  );

  it.each(['isUploadingAttachments', 'isUpdatingInternalToolsConfig', 'isConversationSending', 'isActiveParticipantWithdrawn'] as const)(
    'keeps the editor Test input and Send blocked during %s', (flag) => {
      const busy = deriveChatBoxInputState({ ...base, isEditorTest: true, [flag]: true });
      expect(busy.isDraftInputBusy).toBe(true);
      expect(busy.disabledSend).toBe(true);
    },
  );

  it('keeps selected editor Test playback read-only without showing a loading spinner', () => {
    const playback = deriveChatBoxInputState({ ...base, isEditorTest: true, activeConversation: { isPlayback: true } });
    expect(playback.isDraftInputBusy).toBe(true);
    expect(playback.isComposerBusy).toBe(true);
    expect(playback.isInputLoading).toBe(true);
    expect(playback.isComposerLoading).toBe(false);
    expect(playback.disabledSend).toBe(true);
    expect(deriveChatBoxInputState({ ...base, activeConversation: { isPlayback: true } }).isDraftInputBusy).toBe(false);
  });

  it('disabled when no chat input', () => {
    expect(deriveChatBoxInputState({ ...base, hasChatInput: false }).disabledSend).toBe(true);
  });

  it('disabled when broken participant', () => {
    expect(deriveChatBoxInputState({ ...base, isActiveParticipantBroken: true }).disabledSend).toBe(true);
  });
});

describe('flattenChatBoxProps', () => {
  it('extracts nested fields', () => {
    const r = flattenChatBoxProps({ user: { id: 'u', name: 'N', avatar: 'a' } });
    expect(r.userId).toBe('u');
    expect(r.userName).toBe('N');
  });

  it('handles empty props', () => {
    const r = flattenChatBoxProps({});
    expect(r.userId).toBeUndefined();
  });
});

describe('deriveChatBoxIds', () => {
  it('extracts from activeConversation', () => {
    const r = deriveChatBoxIds({ id: '00000001-0000-4000-8001-000000000000', uuid: 'u', isSending: true }, '00000042-0000-4000-8001-000000000000');
    expect(r.conversationId).toBe('00000001-0000-4000-8001-000000000000');
    expect(r.projectIdString).toBe('00000042-0000-4000-8001-000000000000');
    expect(r.isConversationSending).toBe(true);
  });

  it('handles undefined', () => {
    const r = deriveChatBoxIds(undefined, undefined);
    expect(r.conversationId).toBeUndefined();
    expect(r.projectIdString).toBeUndefined();
  });
});

describe('resolveConversationStarters', () => {
  const starters = ['Hi'];

  it('returns starters when fresh', () => {
    expect(resolveConversationStarters(false, 0, starters)).toBe(starters);
  });

  it('returns empty when starter sent', () => {
    expect(resolveConversationStarters(true, 0, starters)).toEqual([]);
  });

  it('returns empty when messages exist', () => {
    expect(resolveConversationStarters(false, 5, starters)).toEqual([]);
  });
});

describe('buildCanvasProps', () => {
  // #4106: the builder chip's opener reaches the transcript through the canvas group.
  it('hands the builder-entity opener to the transcript', () => {
    const onOpenBuilderEntity = vi.fn();
    expect(buildCanvasProps({ onOpenBuilderEntity }).onOpenBuilderEntity).toBe(onOpenBuilderEntity);
    expect(buildCanvasProps(undefined).onOpenBuilderEntity).toBeUndefined();
  });
});
