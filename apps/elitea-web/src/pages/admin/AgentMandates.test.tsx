/** Console › Agent registry › Mandates (ADR-0039, issue 4133). */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { AdminAgentMandates } from './AgentMandates';
import {
  BINDING,
  BINDING_ID,
  MANDATE,
  MANDATE_ID,
  pick,
  recordWrites,
  refuseList,
  serveChoices,
  serveList,
  setField,
  signInAs,
  tomorrow,
} from './__tests__/agentGovernance';
import { renderAdminRoute } from './__tests__/testRouter';
import { enabledWriteControls, findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

const LIST = '*/console/mandates';
const row = (): Promise<HTMLElement> => screen.findByTestId(`agent-mandates-row-${MANDATE_ID}`);
const button = (action: string): HTMLElement => screen.getByTestId(`agent-mandates-${action}-${MANDATE_ID}`);

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example/api/v2' });
  serveConsoleLevel('write', 'agent-registry');
  signInAs('99');
});

afterEach(() => {
  resetGeneratedClient();
  signInAs(undefined);
});

const PROJECT = '00000007-0000-4000-8001-000000000000';

describe('AdminAgentMandates', () => {
  it('lists the mandates with their authority, and filters by state', async () => {
    const reads = serveList(LIST, [{ ...MANDATE, kind: 'delegated_background', subject_user_id: '00000041-0000-4000-8001-000000000000' }]);
    renderAdminRoute(<AdminAgentMandates />);
    const line = await row();
    expect(line).toHaveTextContent('For a user, in the background');
    expect(line).toHaveTextContent('For user 00000041…');
    expect(line).toHaveTextContent('jira.issue.read');
    setField('agent-mandates-filter-state', 'suspended');
    await waitFor(() => expect(reads.at(-1)?.get('state')).toBe('suspended'));
  });

  it('shows no mandates as empty', async () => {
    serveList(LIST, []);
    renderAdminRoute(<AdminAgentMandates />);
    expect(await screen.findByTestId('agent-mandates-empty')).toHaveTextContent('No mandates match');
  });

  it.each([
    ['proposed', 'approve', 'Approve', 'until it ends'],
    ['active', 'suspend', 'Suspend', 'stop at their next check'],
    ['active', 'revoke', 'Revoke', 'This is final.'],
    ['expired', 'revoke', 'Revoke', 'This is final.'],
  ])('changes a mandate that is %s with %s after a confirmation', async (state, action, name, text) => {
    serveList(LIST, [{ ...MANDATE, state }]);
    const writes = recordWrites('*/console/mandates/*');
    renderAdminRoute(<AdminAgentMandates />);
    await row();
    await userEvent.click(button(action));
    const dialog = await screen.findByTestId('agent-mandates-confirm');
    expect(dialog).toHaveTextContent(text);
    expect(writes).toEqual([]);
    await userEvent.click(within(dialog).getByRole('button', { name }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.path).toBe(`/api/v2/console/mandates/${MANDATE_ID}:${action}`);
  });

  it('offers only Revoke on an expired mandate', async () => {
    serveList(LIST, [{ ...MANDATE, state: 'expired' }]);
    renderAdminRoute(<AdminAgentMandates />);
    expect(within(await row()).getAllByRole('button').map((entry) => entry.textContent)).toEqual(['Revoke']);
  });

  it('does not offer Approve to the person who created the mandate, and shows a refused approval', async () => {
    serveList(LIST, [MANDATE, { ...MANDATE, id: `${MANDATE_ID}-2`, issued_by: '99' }]);
    recordWrites('*/console/mandates/*', { error: 'the agent identity binding is not active' }, 409);
    renderAdminRoute(<AdminAgentMandates />);
    await row();
    expect(screen.getByTestId(`agent-mandates-approve-${MANDATE_ID}-2`)).toBeDisabled();
    await userEvent.click(button('approve'));
    await userEvent.click(within(await screen.findByTestId('agent-mandates-confirm')).getByRole('button', { name: 'Approve' }));
    expect(await screen.findByTestId('agent-mandates-confirm-error')).toHaveTextContent('binding is not active');
  });

  it('issues a mandate for a user, and holds the button until the form is valid', async () => {
    serveList(LIST, []);
    const identities = serveList('*/console/agent_identities', [BINDING]);
    serveChoices('*/console/agent_identities/choices', [{ id: PROJECT, name: 'Alpha' }]);
    const writes = recordWrites(LIST, MANDATE as never, 201);
    renderAdminRoute(<AdminAgentMandates />);
    await screen.findByTestId('agent-mandates-empty');
    await userEvent.click(screen.getByTestId('agent-mandates-create'));
    const dialog = await screen.findByTestId('agent-mandate-create');
    const send = within(dialog).getByRole('button', { name: 'Send for approval' });
    expect(identities).toEqual([]);
    await pick('agent-mandate-project', 'Alpha');
    await waitFor(() => expect(identities).toHaveLength(1));
    await userEvent.click(within(dialog).getByRole('combobox', { name: /Agent identity/ }));
    await userEvent.click(await screen.findByRole('option', { name: /Agent 00000031…/ }));
    setField('agent-mandate-kind', 'delegated_background');
    setField('agent-mandate-operations', 'jira.issue.read, jira.issue.read');
    const until = tomorrow();
    setField('agent-mandate-expires', until);
    setField('agent-mandate-starts', '2099-01-01T00:00');
    expect(dialog).toHaveTextContent('The start must be before the end.');
    setField('agent-mandate-starts', '');
    // A mandate for a user must name the user.
    expect(send).toBeDisabled();
    setField('agent-mandate-user', '00000041-0000-4000-8001-000000000000');
    expect(send).toBeEnabled();
    await userEvent.click(send);
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.body).toEqual({
      tenant_project_id: PROJECT,
      kind: 'delegated_background',
      agent_binding_id: BINDING_ID,
      subject_user_id: '00000041-0000-4000-8001-000000000000',
      operation_scopes: ['jira.issue.read'],
      expires_at: new Date(until).toISOString(),
    });
  }, 30_000);

  it('is view only at the read level', async () => {
    serveConsoleLevel('read', 'agent-registry');
    serveList(LIST, [{ ...MANDATE, state: 'active' }]);
    renderAdminRoute(<AdminAgentMandates />);
    await row();
    await findViewOnlyNotice();
    expect(enabledWriteControls()).toEqual([]);
  });

  it.each([
    [404, 'off', 'not enabled on this deployment'],
    [403, 'forbidden', 'do not let you read mandates'],
    [503, 'error', 'the policy is unavailable'],
  ])('tells a %s answer apart, and offers no create', async (status, state, text) => {
    refuseList(LIST, status, 'the policy is unavailable');
    renderAdminRoute(<AdminAgentMandates />);
    expect(await screen.findByTestId(`agent-mandates-${state}`)).toHaveTextContent(text);
    expect(screen.getByTestId('agent-mandates-create')).toBeDisabled();
  });
});
