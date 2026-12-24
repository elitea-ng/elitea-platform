/**
 * The canonical fan-out contract fixtures (`libs/jsonschema/runtime/v1/fixtures/fanout-*`),
 * read as they are: Main and the Worker validate the same files, so a Web test
 * built on them breaks when the contract does.
 */
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const FIXTURES = resolve(import.meta.dirname, '../../../../../../libs/jsonschema/runtime/v1/fixtures');

/** One fixture by file stem, e.g. `fanout-interrupt-card-v1.static-pause`. */
export function fanoutFixture<T = Record<string, unknown>>(stem: string): T {
  return JSON.parse(readFileSync(resolve(FIXTURES, `${stem}.json`), 'utf8')) as T;
}

/** The raw fixture bytes, for byte-exact assertions. */
export function fanoutFixtureText(stem: string): string {
  return readFileSync(resolve(FIXTURES, `${stem}.json`), 'utf8');
}

/** The toolkit that the sign-in card of a delegated-auth fixture names, as a toolkit id is written now: a GUID. */
export const DELEGATED_AUTH_TOOLKIT_ID = '00000017-0000-4000-8001-000000000000';

/**
 * The bound sign-in card (`fanout-interrupt-card-v1.delegated-auth-toolkit`) with its toolkit named by GUID.
 * The shared fixture still writes `display.toolkit_id` as a number (the schema in libs/jsonschema too); a
 * client reads only a GUID there, so the test gives the id the worker sends.
 */
export function delegatedAuthToolkitCard(): Record<string, unknown> {
  const raw = fanoutFixture<Record<string, unknown>>('fanout-interrupt-card-v1.delegated-auth-toolkit');
  return { ...raw, display: { ...(raw['display'] as Record<string, unknown>), toolkit_id: DELEGATED_AUTH_TOOLKIT_ID } };
}
