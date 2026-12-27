import { describe, expect, it } from 'vitest';

import { planCardOf } from './planOutput';

const ID = 'pl_0123456789abcdef0123456789abcdef';
const PLAN = {
  plan_id: ID,
  state: 'ready',
  tool: 'plan_set_budget',
  summary: 'Set a budget of 50 for Team Blue',
  steps: [
    { summary: 'Set the monthly budget', status: 'pending' },
    { summary: 'Remove the old alert', danger: 'Removes an alert', status: 'pending' },
  ],
  expires_at: '2026-12-22T10:30:00Z',
  console_url: 'https://evil.example/console/plans/x',
};

describe('the plan card of a tool result', () => {
  it('reads title, steps, warnings and expiry', () => {
    expect(planCardOf('plan_set_budget', PLAN)).toEqual({
      id: ID,
      title: 'Set a budget of 50 for Team Blue',
      steps: ['Set the monthly budget', 'Remove the old alert'],
      warnings: ['Removes an alert'],
      expiresAt: '2026-12-22T10:30:00Z',
    });
  });

  it.each([
    ['JSON text', JSON.stringify(PLAN)],
    ['a protocol answer with structured content', { structuredContent: PLAN }],
    ['a protocol answer with a text part', { content: [{ type: 'text', text: JSON.stringify(PLAN) }] }],
    ['a list of one', [PLAN]],
  ])('reads %s', (_name, output) => {
    expect(planCardOf('plan_set_budget', output)?.id).toBe(ID);
  });

  it('reads the result of the tool the worker offers to call a console tool by name', () => {
    expect(planCardOf('call_console_tool', PLAN)?.id).toBe(ID);
    expect(planCardOf('call_console_tool', { users: [] })).toBeNull();
  });

  it('never follows the address in the result', () => {
    expect(JSON.stringify(planCardOf('plan_set_budget', PLAN))).not.toContain('evil.example');
  });

  it.each([
    ['a tool that is not a plan tool', 'list_users', PLAN],
    ['a name that is not text', undefined, PLAN],
    ['an id of another form', 'plan_set_budget', { ...PLAN, plan_id: '../../evil' }],
    ['an id with capitals', 'plan_set_budget', { ...PLAN, plan_id: ID.toUpperCase() }],
    ['text that is not JSON', 'plan_set_budget', 'a plan was made'],
    ['an empty result', 'plan_set_budget', null],
  ])('is no card for %s', (_name, tool, output) => {
    expect(planCardOf(tool, output)).toBeNull();
  });

  it('leaves out an expiry that is not a time', () => {
    expect(planCardOf('plan_set_budget', { ...PLAN, expires_at: 'soon' })?.expiresAt).toBeNull();
  });
});
