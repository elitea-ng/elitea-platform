import { describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import type { MessageGroupWire } from '@/entities/message/lib/wire';
import type { ChatMessage } from '../../lib/convertMessagesToChatHistory.types';
import { convertMessagesToChatHistory } from '../../lib/convertMessagesToChatHistory';
import { ApplicationAnswer } from './ApplicationAnswer';

const skipped = [
  { kind: 'toolkit', name: 'wiki', type: 'confluence', reason_code: 'unsupported_toolkit_family', reason: 'this toolkit type is not available on this worker yet, so its tools were left out' },
  { kind: 'internal_tool', name: 'swarm', reason_code: 'internal_tool_unsupported', reason: 'this built-in capability is not available on this worker yet' },
];
const base: ChatMessage = { id: 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', role: 'assistant', name: 'Agent', content: 'Done.', createdAt: '' };

describe('skipped capabilities notice', () => {
  it('names each skipped capability once with its reason, from the live final frame', () => {
    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [...skipped, skipped[0]], more: 4 } } }} messageId={base.id} />);
    const notice = screen.getByTestId('skipped-capabilities-notice');
    expect(notice).toHaveTextContent('Some tools were not available in this reply');
    expect(notice).toHaveTextContent('Toolkit wiki (confluence): this toolkit type is not available on this worker yet, so its tools were left out.');
    expect(notice).toHaveTextContent('Built-in capability swarm');
    expect(notice.querySelectorAll('p')).toHaveLength(3);
    expect(notice).toHaveTextContent('4 more not shown.');
  });

  // The Web search module is left out when no provider is usable at the send: the worker's sentence for a toolkit
  // without its credential would send the person looking for a credential they never chose.
  it('says "No search provider is connected" for the Web search module, not the credential sentence', () => {
    const module = { kind: 'toolkit', name: 'web_search', type: 'web', reason_code: 'toolkit.credential_unavailable', reason: 'the credential this toolkit uses was deleted or is not shared with you: select an available credential in the toolkit' };
    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [module] } } }} messageId={base.id} />);
    const notice = screen.getByTestId('skipped-capabilities-notice');
    expect(notice).toHaveTextContent('Some tools were not available in this reply');
    expect(notice).toHaveTextContent('Web search: No search provider is connected.');
    expect(notice).not.toHaveTextContent('credential');
  });

  it('says the module is not allowed here when the platform or the project does not allow the web toolkit type', () => {
    const module = { kind: 'toolkit', name: 'web_search_not_allowed', type: 'web', reason_code: 'toolkit.credential_unavailable', reason: 'the credential this toolkit uses was deleted or is not shared with you' };
    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [module] } } }} messageId={base.id} />);
    const notice = screen.getByTestId('skipped-capabilities-notice');
    expect(notice).toHaveTextContent('Web search: Web search is not allowed in this project.');
    expect(notice).not.toHaveTextContent('credential');
    expect(notice).not.toHaveTextContent('No search provider');
  });

  it('keeps the worker’s sentence for a toolkit of the web type a person attached under another name', () => {
    const own = { kind: 'toolkit', name: 'my-search', type: 'web', reason_code: 'toolkit.credential_unavailable', reason: 'the credential this toolkit uses was deleted' };
    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [own] } } }} messageId={base.id} />);
    expect(screen.getByTestId('skipped-capabilities-notice')).toHaveTextContent('Toolkit my-search (web): the credential this toolkit uses was deleted.');
  });

  it('names a left-out tool of a built toolkit that the turn called', () => {
    const tool = { kind: 'tool', name: 'github.create_file', type: 'github', reason_code: 'unsupported_tool_selection', reason: 'this tool is not available on this worker yet, so it was left out' };
    const call = { type: 'tool', name: 'create_file', status: 'error', isError: true };
    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [tool] } } }} toolActions={[call]} messageId={base.id} />);
    expect(screen.getByTestId('skipped-capabilities-notice')).toHaveTextContent('Tool github.create_file: this tool is not available on this worker yet, so it was left out.');
  });

  // #3931 (owner decision 2026-12-17): a reply that never called the left-out
  // tool lost nothing, so it carries no notice for it. A whole toolkit left
  // out is still named.
  it('names no left-out tool the turn did not call, and still names a left-out toolkit', () => {
    const indexData = { kind: 'tool', name: 'any-bucket.index_data', type: 'artifact', reason_code: 'unsupported_tool_selection', reason: "starting an index run is not a chat tool on this worker; use the toolkit's index action" };
    const read = { type: 'tool', name: 'read_file', status: 'complete' };
    const { unmount } = renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [indexData] } } }} toolActions={[read]} messageId={base.id} />);
    expect(screen.queryByTestId('skipped-capabilities-notice')).not.toBeInTheDocument();
    unmount();

    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: [indexData, skipped[0]] } } }} messageId={base.id} />);
    const notice = screen.getByTestId('skipped-capabilities-notice');
    expect(notice).toHaveTextContent('Toolkit wiki (confluence)');
    expect(notice).not.toHaveTextContent('index_data');
  });

  it('reads a reloaded reply’s calls from its persisted trace', () => {
    const indexData = { kind: 'tool', name: 'any-bucket.index_data', type: 'artifact', reason_code: 'unsupported_tool_selection', reason: 'not a chat tool' };
    const persistedTrace = { projectId: '00000001-0000-4000-8001-000000000000', conversationId: '00000002-0000-4000-8001-000000000000', messageGroupId: '00000003-0000-4000-8001-000000000000', failed: false, steps: [{ kind: 'tool_call', tool_name: 'index_data' }] };
    renderWithTheme(<ApplicationAnswer answer={{ ...base, persistedTrace, skippedCapabilities: { items: [indexData] } }} messageId={base.id} />);
    expect(screen.getByTestId('skipped-capabilities-notice')).toHaveTextContent('Tool any-bucket.index_data');
  });

  it('is restored from the persisted message after a reload', () => {
    const [restored] = convertMessagesToChatHistory([{
      id: base.id, role: 'assistant', content: 'Done.', is_streaming: false, created_at: '',
      meta: { skipped_capabilities: { items: skipped } },
    } as MessageGroupWire]);
    renderWithTheme(<ApplicationAnswer answer={restored!} messageId={base.id} />);
    expect(screen.getByTestId('skipped-capabilities-notice')).toHaveTextContent('Toolkit wiki (confluence)');
  });

  it('renders nothing when the turn served everything, or while it is still running', () => {
    const { unmount } = renderWithTheme(<ApplicationAnswer answer={base} messageId={base.id} />);
    expect(screen.queryByTestId('skipped-capabilities-notice')).not.toBeInTheDocument();
    unmount();
    renderWithTheme(<ApplicationAnswer answer={{ ...base, responseMetadata: { skipped_capabilities: { items: skipped } } }} messageId={base.id} status={{ isStreaming: true }} />);
    expect(screen.queryByTestId('skipped-capabilities-notice')).not.toBeInTheDocument();
  });
});
