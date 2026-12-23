/**
 * The 200 examples of `getAgentPlan` and `getAgentPlanSlot` in
 * `services/elitea-main/api/openapi/v2.yaml`, as the visual specs serve them: the pinned
 * container mounts only this app, not the contract. `src/pages/admin/AgentPlan.test.tsx`
 * and `AgentPlanSlot.test.tsx` assert that they still equal the contract examples.
 */
export const AGENT_PLAN_EXAMPLE = {
  id: 'pl_4f9c1d2e3a4b5c6d7e8f901234567890',
  state: 'ready',
  decision: 'confirm',
  tool: 'plan_set_budget',
  client: 'com.example.coding-agent',
  via: 'mcp',
  level: 'dangerous',
  console_only: false,
  summary: 'Set the monthly budget of project 12.',
  target: 'Team Blue',
  people: null,
  projects: 1,
  steps: [
    {
      index: 0,
      kind: 'budget_project',
      summary: 'Set the budget of project 12.',
      danger: 'dangerous',
      console_only: false,
      grants_access: false,
      status: 'not_run',
      error_code: '',
      created_id: '',
    },
  ],
  slots: [],
  diff: [{ step: 0, field: 'limit_usd', before: 100, after: 250 }],
  digest: '3b1f0a2c9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a',
  confirmation: null,
  outcome_code: '',
  created_at: '2026-12-22T10:00:00Z',
  expires_at: '2026-12-22T10:30:00Z',
  closed_at: null,
};

export const AGENT_PLAN_SLOT_EXAMPLE = {
  plan_id: 'pl_4f9c1d2e3a4b5c6d7e8f901234567890',
  state: 'pending_slots',
  plan_summary: 'Add the provider Example.',
  step_summary: 'Create the provider Example.',
  danger: 'critical',
  slot: {
    step: 0,
    label: 'API key',
    filled: false,
    reference: false,
    takes_reference: true,
    fingerprint: '',
    changed_at: null,
  },
  open_slots: [0],
  expires_at: '2026-12-22T10:30:00Z',
};
