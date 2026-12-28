import { describe, expect, it } from 'vitest';

import { PERMISSIONS } from '@/shared/lib/permissions';

import { canCreate, isCreatable } from './createGate';

const base = { projectId: '00000002-0000-4000-8001-000000000000', personalProjectId: '00000005-0000-4000-8001-000000000000', creatingChat: false, isPublicProject: false } as const;

describe('canCreate', () => {
  it('needs any one of the kind\'s create permissions', () => {
    expect(canCreate('agents', { ...base, permissions: new Set([PERMISSIONS.applications.create]) })).toBe(true);
    expect(canCreate('agents', { ...base, permissions: new Set() })).toBe(false);
    expect(canCreate('mcps', { ...base, permissions: new Set([PERMISSIONS.toolkits.create]) })).toBe(true);
    expect(canCreate('chat', { ...base, permissions: new Set([PERMISSIONS.chat.folders.create]) })).toBe(true);
  });

  it('lets anyone who sees Artifacts create a bucket', () => {
    expect(canCreate('artifacts', { ...base, permissions: new Set() })).toBe(true);
  });

  it('creates nothing in the public project for a person with no personal project', () => {
    const permissions = new Set([PERMISSIONS.applications.create]);
    const inPublic = { ...base, permissions, projectId: '00000011-0000-4000-8001-000000000000', isPublicProject: true } as const;
    expect(canCreate('agents', { ...inPublic, personalProjectId: undefined })).toBe(false);
    expect(canCreate('artifacts', { ...inPublic, personalProjectId: '' })).toBe(false);
    expect(canCreate('agents', inPublic)).toBe(true);
  });

  it('holds a new chat while one is being created', () => {
    expect(canCreate('chat', { ...base, permissions: new Set([PERMISSIONS.chat.create]), creatingChat: true })).toBe(false);
  });

  it('has no rule for rows that create nothing', () => {
    expect(isCreatable('credentials')).toBe(false);
    expect(isCreatable('catalog')).toBe(false);
    expect(isCreatable('toString')).toBe(false);
    expect(canCreate('credentials', { ...base, permissions: new Set(Object.values(PERMISSIONS.toolkits)) })).toBe(false);
  });
});
