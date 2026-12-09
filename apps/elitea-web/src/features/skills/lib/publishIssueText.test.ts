import { describe, expect, it } from 'vitest';

import { publishIssueText } from './publishIssueText';

// issue 3398: the publish block names the field, its minimum and the count.
describe('publishIssueText', () => {
  it('names the field, the minimum and the current count for a too-short description', () => {
    expect(
      publishIssueText({
        field: 'description',
        issue: 'Description is too short (min 50 chars)',
        fix: 'Expand description (currently 13 chars)',
      }),
    ).toBe(
      'Description needs at least 50 characters to publish (currently 13). Make it longer in the editor, save, and publish again.',
    );
  });

  it('does the same for instructions', () => {
    expect(
      publishIssueText({
        field: 'instructions',
        issue: 'Instructions are too short (min 100 chars)',
        fix: 'Expand instructions (currently 11 chars)',
      }),
    ).toContain('Instructions needs at least 100 characters to publish (currently 11)');
  });

  it('keeps the server wording for every other issue', () => {
    expect(publishIssueText({ field: 'tags', issue: 'No tags defined', fix: 'Add at least one relevant tag' })).toBe(
      'No tags defined — Add at least one relevant tag',
    );
    expect(publishIssueText({ field: 'description', issue: 'Description is missing' })).toBe('Description is missing');
  });
});
