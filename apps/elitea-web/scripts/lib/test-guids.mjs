/**
 * The ids that a seed, a script or a test gives to objects it creates itself,
 * and how it finds the one project that the installation creates (ADR-0068).
 *
 * Every object has a GUID. A seed that must name an object before the server does (a project, a
 * role of a project, the public project in the front-end image) needs an id that
 * is the same in the SQL of the seed, in the shell around it and in the
 * TypeScript of the tests. One formula gives it, three times written:
 *
 *   testGuid(n)  is  00000000-0000-4000-8000-<n as 12 decimal digits>
 *
 *   TypeScript   testGuid(n)                         this file
 *   shell        test_guid n                         deploy/scripts/lib/test-guids.sh
 *   SQL          pg_temp.e2e_guid(n)                 apps/elitea-web/scripts/lib/e2e-seed-prelude.sql
 *
 * `test-guids.test.mjs` runs the three on the same numbers and fails when they
 * differ. Production code never uses it.
 *
 * Why the version and variant digits are 4 and 8: the readers of the generated
 * client accept only a GUID of a known version (`zod.uuid()` refuses
 * 00000000-0000-0000-0000-000000000001, which the Go tests use through
 * objectids.*FromTestNumber). Everything else of the form is the same: the number
 * sits in the last digits.
 *
 * The numbers keep their old meaning where a seed had one: 99 is the public
 * project, 90001 to 90003 the projects of the admin fixtures.
 *
 * The personal project that a seed makes for a user has the GUID of that user with
 * the first eight digits 90100000 (`personalProjectGuid`): the id of the user is
 * random, and the scripts must still find the project from it.
 *
 * The project that the installation makes itself (the "Default Project") is not
 * in this list. A fresh install gives it a random GUID, so a seed reads it from
 * the mapping that the upgrade keeps (`elitea_audit.guid_number_map`, project
 * number 1; never by name) and writes it to `.playwright-state/rig.json` (see
 * `readRigFile`), which the tests read.
 */

/** The name that the project the installation creates (the personas work in it) shows. Nothing finds it by this. */
export const DEFAULT_PROJECT_NAME = 'Default Project';

const PREFIX = '00000000-0000-4000-8000-';

/** The GUID of the seeded object number `n` (a whole number from 0 to 999999999999). */
export function testGuid(n) {
  const value = typeof n === 'bigint' ? n : BigInt(n);
  if (value < 0n || value > 999999999999n) {
    throw new RangeError(`testGuid: ${String(n)} is not a whole number from 0 to 999999999999`);
  }
  return PREFIX + value.toString().padStart(12, '0');
}

/** The GUID of the personal project that a seed makes for the user with this GUID. */
export function personalProjectGuid(userGuid) {
  if (!/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(userGuid)) {
    throw new RangeError(`personalProjectGuid: '${String(userGuid)}' is not a GUID`);
  }
  return `90100000${userGuid.slice(8)}`;
}

/** The public project of the e2e stack (the compose files, the front-end image, the seed). */
export const PUBLIC_PROJECT_GUID = testGuid(99);

/** Where a seed writes what it found, next to the signed-in states: `<state dir>/rig.json`. */
const RIG_FILE = 'rig.json';

/**
 * The project the personas work in, as the seed wrote it, or undefined when no
 * seed ran. `read` gives the text of the file or throws when it is missing.
 */
export function readRigFile(stateDir, read) {
  let text;
  try {
    text = read(`${stateDir}/${RIG_FILE}`);
  } catch {
    return undefined;
  }
  try {
    const parsed = JSON.parse(text);
    const id = parsed?.defaultProjectId;
    return typeof id === 'string' && /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(id) ? { defaultProjectId: id } : undefined;
  } catch {
    return undefined;
  }
}
