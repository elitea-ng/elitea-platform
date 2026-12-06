/**
 * The `BlockedNotice*` examples of `v2.yaml` (client contract 1.72), the one
 * source of blocked notice fixtures for the web's unit tests (ADR-0058 E6.3:
 * mocks come from the contract examples). The Playwright journey serves a
 * copy, `e2e/fixtures/blockedNoticeExamples.ts` (its container mounts only
 * this app); `BlockedNotice.test.tsx` holds that copy equal to these.
 */
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { CORE_SCHEMA, load as loadYaml } from 'js-yaml';

import { parseBlockedNotice, type BlockedNotice, type BlockedNoticeKind } from '@elitea/client-core/stream';

const SPEC = join(import.meta.dirname, '../../../../services/elitea-main/api/openapi/v2.yaml');

interface Spec {
  readonly components: { readonly examples: Record<string, { readonly value: Record<string, unknown> }> };
}

/** The wire value of every `BlockedNotice*` example, by example name. */
export function blockedNoticeExampleValues(): Readonly<Record<string, Record<string, unknown>>> {
  const spec = loadYaml(readFileSync(SPEC, 'utf8'), { schema: CORE_SCHEMA }) as Spec;
  return Object.fromEntries(
    Object.entries(spec.components.examples)
      .filter(([name]) => name.startsWith('BlockedNotice'))
      .map(([name, example]) => [name, example.value]),
  );
}

/** The first example of each kind, parsed. */
export function blockedNoticeExamplesByKind(): ReadonlyMap<BlockedNoticeKind, BlockedNotice> {
  const out = new Map<BlockedNoticeKind, BlockedNotice>();
  for (const value of Object.values(blockedNoticeExampleValues())) {
    const notice = parseBlockedNotice(value);
    if (notice !== undefined && !out.has(notice.kind)) out.set(notice.kind, notice);
  }
  return out;
}
