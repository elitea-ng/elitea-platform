/**
 * What the palette's server searches read and what a symbol opens (issue 3994
 * L3/L4): the wiki toolkit, its models and the open version's pin; the code
 * host at the wiki's commit.
 */
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';

import { openSymbol, remoteSearchSource, symbolLink } from './searchTargets';

const OPEN: WikiManifest = {
  wiki_id: 'acme--svc--main',
  repository: 'acme/svc',
  provider_type: 'github',
  commit_hash: '0123456789abcdef0123456789abcdef01234567',
  canonical_repo_identifier: 'acme/svc:main:01234567',
};
const LATEST = { key: 'v2', latest: true };
const HIT = { name: 'Router', kind: 'class', marker: '', path: 'internal/api/router.go', startLine: 12, endLine: 40, doc: '' };

afterEach(() => {
  vi.restoreAllMocks();
});

describe('remoteSearchSource', () => {
  it('names the toolkit, its models and the open version', () => {
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', { toolkit_configuration_llm_model: 'm', embedding_model: 'e' }, OPEN, LATEST)).toEqual({
      target: { projectId: '00000007-0000-4000-8001-000000000000', toolkitId: '00000042-0000-4000-8001-000000000000', llmModel: 'm', embeddingModel: 'e', repoIdentifierOverride: 'acme/svc:main:01234567' },
      versionKey: 'v2',
      symbols: true,
    });
  });

  it('is absent without a toolkit, settings or an open version', () => {
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', undefined, {}, OPEN, LATEST)).toBeUndefined();
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', undefined, OPEN, LATEST)).toBeUndefined();
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', {}, undefined, LATEST)).toBeUndefined();
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', { llm_model: 3 }, OPEN, LATEST)?.target.llmModel).toBe('');
  });

  it('is absent over an older version: the index, its slugs and its line ranges are the newest generation\'s', () => {
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', {}, OPEN, { key: 'v1', latest: false })).toBeUndefined();
  });

  it('offers no symbols where no code link can be built', () => {
    expect(remoteSearchSource('00000007-0000-4000-8001-000000000000', '00000042-0000-4000-8001-000000000000', {}, { ...OPEN, commit_hash: null }, LATEST)?.symbols).toBe(false);
  });
});

describe('a symbol', () => {
  it('links to its lines at the wiki commit', () => {
    expect(symbolLink(HIT, OPEN)).toBe(
      'https://github.com/acme/svc/blob/0123456789abcdef0123456789abcdef01234567/internal/api/router.go#L12-L40',
    );
  });

  it('opens that link in a new tab, and nothing where there is none', () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    openSymbol(HIT, OPEN);
    expect(open).toHaveBeenCalledWith(expect.stringContaining('router.go#L12-L40'), '_blank', 'noopener,noreferrer');
    open.mockClear();
    openSymbol(HIT, { ...OPEN, commit_hash: null });
    expect(open).not.toHaveBeenCalled();
  });

  it('opens a symbol in the code peek when the reader offers it (issue 3994 L4)', () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    const peek = vi.fn();
    openSymbol(HIT, OPEN, peek);
    expect(peek).toHaveBeenCalledWith({ kind: 'file', source: 'code', path: 'internal/api/router.go', startLine: 12, endLine: 40 });
    expect(open).not.toHaveBeenCalled();
  });
});
