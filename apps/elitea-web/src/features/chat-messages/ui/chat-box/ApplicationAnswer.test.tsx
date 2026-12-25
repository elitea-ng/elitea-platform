import { describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { normaliseAssistantMessage } from '@/entities/message';

import type { ChatMessage } from '../../lib/convertMessagesToChatHistory';
import type { ChatContinueAuthModalSlotProps } from '../chat-continue/ChatContinue';
import { ApplicationAnswer } from './ApplicationAnswer';

describe('ApplicationAnswer', () => {
  it.each(['sharepoint', 'openapi', 'custom-delegated'])('opens configured %s OAuth without losing public settings', (toolkitType) => {
    const onContinue = vi.fn();
    const publicMetadata = {
      authorization_servers: ['https://login.example.test'],
      oauth_authorization_server: {
        authorization_endpoint: 'https://login.example.test/authorize',
        token_endpoint: 'https://login.example.test/token',
      },
      provided_settings: { mcp_client_id: 'public-client', mcp_client_secret: '********', scopes: ['offline_access', 'read'] },
      configuration_uuid: 'config-1',
      toolkit_id: '00000012-0000-4000-8001-000000000000',
    };
    const answer = normaliseAssistantMessage({
      id: 'response-row', uuid: 'answer-configured', content: '',
      created_at: '2026-09-06T00:00:00Z',
      meta: { authorization_requests: [{
        interrupt_id: 'auth-configured', tool_call_id: 'call-1', guardrail_type: 'mcp_auth',
        available_actions: ['authorize', 'skip'], parent_agent_name: 'Child',
        server_url: 'https://api.example.test', toolkit_type: toolkitType,
        resource_metadata: publicMetadata,
      }] },
    }, [], undefined) as unknown as ChatMessage;
    const renderAuthModal = vi.fn((props: ChatContinueAuthModalSlotProps) => <button onClick={() => { props.onClose(true); }}>Complete OAuth</button>);
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} toolActions={answer.toolActions}
      continuation={{ onContinueMcpExecution: onContinue, renderAuthModal }} />);
    fireEvent.click(screen.getByRole('button', { name: 'Authorize' }));
    expect(onContinue).not.toHaveBeenCalled();
    expect(renderAuthModal.mock.lastCall?.[0]).toMatchObject({
      toolkitId: '00000012-0000-4000-8001-000000000000',
      mcpAuthMetadata: { configurationUuid: 'config-1', providedSettings: publicMetadata.provided_settings,
        oauthAuthorizationServer: publicMetadata.oauth_authorization_server },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Complete OAuth' }));
    expect(onContinue).toHaveBeenCalledExactlyOnceWith('answer-configured', false, 'auth-configured');
  });

  it('does not invent endpoints after configured OAuth discovery fails', () => {
    const answer = { id: 'answer-unavailable', role: 'assistant', content: '', toolActions: [{
      id: 'auth-1', authorizationRequestId: 'auth-1', type: 'toolkit', status: 'action_required',
      toolMeta: { interrupt_id: 'auth-1', resource_metadata: {
        authorization_servers: ['https://login.example.test'], provided_settings: { mcp_client_id: 'public-client' },
      } },
      toolOutputs: { server_url: 'https://api.example.test' },
    }] } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} toolActions={answer.toolActions}
      continuation={{ renderAuthModal: () => null, onContinueMcpExecution: vi.fn() }} />);
    expect(screen.getByRole('button', { name: 'Authorize' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Skip' })).toBeEnabled();
    expect(screen.getByText('Authorization details are unavailable. You can skip this tool.')).toBeInTheDocument();
  });

  it('reloads exact parallel Skip controls without inventing OAuth discovery data', () => {
    const onContinue = vi.fn();
    const answer = normaliseAssistantMessage({
      id: 'response-row',
      uuid: 'answer-pending',
      content: 'Both children need authorization.',
      created_at: '2026-09-06T00:00:00Z',
      meta: {
        authorization_requests: ['name', 'surname'].map((id) => ({
          interrupt_id: `auth-${id}`,
          tool_call_id: `call-${id}`,
          guardrail_type: 'mcp_auth',
          available_actions: ['authorize', 'skip'],
          parent_agent_name: `${id} resolver`,
          parent_agent_call_id: `child-${id}`,
          parent_agent_path: [{ name: `${id} resolver`, call_id: `child-${id}` }],
          resource_metadata: null,
          authorization_servers: null,
        })),
      },
    }, [], undefined) as unknown as ChatMessage;

    renderWithTheme(<ApplicationAnswer
      answer={answer}
      messageId={answer.id}
      toolActions={answer.toolActions}
      continuation={{ onContinueMcpExecution: onContinue }}
    />);

    const skipButtons = screen.getAllByRole('button', { name: 'Skip' });
    expect(skipButtons).toHaveLength(2);
    // Reference `AnswerApprovals`: each delegated request sits in its own
    // instance accordion, below the answer content, as a bare card.
    const bucket = screen.getAllByTestId('chat-answer-nested-agent-accordion-details-surname resolver').at(-1) as HTMLElement;
    const answerText = screen.getByText('Both children need authorization.');
    expect(answerText.compareDocumentPosition(bucket) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    expect(screen.getAllByTestId('chat-answer-nested-agent-accordion-summary-name resolver').at(-1)?.textContent).toBe('name resolver');
    for (const button of screen.getAllByRole('button', { name: 'Authorize' })) {
      expect(button).toBeDisabled();
    }
    fireEvent.click(skipButtons[1]!);
    expect(onContinue).toHaveBeenCalledExactlyOnceWith('answer-pending', true, 'auth-surname');
  });

  it('renders durable partial content with its terminal error', () => {
    const answer = {
      id: 'answer-1',
      role: 'assistant',
      content: 'The response reached this durable point.',
      exception: 'The runtime operation failed.',
    } as ChatMessage;

    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);

    expect(screen.getByText('The response reached this durable point.')).toBeInTheDocument();
    expect(screen.getByText('The runtime operation failed.')).toBeInTheDocument();
  });

  it('restores a typed continuation failure with inspectable and copyable partial output', async () => {
    const user = userEvent.setup();
    const answer = normaliseAssistantMessage({
      id: 'partial-row', uuid: 'partial-answer', content: 'An unfinished answer.',
      created_at: '2026-09-23T00:00:00Z',
      meta: { is_error: true, error: 'Automatic continuation could not finish.',
        error_code: 'OUTPUT_CONTINUATION_EXHAUSTED' },
    }, [], undefined) as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    expect(screen.getByText('The model response is incomplete')).toBeInTheDocument();
    expect(screen.queryByText('An unfinished answer.')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Show partial response' }));
    expect(screen.getByText('An unfinished answer.')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Copy partial response' }));
    expect(await navigator.clipboard.readText()).toBe('An unfinished answer.');
    await user.click(screen.getByText('Details for support'));
    await user.click(screen.getByRole('button', { name: 'Copy error reference' }));
    expect(await navigator.clipboard.readText()).toBe('Error code: OUTPUT_CONTINUATION_EXHAUSTED\nMessage ID: partial-answer');
  });

  it('restores a refused recovery frontier with its registered text and support reference (PM-2)', async () => {
    const user = userEvent.setup();
    const text = 'This run stopped at a point where it cannot be safely continued. Nothing was repeated. Start it again, and share the support reference with your administrator if it happens again.';
    const answer = normaliseAssistantMessage({
      id: 'frontier-row', uuid: 'frontier-answer', content: '',
      created_at: '2026-10-29T00:00:00Z',
      meta: { is_error: true, error: text, error_code: 'RECOVERY_FRONTIER_UNSUPPORTED' },
    }, [], undefined) as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    expect(screen.getByText(text)).toBeInTheDocument();
    await user.click(screen.getByText('Details for support'));
    await user.click(screen.getByRole('button', { name: 'Copy error reference' }));
    expect(await navigator.clipboard.readText()).toBe('Error code: RECOVERY_FRONTIER_UNSUPPORTED\nMessage ID: frontier-answer');
  });

  it('copies a message reference for untyped failures without copying private output', async () => {
    const user = userEvent.setup();
    const answer = { id: 'failed-message', role: 'assistant', content: 'Private output',
      exception: 'The runtime operation failed.' } as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    await user.click(screen.getByText('Details for support'));
    await user.click(screen.getByRole('button', { name: 'Copy error reference' }));
    expect(await navigator.clipboard.readText()).toBe('Message ID: failed-message');
  });

  it('does not present the welcome placeholder id as a failure reference', () => {
    const answer = { id: 'welcome_message_id', role: 'assistant', content: 'Failed', exception: 'The run failed.' } as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    expect(screen.getByTestId('failure-reference')).not.toHaveTextContent('welcome_message_id');
    expect(screen.getByTestId('failure-reference')).toHaveTextContent('No error reference is available');
  });

  it('does not show an error reference for successful responses', () => {
    const answer = { id: 'success', role: 'assistant', content: 'Complete' } as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    expect(screen.queryByTestId('failure-reference')).not.toBeInTheDocument();
  });

  it('shows the run brief at the top and the goal check under the answer (ADR-0045 decision 11)', () => {
    const answer = {
      id: 'checked',
      role: 'assistant',
      name: 'Agent',
      createdAt: '2026-11-03T12:00:00Z',
      content: 'Complete',
      runBrief: { state: 'ready', brief: { goal: 'Write the report', done_when: [{ id: 'c1', text: 'It has a summary' }], constraints: [], assumptions: [], ambiguity: 'low' } },
      goalCheck: { outcome: 'blocked', conditions: [], met: 0, total: 1, reason: 'No data source' },
    } as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    const card = screen.getByTestId('run-brief-card');
    const notice = screen.getByTestId('goal-check-notice');
    expect(card).toHaveTextContent('Goal: Write the report · Done when: 1 check');
    expect(notice).toHaveTextContent('Blocked on: No data source');
    expect(card.compareDocumentPosition(screen.getByText('Complete')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByText('Complete').compareDocumentPosition(notice) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('copies authoritative text items without duplicating collapsed group content', async () => {
    const user = userEvent.setup();
    const answer = { id: 'items', role: 'assistant', content: 'Stale group text',
      exception: 'Incomplete', failureCode: 'OUTPUT_CONTINUATION_EXHAUSTED',
      messageItems: [{ id: '00000001-0000-4000-8001-000000000000', item_type: 'text_message', item_details: { content: 'First fragment' } },
        { id: '00000002-0000-4000-8001-000000000000', item_type: 'text_message', item_details: { content: 'Second fragment' } }],
    } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    await user.click(screen.getByRole('button', { name: 'Copy partial response' }));
    expect(await navigator.clipboard.readText()).toBe('First fragment\n\nSecond fragment');
  });

  it('shows continuation guidance without empty partial-output controls', () => {
    const answer = { id: 'empty', role: 'assistant', content: '',
      exception: 'Automatic continuation could not finish.',
      failureCode: 'OUTPUT_CONTINUATION_EXHAUSTED' } as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    expect(screen.getByTestId('continuation-error')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Copy partial response' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Show partial response' })).not.toBeInTheDocument();
  });

  it('renders a refusal that arrived before any content', () => {
    // The shape `recordStreamFailure` appends when a run is refused before it
    // streams anything (`lib/chatStreamSettle.ts`): no content, no tool
    // actions, only the reason. Nothing else on the row would be visible, so
    // if the exception did not render the turn would look like a lost message
    // — which is exactly what a live stack showed.
    const answer = {
      id: 'answer-2',
      role: 'assistant',
      content: '',
      exception: 'Configuration type is not supported.',
      isStreaming: false,
      isLoading: false,
    } as ChatMessage;

    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);

    expect(screen.getByTestId('error-trace')).toBeInTheDocument();
    expect(screen.getByText('Configuration type is not supported.')).toBeInTheDocument();
  });

  it('renders every authorization request and resumes only after OAuth succeeds', () => {
    const onContinue = vi.fn();
    const action = (id: string) => ({
      id,
      authorizationRequestId: id,
      type: 'toolkit',
      status: 'action_required',
      toolMeta: { interrupt_id: id, authorization_servers: ['https://login.example.test'] },
      toolOutputs: { server_url: 'https://mcp.example.test' },
    });
    const answer = {
      id: 'answer-auth',
      role: 'assistant',
      content: '',
      toolActions: [action('auth-1'), action('auth-2')],
    } as unknown as ChatMessage;

    renderWithTheme(<ApplicationAnswer
      answer={answer}
      messageId={answer.id}
      toolActions={answer.toolActions}
      continuation={{
        onContinueMcpExecution: onContinue,
        renderAuthModal: (props) => <button onClick={() => { props.onClose(true); }}>Complete OAuth</button>,
      }}
    />);

    expect(screen.getAllByRole('button', { name: 'Authorize' })).toHaveLength(2);
    fireEvent.click(screen.getAllByRole('button', { name: 'Authorize' })[0]!);
    expect(onContinue).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Complete OAuth' }));
    expect(onContinue).toHaveBeenCalledWith('answer-auth', false, 'auth-1');
  });
});

/**
 * The two elements this row lacked entirely, both visible in every reference
 * screenshot and measured on the live production transcript.
 */
describe('ApplicationAnswer caption line and reasoning summary', () => {
  const withActions = {
    id: 'answer-3',
    role: 'assistant',
    content: 'Hello! How can I help you today?',
    createdAt: '2026-08-29T10:00:00Z',
    toolActions: [
      {
        id: 'step-1',
        type: 'thinking_step',
        status: 'complete',
        name: 'Thinking step',
        content: 'The user is greeting me.',
        created_at: '2026-08-29T10:00:00Z',
        timestamp: '2026-08-29T10:00:01Z',
        ended_at: '2026-08-29T10:00:01Z',
      },
    ],
  } as unknown as ChatMessage;

  it('draws the reply as plain text under a name caption, the thinking first and the time in the action row', () => {
    renderWithTheme(
      <ApplicationAnswer
        answer={withActions}
        messageId={withActions.id}
        toolActions={withActions.toolActions}
        author={{ participantName: 'Elitea' }}
      />,
    );

    // The caption is the participant's mark and name, not the old `<mark> Elitea to Message` line.
    expect(screen.getByTestId('chat-message-author')).toHaveTextContent('Elitea');
    // Thinking, then the text, then the row that ends in the time.
    const thinking = screen.getByRole('button', { name: /Worked for/ });
    const text = screen.getByText('Hello! How can I help you today?');
    expect(thinking.compareDocumentPosition(text) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const time = screen.getByTestId('chat-message-time');
    expect(time.closest('[data-reply-actions]')).not.toBeNull();
    expect(text.compareDocumentPosition(time) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('captions every reply: the participant, else the answer author, else a generic label (issue 2029)', () => {
    const plain = { ...withActions, authorName: undefined } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={plain} messageId={plain.id} />);
    expect(screen.getByTestId('chat-message-author')).toHaveTextContent('Assistant');
    cleanup();
    const named = { ...withActions, authorName: 'gpt-x' } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={named} messageId={named.id} />);
    expect(screen.getByTestId('chat-message-author')).toHaveTextContent('gpt-x');
    cleanup();
    renderWithTheme(
      <ApplicationAnswer answer={withActions} messageId={withActions.id} author={{ participantName: 'Pipeline Alpha' }} />,
    );

    expect(screen.getByTestId('chat-message-author')).toHaveTextContent('Pipeline Alpha');
    expect(screen.getByTestId('chat-message-avatar')).toBeInTheDocument();
  });

  it('moves the "Using N memories" chip into the action row', () => {
    const answer = { ...withActions, memoriesUsed: 2 } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} author={{ participantName: 'Elitea' }} />);

    const chip = screen.getByTestId('chat-message-memories-used');
    expect(chip).toHaveTextContent('Using 2 memories');
    expect(chip.closest('[data-reply-actions]')).not.toBeNull();
  });

  it('collapses the reasoning behind a "Thought for ..." summary instead of dumping it inline', () => {
    // Reasoning steps used to render as flat, always-open `ActionView` rows
    // under a bright "Thinking step" heading, so the whole chain of thought sat
    // above every answer. The production row shows ONE collapsed line.
    renderWithTheme(
      <ApplicationAnswer
        answer={withActions}
        messageId={withActions.id}
        toolActions={withActions.toolActions}
        author={{ participantName: 'Elitea' }}
      />,
    );

    const summary = screen.getByRole('button', { name: /Worked for/ });
    expect(summary).toBeInTheDocument();
    expect(summary.getAttribute('aria-expanded')).toBe('false');
    // The step text is still in the tree (MUI keeps a collapsed panel
    // mounted) but its panel is closed, so none of it is on screen — the
    // defect was that it had no panel at all and rendered flat above the
    // answer.
    const panel = screen.getByText('The user is greeting me.').closest('.MuiCollapse-root');
    expect(panel).not.toBeNull();
    expect(panel?.className).toContain('MuiCollapse-hidden');
  });

  it('opens the reasoning panel of a turn the reader WATCHED stream, on demand', async () => {
    // The regression the toolkit journey caught, and the reason a click test
    // on a freshly-mounted row could not: this panel mounts with its first
    // action, which arrives while the turn is still streaming. MUI decides
    // controlled-vs-uncontrolled once, on that first render, so a panel that
    // took `expanded` only while `isStreaming` mounted CONTROLLED and stayed
    // controlled — and it was passed no `onChange`. When the turn settled the
    // panel closed and the summary became inert: every tool call and every
    // reasoning step of the turn was unreachable until a page reload.
    //
    // Reloading is what the earlier test above renders, which is why it kept
    // passing. The transition is the subject here, so the render starts
    // streaming and the flag is dropped exactly as the settle path drops it.
    const user = userEvent.setup();
    const { rerender } = renderWithTheme(
      <ApplicationAnswer
        answer={withActions}
        messageId={withActions.id}
        toolActions={withActions.toolActions}
        author={{ participantName: 'Elitea' }}
        status={{ isStreaming: true }}
      />,
    );

    // Folded while the turn runs: the reader opens it on demand.
    expect(screen.getByRole('button', { name: /Worked for/ }).getAttribute('aria-expanded')).toBe('false');

    rerender(
      <ApplicationAnswer
        answer={withActions}
        messageId={withActions.id}
        toolActions={withActions.toolActions}
        author={{ participantName: 'Elitea' }}
        status={{ isStreaming: false }}
      />,
    );

    // Still folded once the turn settles; the summary stays live, so the
    // reader can open it.
    const summary = screen.getByRole('button', { name: /Worked for/ });
    expect(summary.getAttribute('aria-expanded')).toBe('false');

    await user.click(summary);
    expect(summary.getAttribute('aria-expanded')).toBe('true');
    await user.click(screen.getByRole('button', { name: /Thought for/ }));
    expect(screen.getByText('The user is greeting me.')).toBeVisible();
  });
});

// Issue #625 item 1: per-word TTS highlight sync. `spokenRange` is one GLOBAL
// range (`useReadAloud`'s state, not per-message), so this row must gate it
// on `speakingMessageId` itself rather than trust the caller never to pass it
// for a row TTS is not reading.
describe('ApplicationAnswer TTS highlight gating', () => {
  const answer = {
    id: 'answer-tts',
    role: 'assistant',
    content: 'the quick brown fox',
  } as ChatMessage;

  it('highlights the spoken word when this row is the one speakingMessageId names', () => {
    const start = answer.content.indexOf('quick');
    renderWithTheme(
      <ApplicationAnswer
        answer={answer}
        messageId={answer.id}
        tts={{ speakingMessageId: answer.id, spokenRange: { start, end: start + 'quick'.length } }}
      />,
    );

    expect(screen.getByTestId('spoken-highlight')).toHaveTextContent('quick');
  });

  it('does not highlight when speakingMessageId names a DIFFERENT row', () => {
    const start = answer.content.indexOf('quick');
    renderWithTheme(
      <ApplicationAnswer
        answer={answer}
        messageId={answer.id}
        tts={{ speakingMessageId: 'some-other-message', spokenRange: { start, end: start + 'quick'.length } }}
      />,
    );

    expect(screen.queryByTestId('spoken-highlight')).not.toBeInTheDocument();
  });

  it('does not highlight while TTS is idle (no speakingMessageId, no spokenRange)', () => {
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);

    expect(screen.queryByTestId('spoken-highlight')).not.toBeInTheDocument();
  });
});

// "Open as document" (issue #879) — carves the WHOLE answer into a
// `document` canvas, forcing the kind rather than guessing it (the answer
// action always means "this is prose", unlike the selection-drag affordance
// which has to infer it from the highlighted text's shape).
describe('ApplicationAnswer copy choices (issue 4336)', () => {
  const answer = { id: 'answer-copy-1', role: 'assistant', content: '**Bold** answer' } as ChatMessage;

  it('copies the markdown from the Copy button and the plain text from the more-actions menu', async () => {
    const user = userEvent.setup();
    const onCopy = vi.fn();
    const onCopyText = vi.fn();
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} actions={{ onCopy, onCopyText }} />);

    await user.click(screen.getByRole('button', { name: 'Copy to clipboard' }));
    expect(onCopy).toHaveBeenCalledTimes(1);
    expect(onCopyText).not.toHaveBeenCalled();

    await user.click(screen.getByTestId('answer-more-actions'));
    await user.click(screen.getByTestId('answer-copy-text'));
    expect(onCopyText).toHaveBeenCalledTimes(1);
  });

  it('offers no plain-text row without its handler', async () => {
    const user = userEvent.setup();
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} actions={{ onCopy: vi.fn(), onDelete: vi.fn() }} />);
    await user.click(screen.getByTestId('answer-more-actions'));
    expect(screen.queryByTestId('answer-copy-text')).not.toBeInTheDocument();
  });
});

describe('ApplicationAnswer "Open as document" action (issue #879)', () => {
  const answer = {
    id: 'answer-doc-1',
    role: 'assistant',
    content: 'A whole prose answer, not yet split into any canvas.',
  } as ChatMessage;

  it('carves the whole answer out as a document canvas when clicked', async () => {
    const user = userEvent.setup();
    const onCreateCanvasFromSelection = vi.fn();
    renderWithTheme(
      <ApplicationAnswer
        answer={answer}
        messageId={answer.id}
        actions={{ onCreateCanvasFromSelection }}
      />,
    );

    // A row in the reply's ⋯ menu.
    await user.click(screen.getByTestId('answer-more-actions'));
    await user.click(screen.getByTestId('answer-open-as-document'));

    expect(onCreateCanvasFromSelection).toHaveBeenCalledWith({
      messageGroupUuid: answer.id,
      selectedText: answer.content,
      messageItemId: undefined,
      kind: 'document',
      // The action's name promises the EDITOR, not just a carved block.
      openAfterCreate: true,
    });
  });

  it('renders no such control without a canvas-creation handler', () => {
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} />);
    expect(screen.queryByTestId('answer-open-as-document')).not.toBeInTheDocument();
  });

  it('renders no such control for an answer with no words to carve', () => {
    const empty = { id: 'answer-doc-2', role: 'assistant', content: '' } as ChatMessage;
    renderWithTheme(
      <ApplicationAnswer
        answer={empty}
        messageId={empty.id}
        actions={{ onCreateCanvasFromSelection: vi.fn() }}
      />,
    );
    expect(screen.queryByTestId('answer-open-as-document')).not.toBeInTheDocument();
  });
});

/**
 * #1098: an answer that holds a canvas can be regenerated. The server keeps
 * the canvas (and its versions) and replaces only the words, so the client
 * must neither disable the action nor hide the loader behind the kept canvas.
 */
describe('ApplicationAnswer regenerate with a canvas (#1098)', () => {
  const canvasItem = {
    id: '00009102-0000-4000-8001-000000000000',
    item_type: 'canvas_message',
    order_index: 0,
    item_details: {
      id: '00009102-0000-4000-8001-000000000000',
      uuid: '60000000-0000-4000-8000-000000001098',
      item_type: 'canvas_message',
      name: 'Edited canvas',
      canvas_type: 'document',
      canvas_content: 'What the user wrote.',
      code_language: 'document',
      editors: [],
      latest_version: { id: '00000005-0000-4000-8001-000000000000', canvas_content: 'What the user wrote.', code_language: 'document', created_at: '2026-11-01T10:00:00Z' },
    },
  };

  it('offers an enabled Regenerate on an answer that holds a canvas', async () => {
    const user = userEvent.setup();
    const onRegenerate = vi.fn();
    const answer = { id: 'answer-canvas-1', role: 'assistant', content: '', messageItems: [canvasItem] } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} isLastMessage actions={{ onRegenerate }} />);

    const regenerate = screen.getByRole('button', { name: 'Regenerate' });
    expect(regenerate).toBeEnabled();
    await user.click(regenerate);
    expect(onRegenerate).toHaveBeenCalledTimes(1);
  });

  it('shows the loader while a canvas answer regenerates, although the canvas is kept', () => {
    const answer = { id: 'answer-canvas-2', role: 'assistant', content: '', messageItems: [canvasItem] } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} isLastMessage status={{ isLoading: true }} />);
    expect(screen.getByText('Loading...')).toBeInTheDocument();
  });
});

/**
 * issue 975: a REGENERATED answer must be captioned with the time it was
 * regenerated. The row is rewritten in place and keeps its `createdAt`, so a
 * caption reading that field alone put fresh text under the time the text it
 * REPLACED had arrived.
 */
describe('ApplicationAnswer caption time', () => {
  const twoDaysAgo = new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString();
  const justNow = new Date(Date.now() - 30 * 1000).toISOString();

  it('captions a rewritten answer with its update time, not its creation time', () => {
    const answer = {
      id: 'answer-time-1',
      role: 'assistant',
      content: 'The regenerated answer.',
      createdAt: twoDaysAgo,
      updatedAt: justNow,
    } as unknown as ChatMessage;

    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} author={{ participantName: 'Elitea' }} />);

    // `formatDistanceToNow` rounds, so the assertion is on the DISTANCE being
    // minutes rather than days — which is the claim — not on one wording.
    expect(screen.getByText(/minute[s]? ago|less than a minute ago/)).toBeInTheDocument();
    expect(screen.queryByText(/2 days ago/), 'the replaced text’s time must not caption the new text').toBeNull();
  });

  it('falls back to the creation time for an answer that was never rewritten', () => {
    const answer = {
      id: 'answer-time-2',
      role: 'assistant',
      content: 'The original answer.',
      createdAt: twoDaysAgo,
    } as unknown as ChatMessage;

    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} author={{ participantName: 'Elitea' }} />);

    expect(screen.getByText(/2 days ago/)).toBeInTheDocument();
  });

  it('renders the answer surface as a full-width card with border styling and swarm badge for child replies', () => {
    const answer = {
      id: 'answer-card-1',
      role: 'assistant',
      content: 'Card styled response.',
    } as unknown as ChatMessage;
    renderWithTheme(
      <ApplicationAnswer
        answer={answer}
        messageId={answer.id}
        author={{ participantName: 'Elitea', isSwarmChild: true, swarmAgentName: 'Researcher' }}
      />,
    );
    expect(screen.getByText('Researcher')).toBeInTheDocument();
    const surface = screen.getByTestId('chat-answer-content');
    expect(surface).toHaveStyle({ width: '100%' });
  });

  it('suppresses a lingering pending run brief once the turn has settled', () => {
    const pendingBrief = {
      state: 'pending',
      goal: 'Audit webhooks',
      constraints: [],
      deliverables: [],
      riskFlags: [],
      clarifyingQuestions: [],
    };
    const answer = {
      id: 'answer-brief-1',
      role: 'assistant',
      content: 'Completed audit.',
      runBrief: pendingBrief,
    } as unknown as ChatMessage;

    const { rerender } = renderWithTheme(
      <ApplicationAnswer answer={answer} messageId={answer.id} status={{ isLoading: true, isStreaming: true }} />,
    );
    expect(screen.getByTestId('run-brief-card')).toHaveTextContent('Writing the brief');

    rerender(
      <ApplicationAnswer answer={answer} messageId={answer.id} status={{ isLoading: false, isStreaming: false }} />,
    );
    expect(screen.queryByTestId('run-brief-card')).toBeNull();
  });

  // #4091: a pinned or mentioned skill the run applied shows in the reply's steps.
  it('shows the skills the run applied as steps, and none for a skill the model loaded itself', () => {
    const answer = {
      id: 'answer-skills', role: 'assistant', content: 'Hi! Nice to meet you.',
      responseMetadata: { invoked_skills: [{ skill_id: '00000007-0000-4000-8001-000000000000', name: 'first' }, { skill_id: '00000008-0000-4000-8001-000000000000', name: 'by-model', loaded_by_model: true }] },
    } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} toolActions={[]} />);
    expect(screen.getByText('Skill applied:')).toBeInTheDocument();
    expect(screen.getByText('first')).toBeInTheDocument();
    expect(screen.queryByText('by-model')).toBeNull();
  });

  it('shows the same step for a reply read back from the stored message', () => {
    const answer = { id: 'answer-stored', role: 'assistant', content: 'Hi!', invokedSkills: [{ skill_id: '00000007-0000-4000-8001-000000000000', name: 'first' }] } as unknown as ChatMessage;
    renderWithTheme(<ApplicationAnswer answer={answer} messageId={answer.id} toolActions={[]} />);
    expect(screen.getByText('Skill applied:')).toBeInTheDocument();
  });
});
