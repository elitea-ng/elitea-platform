import { describe, expect, it } from 'vitest';

import type { AdminProjectRow } from './api/adminProjectsApi';
import { classifyProjectRow } from './ProjectListEditor';

function row(overrides: Partial<AdminProjectRow>): AdminProjectRow {
  return {
    id: '00000001-0000-4000-8001-000000000000',
    name: 'Team Alpha',
    owner_id: '00000001-0000-4000-8001-000000000000',
    owner_name: 'owner',
    admin_names: [],
    status: 'active',
    suspended: false,
    create_success: true,
    is_personal: false,
    ...overrides,
  };
}

describe('classifyProjectRow (A1, ELITEA-0016)', () => {
  it('is "public" for the well-known public project id, even if it also looks personal', () => {
    expect(classifyProjectRow(row({ id: '00000005-0000-4000-8001-000000000000', is_personal: true }), '00000005-0000-4000-8001-000000000000')).toBe('public');
  });

  it('is "private" for a personal project that is not the public one', () => {
    expect(classifyProjectRow(row({ id: '00000009-0000-4000-8001-000000000000', is_personal: true }), '5')).toBe('private');
  });

  it('is "team" for everything else', () => {
    expect(classifyProjectRow(row({ id: '00000009-0000-4000-8001-000000000000', is_personal: false }), '5')).toBe('team');
  });
});
