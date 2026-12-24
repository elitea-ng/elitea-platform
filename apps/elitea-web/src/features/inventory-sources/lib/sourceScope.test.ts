/**
 * A source's scope between the editor's lines and the engine's commas (issue
 * 3889). A scope saved in the wrong form is one the engine reads as other
 * patterns, and the ingestion reads files nobody chose.
 */
import { describe, expect, it } from 'vitest';

import { invalidPatterns, patternLines, settingsWithScope, storedScope, validInterval } from './sourceScope';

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
    // A scope saved through the API one glob per line (issue 3901).
    expect(patternLines('a/*\r\n b/* \n\nc/*, d/*')).toBe('a/*\nb/*\nc/*\nd/*');
    expect(storedScope(SETTINGS, '1')).toEqual({ branch: 'dev', include: 'a/*\nb/*', exclude: '', autoRefresh: false, minIntervalMinutes: '' });
    expect(storedScope(SETTINGS, '9')).toEqual({ branch: '', include: '', exclude: '', autoRefresh: false, minIntervalMinutes: '' });
  });

  it('saves the lines as the comma-separated string the engine splits', () => {
    const next = settingsWithScope(SETTINGS, '1', {
      branch: ' main ',
      include: 'services/a/*.go\n\n  docs/*  \n',
      exclude: '*_test.go',
      autoRefresh: false,
      minIntervalMinutes: '',
    });
    expect(next['source_configs']).toEqual({
      // The preset is kept: the scope editor does not own it.
      '1': { preset: 'go', branch: 'main', file_patterns: 'services/a/*.go,docs/*', exclude_patterns: '*_test.go' },
      '2': { exclude_patterns: 'vendor/*' },
    });
    expect(next['llm_model']).toBe('m');
  });

  it('removes an emptied field and an emptied entry', () => {
    const next = settingsWithScope(SETTINGS, '2', { branch: '', include: '', exclude: ' ', autoRefresh: false, minIntervalMinutes: '' });
    expect(next['source_configs']).toEqual({ '1': SETTINGS.source_configs['1'] });
  });

  it('starts a toolkit with no source_configs', () => {
    const next = settingsWithScope({ sources: ['5'] }, '5', { branch: '', include: 'py', exclude: '', autoRefresh: false, minIntervalMinutes: '' });
    expect(next['source_configs']).toEqual({ '5': { file_patterns: 'py' } });
  });

  it('saves from the legacy alias the editor showed, and drops the alias', () => {
    // A toolkit last saved by the legacy UI: an empty `source_configs` and
    // two sources under the alias. The editor shows the alias, so a save
    // must keep the other source and leave one map, the one the facade reads.
    const settings = {
      source_configs: '',
      toolkit_configuration_source_configs: {
        '9010': { file_patterns: 'a/*' },
        '9011': { file_patterns: 'b/*' },
      },
    };
    expect(storedScope(settings, '9011').include).toBe('b/*');
    const saved = settingsWithScope(settings, '9010', { branch: '', include: 'c/*', exclude: '', autoRefresh: false, minIntervalMinutes: '' });
    expect(saved).toEqual({
      source_configs: { '9010': { file_patterns: 'c/*' }, '9011': { file_patterns: 'b/*' } },
    });
  });

  it('names the lines with a comma, which the engine would split', () => {
    expect(invalidPatterns('a/*\nb,c\nd')).toEqual(['b,c']);
    expect(invalidPatterns('a/*\n')).toEqual([]);
  });

  it('saves auto-refresh as the JSON true and the interval as a number, beside the scope it keeps', () => {
    const next = settingsWithScope(SETTINGS, '1', {
      branch: 'dev',
      include: 'a/*',
      exclude: '',
      autoRefresh: true,
      minIntervalMinutes: ' 30 ',
    });
    expect(next['source_configs']).toEqual({
      '1': { preset: 'go', branch: 'dev', file_patterns: 'a/*', auto_refresh: true, min_interval_minutes: 30 },
      '2': { exclude_patterns: 'vendor/*' },
    });
    // It reads back as the same scope: the toggle saves and reloads.
    expect(storedScope(next, '1')).toMatchObject({ autoRefresh: true, minIntervalMinutes: '30' });
  });

  it('keeps the job\'s note while auto-refresh stays on, and drops the note and the flag but keeps the interval when it goes off', () => {
    const on = {
      sources: ['1'],
      source_configs: {
        '1': { auto_refresh: true, min_interval_minutes: 45, auto_refresh_reason: 'up_to_date', auto_refresh_checked_at: 'x' },
      },
    };
    const stillOn = settingsWithScope(on, '1', { ...storedScope(on, '1'), branch: 'dev' });
    expect(stillOn['source_configs']).toEqual({
      '1': { auto_refresh: true, min_interval_minutes: 45, auto_refresh_reason: 'up_to_date', auto_refresh_checked_at: 'x', branch: 'dev' },
    });
    const off = settingsWithScope(on, '1', { ...storedScope(on, '1'), autoRefresh: false });
    // Review point 6/8: off keeps what a person chose, so off and on again does not reset it.
    expect(off['source_configs']).toEqual({ '1': { min_interval_minutes: 45 } });
    expect(storedScope(off, '1')).toMatchObject({ autoRefresh: false, minIntervalMinutes: '45' });
  });

  it('leaves the interval out when it is empty, so the job\'s default applies', () => {
    const next = settingsWithScope({ sources: ['1'] }, '1', {
      branch: '',
      include: '',
      exclude: '',
      autoRefresh: true,
      minIntervalMinutes: '  ',
    });
    expect(next['source_configs']).toEqual({ '1': { auto_refresh: true } });
  });

  it('accepts an empty interval or whole minutes from 15 to 1440, and nothing else', () => {
    for (const ok of ['', ' ', '15', '60', '1440']) expect(validInterval(ok)).toBe(true);
    for (const bad of ['14', '1441', '1.5', '-5', 'x', '1e3', '100000']) expect(validInterval(bad)).toBe(false);
  });
});
