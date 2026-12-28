/**
 * The notification routes the visual spec serves on
 * `GET /console/security_signal_routes` (ADR-0058 E5.6d, issue 2673), from the
 * `v2.yaml` `SecuritySignalRouteList` example: the default route with the
 * floor types. The pinned container mounts only this app, not the contract;
 * `src/pages/admin/SecurityRoutes.test.tsx` asserts this still matches the
 * contract example.
 */
export const SECURITY_ROUTES_EXAMPLE = {
  routes: [
    {
      id: '00000000-0000-4000-8000-010000000001',
      name: 'Default security route',
      enabled: true,
      is_default: true,
      min_severity: 'high',
      min_confidence: 'medium',
      categories: [],
      project_ids: [],
      include_platform: false,
      include_floor_types: true,
      include_derived: true,
      recipients: { kind: 'permission', permission: 'security.signals.view', roles: [], user_ids: [], user_count: 0 },
      channels: ['bell', 'email'],
      rate_cap_per_hour: 20,
      digest_hour_utc: 8,
      created_at: '2026-12-01T08:00:00Z',
      updated_at: '2026-12-01T08:00:00Z',
    },
  ],
  floor_types: ['platform.control_disabled', 'platform.signal_dropped'],
};
