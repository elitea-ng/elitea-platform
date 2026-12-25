import { describe, expect, it } from 'vitest';

import type { Project } from '@/entities/project';

import { orderedProjectOptions } from '../lib/projectOptions';

const guid = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;

function project(id: string, name: string): Project {
  return { id: guid(id), name, suspended: false };
}

describe('orderedProjectOptions', () => {
  it('pins the public project first, then sorts the rest alphabetically', () => {
    const projects = [project('00000003-0000-4000-8001-000000000000', 'Zulu'), project('00000011-0000-4000-8001-000000000000', 'Public'), project('00000002-0000-4000-8001-000000000000', 'Alpha'), project('00000005-0000-4000-8001-000000000000', 'mango')];
    const ordered = orderedProjectOptions(projects, guid(11));
    expect(ordered.map((p) => p.name)).toEqual(['Public', 'Alpha', 'mango', 'Zulu']);
  });

  it('uses user-facing names and pins the personal project after the public project', () => {
    const projects = [
      project('00000007-0000-4000-8001-000000000000', 'Zulu'),
      project('00000002-0000-4000-8001-000000000000', 'project_user_00000003-0000-4000-8001-000000000000'),
      project('00000001-0000-4000-8001-000000000000', 'promptlib_public'),
      project('00000004-0000-4000-8001-000000000000', 'Alpha'),
    ];
    const ordered = orderedProjectOptions(projects, guid(1), guid(2));
    expect(ordered.map((p) => [p.id, p.name])).toEqual([
      [guid(1), 'Public'],
      [guid(2), 'Private'],
      [guid(4), 'Alpha'],
      [guid(7), 'Zulu'],
    ]);
  });

  /*
   * `resolvePersonalProjectID` (elitea-main, social handler) has a branch
   * the legacy runtime does not: when the caller has no `project_user_<uid>`
   * project yet it answers the lowest-id project they hold a role in, so
   * `personal_project_id` can address an ORDINARY TEAM PROJECT. Renaming by id
   * alone replaced that project's real name with "Private" everywhere the
   * switcher's name is read.
   */
  it('keeps the real name of a personal-project id that addresses an ordinary project', () => {
    const projects = [project('00000003-0000-4000-8001-000000000000', 'Zulu'), project('00000001-0000-4000-8001-000000000000', 'Default Project')];
    const ordered = orderedProjectOptions(projects, guid(99), guid(1));
    // Still pinned — the ordering half of the old behaviour is unchanged.
    expect(ordered.map((p) => [p.id, p.name])).toEqual([
      [guid(1), 'Default Project'],
      [guid(3), 'Zulu'],
    ]);
  });

  it('keeps the real name of a public project id that addresses an ordinary project', () => {
    const projects = [project('00000003-0000-4000-8001-000000000000', 'Zulu'), project('00000001-0000-4000-8001-000000000000', 'Default Project')];
    const ordered = orderedProjectOptions(projects, guid(1));
    expect(ordered.map((p) => [p.id, p.name])).toEqual([
      [guid(1), 'Default Project'],
      [guid(3), 'Zulu'],
    ]);
  });

  it('substitutes the reserved names only when the row actually carries them', () => {
    const projects = [project('00000002-0000-4000-8001-000000000000', 'project_user_00000003-0000-4000-8001-000000000000'), project('00000001-0000-4000-8001-000000000000', 'promptlib_public')];
    const ordered = orderedProjectOptions(projects, guid(1), guid(2));
    expect(ordered.map((p) => p.name)).toEqual(['Public', 'Private']);
  });

  it('does not infer a personal project from its storage-name pattern', () => {
    const projects = [project('00000002-0000-4000-8001-000000000000', 'project_user_00000003-0000-4000-8001-000000000000'), project('00000001-0000-4000-8001-000000000000', 'promptlib_public')];
    const ordered = orderedProjectOptions(projects, guid(1));
    expect(ordered.map((p) => p.name)).toEqual(['Public', 'project_user_00000003-0000-4000-8001-000000000000']);
  });

  it('is a pure alphabetical sort when no project matches the public id', () => {
    const projects = [project('00000003-0000-4000-8001-000000000000', 'Zulu'), project('00000002-0000-4000-8001-000000000000', 'Alpha')];
    const ordered = orderedProjectOptions(projects, guid(999));
    expect(ordered.map((p) => p.name)).toEqual(['Alpha', 'Zulu']);
  });

  it('handles an empty project list', () => {
    expect(orderedProjectOptions([], guid(11))).toEqual([]);
  });

  it('matches the public project by its id', () => {
    const projects = [project('00000011-0000-4000-8001-000000000000', 'Public'), project('00000001-0000-4000-8001-000000000000', 'A')];
    expect(orderedProjectOptions(projects, guid(11)).map((p) => p.name)).toEqual(['Public', 'A']);
  });
});
