import { describe, expect, it } from 'vitest';

import { sourceChipsFromText } from './sourceChips';

const PINNED = { repository: 'acme/app', providerType: 'github', commitHash: 'abcdef1234567' };

describe('sourceChipsFromText', () => {
  it('reads a code marker with a range into a labelled chip linked at the commit', () => {
    const [chip] = sourceChipsFromText('See <code_source: src/api/router.go:L45-L120>.', PINNED);
    expect(chip?.kind).toBe('code');
    expect(chip?.label).toBe('src/api/router.go · L45–120');
    expect(chip?.href).toBe('https://github.com/acme/app/blob/abcdef1234567/src/api/router.go#L45-L120');
    expect(chip?.internal).toBeUndefined();
  });

  it('reads the range-less code form and a document marker', () => {
    const chips = sourceChipsFromText('<code_source: main.go> and <document_source: docs/x.md:L12-L40>', PINNED);
    expect(chips.map((chip) => [chip.kind, chip.label])).toEqual([
      ['code', 'main.go'],
      ['document', 'docs/x.md · L12–40'],
    ]);
    expect(chips[1]?.href).toContain('/docs/x.md#L12-L40');
  });

  it('gives a wiki marker a deep link into the wiki it came from', () => {
    const [chip] = sourceChipsFromText('<wiki_page: architecture/router-core#request-flow>', { toolkitId: '00000041-0000-4000-8001-000000000000' });
    expect(chip?.label).toBe('router core › request flow');
    expect(chip?.href).toBe('/deepwiki/00000041-0000-4000-8001-000000000000?page=architecture%2Frouter-core#request-flow');
    expect(chip?.internal).toBe(true);
  });

  it('links an object-key marker by the tree page id', () => {
    const [chip] = sourceChipsFromText('<wiki_page: acme--app--main/wiki_pages/architecture/router.md#flow>', { toolkitId: '00000041-0000-4000-8001-000000000000' });
    expect(chip?.label).toBe('router › flow');
    expect(chip?.href).toBe('/deepwiki/00000041-0000-4000-8001-000000000000?page=architecture%2Frouter#flow');
    expect(sourceChipsFromText('<wiki_page: wiki_pages/overview.md>', { toolkitId: '00000041-0000-4000-8001-000000000000' })[0]?.href).toBe('/deepwiki/00000041-0000-4000-8001-000000000000?page=overview');
    // A manifest v3 key (#3985/#3996): each version keeps its own bodies under
    // versions/{id}/; the deep link is still the tree id, which the open
    // version resolves.
    expect(
      sourceChipsFromText('<wiki_page: acme--app--main/versions/v7/wiki_pages/architecture/router.md#flow>', { toolkitId: '00000041-0000-4000-8001-000000000000' })[0]?.href,
    ).toBe('/deepwiki/00000041-0000-4000-8001-000000000000?page=architecture%2Frouter#flow');
  });

  it('links a wiki page with no section to the page alone', () => {
    const [chip] = sourceChipsFromText('<wiki_page: overview>', { toolkitId: '00000007-0000-4000-8001-000000000000' });
    expect(chip?.label).toBe('overview');
    expect(chip?.href).toBe('/deepwiki/00000007-0000-4000-8001-000000000000?page=overview');
  });

  it('never makes a link it cannot pin: no commit, no toolkit', () => {
    const chips = sourceChipsFromText('<code_source: a.go:L1-L2> <wiki_page: p#s>', { repository: 'acme/app', providerType: 'github' });
    expect(chips).toHaveLength(2);
    for (const chip of chips) expect(chip.href).toBeUndefined();
    expect(chips[0]?.tooltip).toContain('no link');
  });

  it('keeps mixtures in reading order and drops repeats', () => {
    const chips = sourceChipsFromText(
      '<wiki_page: a#b> then <code_source: x.go:L1-L5> then <wiki_page: a#b> and <code_source: x.go:L1-L5>',
      { ...PINNED, toolkitId: '00000001-0000-4000-8001-000000000000' },
    );
    expect(chips.map((chip) => chip.kind)).toEqual(['wiki', 'code']);
  });

  it('renders no chip for text with no marker or a marker it cannot read', () => {
    expect(sourceChipsFromText('plain answer, `x` (L3), <unknown: y>, <code_source: >')).toEqual([]);
  });

  it('labels a single line as one line', () => {
    const [chip] = sourceChipsFromText('<code_source: a.go:L7>');
    expect(chip?.label).toBe('a.go · L7');
  });
});
