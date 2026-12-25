import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { SubAgentGroupable } from '@/entities/message/lib/subAgentGrouping';
import { buildToolActions } from '@/entities/message/lib/toolActions';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { resetConfigForTests } from '@/shared/config/get-config';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { server } from '@/test/setup';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import { resolveAnswerAttachments } from './AnswerAttachments';
import { ApplicationAnswer } from './ApplicationAnswer';

const globals = globalThis as unknown as Record<string, unknown>;

afterEach(() => {
  delete globals['elitea_ui_config'];
  resetConfigForTests();
  resetGeneratedClient();
  vi.restoreAllMocks();
});

describe('Assistant answer attachments & HTML preview', () => {
  it('renders persisted skill-output attachments (html preview, storage image, json) without remove buttons', async () => {
    globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });
    server.use(
      http.get('/api/v2/artifacts/objects/00000001-0000-4000-8001-000000000000/chat-attachments/*', () =>
        new HttpResponse('<!doctype html><html><body><h1>Dashboard</h1></body></html>', {
          status: 200,
          headers: { 'Content-Type': 'text/html' },
        }),
      ),
    );

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const message = {
      id: 'ans-1',
      role: 'assistant',
      content: 'Generated all three deliverables.',
      createdAt: '2026-12-06T09:40:00Z',
      messageItems: [
        {
          id: '00000128-0000-4000-8001-000000000000',
          uuid: 'att-img-1',
          item_type: 'attachment_message',
          item_details: {
            attachment_type: 'image',
            bucket: 'chat-attachments',
            name: 'conv-uuid/skill-out-06f6a0ee647810e7--chart.png',
            filepath: '/chat-attachments/conv-uuid/skill-out-06f6a0ee647810e7--chart.png',
            content: [{ type: 'text', text: 'Generated chart.png' }],
          },
        },
        {
          id: '00000129-0000-4000-8001-000000000000',
          uuid: 'att-html-1',
          item_type: 'attachment_message',
          item_details: {
            attachment_type: 'document',
            bucket: 'chat-attachments',
            name: 'conv-uuid/skill-out-06f6a0ee647810e7--dashboard.html',
            filepath: '/chat-attachments/conv-uuid/skill-out-06f6a0ee647810e7--dashboard.html',
            content: [{ type: 'text', text: 'Generated dashboard.html' }],
          },
        },
        {
          id: '00000130-0000-4000-8001-000000000000',
          uuid: 'att-json-1',
          item_type: 'attachment_message',
          item_details: {
            attachment_type: 'document',
            bucket: 'chat-attachments',
            name: 'conv-uuid/skill-out-06f6a0ee647810e7--metrics.json',
            filepath: '/chat-attachments/conv-uuid/skill-out-06f6a0ee647810e7--metrics.json',
            content: [{ type: 'text', text: 'Generated metrics.json' }],
          },
        },
      ],
    } as unknown as ChatMessage;

    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ApplicationAnswer
          answer={message}
          messageId="ans-1"
          feedback={{ projectId: '00000001-0000-4000-8001-000000000000', enabled: true }}
          isLastMessage
        />
      </QueryClientProvider>,
    );

    const cards = screen.getAllByTestId('chat-artifact-file-card');
    expect(cards.map((c) => c.getAttribute('data-name'))).toEqual([
      'chart.png',
      'dashboard.html',
      'metrics.json',
    ]);
    expect(screen.queryByLabelText('Remove attachment')).not.toBeInTheDocument();

    const previewBtn = screen.getByTestId('attachment-preview-html');
    fireEvent.click(previewBtn);

    await waitFor(() => {
      const iframe = screen.getByTestId('html-preview-iframe');
      expect(iframe.getAttribute('sandbox')).toBe('allow-scripts');
      expect(iframe.getAttribute('sandbox')).not.toContain('allow-same-origin');
    });
  });

  it('falls back to settled run_skill_script tool output refs until persisted attachment_message items arrive', () => {
    const toolActions = [
      {
        id: 't1',
        type: 'tool',
        name: 'run_skill_script',
        status: 'complete',
        output: JSON.stringify({
          artifacts: [
            {
              artifact_id: 'att-6ffa9ea5',
              path: 'dashboard.html',
              bucket: 'chat-attachments',
              filepath: '/chat-attachments/conv-uuid/skill-out-06f6a0ee647810e7--dashboard.html',
            },
          ],
        }),
      },
    ] as unknown as readonly SubAgentGroupable[];

    expect(resolveAnswerAttachments(undefined, toolActions, true)).toEqual([]);

    const fallback = resolveAnswerAttachments(undefined, toolActions, false);
    expect(fallback).toHaveLength(1);
    expect((fallback[0] as unknown as Record<string, Record<string, unknown>>)['item_details']?.['name']).toBe('dashboard.html');

    const persisted = [
      {
        id: '00000129-0000-4000-8001-000000000000',
        uuid: 'att-html-1',
        item_type: 'attachment_message',
        item_details: {
          name: 'conv-uuid/skill-out-06f6a0ee647810e7--dashboard.html',
          filepath: '/chat-attachments/conv-uuid/skill-out-06f6a0ee647810e7--dashboard.html',
          bucket: 'chat-attachments',
          attachment_type: 'file',
        },
      },
    ] as unknown as ChatMessage['messageItems'];

    const settled = resolveAnswerAttachments(persisted, toolActions, false);
    expect(settled).toHaveLength(1);
    expect((settled[0] as unknown as Record<string, unknown>)['uuid']).toBe('att-html-1');
  });

  it('renders live SSE ToolActionDraft toolOutputs attachment cards immediately upon turn settlement without messageItems', async () => {
    globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const liveToolActions = [
      {
        id: 'tc-live-1',
        type: 'tool',
        name: 'artifact_write',
        status: 'complete',
        toolOutputs: JSON.stringify({
          attachments: [
            {
              name: 'live-report.html',
              filepath: '/chat-attachments/conv-live/live-report.html',
              bucket: 'chat-attachments',
            },
          ],
        }),
      },
    ] as unknown as SubAgentGroupable[];

    expect(resolveAnswerAttachments(undefined, liveToolActions, true)).toEqual([]);
    const resolved = resolveAnswerAttachments(undefined, liveToolActions, false);
    expect(resolved).toHaveLength(1);

    const liveMessage = {
      id: 'ans-live-1',
      role: 'assistant',
      content: 'Report created.',
      createdAt: '2026-12-07T10:00:00Z',
    } as unknown as ChatMessage;

    const { rerender } = renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ApplicationAnswer
          answer={liveMessage}
          messageId={liveMessage.id}
          feedback={{ projectId: '00000001-0000-4000-8001-000000000000' }}
          toolActions={liveToolActions}
          status={{ isStreaming: true, isLoading: true }}
        />
      </QueryClientProvider>,
    );
    expect(screen.queryByText('live-report.html')).toBeNull();

    rerender(
      <QueryClientProvider client={queryClient}>
        <ApplicationAnswer
          answer={liveMessage}
          messageId={liveMessage.id}
          feedback={{ projectId: '00000001-0000-4000-8001-000000000000' }}
          toolActions={liveToolActions}
          status={{ isStreaming: false, isLoading: false }}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText('live-report.html')).toBeInTheDocument();
    });
  });
  it('shows the file an Artifact create_file made after a reload, from the persisted tool output, and opens it in canvas (#3376)', async () => {
    globals['elitea_ui_config'] = { vite_server_url: '/api/v2', vite_base_uri: '/', vite_public_project_id: '00000001-0000-4000-8001-000000000000' };
    resetConfigForTests();
    configureGeneratedClient({ baseUrl: '/api/v2' });
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    // The persisted trace step as a reload reads it; the output is the exact
    // text the native create_file returns.
    const reloaded = buildToolActions(
      [],
      [
        {
          tool_name: 'create_file',
          toolkit_name: 'files',
          tool_run_id: 'run-create-1',
          timestamp_start: '2026-12-09T10:00:00Z',
          timestamp_finish: '2026-12-09T10:00:01Z',
          tool_output:
            '{"filepath": "/qa5-bucket/qa5-note.md", "filename": "qa5-note.md", "bucket": "qa5-bucket", "message": "File \'qa5-note.md\' created successfully"}',
        },
      ],
      '2026-12-09T10:00:00Z',
      undefined,
      undefined,
    ) as unknown as SubAgentGroupable[];
    expect(resolveAnswerAttachments(undefined, reloaded, false)).toHaveLength(1);

    const onOpenFileInCanvas = vi.fn();
    const message = {
      id: 'ans-reload-1',
      role: 'assistant',
      content: 'qa5-note.md',
      createdAt: '2026-12-09T10:00:02Z',
    } as unknown as ChatMessage;
    renderWithTheme(
      <QueryClientProvider client={queryClient}>
        <ApplicationAnswer
          answer={message}
          messageId={message.id}
          feedback={{ projectId: '00000001-0000-4000-8001-000000000000' }}
          toolActions={reloaded}
          status={{ isStreaming: false, isLoading: false }}
          actions={{ onOpenFileInCanvas }}
        />
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.getAllByText('qa5-note.md').length).toBeGreaterThan(0);
    });
    fireEvent.click(screen.getByTestId('attachment-open-in-canvas'));
    expect(onOpenFileInCanvas).toHaveBeenCalledWith({ bucket: 'qa5-bucket', name: 'qa5-note.md' });
  });
});
