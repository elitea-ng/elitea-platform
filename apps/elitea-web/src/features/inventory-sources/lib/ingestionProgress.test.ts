import { describe, expect, it } from 'vitest';

import type { IngestionStatus } from '@/entities/inventory';

import { currentFilesText, progressDetails, progressHeadline, progressPercent } from './ingestionProgress';

type IngestionProgress = NonNullable<IngestionStatus['progress']>;

function progress(overrides: Partial<IngestionProgress> = {}): IngestionProgress {
  return {
    phase: 'extract',
    filesTotal: 40,
    filesDone: 12,
    filesFailed: 0,
    failedFiles: 0,
    currentFiles: [],
    calls: 0,
    promptTokens: null,
    completionTokens: null,
    etaSeconds: null,
    ...overrides,
  };
}

function status(overrides: Partial<IngestionStatus> = {}): IngestionStatus {
  return {
    running: true,
    lastStatus: '',
    entityCount: null,
    relationCount: null,
    source: '',
    sourceId: '9010',
    message: '',
    progress: null,
    invocationId: '',
    stopRequested: false,
    ...overrides,
  };
}

describe('progressHeadline (issue 3924)', () => {
  it('says the run is starting before the engine first wrote its progress', () => {
    expect(progressHeadline(status())).toBe('Starting the ingestion…');
  });

  it('shows the engine progress line until the progress object arrives', () => {
    expect(progressHeadline(status({ message: 'Cloning the source...' }))).toBe('Cloning the source...');
  });

  it.each([
    ['clone', 'Cloning the source'],
    ['select', 'Selecting files'],
    ['parse', 'Parsing code'],
    ['extract', 'Extracting entities'],
    ['relations', 'Extracting relations'],
    ['quality', 'Checking graph quality'],
    ['communities', 'Detecting communities'],
    ['labels', 'Labelling communities'],
    ['embeddings', 'Generating embeddings'],
    ['commit', 'Saving the graph'],
  ])('names the %s step without a file count when the step is not counted by file', (phase, label) => {
    expect(progressHeadline(status({ progress: progress({ phase, filesTotal: 0 }) }))).toBe(label);
  });

  it('shows a step a newer engine invented as the engine names it', () => {
    expect(progressHeadline(status({ progress: progress({ phase: 'rerank', filesTotal: null }) }))).toBe('rerank');
  });

  it('counts the files of the step, and its failed files only when some failed', () => {
    expect(progressHeadline(status({ progress: progress() }))).toBe('Extracting entities · 12 of 40 files');
    expect(progressHeadline(status({ progress: progress({ filesFailed: 2 }) }))).toBe(
      'Extracting entities · 12 of 40 files, 2 failed',
    );
    expect(progressHeadline(status({ progress: progress({ filesDone: null, filesFailed: null }) }))).toBe(
      'Extracting entities · 0 of 40 files',
    );
  });
});

describe('progressPercent', () => {
  it('is null without a progress object or a file total', () => {
    expect(progressPercent(null)).toBeNull();
    expect(progressPercent(progress({ filesTotal: 0 }))).toBeNull();
    expect(progressPercent(progress({ filesTotal: null }))).toBeNull();
    expect(progressPercent(progress({ filesDone: null }))).toBeNull();
  });

  it('rounds done of total, and never passes 100', () => {
    expect(progressPercent(progress())).toBe(30);
    expect(progressPercent(progress({ filesDone: 45 }))).toBe(100);
  });
});

describe('progressDetails', () => {
  it('is empty without a progress object or anything to say', () => {
    expect(progressDetails(null)).toBe('');
    expect(progressDetails(progress())).toBe('');
  });

  it('shows the tokens only once the model was called', () => {
    expect(progressDetails(progress({ promptTokens: 0, completionTokens: 0, calls: 0 }))).toBe('');
    expect(progressDetails(progress({ promptTokens: 9000, completionTokens: 1200, calls: null }))).toBe('');
    expect(progressDetails(progress({ promptTokens: null, completionTokens: 1200, calls: 3 }))).toBe('');
    expect(progressDetails(progress({ promptTokens: 9000, completionTokens: 1200, calls: 30 }))).toBe(
      '9,000 tokens in, 1,200 out (30 model calls)',
    );
  });

  it('estimates the time left in seconds, minutes or hours', () => {
    expect(progressDetails(progress({ etaSeconds: 0 }))).toBe('');
    expect(progressDetails(progress({ etaSeconds: 45 }))).toBe('under a minute left in this step');
    expect(progressDetails(progress({ etaSeconds: 150 }))).toBe('about 3 min left in this step');
    expect(progressDetails(progress({ etaSeconds: 3 * 3600 }))).toBe('about 3 h left in this step');
  });

  it('keeps the run failed files on the steps that do not count them (issue 3925)', () => {
    expect(progressDetails(progress({ phase: 'embeddings', filesTotal: 0, failedFiles: 2 }))).toBe(
      'Files failed so far: 2 (the next run reads them again)',
    );
    expect(progressDetails(progress({ phase: 'commit', filesTotal: null, failedFiles: 1, etaSeconds: 30 }))).toBe(
      'Files failed so far: 1 (the next run reads them again) · under a minute left in this step',
    );
  });

  it('does not repeat failed files the headline already counts in this step', () => {
    expect(progressDetails(progress({ filesFailed: 2, failedFiles: 2 }))).toBe('');
  });

  it('adds the earlier steps failed files to a counted step', () => {
    // Two failed while extracting entities, one more in the relation step.
    expect(progressDetails(progress({ phase: 'relations', filesFailed: 1, failedFiles: 3 }))).toBe(
      'Files failed so far: 3 (the next run reads them again)',
    );
  });

  it('says nothing about failed files when the engine does not report them', () => {
    expect(progressDetails(progress({ phase: 'commit', filesTotal: 0, failedFiles: null }))).toBe('');
  });
});

describe('currentFilesText', () => {
  it('is empty when no file is being read', () => {
    expect(currentFilesText(null)).toBe('');
    expect(currentFilesText(progress())).toBe('');
  });

  it('names one file, or the first and how many more', () => {
    expect(currentFilesText(progress({ currentFiles: ['src/a.py'] }))).toBe('Reading src/a.py');
    expect(currentFilesText(progress({ currentFiles: ['src/a.py', 'src/b.py', 'src/c.py'] }))).toBe(
      'Reading src/a.py and 2 more',
    );
  });
});
