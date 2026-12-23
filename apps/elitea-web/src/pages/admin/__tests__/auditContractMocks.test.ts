/**
 * The Audit Trail and User activity tests run on the contract's data
 * (ADR-0058 E10.5b, issue 2708).
 *
 * Their handlers used to be hand-written, with rows shaped like the legacy
 * writer (every row traced, `llm` and `tool` types with a `tool_name`) that no
 * Go writer produces, which is how the trace-id and vocabulary defects of
 * epic 2472 passed CI. The files now take every handler and body from the
 * generated contract mocks (`admin.msw.ts`, built from the `v2.yaml`
 * examples); the project activity drawer (issue 3645) and the event-type
 * filter (issue 3646) joined them. This guard fails when a file imports nothing from them or
 * writes an audit row inline again: a key only a row carries, as an object
 * literal key.
 */
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

import { describe, expect, it } from 'vitest';

const ADMIN_DIR = resolve(import.meta.dirname, '..');
const GUARDED = [
  'AuditTrail.test.tsx',
  'AuditTrailAgentFilter.test.tsx',
  'AuditTrailEventTypeFilter.test.tsx',
  'UserActivityDrawer.test.tsx',
  'ProjectActivityDrawer.test.tsx',
] as const;

/** Keys that only an audit span or trace row has (AuditSpan, AuditTrace). */
const ROW_KEYS = [
  'trace_id',
  'span_id',
  'event_type',
  'event_types',
  'root_action',
  'root_event_type',
  'span_count',
  'start_time',
  'http_route',
  'tool_name',
];

const ROW_KEY_LITERAL = new RegExp(`(^|[{,\\s])(${ROW_KEYS.join('|')})\\s*:`, 'm');

describe('audit tests use the contract mocks', () => {
  for (const file of GUARDED) {
    const source = readFileSync(resolve(ADMIN_DIR, file), 'utf8');

    it(`${file} imports its handlers from the generated contract mocks`, () => {
      expect(source).toContain("from '@/shared/api/generated/admin/admin.msw'");
    });

    it(`${file} writes no audit row inline`, () => {
      const match = ROW_KEY_LITERAL.exec(source);
      expect(match?.[0] ?? null, `an inline row key in ${file}`).toBeNull();
    });
  }
});
