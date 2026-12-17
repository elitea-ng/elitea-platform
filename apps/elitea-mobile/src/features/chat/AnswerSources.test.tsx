import { fireEvent, render, screen } from '@testing-library/react-native';
import { router } from 'expo-router';
import * as WebBrowser from 'expo-web-browser';

import { LiveAnswerSources } from '@/features/chat/AnswerSources';
import { chatSources, inventoryEntityUrl, wikiToolkitOf } from '@/features/chat/chatSources';
import { providerFields, type ToolStep } from '@/features/chat/toolActivity';
import { __resetSessionForTests, setSession } from '@/state/session';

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

const WIKI_STEP = step({ toolkitType: 'wikis_query', toolkitId: '41' });
const INVENTORY_STEP = step({ id: 's2', toolkitType: 'inventory_search', toolkitId: '12', citedEntities: ['CheckoutService'] });

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: ORIGIN, projectId: 7 });
  jest.mocked(router.push).mockClear();
  jest.mocked(WebBrowser.openBrowserAsync).mockClear();
});

describe('answer sources (#4016)', () => {
  it('reads each marker kind as web does, and the cited entities', async () => {
    const sources = chatSources(ANSWER, [WIKI_STEP], [{ toolkitId: '12', name: 'CheckoutService' }], ORIGIN);
    expect(sources.map((s) => [s.kind, s.label])).toEqual([
      ['wiki', 'router › request flow'],
      ['code', 'src/router.ts · L45–120'],
      ['document', 'docs/setup.md'],
      ['entity', 'CheckoutService'],
    ]);
    expect(sources[0].target).toEqual({ kind: 'wiki', toolkitId: 41, page: 'architecture/router', slug: 'request-flow' });
    // A chat answer has no commit: a file is a label, never a guessed link.
    expect(sources[1].target).toBeNull();
    expect(sources[3].target).toEqual({ kind: 'web', url: `${ORIGIN}/inventory/12?q=CheckoutService` });
  });

  it('makes a wiki chip a label when the answer queried no wiki, or several', async () => {
    expect(wikiToolkitOf([])).toBeNull();
    expect(wikiToolkitOf([WIKI_STEP, step({ id: 's3', toolkitType: 'wikis_query', toolkitId: '42' })])).toBeNull();
    expect(chatSources(ANSWER, [], [], ORIGIN)[0].target).toBeNull();
  });

  it('reads the wiki and the cited entities from a provider tool output', async () => {
    expect(providerFields(JSON.stringify({ output: 'x', toolkit_id: '41', toolkit_type: 'wikis_query' }))).toEqual({ toolkitType: 'wikis_query', toolkitId: '41' });
    const inventory = JSON.stringify({ output: JSON.stringify({ citations: [{ entity_name: 'Cart' }] }), toolkit_id: 12, toolkit_type: 'inventory_search' });
    expect(providerFields(inventory)).toEqual({ toolkitType: 'inventory_search', toolkitId: '12', citedEntities: ['Cart'] });
    expect(providerFields('plain text')).toEqual({});
  });

  it('encodes the entity search in the web URL', async () => {
    expect(inventoryEntityUrl(ORIGIN, '12', 'a b&c')).toBe(`${ORIGIN}/inventory/12?q=a%20b%26c`);
  });

  it('draws a chip per kind; a wiki chip opens the page in the app', async () => {
    await render(<LiveAnswerSources text={ANSWER} steps={[WIKI_STEP, INVENTORY_STEP]} />);
    expect(screen.getByText('Sources')).toBeTruthy();
    expect(screen.getByTestId('source-chip-wiki')).toBeTruthy();
    expect(screen.getByTestId('source-label-code')).toBeTruthy();
    expect(screen.getByTestId('source-label-document')).toBeTruthy();
    await fireEvent.press(screen.getByTestId('source-chip-wiki'));
    expect(router.push).toHaveBeenCalledWith({ pathname: '/wiki/[toolkitId]/page', params: { toolkitId: '41', page: 'architecture/router', slug: 'request-flow' } });
  });

  it('opens an entity in the web app', async () => {
    await render(<LiveAnswerSources text="No markers here." steps={[INVENTORY_STEP]} />);
    await fireEvent.press(screen.getByTestId('source-chip-entity'));
    expect(WebBrowser.openBrowserAsync).toHaveBeenCalledWith(`${ORIGIN}/inventory/12?q=CheckoutService`);
  });

  it('draws nothing for an answer that cites nothing', async () => {
    await render(<LiveAnswerSources text="Plain answer, <not_a_marker: x>." steps={[]} />);
    expect(screen.queryByTestId('answer-sources')).toBeNull();
  });
});
