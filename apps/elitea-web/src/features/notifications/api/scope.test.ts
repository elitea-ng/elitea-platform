import { describe, expect, it } from 'vitest';

import { normalizeNotification, notificationScope } from './normalize';
import type { NotificationWire } from './notifications';

// Client contract 1.75 (ADR-0058 E11.5a, issue 2485): a platform notification
// names no project. The wire keeps `project_id` a required integer (0 for a
// platform row) and adds `scope`, which a reader parses leniently.
const wire: NotificationWire = {
  id: 9,
  event_type: 'personal_access_token_expiring',
  created_at: '2026-12-06T09:00:00Z',
  is_seen: false,
};

describe('notificationScope', () => {
  it('trusts a known scope', () => {
    expect(notificationScope({ scope: 'platform', project_id: '00000000-0000-4000-8001-000000000000' })).toBe('platform');
    expect(notificationScope({ scope: 'project', project_id: '00000007-0000-4000-8001-000000000000' })).toBe('project');
  });

  it('falls back to project_id when the server sends no scope (before 1.75)', () => {
    expect(notificationScope({ project_id: '00000000-0000-4000-8001-000000000000' })).toBe('platform');
    expect(notificationScope({ project_id: '00000000-0000-4000-8001-000000000000' })).toBe('platform');
    expect(notificationScope({ project_id: '00000007-0000-4000-8001-000000000000' })).toBe('project');
  });

  it('reads an unknown scope by project_id instead of failing', () => {
    expect(notificationScope({ scope: 'tenant', project_id: '00000000-0000-4000-8001-000000000000' })).toBe('platform');
    expect(notificationScope({ scope: 'tenant', project_id: '00000003-0000-4000-8001-000000000000' })).toBe('project');
  });
});

describe('normalizeNotification scope', () => {
  it('keeps no project on a platform notification', () => {
    const result = normalizeNotification({ ...wire, project_id: '00000000-0000-4000-8001-000000000000', scope: 'platform' });
    expect(result.scope).toBe('platform');
    expect('projectId' in result).toBe(false);
  });

  it('treats project_id 0 without scope as a platform notification', () => {
    const result = normalizeNotification({ ...wire, project_id: '00000000-0000-4000-8001-000000000000' });
    expect(result.scope).toBe('platform');
    expect('projectId' in result).toBe(false);
  });

  it('keeps the project of a project notification', () => {
    const result = normalizeNotification({ ...wire, event_type: 'run_finished', project_id: '00000007-0000-4000-8001-000000000000', scope: 'project' });
    expect(result.scope).toBe('project');
    expect(result.projectId).toBe('00000007-0000-4000-8001-000000000000');
  });
});
