import { act, fireEvent, render, screen } from '@testing-library/react-native';
import { ScrollView } from 'react-native';
import { buildWikiTree, versionOptions, type WikiManifest } from '@elitea/client-core/wiki';

import { fetchWiki, fetchWikiPage, fetchWikiToolkits } from '@/api/queries/wikis';
import { WikiPageView, WikiTreeView } from '@/features/wiki/WikiViews';
import { DRAW_TIMEOUT_MS, inlineScript, mermaidDocument, readDrawMessage } from '@/features/wiki/MermaidDiagram';
import { parseWikiPageLink, wikiPageMarkdown, wikiSections } from '@/features/wiki/wikiMarkdown';
import { pageOf, wikiWebUrl } from '@/features/wiki/wikiRoutes';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { FAKE_ORIGIN, fakeServer } from '@/test/fakeServer';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());
// The bundled Mermaid script (assets/generated/mermaid.min.txt), read from the app.
jest.mock('expo-asset', () => ({ Asset: { loadAsync: jest.fn(async () => [{ localUri: 'file:///bundle/mermaid.min.txt' }]) } }));
jest.mock('expo-file-system', () => ({
  File: class {
    text() {
      return Promise.resolve('window.mermaid={/* bundled */};');
    }
  },
}));

const WIKI_ID = 'acme--repo--main';
/** A version-3 manifest (#3985): pages described, under the version's own keys. */
const V3: WikiManifest = {
  schema_version: 3,
  wiki_id: WIKI_ID,
  wiki_title: 'acme/repo',
  wiki_version_id: 'v2',
  created_at: '2026-12-16T14:02:00Z',
  repository: 'acme/repo',
  branch: 'main',
  provider_type: 'github',
  commit_hash: 'abcdef1234567890',
  pages: [
    { key: `${WIKI_ID}/versions/v2/wiki_pages/README.md`, kind: 'index', title: 'Overview', section: '', order: 0 },
    { key: `${WIKI_ID}/versions/v2/wiki_pages/architecture/router.md`, title: 'Router', section: 'architecture', section_title: 'Architecture', order: 1 },
    { key: `${WIKI_ID}/versions/v2/wiki_pages/architecture/cache.md`, title: 'Cache', section: 'architecture', section_title: 'Architecture', order: 2, status: 'failed', error: 'model timeout' },
  ],
};
const V1: WikiManifest = { ...V3, wiki_version_id: 'v1', created_at: '2026-12-10T09:00:00Z', commit_hash: '1111111aaaa' };
const OTHER: WikiManifest = { ...V3, wiki_id: 'other--repo--main', repository: 'other/repo', wiki_version_id: 'o1' };

beforeEach(() => {
  __resetSessionForTests();
  setSession({ serverOrigin: FAKE_ORIGIN, projectId: gid(7) });
  setCredential({ kind: 'pat', token: 't' });
});

describe('wiki reads (#3994 L9)', () => {
  it('lists the wiki toolkits by type, and keeps only wiki rows', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/tools/prompt_lib/${gid(7)}`, {
      status: 200,
      body: { rows: [{ id: gid(41), name: 'Repo wiki', type: 'wikis', description: 'acme/repo' }, { id: gid(9), name: 'GitHub', type: 'github' }], total: 2 },
    });
    await expect(fetchWikiToolkits(gid(7), server.client)).resolves.toEqual([{ id: gid(41), name: 'Repo wiki', description: 'acme/repo' }]);
    expect(server.requests[0].url.searchParams.getAll('type')).toEqual(['wikis']);
  });

  it("reads a toolkit's versions from the bucket, filtered to its repository", async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/tool/prompt_lib/${gid(7)}/${gid(41)}`, { status: 200, body: { id: gid(41), name: 'Repo wiki', type: 'wikis', settings: { repository: 'acme/repo', branch: 'main' } } });
    server.on('GET', `/artifacts/objects/${gid(7)}/wiki-artifacts`, {
      status: 200,
      body: {
        objects: [
          { key: `${WIKI_ID}/wiki_manifest_v2.json`, size_bytes: 10 },
          { key: `${WIKI_ID}/wiki_manifest_v1.json`, size_bytes: 10 },
          { key: 'other--repo--main/wiki_manifest_o1.json', size_bytes: 10 },
          { key: `${WIKI_ID}/versions/v2/wiki_pages/README.md`, size_bytes: 40 },
        ],
        common_prefixes: [],
      },
    });
    server.on('GET', `/artifacts/objects/${gid(7)}/wiki-artifacts/${WIKI_ID}/wiki_manifest_v2.json`, { status: 200, raw: new TextEncoder().encode(JSON.stringify(V3)) });
    server.on('GET', `/artifacts/objects/${gid(7)}/wiki-artifacts/${WIKI_ID}/wiki_manifest_v1.json`, { status: 200, raw: new TextEncoder().encode(JSON.stringify(V1)) });
    server.on('GET', `/artifacts/objects/${gid(7)}/wiki-artifacts/other--repo--main/wiki_manifest_o1.json`, { status: 200, raw: new TextEncoder().encode(JSON.stringify(OTHER)) });
    const wiki = await fetchWiki(gid(7), gid(41), server.client);
    expect(wiki?.toolkit).toEqual({ id: gid(41), name: 'Repo wiki' });
    expect(wiki?.versions.map((v) => v.wiki_version_id).sort()).toEqual(['v1', 'v2']);
    expect(wiki?.otherWikis).toBe(true);
  });

  it('asks for a page by its key, each segment encoded on its own', async () => {
    const server = fakeServer();
    server.on('GET', `/artifacts/objects/${gid(7)}/wiki-artifacts/`, { status: 200, raw: new TextEncoder().encode('# Router\n') });
    await expect(fetchWikiPage(gid(7), WIKI_ID, 'versions/v2/wiki_pages/architecture/my page.md', server.client)).resolves.toBe('# Router\n');
    expect(server.requests[0].url.pathname).toBe(`/api/v2/artifacts/objects/${gid(7)}/wiki-artifacts/${WIKI_ID}/versions/v2/wiki_pages/architecture/my%20page.md`);
  });

  it('reads no wiki for a toolkit that is gone', async () => {
    const server = fakeServer();
    server.on('GET', `/elitea_core/tool/prompt_lib/${gid(7)}/${gid(41)}`, { status: 404, body: {} });
    await expect(fetchWiki(gid(7), gid(41), server.client)).resolves.toBeNull();
  });
});

describe('page Markdown', () => {
  const source = { repository: 'acme/repo', provider_type: 'github', commit_hash: 'abcdef1234' };

  it('turns markers into links pinned to the commit, and wiki pages into in-app links', async () => {
    const out = wikiPageMarkdown('Routing is in <code_source: src/router.ts:L45-L120>; see <wiki_page: wiki_pages/architecture/cache.md#eviction>.', source);
    expect(out).toBe(
      'Routing is in [src/router.ts · L45–120](https://github.com/acme/repo/blob/abcdef1234/src/router.ts#L45-L120); see [cache](wikipage:architecture%2Fcache#eviction).',
    );
    expect(parseWikiPageLink('wikipage:architecture%2Fcache#eviction')).toEqual({ page: 'architecture/cache', slug: 'eviction' });
    expect(parseWikiPageLink('https://example.com')).toBeNull();
  });

  it('shows a file the commit does not pin as code, never a link', async () => {
    expect(wikiPageMarkdown('In <code_source: a.ts>.', { repository: 'acme/repo', provider_type: 'github', commit_hash: null })).toBe('In `a.ts`.');
  });

  it('leaves fenced code alone and keeps a heading readable', async () => {
    const page = ['## `Registry` (L24-L81) in <code_source: src/reg.ts>', '```python', '# From: <code_source: src/reg.ts>', '```'].join('\n');
    expect(wikiPageMarkdown(page, source).split('\n')).toEqual([
      '## Registry',
      '',
      '[src/reg.ts · L24–81](https://github.com/acme/repo/blob/abcdef1234/src/reg.ts#L24-L81)',
      '```python',
      '# From: <code_source: src/reg.ts>',
      '```',
    ]);
  });
});

describe('the reader screens', () => {
  const tree = buildWikiTree({ wikiId: WIKI_ID, pages: V3.pages ?? [], structure: null });

  it('builds the tree from the v3 manifest: Overview, sections, a failed page', async () => {
    expect(tree.overview?.title).toBeDefined();
    expect(tree.sections.map((s) => [s.title, s.pages.map((p) => [p.title, p.failed])])).toEqual([
      ['Architecture', [['Router', false], ['Cache', true]]],
    ]);
    expect(pageOf(tree, 'architecture/router').previous?.overview).toBe(true);
    expect(pageOf(tree, 'missing').page).toBeNull();
    expect(wikiWebUrl('https://ai.example.com', gid(41), 'architecture/router')).toBe(`https://ai.example.com/deepwiki/${gid(41)}?page=architecture%2Frouter`);
  });

  it('lists the versions newest first and lets one be picked', async () => {
    const onSelect = jest.fn();
    const onOpen = jest.fn();
    await render(
      <WikiTreeView
        status={{ kind: 'ready' }}
        title="Repo wiki"
        versions={versionOptions([V1, V3], { timeZone: 'UTC', locale: 'en-US' })}
        selectedVersion="v2"
        onSelectVersion={onSelect}
        tree={tree}
        onOpenPage={onOpen}
        onRetry={() => {}}
        otherWikis={false}
      />,
    );
    expect(screen.getByText('Latest · Dec 16, 14:02 · abcdef12')).toBeTruthy();
    await fireEvent.press(screen.getByTestId('wiki-version-v1'));
    expect(onSelect).toHaveBeenCalledWith('v1');
    await fireEvent.press(screen.getByTestId('wiki-page-row-architecture/router'));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: 'architecture/router' }));
    expect(screen.getByText('This page could not be generated.')).toBeTruthy();
  });

  it('says why a repository has no wiki yet', async () => {
    await render(
      <WikiTreeView
        status={{ kind: 'ready' }}
        title="Repo wiki"
        versions={[]}
        selectedVersion={null}
        onSelectVersion={() => {}}
        tree={tree}
        onOpenPage={() => {}}
        onRetry={() => {}}
        otherWikis
      />,
    );
    expect(screen.getByText('Repo wiki has no wiki yet')).toBeTruthy();
  });

  const pageView = (text: string, extra: Partial<Parameters<typeof WikiPageView>[0]> = {}) => (
    <WikiPageView
      state={{ kind: 'text', text }}
      title="Router"
      source={{ repository: 'acme/repo', provider_type: 'github', commit_hash: 'abcdef1234' }}
      onOpenPage={() => {}}
      onOpenWeb={null}
      previous={null}
      next={null}
      onNavigate={() => {}}
      onRetry={() => {}}
      {...extra}
    />
  );
  const DIAGRAM = ['# Router', 'Requests go through <wiki_page: architecture/cache>.', '```mermaid', 'graph TD; A-->B', '```'].join('\n');

  it('draws a diagram in the sandboxed view, and opens a cited page in the app', async () => {
    const onOpenPage = jest.fn();
    await render(pageView(DIAGRAM, { onOpenPage }));
    const web = await screen.findByTestId('wiki-diagram-webview');
    expect(web.props.source.html).toContain('graph TD; A-->B');
    // Mermaid comes from the app itself: the document names no other host.
    expect(web.props.source.html).toContain('window.mermaid={/* bundled */};');
    expect(web.props.source.html).not.toMatch(/https?:\/\//);
    expect(web.props.onShouldStartLoadWithRequest({ url: 'https://evil.example/' })).toBe(false);
    await act(() => web.props.onMessage({ nativeEvent: { data: JSON.stringify({ kind: 'drawn', height: 240 }) } }));
    expect(screen.getByTestId('wiki-diagram-drawn').props.style).toEqual(expect.arrayContaining([expect.objectContaining({ height: 240 })]));
    expect(screen.queryByTestId('wiki-diagram')).toBeNull();
    await fireEvent.press(screen.getByText('cache'));
    expect(onOpenPage).toHaveBeenCalledWith('architecture/cache', null);
  });

  it('shows the source card when the diagram cannot be drawn', async () => {
    const onOpenWeb = jest.fn();
    await render(pageView(DIAGRAM, { onOpenWeb }));
    await act(async () => (await screen.findByTestId('wiki-diagram-webview')).props.onMessage({ nativeEvent: { data: '{"kind":"error"}' } }));
    expect(screen.getByTestId('wiki-diagram')).toBeTruthy();
    expect(screen.getByText('graph TD; A-->B')).toBeTruthy();
    await fireEvent.press(screen.getByText('View in the web app'));
    expect(onOpenWeb).toHaveBeenCalled();
  });

  it('falls back to the source when the diagram does not draw in time', async () => {
    jest.useFakeTimers();
    try {
      await render(pageView(DIAGRAM));
      await act(() => jest.advanceTimersByTime(DRAW_TIMEOUT_MS));
      expect(screen.getByTestId('wiki-diagram')).toBeTruthy();
    } finally {
      jest.useRealTimers();
    }
  });

  it('keeps a diagram source and the bundled script inside their script elements', () => {
    const html = mermaidDocument('graph TD; A["</script><script>alert(1)</script>"]', false, '#fff', 'var s="</script>";');
    expect(html).not.toContain('</script><script>alert(1)');
    expect(html).toContain('var s="<\\/script>";');
    expect(inlineScript('a</SCRIPT>b')).toBe('a<\\/SCRIPT>b');
    expect(html).toContain("securityLevel:'strict'");
    expect(html).toContain("default-src 'none'; script-src 'unsafe-inline';");
    expect(readDrawMessage('{"kind":"drawn","height":99999}')).toEqual({ kind: 'drawn', height: 2000 });
    expect(readDrawMessage('nonsense')).toBeNull();
  });

  it('says a page is not in this version, and offers the tree', async () => {
    const onOpenTree = jest.fn();
    await render(pageView('', { state: { kind: 'missing' }, onOpenTree }));
    expect(screen.getByText('This page is not in this version')).toBeTruthy();
    await fireEvent.press(screen.getByText('Show all pages'));
    expect(onOpenTree).toHaveBeenCalled();
  });

  it('cuts a page at its headings with web slugs, and follows a section link until the person scrolls', async () => {
    expect(wikiSections('intro\n# Usage\na\n```\n# not a heading\n```\n## Usage\nb').map((s) => s.slug)).toEqual([null, 'usage', 'usage-2']);
    const scrollTo = jest.spyOn(ScrollView.prototype, 'scrollTo').mockImplementation(() => {});
    try {
      await render(pageView('# Router\ntext\n## Request flow\nmore', { slug: 'request-flow' }));
      await fireEvent(screen.getByTestId('wiki-page-body'), 'layout', { nativeEvent: { layout: { y: 40 } } });
      await fireEvent(screen.getByTestId('wiki-section-request-flow'), 'layout', { nativeEvent: { layout: { y: 300 } } });
      expect(scrollTo).toHaveBeenLastCalledWith({ y: 340, animated: false });
      // A diagram above draws taller: the heading moves, and the page follows it.
      await fireEvent(screen.getByTestId('wiki-section-request-flow'), 'layout', { nativeEvent: { layout: { y: 900 } } });
      expect(scrollTo).toHaveBeenLastCalledWith({ y: 940, animated: false });
      // Once the person scrolls, the page stays where they put it.
      await fireEvent(screen.getByTestId('wiki-page'), 'scrollBeginDrag');
      scrollTo.mockClear();
      await fireEvent(screen.getByTestId('wiki-section-request-flow'), 'layout', { nativeEvent: { layout: { y: 1200 } } });
      expect(scrollTo).not.toHaveBeenCalled();
    } finally {
      scrollTo.mockRestore();
    }
  });

  it('says a failed page could not be generated, with its reason', async () => {
    await render(
      <WikiPageView
        state={{ kind: 'failed', error: 'model timeout' }}
        title="Cache"
        source={{}}
        onOpenPage={() => {}}
        onOpenWeb={null}
        previous={null}
        next={null}
        onNavigate={() => {}}
        onRetry={() => {}}
      />,
    );
    expect(screen.getByText('This page could not be generated')).toBeTruthy();
    expect(screen.getByText('model timeout')).toBeTruthy();
  });
});
