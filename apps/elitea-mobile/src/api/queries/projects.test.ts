import { createApiClient } from '@/api/client';
import type { BaseFetch } from '@/api/middleware';
import { PROJECT_LIST_SEGMENT, fetchProjects, groupProjects, resolveProjectSelection, selectableProjects, type Project } from '@/api/queries/projects';
import { __resetSessionForTests, setCredential, setSession } from '@/state/session';
import { gid } from '@/test/ids';

jest.mock('expo-secure-store', () => require('@/test/fakeSecureStore').fakeSecureStoreModule());

const ORIGIN = 'https://ai.example.com';
const P = (id: number, suspended = false): Project => ({ id: gid(id), name: `p${id}`, suspended });

describe('resolveProjectSelection', () => {
  const projects = [P(3, true), P(5), P(7)];

  it('keeps a valid selection', () => {
    expect(resolveProjectSelection(projects, gid(7))).toBe(gid(7));
  });

  it('falls back to the first non-suspended project when the id is unknown', () => {
    expect(resolveProjectSelection(projects, gid(99))).toBe(gid(5));
  });

  it('falls back when the selected project is suspended', () => {
    expect(resolveProjectSelection(projects, gid(3))).toBe(gid(5));
  });

  it('falls back when nothing is selected', () => {
    expect(resolveProjectSelection(projects, null)).toBe(gid(5));
  });

  it('returns null when no project is usable', () => {
    expect(resolveProjectSelection([P(3, true)], gid(3))).toBeNull();
    expect(resolveProjectSelection([], null)).toBeNull();
  });

  it('falls back to the personal project before the first one', () => {
    expect(resolveProjectSelection(projects, null, gid(7))).toBe(gid(7));
    expect(resolveProjectSelection(projects, gid(99), gid(7))).toBe(gid(7));
    // A kept selection wins over the personal project.
    expect(resolveProjectSelection(projects, gid(5), gid(7))).toBe(gid(5));
    // A personal project not in the list (or suspended) is not chosen.
    expect(resolveProjectSelection(projects, null, gid(3))).toBe(gid(5));
    expect(resolveProjectSelection(projects, null, gid(42))).toBe(gid(5));
  });

  it('hides suspended projects from the switcher', () => {
    expect(selectableProjects(projects).map((p) => p.id)).toEqual([gid(5), gid(7)]);
  });
});

describe('groupProjects', () => {
  // listProjects rows (ProjectWithGroups, client contract 1.2) after fetchProjects, with the
  // personal project named by getCurrentAuthor's personal_project_id.
  const list = [P(1), P(7), P(12), P(13, true)];

  it('puts the personal project first and the usable team projects after it', () => {
    expect(groupProjects(list, gid(7))).toEqual({ personal: P(7), team: [P(1), P(12)] });
  });

  it('lists everything as team projects until the personal project is known', () => {
    expect(groupProjects(list, null)).toEqual({ personal: null, team: [P(1), P(7), P(12)] });
    expect(groupProjects(list, gid(99))).toEqual({ personal: null, team: [P(1), P(7), P(12)] });
  });
});

describe('fetchProjects', () => {
  beforeEach(() => {
    __resetSessionForTests();
    setSession({ hydrated: true, serverOrigin: ORIGIN, projectId: gid(1) });
    setCredential({ kind: 'pat', token: 't' });
  });

  it('reads the list route and keeps id, name and suspended only', async () => {
    const urls: string[] = [];
    const fetch: BaseFetch = async (input) => {
      urls.push(input.url);
      return new Response(
        JSON.stringify([
          { id: gid(2), name: 'Alpha', suspended: false, owner_id: 1, plugins: [], groups: [] },
          { id: 0, name: 'bad id' },
          { id: 7, name: 'an old number' },
          { id: '7', name: 'an old number as text' },
          { id: gid(4), name: 'Beta', suspended: true },
        ]),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      );
    };
    const client = createApiClient({ origin: ORIGIN, auth: { kind: 'session' }, fetch });
    await expect(fetchProjects(client)).resolves.toEqual([
      { id: gid(2), name: 'Alpha', suspended: false },
      { id: gid(4), name: 'Beta', suspended: true },
    ]);
    expect(urls).toEqual([`${ORIGIN}/api/v2/projects/project/default/${PROJECT_LIST_SEGMENT}`]);
  });
});
