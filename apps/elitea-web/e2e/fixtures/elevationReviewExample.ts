/**
 * The 200 example of `getElevationReview` in `services/elitea-main/api/openapi/v2.yaml`, as the
 * visual spec serves it: the pinned container mounts only this app, not the contract.
 * `src/pages/admin/BreakGlassReview.test.tsx` asserts it still equals the contract example.
 */
export const ELEVATION_REVIEW_EXAMPLE = {
  elevation: {
    id: '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a',
    state: 'review_pending',
    path: 'approved',
    level: 'admin',
    reason_code: 'incident',
    reason: 'The model provider is down and the routing must be changed now.',
    ticket: 'INC-4711',
    duration_minutes: 60,
    person: {
      id: '00000000-0000-4000-8000-001000000012',
      name: 'Rui Responder',
      email: 'rui@example.com',
    },
    approver: {
      id: '00000000-0000-4000-8000-001000000011',
      name: 'Ada Admin',
      email: 'ada@example.com',
    },
    denial_reason_code: null,
    requested_at: '2026-11-25T10:00:00Z',
    request_expires_at: null,
    decided_at: '2026-11-25T10:05:00Z',
    started_at: '2026-11-25T10:06:00Z',
    expires_at: '2026-11-25T11:06:00Z',
    ended_at: '2026-11-25T10:40:00Z',
    end_reason: 'holder',
    review_state: 'review_pending',
    time_left_seconds: 0,
  },
  reviewers: [
    {
      id: '00000000-0000-4000-8000-001000000014',
      name: 'Sam Auditor',
      email: 'sam@example.com',
    },
  ],
  can_review: true,
  review: null,
  reviewer_changes: [],
  changes: {
    total: 2,
    rows: [
      {
        id: 90211,
        at: '2026-11-25T10:12:00Z',
        user_id: '00000000-0000-4000-8000-001000000012',
        action: 'gateway.provider.update',
        method: 'PUT',
        route: '/api/v2/admin/gateway/providers/administration/{providerID}',
        status: 200,
        entity_type: 'provider',
        entity_id: '00000000-0000-4000-8000-010000000007',
        entity_name: 'primary',
        flagged: true,
      },
      {
        id: 90207,
        at: '2026-11-25T10:08:00Z',
        user_id: '00000000-0000-4000-8000-001000000012',
        action: 'platform.setting.update',
        method: 'PUT',
        route: '/api/v2/admin/plugin_config_values/administration/{plugin}',
        status: 200,
        entity_type: null,
        entity_id: null,
        entity_name: null,
        flagged: false,
      },
    ],
  },
  reverts: [],
  provisional_grants: [
    {
      id: '0193a1c4-9b2e-7d01-8c11-4a5e6f7a8b9c',
      kind: 'role',
      person: {
        id: '00000000-0000-4000-8000-001000000015',
        name: 'Pat Partner',
        email: 'pat@example.com',
      },
      granted_by: {
        id: '00000000-0000-4000-8000-001000000012',
        name: 'Rui Responder',
        email: 'rui@example.com',
      },
      role: 'admin',
      project_id: null,
      project_role: null,
      granted_at: '2026-11-25T10:20:00Z',
      confirmed_at: null,
      confirmed_by: null,
    },
  ],
} as const;
