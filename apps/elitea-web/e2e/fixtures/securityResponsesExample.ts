/**
 * The responses the visual spec and the journey serve on
 * `GET /console/security_signal_responses` (ADR-0058 E5.14c, issue 2677),
 * from the `v2.yaml` `SecuritySignalResponseList` example: one active
 * throttle a rule started. The pinned container mounts only this app, not
 * the contract; `src/pages/admin/SecurityResponses.test.tsx` asserts this
 * still matches the contract example.
 */
export const SECURITY_RESPONSES_EXAMPLE = {
  responses: [
    {
      id: '00000000-0000-4000-8000-010000000041',
      kind: 'throttle_user',
      state: 'active',
      cause: 'rule',
      rule_id: 'derived.authz_probe',
      signal_id: '6f1e0a2b-3c4d-4e5f-8a9b-0c1d2e3f4a5b',
      subject: '3b7c9e2a-1d4f-4a6b-8c0e-2f5a7d9b1c3e',
      requests_per_min: 5,
      started_at: '2026-12-10T09:30:00Z',
      expires_at: '2026-12-10T10:30:00Z',
      ended_at: null,
      ended_by: null,
      end_failures: 0,
    },
  ],
};
