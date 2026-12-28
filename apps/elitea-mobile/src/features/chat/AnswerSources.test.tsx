import { fireEvent, render, screen } from '@testing-library/react-native';
import { router } from 'expo-router';
import * as WebBrowser from 'expo-web-browser';

import { LiveAnswerSources } from '@/features/chat/AnswerSources';
import { chatSources, inventoryEntityUrl, wikiToolkitOf } from '@/features/chat/chatSources';
import { fetchCitedEntities } from '@/api/queries/messageTraces';
import { MAX_TOOL_TEXT, providerFields, reduceToolFrame, type ToolStep } from '@/features/chat/toolActivity';
import { fakeServer } from '@/test/fakeServer';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-router', () => ({ router: { push: jest.fn() } }));
jest.mock('expo-web-browser', () => ({ openBrowserAsync: jest.fn(async () => ({ type: 'opened' })) }));
jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ORIGIN = 'https://ai.example.com';
const ANSWER = [
  'The router lives in <wiki_page: acme--repo--main/wiki_pages/architecture/router.md#request-flow>.',
  'See <code_source: src/router.ts:L45-L120> and <document_source: docs/setup.md>.',
].join('\n');

function step(extra: Partial<ToolStep> = {}): ToolStep {
  return {
    id: 's1',
    name: 'ask',
    displayName: null,
    toolkit: 'Repo wiki',
    parentAgent: null,
    status: 'done',
    startedAt: null,
    endedAt: null,
    inputs: null,
    inputsTruncated: false,
    output: null,
    outputTruncated: false,
    partial: false,
    error: null,
    chunks: null,
    ...extra,
  };
}

const WIKI_STEP = step({ toolkitType: 'wikis_query', toolkitId: gid(41) });
const INVENTORY_STEP = step({ id: 's2', toolkitType: 'inventory_search', toolkitId: gid(12), citedEntities: ['CheckoutService'] });

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: ORIGIN, projectId: gid(7) });
  jest.mocked(router.push).mockClear();
  jest.mocked(WebBrowser.openBrowserAsync).mockClear();
});

describe('answer sources (#4016)', () => {
  it('reads each marker kind as web does, and the cited entities', async () => {
    const sources = chatSources(ANSWER, [WIKI_STEP], [{ toolkitId: gid(12), name: 'CheckoutService' }], ORIGIN);
    expect(sources.map((s) => [s.kind, s.label])).toEqual([
      ['wiki', 'router › request flow'],
      ['code', 'src/router.ts · L45–120'],
      ['document', 'docs/setup.md'],
      ['entity', 'CheckoutService'],
    ]);
    expect(sources[0].target).toEqual({ kind: 'wiki', toolkitId: gid(41), page: 'architecture/router', slug: 'request-flow' });
    // A chat answer has no commit: a file is a label, never a guessed link.
    expect(sources[1].target).toBeNull();
    expect(sources[3].target).toEqual({ kind: 'web', url: `${ORIGIN}/inventory/${gid(12)}?tab=entities&q=CheckoutService` });
  });

  it('makes a wiki chip a label when the answer queried no wiki, or several', async () => {
    expect(wikiToolkitOf([])).toBeNull();
    expect(wikiToolkitOf([WIKI_STEP, step({ id: 's3', toolkitType: 'wikis_query', toolkitId: gid(42) })])).toBeNull();
    expect(chatSources(ANSWER, [], [], ORIGIN)[0].target).toBeNull();
  });

  it('reads the wiki and the cited entities from a provider tool output', async () => {
    expect(providerFields(JSON.stringify({ output: 'x', toolkit_id: gid(41), toolkit_type: 'wikis_query' }))).toEqual({ toolkitType: 'wikis_query', toolkitId: gid(41) });
    const inventory = JSON.stringify({ output: JSON.stringify({ citations: [{ entity_name: 'Cart' }] }), toolkit_id: gid(12), toolkit_type: 'inventory_search' });
    expect(providerFields(inventory)).toEqual({ toolkitType: 'inventory_search', toolkitId: gid(12), citedEntities: ['Cart'] });
    expect(providerFields('plain text')).toEqual({});
  });

  it('encodes the entity search in the web URL', async () => {
    expect(inventoryEntityUrl(ORIGIN, gid(12), 'a b&c')).toBe(`${ORIGIN}/inventory/${gid(12)}?tab=entities&q=a%20b%26c`);
  });

  it('draws a chip per kind; a wiki chip opens the page in the app', async () => {
    await render(<LiveAnswerSources text={ANSWER} steps={[WIKI_STEP, INVENTORY_STEP]} />);
    expect(screen.getByText('Sources')).toBeTruthy();
    expect(screen.getByTestId('source-chip-wiki')).toBeTruthy();
    expect(screen.getByTestId('source-label-code')).toBeTruthy();
    expect(screen.getByTestId('source-label-document')).toBeTruthy();
    await fireEvent.press(screen.getByTestId('source-chip-wiki'));
    expect(router.push).toHaveBeenCalledWith({ pathname: '/wiki/[toolkitId]/page', params: { toolkitId: gid(41), page: 'architecture/router', slug: 'request-flow' } });
  });

  it('opens an entity in the web app', async () => {
    await render(<LiveAnswerSources text="No markers here." steps={[INVENTORY_STEP]} />);
    await fireEvent.press(screen.getByTestId('source-chip-entity'));
    expect(WebBrowser.openBrowserAsync).toHaveBeenCalledWith(`${ORIGIN}/inventory/${gid(12)}?tab=entities&q=CheckoutService`);
  });

  it('draws nothing for an answer that cites nothing', async () => {
    await render(<LiveAnswerSources text="Plain answer, <not_a_marker: x>." steps={[]} />);
    expect(screen.queryByTestId('answer-sources')).toBeNull();
  });

  it('reads the entities of a chunked output longer than the shown cap', () => {
    const document = JSON.stringify({ answer: 'x'.repeat(3 * MAX_TOOL_TEXT), citations: [{ entity_name: 'CheckoutService' }] });
    const whole = JSON.stringify({ output: document, toolkit_id: gid(12), toolkit_type: 'inventory_search' });
    const cut = Math.ceil(whole.length / 3);
    const parts = [whole.slice(0, cut), whole.slice(cut, 2 * cut), whole.slice(2 * cut)];
    const meta = { tool_run_id: 'r1', tool_name: 'investigate', metadata: { toolkit_name: 'Graph', toolkit_type: 'inventory_search', toolkit_id: gid(12) } };
    let steps = reduceToolFrame([], { type: 'agent_tool_start', response_metadata: meta } as never);
    parts.forEach((part, index) => {
      steps = reduceToolFrame(steps, { type: 'agent_tool_output_chunk', content: part, response_metadata: { tool_output_chunk: { tool_call_id: 'r1', index, total: 3 } } } as never);
    });
    steps = reduceToolFrame(steps, { type: 'agent_tool_end', response_metadata: { ...meta, tool_output_chunks: { total: 3 } } } as never);
    expect(steps[0]).toMatchObject({ toolkitType: 'inventory_search', toolkitId: gid(12), citedEntities: ['CheckoutService'], outputTruncated: true });
    expect(steps[0].providerChunks).toBeUndefined();
  });

  it('keeps the same entity name of two graphs apart in a stored answer', async () => {
    setCredential({ kind: 'pat', token: 't' });
    const server = fakeServer();
    const output = (id: string) => JSON.stringify({ output: JSON.stringify({ citations: [{ entity_name: 'User' }] }), toolkit_id: id, toolkit_type: 'inventory_search' });
    server.on('GET', `/elitea_core/message_trace/prompt_lib/${gid(7)}/${gid(1)}`, { status: 200, body: { tool_output: output(gid(5)) } });
    server.on('GET', `/elitea_core/message_trace/prompt_lib/${gid(7)}/${gid(2)}`, { status: 200, body: { tool_output: output(gid(9)) } });
    const steps = [gid(1), gid(2)].map((traceId) => ({ traceId, messageGroupId: gid(11), toolkitType: 'inventory_search' }));
    await expect(fetchCitedEntities(gid(7), steps, server.client)).resolves.toEqual([
      { toolkitId: gid(5), name: 'User' },
      { toolkitId: gid(9), name: 'User' },
    ]);
  });
});
