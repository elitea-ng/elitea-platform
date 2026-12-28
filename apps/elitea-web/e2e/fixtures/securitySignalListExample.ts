/**
 * The 200 examples of `listSecuritySignals` and `getSecuritySignal` in
 * `services/elitea-main/api/openapi/v2.yaml` (ADR-0058 E5.4a), as the visual
 * spec serves them. `src/pages/admin/SecuritySignals.test.tsx` asserts they
 * still equal the contract examples.
 */
export const SECURITY_SIGNAL_LIST_EXAMPLE = {
  signals: [
    {
      signal_id: '9d4c2b1a-8e7f-4d6c-b5a4-3c2d1e0f9a8b',
      project_id: '254d24d7-d582-43db-8eba-218657890e39',
      time: '2026-12-07T09:41:12.204518Z',
      recorded_at: '2026-12-07T09:41:12.310204Z',
      type: 'prompt.injection',
      category: 'prompt',
      severity: 'high',
      confidence: 'medium',
      disposition: 'blocked',
      origin: 'server',
      actor: {
        type: 'user',
        id: '3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31',
        role: 'affected'
      },
      target: {
        type: 'application',
        id: '66c32f2a-cf41-4b52-9e60-419965a1015e',
        release_id: '00000000-0000-4000-8000-006000000012'
      },
      count: 1,
      floor: false,
      derived: false,
      correlation: {
        execution_id: '6a1d2c3b-7e8f-4a5b-9c0d-1e2f3a4b5c6d',
        conversation_id: '0b9c8d7e-6f5a-4b3c-8d2e-1f0a9b8c7d6e',
        trace_id: '4bf92f3577b34da6a3ce929d0e0e4736'
      },
      triage_state: 'new'
    },
    {
      signal_id: '1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d',
      project_id: null,
      time: '2026-12-07T08:02:44.118300Z',
      recorded_at: '2026-12-07T08:02:44.120911Z',
      type: 'platform.control_disabled',
      category: 'platform',
      severity: 'high',
      confidence: null,
      disposition: null,
      origin: 'server',
      actor: {
        type: 'system',
        id: 'elitea-main',
        role: 'subject'
      },
      target: null,
      count: 1,
      floor: true,
      derived: false,
      correlation: {
        execution_id: null,
        conversation_id: null,
        trace_id: null
      },
      triage_state: 'new'
    }
  ],
  next_cursor: 'MTc2NTA5NDU2NDExODMwMC40MTI'
};

export const SECURITY_SIGNAL_DETAIL_EXAMPLE = {
  signal_id: '5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f',
  project_id: '254d24d7-d582-43db-8eba-218657890e39',
  time: '2026-12-07T09:45:00.000000Z',
  recorded_at: '2026-12-07T09:45:00.081342Z',
  type: 'derived.prompt_attack_burst',
  category: 'derived',
  severity: 'high',
  confidence: null,
  disposition: null,
  origin: 'server',
  actor: {
    type: 'user',
    id: '3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31',
    role: 'subject'
  },
  target: null,
  count: 3,
  floor: false,
  derived: true,
  correlation: {
    execution_id: null,
    conversation_id: null,
    trace_id: null
  },
  triage_state: 'new',
  signal: {
    type: 'derived.prompt_attack_burst',
    taxonomy_version: '1.10.0',
    category: 'derived',
    severity: 'high',
    count: 3,
    first_seen: '2026-12-07T09:41:12.204518Z',
    last_seen: '2026-12-07T09:44:51.902114Z',
    folded: [
      '9d4c2b1a-8e7f-4d6c-b5a4-3c2d1e0f9a8b',
      '2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e',
      '7e8f9a0b-1c2d-4e3f-8a4b-5c6d7e8f9a0b'
    ],
    origin: 'server'
  },
  contributing_signal_ids: [
    '9d4c2b1a-8e7f-4d6c-b5a4-3c2d1e0f9a8b',
    '2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e',
    '7e8f9a0b-1c2d-4e3f-8a4b-5c6d7e8f9a0b'
  ]
};
