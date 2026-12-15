/**
 * Reading the estimate document. A document without the numbers is NO
 * estimate, never an estimate of zero: zero would read as a free run.
 */
import { describe, expect, it } from 'vitest';

import { formatBytes, readEstimate } from './estimate';

const DOCUMENT = {
  files: 12,
  files_selected: 14,
  bytes: 48_000,
  chunks: 60,
  model_calls: 132,
  threshold: { files: 2000, chunks: 20_000 },
  confirmation_required: true,
};

describe('readEstimate', () => {
  it('reads the numbers and the threshold', () => {
    expect(readEstimate(DOCUMENT)).toEqual({
      files: 12,
      filesSelected: 14,
      bytes: 48_000,
      chunks: 60,
      modelCalls: 132,
      thresholdFiles: 2000,
      thresholdChunks: 20_000,
      confirmationRequired: true,
    });
  });

  it('reads a document without the numbers as no estimate', () => {
    expect(readEstimate(undefined)).toBeNull();
    expect(readEstimate({})).toBeNull();
    expect(readEstimate({ ...DOCUMENT, chunks: '60' })).toBeNull();
    expect(readEstimate({ ...DOCUMENT, threshold: null })).toBeNull();
  });
});

describe('formatBytes', () => {
  it('uses the largest unit that keeps the number at 1 or more', () => {
    expect(formatBytes(900)).toBe('900 bytes');
    expect(formatBytes(1536)).toBe('1.5 KB');
    expect(formatBytes(260 * 1024 * 1024)).toBe('260.0 MB');
    // Truncated, as the engine's refusal text is: never rounded up.
    expect(formatBytes(2_055_208)).toBe('1.9 MB');
    expect(formatBytes(1_048_000)).toBe('1023.4 KB');
  });
});
