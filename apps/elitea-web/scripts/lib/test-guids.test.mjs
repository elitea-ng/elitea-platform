/**
 * The three writings of the test GUID formula agree (ADR-0068): TypeScript
 * (test-guids.mjs), shell (deploy/scripts/lib/test-guids.sh) and SQL
 * (e2e-seed-prelude.sql). The SQL is checked by its text, the shell is run.
 */
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

import { DEFAULT_PROJECT_NAME, PUBLIC_PROJECT_GUID, personalProjectGuid, readRigFile, testGuid } from './test-guids.mjs';

const HERE = dirname(fileURLToPath(import.meta.url));
const SHELL = join(HERE, '..', '..', '..', '..', 'deploy', 'scripts', 'lib', 'test-guids.sh');
const PRELUDE = join(HERE, 'e2e-seed-prelude.sql');
const ZOD_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

describe('testGuid', () => {
  it('puts the number in the last twelve digits', () => {
    expect(testGuid(1)).toBe('00000000-0000-4000-8000-000000000001');
    expect(testGuid(99)).toBe('00000000-0000-4000-8000-000000000099');
    expect(testGuid(90001)).toBe('00000000-0000-4000-8000-000000090001');
    expect(testGuid(999999999999n)).toBe('00000000-0000-4000-8000-999999999999');
  });

  it('is a GUID that a strict reader of the generated client accepts', () => {
    for (const n of [0, 1, 99, 90001, 123456789012]) expect(testGuid(n)).toMatch(ZOD_UUID);
  });

  it('refuses what is not a number of twelve digits', () => {
    expect(() => testGuid(-1)).toThrow(RangeError);
    expect(() => testGuid(1000000000000n)).toThrow(RangeError);
  });

  it('is the public project of the compose files', () => {
    expect(PUBLIC_PROJECT_GUID).toBe('00000000-0000-4000-8000-000000000099');
  });
});

describe('personalProjectGuid', () => {
  const USER = '9934bfd2-0b3d-4790-bb6f-091c68589e7e';

  it('is the GUID of the user with the first eight digits 90100000', () => {
    expect(personalProjectGuid(USER)).toBe('90100000-0b3d-4790-bb6f-091c68589e7e');
    expect(personalProjectGuid(USER)).toMatch(ZOD_UUID);
    expect(() => personalProjectGuid('7')).toThrow(RangeError);
  });

  it('is the same in the shell and in the SQL', () => {
    const shell = (script) => spawnSync('bash', ['-c', `. "${SHELL}"; ${script}`], { encoding: 'utf8' });
    expect(shell(`test_personal_project ${USER}`).stdout.trim()).toBe(personalProjectGuid(USER));
    expect(shell('test_personal_project 7').status).not.toBe(0);
    expect(readFileSync(PRELUDE, 'utf8')).toContain("SELECT ('90100000' || substr(u::text, 9))::uuid");
  });
});

describe('the shell writing', () => {
  const shell = (script) => spawnSync('bash', ['-c', `. "${SHELL}"; ${script}`], { encoding: 'utf8' });

  it('gives the same GUID for the same numbers', () => {
    for (const n of [0, 1, 99, 90001, 90107, 123456789012]) {
      const out = shell(`test_guid ${n}`);
      expect(out.status).toBe(0);
      expect(out.stdout.trim()).toBe(testGuid(n));
    }
  });

  it('refuses a number that is not one, and one that is too long', () => {
    for (const bad of ["''", 'abc', '-1', '1234567890123']) {
      const out = shell(`test_guid ${bad}`);
      expect(out.status, bad).not.toBe(0);
      expect(out.stdout).toBe('');
    }
  });

  it('reads a number with leading zeros as a decimal', () => {
    expect(shell('test_guid 0099').stdout.trim()).toBe(testGuid(99));
  });

  it('gives the tenant schema of a project: p_ and the 32 digits', () => {
    const out = shell('test_schema 9934BFD2-0b3d-4790-bb6f-091c68589e7e');
    expect(out.status).toBe(0);
    expect(out.stdout.trim()).toBe('p_9934bfd20b3d4790bb6f091c68589e7e');
    expect(shell('test_schema 42').status).not.toBe(0);
  });

  it('asks for the default project by its number in the mapping of the upgrade, not by its name', () => {
    const query = shell('test_default_project_query').stdout;
    expect(query).toContain("FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 1");
    expect(query).not.toContain('name');
  });

  it('names the default project as the TypeScript does', () => {
    expect(shell('printf %s "$TEST_DEFAULT_PROJECT_NAME"').stdout).toBe(DEFAULT_PROJECT_NAME);
  });
});

describe('the SQL writing', () => {
  const sql = readFileSync(PRELUDE, 'utf8');

  it('has the same formula', () => {
    expect(sql).toContain("('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid");
  });

  it('finds the default project by the same number in the mapping, not by a name', () => {
    expect(sql).toContain("FROM elitea_audit.guid_number_map\nWHERE kind = 'project' AND old_number = 1");
    expect(sql).not.toContain(DEFAULT_PROJECT_NAME);
  });
});

describe('readRigFile', () => {
  const GUID = '9934bfd2-0b3d-4790-bb6f-091c68589e7e';
  it('reads the project that the seed found', () => {
    const read = (path) => {
      expect(path).toBe('/state/rig.json');
      return JSON.stringify({ defaultProjectId: GUID });
    };
    expect(readRigFile('/state', read)).toEqual({ defaultProjectId: GUID });
  });

  it('is undefined when no seed ran, or the file is not the seed\'s', () => {
    expect(readRigFile('/state', () => { throw new Error('ENOENT'); })).toBeUndefined();
    expect(readRigFile('/state', () => 'not json')).toBeUndefined();
    expect(readRigFile('/state', () => JSON.stringify({ defaultProjectId: 1 }))).toBeUndefined();
    expect(readRigFile('/state', () => JSON.stringify({ defaultProjectId: GUID.toUpperCase() }))).toBeUndefined();
  });
});
