import { act, render, renderHook, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useChatStreamTransport } from '@/features/chat-messages/model/useChatStreamTransport';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { installTestEventSource, type TestEventSourceRegistry } from '@/shared/api/sse/testing';
import { resetConfigForTests } from '@/shared/config/get-config';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';
import { useChatBoxComposer } from '@/widgets/chat-box/ui/hooks/useChatBoxComposer';

import { UserInputFooter } from './UserInputFooter';
import type { UserInputStyles } from './UserInput.styles';

const mockStyles = {
  footerRow: {},
  actionButtonsGroup: {},
  footerRightGroup: {},
  buttonWrapper: {},
  stopButton: () => ({}),
} as unknown as UserInputStyles;

const BASE = '/api/v2';
const globals = globalThis as unknown as Record<string, unknown>;
let registry: TestEventSourceRegistry;

beforeEach(() => {
  registry = installTestEventSource();
  globals['elitea_ui_config'] = {
    vite_server_url: BASE,
    vite_base_uri: '/',
    vite_public_project_id: 'public-1',
  };
  resetConfigForTests();
  configureGeneratedClient({ baseUrl: BASE });
});

afterEach(() => {
  registry.restore();
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
});

describe('V4 immediate Stopping... state and pipeline composer zero-steering guard', () => {
  it('disables StopButton immediately and renders Stopping... label when isStopping is true', async () => {
    const user = userEvent.setup();
    const onStop = vi.fn();
    const baseControlProps = {
      isSpeakingMode: false,
      isRecording: false,
      question: '',
      disabledSend: false,
      onEnterSpeakingMode: undefined,
      onExitSpeakingMode: undefined,
      onSend: vi.fn(),
      tooltipOfSendButton: undefined,
      config: undefined,
    };
    const { rerender } = renderWithTheme(
      <UserInputFooter
        footer={null}
        showStop
        showSend={false}
        sendControl={undefined}
        sendControlProps={baseControlProps}
        showLoading={false}
        uploadProgress={undefined}
        onStop={onStop}
        stopButtonConfig={{ isStopping: false }}
        styles={mockStyles}
      />,
    );

    const stopBtn = screen.getByRole('button', { name: /Stop/ });
    expect(stopBtn).toBeEnabled();
    await user.click(stopBtn);
    expect(onStop).toHaveBeenCalledTimes(1);

    rerender(
      <UserInputFooter
        footer={null}
        showStop
        showSend={false}
        sendControl={undefined}
        sendControlProps={baseControlProps}
        showLoading={false}
        uploadProgress={undefined}
        onStop={onStop}
        stopButtonConfig={{ isStopping: true }}
        styles={mockStyles}
      />,
    );

    const stoppingBtn = screen.getByRole('button', { name: 'Stopping...' });
    expect(stoppingBtn).toBeDisabled();
  });

  it('sets isStopping synchronously on stop() in useChatStreamTransport even before stop API settles', async () => {
    let resolveStop: (() => void) | undefined;
    server.use(
      http.delete(`${BASE}/elitea_core/task/prompt_lib/00000001-0000-4000-8001-000000000000/resp-1`, () =>
        new Promise((resolve) => {
          resolveStop = () => resolve(HttpResponse.json({ ok: true }));
        }),
      ),
    );
    const setChatHistory = vi.fn();
    const { result } = renderHook(() =>
      useChatStreamTransport({
        conversationUuid: 'conv-stop',
        setChatHistory,
        onStreamError: vi.fn(),
        onContextChanged: vi.fn(),
      }),
    );

    act(() => {
      const attached = result.current.attachExistingRun({
        run: {
          execution_id: 'exec-1',
          response_message_id: 'resp-1',
          question_id: 'q-1',
          execution_generation: 'gen-1',
          can_control: true,
          phase: 'RUNNING',
          events_url: '/api/v2/executions/00000001-0000-4000-8001-000000000000/exec-1/events',
        } as never,
        conversationUuid: 'conv-stop',
        projectId: '00000001-0000-4000-8001-000000000000',
      });
      expect(attached).toBe(true);
    });

    expect(result.current.isStopping).toBe(false);
    act(() => {
      result.current.stop();
    });
    expect(result.current.isStopping).toBe(true);
    // Repeat stop clicks while stopping remain no-ops until terminal detach
    act(() => {
      result.current.stop();
    });
    expect(result.current.isStopping).toBe(true);

    resolveStop?.();
    await act(async () => {
      await Promise.resolve();
    });
  });

  it('suppresses mid-flight steering POST when isPipelineTarget is true in useChatBoxComposer', async () => {
    const steerCalls: string[] = [];
    server.use(
      http.post(`${BASE}/elitea_core/messages/steer/*`, ({ request }) => {
        steerCalls.push(request.url);
        return HttpResponse.json({ id: 'steer-1', status: 'queued' });
      }),
    );
    let submitDuringStream: (() => void) | undefined;

    function Probe({ isPipelineTarget }: { readonly isPipelineTarget: boolean }) {
      const result = useChatBoxComposer({
        ref: { current: null },
        chatInputRef: { current: null },
        hidden: false,
        state: {
          question: 'hello mid-flight',
          setQuestion: vi.fn(),
          isInputLoading: false,
          attachments: [],
          setAttachments: vi.fn(),
          isSpeakingMode: false,
          isRecording: false,
          skillMention: {
            selectedSkills: [],
            setSelectedSkills: vi.fn(),
            activePhase: 'idle',
            clearSelection: vi.fn(),
            removeSkill: vi.fn(),
            onInputChange: vi.fn(),
            onSelectSkill: vi.fn(),
            filteredSkills: [],
          },
          skill: { argumentHintFor: vi.fn() },
          drafts: { reset: vi.fn(), save: vi.fn() },
        } as never,
        data: {
          setChatHistory: vi.fn(),
          streaming: { setStreamingInfo: vi.fn(), currentStreamIdRef: { current: null } },
          attachments: { state: { items: [], isUploading: false, uploadProgress: 0 }, reset: vi.fn(), remove: vi.fn(), upload: vi.fn() },
        } as never,
        handlers: { handleSend: vi.fn(), handleStop: vi.fn() } as never,
        deleteAlert: { close: vi.fn(), confirmDelete: vi.fn(), dialogProps: {} } as never,
        messages: [],
        onChangeParticipant: vi.fn(),
        participants: [],
        isAgentsPage: false,
        isStreaming: true,
        isStopping: false,
        isPipelineTarget,
        projectId: '00000001-0000-4000-8001-000000000000',
        conversationId: 'conv-1',
        conversationUuid: 'conv-1',
        editorTest: {},
        readAloud: { stop: vi.fn() },
        onConversationCreated: undefined,
        onSkillsUnavailable: vi.fn(),
        send: {
          streamTarget: () => ({ projectId: '00000001-0000-4000-8001-000000000000', responseMessageId: 'msg-1' }),
          reattachStreamedExecution: vi.fn(),
          stop: vi.fn(),
          sendQuestion: vi.fn(),
        } as never,
        unattended: { wire: () => undefined },
      });
      submitDuringStream = () => {
        result.steering.onSend('hello mid-flight');
      };
      return null;
    }

    render(<Probe isPipelineTarget />);
    await act(async () => {
      submitDuringStream?.();
      await Promise.resolve();
    });
    expect(steerCalls).toHaveLength(0);
  });
});
