/** Reading the API's "restricted" answer (ADR-0056 A5.3, #2833) for the restricted state (issue 3989). */
import { describe, expect, it } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';

import { isAccessRefusal, isRestrictedManifest } from './wikiAccess';

const http = (status: number) => new EliteaApiError({ kind: 'http', status, url: '/x', body: null });

describe('wikiAccess', () => {
  it('reads a 403 as a refusal, and nothing else', () => {
    expect(isAccessRefusal(http(403))).toBe(true);
    expect(isAccessRefusal(http(404))).toBe(false);
    expect(isAccessRefusal(new Error('403'))).toBe(false);
    expect(isAccessRefusal(null)).toBe(false);
  });

  it('reads a wiki listed as restricted', () => {
    expect(isRestrictedManifest({ wiki_id: 'w', status: 'restricted' })).toBe(true);
    expect(isRestrictedManifest({ wiki_id: 'w' })).toBe(false);
    expect(isRestrictedManifest(undefined)).toBe(false);
  });
});
