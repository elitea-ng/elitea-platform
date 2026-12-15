/**
 * A source's scope between the editor's lines and the engine's commas (issue
 * 3889). A scope saved in the wrong form is one the engine reads as other
 * patterns, and the ingestion reads files nobody chose.
 */
import { describe, expect, it } from 'vitest';

import { invalidPatterns, patternLines, settingsWithScope, storedScope } from './sourceScope';

const SETTINGS = {
  llm_model: 'm',
  sources: ['1', '2'],
  source_configs: {
    '1': { branch: 'dev', file_patterns: 'a/*, b/*', preset: 'go' },
    '2': { exclude_patterns: 'vendor/*' },
  },
};

describe('source scope', () => {
  it('shows the stored patterns one per line', () => {
    expect(patternLines(' a/* ,b/*,, ')).toBe('a/*\nb/*');
    expect(storedScope(SETTINGS, '1')).toEqual({ branch: 'dev', include: 'a/*\nb/*', exclude: '' });
    expect(storedScope(SETTINGS, '9')).toEqual({ branch: '', include: '', exclude: '' });
  });

  it('saves the lines as the comma-separated string the engine splits', () => {
    const next = settingsWithScope(SETTINGS, '1', {
      branch: ' main ',
      include: 'services/a/*.go\n\n  docs/*  \n',
      exclude: '*_test.go',
    });
    expect(next['source_configs']).toEqual({
      // The preset is kept: the scope editor does not own it.
      '1': { preset: 'go', branch: 'main', file_patterns: 'services/a/*.go,docs/*', exclude_patterns: '*_test.go' },
      '2': { exclude_patterns: 'vendor/*' },
    });
    expect(next['llm_model']).toBe('m');
  });

  it('removes an emptied field and an emptied entry', () => {
    const next = settingsWithScope(SETTINGS, '2', { branch: '', include: '', exclude: ' ' });
    expect(next['source_configs']).toEqual({ '1': SETTINGS.source_configs['1'] });
  });

  it('starts a toolkit with no source_configs', () => {
    const next = settingsWithScope({ sources: ['5'] }, '5', { branch: '', include: 'py', exclude: '' });
    expect(next['source_configs']).toEqual({ '5': { file_patterns: 'py' } });
  });

  it('names the lines with a comma, which the engine would split', () => {
    expect(invalidPatterns('a/*\nb,c\nd')).toEqual(['b,c']);
    expect(invalidPatterns('a/*\n')).toEqual([]);
  });
});
