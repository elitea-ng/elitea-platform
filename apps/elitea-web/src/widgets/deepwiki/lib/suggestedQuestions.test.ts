import { describe, expect, it } from 'vitest';

import type { WikiManifest } from '@/entities/wiki';

import { pageSuggestedQuestions } from './suggestedQuestions';

const KEY = 'w/versions/V/wiki_pages/core/store.md';

describe('pageSuggestedQuestions (issue 3994 L5)', () => {
  it("reads the page's engine-written questions, at most three, blanks dropped", () => {
    const manifest: WikiManifest = {
      schema_version: 3,
      pages: [
        { key: 'w/versions/V/wiki_pages/README.md', kind: 'index' },
        { key: KEY, suggested_questions: ['How are notes stored?', ' ', 'Explain NoteStore.', 'A', 'B'] },
      ],
    };
    expect(pageSuggestedQuestions(manifest, KEY)).toEqual(['How are notes stored?', 'Explain NoteStore.', 'A']);
  });

  it('gives none for a key list, another page, no page or no manifest', () => {
    expect(pageSuggestedQuestions({ pages: [KEY] }, KEY)).toEqual([]);
    expect(pageSuggestedQuestions({ pages: [{ key: KEY }] }, KEY)).toEqual([]);
    expect(pageSuggestedQuestions({ pages: [{ key: KEY, suggested_questions: ['Q?'] }] }, 'other')).toEqual([]);
    expect(pageSuggestedQuestions({ pages: [{ key: KEY, suggested_questions: ['Q?'] }] }, null)).toEqual([]);
    expect(pageSuggestedQuestions(undefined, KEY)).toEqual([]);
  });
});
