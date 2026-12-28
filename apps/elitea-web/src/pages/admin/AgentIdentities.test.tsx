/** Console › Agent registry › Agent identities (ADR-0039, issue 4133). */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { AdminAgentIdentities } from './AgentIdentities';
import {
  BINDING,
  BINDING_ID,
  DIGEST,
  EXTERNAL_ID,
  pick,
  recordWrites,
  refuseList,
  serveChoices,
  serveList,
  setField,
  signInAs,
} from './__tests__/agentGovernance';
import { renderAdminRoute } from './__tests__/testRouter';
import { enabledWriteControls, findViewOnlyNotice, serveConsoleLevel } from './__tests__/viewOnly';

const G = (n: number): string => `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;
const LIST = '*/console/agent_identities';
const EXTERNAL = '*/console/external_agent_identities';
const CHOICES = '*/console/agent_identities/choices';

/** The project, agent and version the create form chooses from. */
function serveCreateChoices(): URLSearchParams[] {
  return serveChoices(CHOICES, (params) => {
    if (params.get('kind') === 'project') return [{ id: G(7), name: 'Alpha' }, { id: G(8), name: 'Beta' }];
    if (params.get('kind') === 'agent') return params.get('project_id') === G(7) ? [{ id: G(31), name: 'Writer' }] : [];
    return params.get('application_id') === G(31) ? [{ id: G(4), name: 'v1', detail: 'draft' }] : [];
  });
}
const row = (): Promise<HTMLElement> => screen.findByTestId(`agent-identities-row-${BINDING_ID}`);
const button = (action: string): HTMLElement => screen.getByTestId(`agent-identities-${action}-${BINDING_ID}`);

beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example/api/v2' });
  serveConsoleLevel('write', 'agent-registry');
  signInAs('99');
});

afterEach(() => {
  resetGeneratedClient();
  signInAs(undefined);
});

describe('AdminAgentIdentities', () => {
  it('lists the identities with the agent, the state and the proposer', async () => {
    const reads = serveList(LIST, [BINDING]);
    renderAdminRoute(<AdminAgentIdentities />);
    const line = await row();
    expect(line).toHaveTextContent('Agent 00000031…, version 00000004…');
    expect(line).toHaveTextContent('Awaiting approval');
    expect(line).toHaveTextContent('Proposed by user 12');
    expect(screen.getByTestId(`agent-identities-agent-${BINDING_ID}`)).toHaveAttribute('href', '/app/00000007-0000-4000-8001-000000000000/agents/all/00000031-0000-4000-8001-000000000000');
    expect(reads[0]?.get('limit')).toBe('200');
    expect(screen.queryByTestId('agent-identities-limit')).toBeNull();
  });

  it('narrows the list by project and state', async () => {
    const reads = serveList(LIST, []);
    renderAdminRoute(<AdminAgentIdentities />);
    await screen.findByTestId('agent-identities-empty');
    setField('agent-identities-filter-project', 'seven');
    expect(screen.getByTestId('agent-identities-filter-show')).toBeDisabled();
    setField('agent-identities-filter-project', G(7));
    await userEvent.click(screen.getByTestId('agent-identities-filter-show'));
    await waitFor(() => expect(reads.at(-1)?.get('tenant_project_id')).toBe(G(7)));
    // A state change takes the typed project with it, without Show.
    setField('agent-identities-filter-project', G(9));
    setField('agent-identities-filter-state', 'active');
    await waitFor(() => expect(reads.at(-1)?.get('state')).toBe('active'));
    expect(reads.at(-1)?.get('tenant_project_id')).toBe(G(9));
  });

  it('says when the list is cut at the most rows one call returns', async () => {
    serveList(LIST, Array.from({ length: 200 }, (_, index) => ({ ...BINDING, id: `${BINDING_ID}-${index}` })));
    renderAdminRoute(<AdminAgentIdentities />);
    expect(await screen.findByTestId('agent-identities-limit', undefined, { timeout: 15_000 })).toHaveTextContent('newest 200');
  }, 30_000);

  it('approves after a confirmation, and only then', async () => {
    serveList(LIST, [BINDING]);
    const writes = recordWrites('*/console/agent_identities/*');
    renderAdminRoute(<AdminAgentIdentities />);
    await row();
    await userEvent.click(button('approve'));
    const dialog = await screen.findByTestId('agent-identities-confirm');
    expect(writes).toEqual([]);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Approve' }));
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.path).toBe(`/api/v2/console/agent_identities/${BINDING_ID}:approve`);
    await waitFor(() => expect(screen.queryByTestId('agent-identities-confirm')).toBeNull());
  });

  it('does not offer Approve to the person who proposed the identity', async () => {
    signInAs('12');
    serveList(LIST, [BINDING]);
    renderAdminRoute(<AdminAgentIdentities />);
    await row();
    expect(button('approve')).toBeDisabled();
    expect(screen.getByLabelText('You proposed this. A different administrator must approve it.')).toBeInTheDocument();
    expect(button('revoke')).toBeEnabled();
  });

  it('confirms a revocation with its consequences, sends nothing on Cancel, and shows a refusal', async () => {
    serveList(LIST, [{ ...BINDING, state: 'active' }]);
    const writes = recordWrites('*/console/agent_identities/*', { error: 'the binding is already revoked' }, 409);
    renderAdminRoute(<AdminAgentIdentities />);
    await row();
    await userEvent.click(button('revoke'));
    let dialog = await screen.findByTestId('agent-identities-confirm');
    expect(dialog).toHaveTextContent('This is final.');
    expect(dialog).toHaveTextContent('its mandates are revoked');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(screen.queryByTestId('agent-identities-confirm')).toBeNull());
    expect(writes).toEqual([]);

    await userEvent.click(button('revoke'));
    dialog = await screen.findByTestId('agent-identities-confirm');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Revoke' }));
    expect(await screen.findByTestId('agent-identities-confirm-error')).toHaveTextContent('the binding is already revoked');
    expect(writes[0]?.path).toBe(`/api/v2/console/agent_identities/${BINDING_ID}:revoke`);
  });

  it('offers no action on a revoked identity, and Suspend on an active one', async () => {
    serveList(LIST, [
      { ...BINDING, state: 'revoked' },
      { ...BINDING, id: `${BINDING_ID}-2`, state: 'active' },
    ]);
    renderAdminRoute(<AdminAgentIdentities />);
    expect(within(await row()).queryAllByRole('button')).toEqual([]);
    expect(screen.getByTestId(`agent-identities-suspend-${BINDING_ID}-2`)).toBeEnabled();
    expect(screen.queryByTestId(`agent-identities-approve-${BINDING_ID}-2`)).toBeNull();
    expect(screen.queryByTestId(`agent-identities-repin-${BINDING_ID}-2`)).toBeNull();
  });

  it('marks a changed definition and re-pins it after a confirmation', async () => {
    serveList(LIST, [{ ...BINDING, state: 'active', computed_definition_digest: 'cd'.repeat(32) }]);
    const writes = recordWrites('*/console/agent_identities/*');
    renderAdminRoute(<AdminAgentIdentities />);
    await row();
    expect(screen.getByTestId(`agent-identities-definition-${BINDING_ID}`)).toHaveAttribute('data-changed', 'true');
    await userEvent.click(button('repin'));
    const dialog = await screen.findByTestId('agent-identities-confirm');
    expect(dialog).toHaveTextContent('a different administrator must approve it');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Re-pin' }));
    await waitFor(() => expect(writes[0]?.path).toBe(`/api/v2/console/agent_identities/${BINDING_ID}:repin`));
  });

  it('proposes an identity from the form, and holds the button until the form is valid', async () => {
    serveList(LIST, []);
    serveCreateChoices();
    serveList(EXTERNAL, [
      { id: EXTERNAL_ID, mode: 'dedicated_agent', provider: 'entra', external_id: 'object-1', state: 'active' },
      { id: 'retired', mode: 'dedicated_agent', provider: 'entra', external_id: 'object-2', state: 'retired' },
    ]);
    const writes = recordWrites(LIST, BINDING as never, 201);
    renderAdminRoute(<AdminAgentIdentities />);
    await screen.findByTestId('agent-identities-empty');
    await userEvent.click(screen.getByTestId('agent-identities-create'));
    const dialog = await screen.findByTestId('agent-identity-create');
    const send = within(dialog).getByRole('button', { name: 'Send for approval' });
    await pick('agent-identity-project', 'Alpha');
    await pick('agent-identity-agent', 'Writer');
    await pick('agent-identity-version', 'v1 (draft)');
    setField('agent-identity-digest', '0'.repeat(64));
    expect(send).toBeDisabled();
    setField('agent-identity-digest', DIGEST.toUpperCase());
    // No approval is possible without an external identity, so none is sent.
    expect(send).toBeDisabled();
    await userEvent.click(within(dialog).getByRole('combobox', { name: /External identity/ }));
    expect(screen.queryByRole('option', { name: /object-2/ })).toBeNull();
    await userEvent.click(await screen.findByRole('option', { name: /object-1/ }));
    expect(send).toBeEnabled();
    await userEvent.click(send);
    await waitFor(() => expect(writes).toHaveLength(1));
    expect(writes[0]?.body).toEqual({
      tenant_project_id: G(7),
      application_id: G(31),
      application_version_id: G(4),
      definition_digest: DIGEST,
      mode: 'dedicated_agent',
      external_agent_identity_id: EXTERNAL_ID,
    });
    await waitFor(() => expect(screen.queryByTestId('agent-identity-create')).toBeNull());
  });

  it('chooses the project, agent and version by name, and clears what depended on a changed choice', async () => {
    serveList(LIST, []);
    serveList(EXTERNAL, []);
    const reads = serveCreateChoices();
    renderAdminRoute(<AdminAgentIdentities />);
    await screen.findByTestId('agent-identities-empty');
    await userEvent.click(screen.getByTestId('agent-identities-create'));
    const dialog = await screen.findByTestId('agent-identity-create');
    // The agent and the version wait for what they depend on, and read nothing.
    expect(screen.getByTestId('agent-identity-agent')).toBeDisabled();
    expect(screen.getByTestId('agent-identity-version')).toBeDisabled();
    expect(dialog).toHaveTextContent('Choose the project first.');
    expect(reads.map((read) => read.get('kind'))).not.toContain('agent');
    await pick('agent-identity-project', 'Alpha');
    await pick('agent-identity-agent', 'Writer');
    await pick('agent-identity-version', /v1/);
    const agentRead = reads.find((read) => read.get('kind') === 'agent');
    expect(agentRead?.get('project_id')).toBe(G(7));
    const versionRead = reads.find((read) => read.get('kind') === 'version');
    expect(versionRead?.get('project_id')).toBe(G(7));
    expect(versionRead?.get('application_id')).toBe(G(31));
    expect(screen.getByTestId('agent-identity-agent')).toHaveValue('Writer');
    // Another project: the agent and the version of the first are gone.
    await pick('agent-identity-project', 'Beta');
    expect(screen.getByTestId('agent-identity-agent')).toHaveValue('');
    expect(screen.getByTestId('agent-identity-version')).toBeDisabled();
    expect(screen.getByTestId('agent-identity-version')).toHaveValue('');
  }, 30_000);

  it('asks for a SPIFFE id for a runtime domain identity, and keeps the form open on a refusal', async () => {
    serveList(LIST, []);
    serveCreateChoices();
    serveList(EXTERNAL, [
      { id: EXTERNAL_ID, mode: 'runtime_domain_binding', provider: 'spire', external_id: 'object-3', state: 'pending_activation' },
    ]);
    const writes = recordWrites(LIST, { error: 'the policy does not allow this identity mode' }, 409);
    renderAdminRoute(<AdminAgentIdentities />);
    await screen.findByTestId('agent-identities-empty');
    await userEvent.click(screen.getByTestId('agent-identities-create'));
    const dialog = await screen.findByTestId('agent-identity-create');
    const send = within(dialog).getByRole('button', { name: 'Send for approval' });
    await pick('agent-identity-project', 'Alpha');
    await pick('agent-identity-agent', 'Writer');
    await pick('agent-identity-version', 'v1 (draft)');
    setField('agent-identity-digest', DIGEST);
    setField('agent-identity-mode', 'runtime_domain_binding');
    await userEvent.click(within(dialog).getByRole('combobox', { name: /External identity/ }));
    await userEvent.click(await screen.findByRole('option', { name: /object-3/ }));
    setField('agent-identity-workload', 'runtime');
    expect(send).toBeDisabled();
    setField('agent-identity-workload', 'spiffe://example.org/runtime');
    await userEvent.click(send);
    expect(await screen.findByTestId('agent-identity-create-error')).toHaveTextContent('does not allow this identity mode');
    expect(writes[0]?.body).toMatchObject({ mode: 'runtime_domain_binding', workload_identity: 'spiffe://example.org/runtime' });
  });

  it('stays open while the change is in flight, then shows the refusal and reloads the list', async () => {
    const reads = serveList(LIST, [{ ...BINDING, state: 'active' }]);
    let answer: () => void = () => undefined;
    const held = new Promise<void>((resolve) => {
      answer = resolve;
    });
    server.use(
      http.post('*/console/agent_identities/*', async () => {
        await held;
        return HttpResponse.json({ error: 'the binding changed' }, { status: 409 });
      }),
    );
    renderAdminRoute(<AdminAgentIdentities />);
    await row();
    await userEvent.click(button('suspend'));
    const dialog = await screen.findByTestId('agent-identities-confirm');
    expect(dialog).toHaveTextContent(DIGEST);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Suspend' }));
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Suspend' })).toBeDisabled());
    await userEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await userEvent.keyboard('{Escape}');
    const before = reads.length;
    answer();
    expect(await screen.findByTestId('agent-identities-confirm-error')).toHaveTextContent('the binding changed');
    await waitFor(() => expect(reads.length).toBeGreaterThan(before));
  });

  it('is view only at the read level', async () => {
    serveConsoleLevel('read', 'agent-registry');
    serveList(LIST, [{ ...BINDING, computed_definition_digest: 'cd'.repeat(32) }]);
    renderAdminRoute(<AdminAgentIdentities />);
    await row();
    await findViewOnlyNotice();
    expect(enabledWriteControls()).toEqual([]);
    expect(button('repin')).toBeDisabled();
    expect(screen.getByTestId('agent-identities-filter-show')).toBeEnabled();
  });

  it.each([
    [404, 'off', 'not enabled on this deployment'],
    [403, 'forbidden', 'do not let you read agent identities'],
    [503, 'error', 'the policy is unavailable'],
  ])('tells a %s answer apart, and offers no create', async (status, state, text) => {
    refuseList(LIST, status, 'the policy is unavailable');
    renderAdminRoute(<AdminAgentIdentities />);
    expect(await screen.findByTestId(`agent-identities-${state}`)).toHaveTextContent(text);
    expect(screen.queryByTestId('agent-identities-empty')).toBeNull();
    expect(screen.getByTestId('agent-identities-create')).toBeDisabled();
  });
});
