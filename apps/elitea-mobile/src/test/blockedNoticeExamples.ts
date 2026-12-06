/*
 * Test-only: the `BlockedNotice*` examples of `v2.yaml` (client contract
 * 1.72), the one source of blocked notice fixtures (ADR-0058 E6.6: mocks come
 * from the contract examples, the same ones the web's tests read).
 */
import { parse } from 'yaml';

import type { BlockedNoticeKind } from '@elitea/client-core/stream';

// The app's tsconfig has no Node types; jest runs this file in Node.
declare const __dirname: string;
interface NodeFs {
  readFileSync(path: string, encoding: 'utf8'): string;
}
// eslint-disable-next-line @typescript-eslint/no-require-imports
const fs = require('fs') as NodeFs;

const SPEC = `${__dirname}/../../../../services/elitea-main/api/openapi/v2.yaml`;

interface Spec {
  readonly components: { readonly examples: Record<string, { readonly value: Record<string, unknown> }> };
}

let examples: Readonly<Record<string, Record<string, unknown>>> | null = null;

/** The wire value of every `BlockedNotice*` example, by example name. */
export function blockedNoticeExampleValues(): Readonly<Record<string, Record<string, unknown>>> {
  if (examples === null) {
    const spec = parse(fs.readFileSync(SPEC, 'utf8'), { uniqueKeys: false }) as Spec;
    examples = Object.fromEntries(
      Object.entries(spec.components.examples)
        .filter(([name]) => name.startsWith('BlockedNotice'))
        .map(([name, example]) => [name, example.value]),
    );
  }
  return examples;
}

/** The first example of each kind, as it travels on the wire. */
export function blockedNoticeWireByKind(): ReadonlyMap<BlockedNoticeKind, Record<string, unknown>> {
  const out = new Map<BlockedNoticeKind, Record<string, unknown>>();
  for (const value of Object.values(blockedNoticeExampleValues())) {
    const kind = value.kind as BlockedNoticeKind;
    if (!out.has(kind)) out.set(kind, value);
  }
  return out;
}
