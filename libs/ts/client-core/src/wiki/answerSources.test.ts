import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { answerSourcesFromText, inventoryCitationsOf, wikiPageIdOf, wikiToolkitIdOf } from './answerSources';

describe('answerSourcesFromText', () => {
  it('reads the three marker kinds in reading order, repeated ones once', () => {
    const text = [
      'See <wiki_page: acme--repo--main/wiki_pages/architecture/router-core.md#request-flow>.',
      'Code: <code_source: src/router.ts:L45-L120>, again <code_source: src/router.ts:L45-L120>.',
      'Docs: <document_source: docs/setup.md>.',
    ].join('\n');
    const sources = answerSourcesFromText(text, { toolkitId: '00000041-0000-4000-8001-000000000000' });
    assert.deepEqual(
      sources.map((source) => [source.kind, source.label]),
      [
        ['wiki', 'router core › request flow'],
        ['code', 'src/router.ts · L45–120'],
        ['document', 'docs/setup.md'],
      ],
    );
    const wiki = sources[0];
    assert.equal(wiki?.kind, 'wiki');
    if (wiki?.kind === 'wiki') {
      assert.equal(wiki.page, 'architecture/router-core');
      assert.equal(wiki.slug, 'request-flow');
      assert.equal(wiki.toolkitId, '00000041-0000-4000-8001-000000000000');
    }
  });

  it('links a code source only when the commit pins it', () => {
    const marker = '<code_source: src/a.ts:L3-L4>';
    const [pinned] = answerSourcesFromText(marker, { repository: 'acme/repo', providerType: 'github', commitHash: 'abcdef1234' });
    assert.equal(pinned?.kind === 'code' ? pinned.href : undefined, 'https://github.com/acme/repo/blob/abcdef1234/src/a.ts#L3-L4');
    const [label] = answerSourcesFromText(marker, { repository: 'acme/repo', providerType: 'github' });
    assert.equal(label?.kind === 'code' ? label.href : 'missing', undefined);
  });

  it('gives a wiki source no toolkit when none is known', () => {
    const [source] = answerSourcesFromText('<wiki_page: overview>');
    assert.equal(source?.kind === 'wiki' ? source.toolkitId : 'missing', undefined);
  });
});

describe('wikiPageIdOf', () => {
  it('takes the path under wiki_pages/ without .md, whatever the key form', () => {
    assert.equal(wikiPageIdOf('w/versions/v1/wiki_pages/a/b.md'), 'a/b');
    assert.equal(wikiPageIdOf('wiki_pages/README.md'), 'README');
    assert.equal(wikiPageIdOf('plain/page'), 'plain/page');
  });
});

describe('wikiToolkitIdOf', () => {
  const output = (id: string) => JSON.stringify({ output: 'x', toolkit_id: id, toolkit_type: 'wikis_query' });

  it('names the one wiki the answer queried', () => {
    assert.equal(wikiToolkitIdOf([output('00000041-0000-4000-8001-000000000000'), output('00000041-0000-4000-8001-000000000000'), '{"toolkit_type":"github","toolkit_id":"9"}']), '00000041-0000-4000-8001-000000000000');
  });

  it('names none when several wikis answered, or none did', () => {
    assert.equal(wikiToolkitIdOf([output('00000041-0000-4000-8001-000000000000'), output('00000042-0000-4000-8001-000000000000')]), null);
    assert.equal(wikiToolkitIdOf(['plain text', null, 3]), null);
  });

  it('reads an output wrapped in an untrusted envelope', () => {
    assert.equal(wikiToolkitIdOf([`<untrusted source="tool">${output('7')}</untrusted>`]), '7');
  });
});

describe('inventoryCitationsOf', () => {
  const wrap = (document: unknown, type = 'inventory_search') =>
    JSON.stringify({ output: JSON.stringify(document), toolkit_id: '00000012-0000-4000-8001-000000000000', toolkit_type: type, truncated: false });

  it('reads the entity citations of an investigate answer', () => {
    const raw = wrap({ answer: 'x', citations: [{ entity_name: 'CheckoutService' }, { source_toolkit: 'repo', file_path: 'a.py' }, { entity_name: ' CheckoutService ' }, { entity_name: 'place_order' }] });
    assert.deepEqual(inventoryCitationsOf(raw), { toolkitId: '00000012-0000-4000-8001-000000000000', entities: ['CheckoutService', 'place_order'] });
  });

  it('is null for another toolkit, or no entity', () => {
    assert.equal(inventoryCitationsOf(wrap({ citations: [{ entity_name: 'X' }] }, 'wikis_query')), null);
    assert.equal(inventoryCitationsOf(wrap({ citations: [] })), null);
    assert.equal(inventoryCitationsOf('not json'), null);
  });
});
